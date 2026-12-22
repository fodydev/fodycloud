// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/service"
)

// An app's pages: one tab each, under a shared header (_apphead.html) with
// its status, addresses and actions. Overview is /apps/{name}; the others
// are /apps/{name}/{tab}. Plain links: they work without JavaScript.
type appTab struct{ ID, Label, Template string }

var appTabs = []appTab{
	{"", "Overview", "app"},
	{"logs", "Logs", "applogs"},
	{"settings", "Settings", "appsettings"},
	{"domains", "Domains", "appdomains"},
	{"advanced", "Advanced", "appadvanced"},
}

func findTab(id string) (appTab, bool) {
	for _, t := range appTabs {
		if t.ID == id {
			return t, true
		}
	}
	return appTab{}, false
}

// appState is what the header shows and polls on: "moving" during a move,
// else the app's status.
func appState(a *service.App) string {
	if a.Moving {
		return "moving"
	}
	return a.Status
}

// transitional states change by themselves: the header polls while the app
// is in one (or a deployment runs), and stops once it settles.
func transitional(a *service.App, latest *service.Deployment) bool {
	switch appState(a) {
	case "moving", "detecting", "queued", "building", "deploying":
		return true
	}
	return latest != nil && (latest.Status == "queued" || latest.Status == "building" || latest.Status == "deploying")
}

// anyTransitional reports whether one of the apps is in a transitional
// state (the apps table then polls itself).
func anyTransitional(apps []*service.App) bool {
	for _, a := range apps {
		if transitional(a, nil) {
			return true
		}
	}
	return false
}

// needsReload reports whether the page must reload rather than swap its
// header: the state it shows (analysing, moving) has cards of its own, and
// the app left it.
func needsReload(shown, state string) bool {
	return (shown == "detecting" || shown == "moving") && shown != state
}

// appData loads what a tab of the app shows. posted holds a failed form's
// values, shown again (nil otherwise).
func (w *Web) appData(r *http.Request, u *auth.User, name string, tab appTab, posted map[string]string) (map[string]any, error) {
	ctx := r.Context()
	app, err := w.Svc.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	deps, _ := w.Svc.ListDeployments(ctx, u, name, 10)
	info, _ := w.Svc.PlanInfo(ctx, u)
	var latest, move *service.Deployment
	if len(deps) > 0 {
		latest = deps[0]
	}
	if app.Moving { // the move under way, shown with its progress
		for _, d := range deps {
			if d.Kind == "move" && slices.Contains([]string{"queued", "building", "deploying"}, d.Status) {
				move = d
				break
			}
		}
	}
	if posted == nil {
		posted = map[string]string{}
	}
	data := map[string]any{"App": app, "Deployments": deps, "Latest": latest, "Move": move, "Plan": info, "Regions": w.regions(ctx),
		"Tab": tab.ID, "Tabs": appTabs, "State": appState(app), "Live": transitional(app, latest), "Posted": posted}
	form := func() stackForm {
		if posted["language"] != "" {
			return postedStackForm(app, posted)
		}
		return newStackForm(app, "", "", nil)
	}
	switch tab.ID {
	case "logs":
		if id, log, err := w.Svc.PreviousRuntimeLog(ctx, u, name); err == nil && id != 0 {
			data["Previous"] = map[string]any{"ID": id, "Log": log}
		}
	case "":
		rng := r.URL.Query().Get("range")
		if !slices.Contains(service.MetricRanges, rng) {
			rng = "24h"
		}
		metrics, err := w.Svc.AppMetrics(ctx, u, name, rng)
		if err != nil {
			w.Log.Error("app metrics", "app", name, "err", err)
		}
		data["Charts"], data["Range"], data["Ranges"], data["Form"] = metricCharts(metrics), rng, service.MetricRanges, form()
	case "settings", "advanced":
		services, err := w.Svc.Services(ctx, u, name)
		if err != nil {
			w.Log.Error("app services", "app", name, "err", err)
		}
		rows := storageRows(services, info.Limits)
		data["Services"], data["MoveCopies"] = rows, moveCopies(rows)
		if tab.ID == "settings" {
			data["Sizes"] = sizeOptions(app, info)
			env, _ := w.Svc.ListEnv(ctx, u, name, false)
			data["Env"], data["EnvKeys"], data["Form"] = env, strings.Join(slices.Sorted(maps.Keys(env)), " "), form()
		} else {
			nextMove, err := w.Svc.NextMoveAt(ctx, u, name)
			if err != nil {
				w.Log.Error("next move", "app", name, "err", err)
			}
			data["NextMove"] = nextMove
		}
	}
	return data, nil
}

// postedStackForm is the stack form as the student filled it in.
func postedStackForm(app *service.App, p map[string]string) stackForm {
	dir := p["root_dir"]
	f := newStackForm(app, p["language"], p["framework"], &dir)
	f.Stack.Version, f.Stack.BuildCommand, f.Stack.StartCommand, f.Stack.PublishDir = p["version"], p["build_command"], p["start_command"], p["publish_dir"]
	return f
}

func (w *Web) appPageRoutes(mux *http.ServeMux) {
	show := func(tab appTab) http.HandlerFunc {
		return w.authed(func(rw http.ResponseWriter, r *http.Request, u *auth.User) {
			data, err := w.appData(r, u, r.PathValue("name"), tab, nil)
			if err != nil {
				http.NotFound(rw, r)
				return
			}
			rw.Header().Set("Cache-Control", "no-store") // connection URLs contain passwords
			w.render(rw, r, tab.Template, data["App"].(*service.App).Name, u, data)
		})
	}
	for _, tab := range appTabs {
		path := "GET /apps/{name}"
		if tab.ID != "" {
			path += "/" + tab.ID
		}
		mux.HandleFunc(path, show(tab))
	}
	// The header alone, polled while the app is in a transitional state
	// (?shown: the state the page shows). Leaving a state with a card of its
	// own reloads the page (HX-Refresh).
	mux.HandleFunc("GET /apps/{name}/head", w.authed(func(rw http.ResponseWriter, r *http.Request, u *auth.User) {
		tab, ok := findTab(r.URL.Query().Get("tab"))
		if !ok {
			tab = appTabs[0]
		}
		data, err := w.appData(r, u, r.PathValue("name"), appTab{ID: tab.ID, Label: tab.Label, Template: "apphead"}, nil)
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		if needsReload(r.URL.Query().Get("shown"), data["State"].(string)) {
			rw.Header().Set("HX-Refresh", "true")
			rw.WriteHeader(http.StatusNoContent)
			return
		}
		b, err := w.fragment("apphead", u, data)
		if err != nil {
			w.Log.Error("app header", "err", err)
			http.Error(rw, "error", http.StatusInternalServerError)
			return
		}
		if unchanged(rw, r, b) {
			return
		}
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		rw.Write(b) //nolint:errcheck
	}))
}

// fragment renders a page's "partial" template alone (an htmx poll's answer).
func (w *Web) fragment(name string, u *auth.User, data any) ([]byte, error) {
	var b bytes.Buffer
	p := page{User: u, BaseDomain: w.BaseDomain, Data: data, Site: "dashboard", sites: w.sites, Nav: name}
	err := w.pages[name].ExecuteTemplate(&b, "partial", p)
	return b.Bytes(), err
}

// sizeOption is one choice of the Size card.
type sizeOption struct {
	Value, Label string
	Selected     bool
	Fits         bool // within the account's budget, with the other apps
}

// sizeOptions lists the plan's sizes for an app, marking the ones that fit
// beside what the account's other apps hold (service/budget.go).
func sizeOptions(app *service.App, info *service.PlanInfo) []sizeOption {
	p := info.Limits
	others := info.MemoryUsed
	if app.Status != "stopped" {
		others -= p.SizeBytes(app.Memory)
	}
	var out []sizeOption
	for _, s := range p.Sizes() {
		lim := p.ForApp(s)
		out = append(out, sizeOption{
			Value:    s,
			Label:    service.HumanBytes(p.SizeBytes(s)) + " · " + strconv.FormatFloat(lim.CPUs, 'f', -1, 64) + " vCPU",
			Selected: p.SizeBytes(s) == p.SizeBytes(app.Memory),
			Fits:     app.Status == "stopped" || others+p.SizeBytes(s) <= info.MemoryTotal,
		})
	}
	return out
}

// actionTab is the tab an app action belongs to: where its form is, so where
// the student goes back after it, or sees it again after an error. A form's
// hidden "tab" field wins (the header's actions are on every tab).
func actionTab(path string, r *http.Request) appTab {
	if t, ok := findTab(r.FormValue("tab")); ok && r.Form.Has("tab") {
		return t
	}
	switch {
	case path == "env" || path == "health-check" || path == "size" || strings.HasPrefix(path, "services/"):
		return appTabs[2]
	case strings.HasPrefix(path, "domains"):
		return appTabs[3]
	case path == "delete":
		return appTabs[4]
	}
	return appTabs[0]
}

// tabURL is a tab's address.
func tabURL(app string, t appTab) string {
	if t.ID == "" {
		return "/apps/" + app
	}
	return "/apps/" + app + "/" + t.ID
}

// postedValues are a failed app form's fields, shown again (never a
// confirmation word or a password).
func postedValues(r *http.Request) map[string]string {
	m := map[string]string{}
	for k := range r.PostForm {
		if k != "confirm" && k != "password" {
			m[k] = r.PostForm.Get(k)
		}
	}
	return m
}
