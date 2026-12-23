// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves the server-rendered dashboard (html/template + htmx).
package web

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/api"
	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/config"
	"github.com/fodydev/fodycloud/internal/oauth"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
	"github.com/fodydev/fodycloud/internal/stacks"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

//go:embed templates/*.html
var templateFS embed.FS

// Web serves the dashboard.
type Web struct {
	Svc           *service.Service
	Auth          *auth.Store
	API           *api.API
	Log           *slog.Logger
	BaseDomain    string
	SecureCookies bool
	// Operator names who runs the platform, in the legal policies.
	Operator config.Operator

	// The running version and where its source is (<domain>/source).
	Version       string
	SourceURL     string // the public repository
	SourceArchive string // path of the exact source archive ("" or missing = none)

	// Abuse protection (nil disables a limit).
	LoginLimiter  *ratelimit.Limiter // per client IP
	SignupLimiter *ratelimit.Limiter // per client IP (also used for password-reset requests)
	WakeLimiter   *ratelimit.Limiter // per client IP
	Lockout       *ratelimit.Lockout // per account, after failed logins

	// Forges students can sign in with (nil or empty: email and password only).
	Forges *oauth.Registry

	// Regions. PingHost is this server's latency probe
	// (appsdns.PingHandler), "" without the apps' DNS. StatusPage serves
	// status.<domain> from Svc.Status, and this server's copy host,
	// StatusCopyHost, with the same live page.
	PingHost       string
	StatusPage     bool
	StatusCopyHost string

	sites     sites.Sites
	pages     map[string]*template.Template
	docs      map[string]*docPage // /docs on the home site and the dashboard
	adminDocs map[string]*docPage // admin.<domain>/docs
	legalDocs map[string]*docPage // <domain>/legal, rendered for legalDate
	legalMu   sync.Mutex
	legalDate string    // the policies' effective date legalDocs show
	homeCache homeCache // the home page's data (home.go)
}

// limited applies an optional per-IP limiter; it writes a 429 when refused.
func (w *Web) limited(l *ratelimit.Limiter, name string, rw http.ResponseWriter, r *http.Request) bool {
	if l == nil {
		return false
	}
	if ok, wait := l.Allow(ratelimit.ClientIP(r)); !ok {
		w.log().Info("rate limited", "limit", name, "ip", ratelimit.ClientIP(r), "path", r.URL.Path, "request_id", requestID(r))
		ratelimit.TooMany(rw, wait, "Too many requests, please slow down.")
		return true
	}
	return false
}

var funcs = template.FuncMap{
	"asset": func(name string) string { return "/static/" + name + "?v=" + assetVersions[name] },
	"dict": func(kv ...any) (map[string]any, error) {
		if len(kv)%2 != 0 {
			return nil, errors.New("dict needs key/value pairs")
		}
		m := make(map[string]any, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			k, ok := kv[i].(string)
			if !ok {
				return nil, errors.New("dict keys must be strings")
			}
			m[k] = kv[i+1]
		}
		return m, nil
	},
	"date": func(t any) string {
		switch v := t.(type) {
		case time.Time:
			return v.Format("2006-01-02 15:04")
		case *time.Time:
			if v == nil {
				return "never"
			}
			return v.Format("2006-01-02")
		}
		return ""
	},
	"short": func(s string) string {
		if len(s) > 8 {
			return s[:8]
		}
		return s
	},
	"bytes":    service.HumanBytes,
	"duration": func(secs int64) string { return service.FormatDuration(time.Duration(secs) * time.Second) },
	"active": func(status string) bool {
		return status == "queued" || status == "building" || status == "deploying"
	},
	"stacklabel": func(s stacks.Stack) string {
		l, p, ok := stacks.Find(s.Language, s.Framework)
		switch {
		case !ok:
			return s.Language + " / " + s.Framework
		case l.ID == "static":
			return l.Label
		}
		return l.Label + " · " + p.Label
	},
	// size writes a plan's size ("512m", "5G") for people: "512 MB", "5 GB".
	"size": func(v string) string {
		if n, err := plans.ParseSize(v); err == nil && n > 0 {
			return service.HumanBytes(n)
		}
		return v
	},
	"join":        strings.Join,
	"statuslabel": statuspage.StatusLabel,
	"istrue":      func(b *bool) bool { return b != nil && *b },
	"utc":         func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	// localtime writes a time in UTC; static/app.js shows it in the reader's
	// time zone.
	"localtime": func(t any) template.HTML { return localTime(t, "2006-01-02 15:04 UTC", "") },
	"localdate": func(t any) template.HTML { return localTime(t, "2006-01-02", "date") },
	"ago":       ago,
	"list":      func(v ...string) []string { return v },
	// regionlabel is a region's label, or its name when unknown.
	"regionlabel": func(labels map[string]string, name string) string {
		if l := labels[name]; l != "" {
			return l
		}
		return name
	},
	// percent badges a resource's use: over 90% fails, over 75% warns.
	"level": func(pct float64) string {
		switch {
		case pct >= 90:
			return "failed"
		case pct >= 75:
			return "sleeping"
		}
		return "running"
	},
}

func localTime(v any, layout, mode string) template.HTML {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case *time.Time:
		if x == nil {
			return "never"
		}
		t = *x
	default:
		return ""
	}
	return template.HTML(fmt.Sprintf(`<time datetime="%s" data-local="%s">%s</time>`,
		t.UTC().Format(time.RFC3339), mode, template.HTMLEscapeString(t.UTC().Format(layout))))
}

// ago is a short "3 min ago" for recent times, else the date.
func ago(v any) string {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case *time.Time:
		if x == nil {
			return "never"
		}
		t = *x
	default:
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return t.UTC().Format("2006-01-02")
}

// Init parses the templates.
func (w *Web) Init() error {
	w.sites = sites.For(w.BaseDomain)
	if err := w.initDocs(); err != nil {
		return err
	}
	w.pages = map[string]*template.Template{}
	entries, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := strings.TrimSuffix(strings.TrimPrefix(e, "templates/"), ".html")
		if name == "layout" || strings.HasPrefix(name, "_") { // _*.html: partials shared by every page
			continue
		}
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/_*.html", e)
		if err != nil {
			return err
		}
		w.pages[name] = t
	}
	return nil
}

type page struct {
	Title      string
	User       *auth.User  // the signed-in student (dashboard pages)
	Admin      *auth.Admin // the signed-in admin (admin site pages)
	BaseDomain string
	OK, Err    string
	Data       any
	// NeedsVerification shows the "confirm your email" banner.
	NeedsVerification bool
	// Nav is the current page (template name), used to highlight the menu.
	Nav string
	// Site is the site serving the page ("admin" switches the menu).
	Site  string
	sites sites.Sites
	// Forges students can log in with (dashboard site only).
	Forges []*oauth.Provider
	// StatusURL is the status page's address ("" = no status page).
	StatusURL string
	// Notices are the incidents and maintenance of the student's regions.
	Notices []statuspage.Incident
	// Policy is the policies' update the student hasn't acknowledged.
	Policy *service.PolicyUpdate
}

// URL is the absolute address of a path on a site, for links between the
// platform's sites: {{.URL "docs" "/user/stacks"}}. Signed-in students read
// the guides inside the dashboard; everyone else on the home site.
func (p page) URL(site, path string) string {
	s := sites.ByName(site)
	if s == sites.Docs && p.User != nil && p.Site != "admin" {
		return p.sites.URL(sites.Dashboard, strings.TrimSuffix("/docs"+path, "/"))
	}
	return p.sites.URL(s, path)
}

// renderAdmin renders an admin-site page for a signed-in admin.
func (w *Web) renderAdmin(rw http.ResponseWriter, r *http.Request, name, title string, ad *auth.Admin, data any) {
	w.renderPage(rw, r, http.StatusOK, name, title, nil, ad, data)
}

func (w *Web) render(rw http.ResponseWriter, r *http.Request, name, title string, u *auth.User, data any) {
	w.renderPage(rw, r, http.StatusOK, name, title, u, nil, data)
}

// renderInvalid renders a form's page again after its submission failed:
// status 422, the values typed (in data) and the error, so nothing typed is
// lost, as a redirect would lose it.
func (w *Web) renderInvalid(rw http.ResponseWriter, r *http.Request, name, title string, u *auth.User, data any, err error) {
	p := w.newPage(rw, r, name, title, u, nil, data)
	p.OK, p.Err = "", w.errText(r, err)
	w.execute(rw, r, http.StatusUnprocessableEntity, name, p)
}

func (w *Web) renderPage(rw http.ResponseWriter, r *http.Request, code int, name, title string, u *auth.User, ad *auth.Admin, data any) {
	w.execute(rw, r, code, name, w.newPage(rw, r, name, title, u, ad, data))
}

func (w *Web) newPage(rw http.ResponseWriter, r *http.Request, name, title string, u *auth.User, ad *auth.Admin, data any) page {
	p := page{Admin: ad, Title: title, User: u, BaseDomain: w.BaseDomain, Data: data,
		NeedsVerification: u != nil && !u.EmailVerified && w.Svc != nil && w.Svc.RequireVerification, Nav: name, sites: w.sites}
	if r.Header.Get("HX-Request") != "true" { // a poll mustn't take the next page's message
		p.OK, p.Err = w.takeFlash(rw, r)
		if p.OK == "" {
			p.OK = notices[r.URL.Query().Get("notice")]
		}
	}
	switch w.sites.Of(r.Host) {
	case sites.Admin:
		p.Site = "admin"
	case sites.Dashboard:
		p.Forges = w.Forges.List()
	}
	if w.StatusPage {
		p.StatusURL = w.sites.URL(sites.Status, "/")
	}
	if u != nil && w.Svc != nil {
		var err error
		if p.Notices, err = w.Svc.ActiveNotices(r.Context(), u); err != nil {
			w.Log.Error("status notices", "err", err)
		}
		if p.Policy, err = w.Svc.PolicyNotice(r.Context(), u); err != nil {
			w.Log.Error("policy notice", "err", err)
		}
	}
	return p
}

// execute writes a page (its fragment for htmx requests) with status code.
func (w *Web) execute(rw http.ResponseWriter, r *http.Request, code int, name string, p page) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	tmpl := w.pages[name]
	target := "layout.html"
	if r.Header.Get("HX-Request") == "true" && tmpl.Lookup("partial") != nil {
		target = "partial"
	}
	if code != http.StatusOK {
		rw.WriteHeader(code)
	}
	if err := tmpl.ExecuteTemplate(rw, target, p); err != nil {
		w.Log.Error("render", "page", name, "err", err)
	}
}

// errText is the message an error shows the student: an internal error (5xx) is logged with
// the request's path and ID before the student sees "internal error".
func (w *Web) errText(r *http.Request, err error) string {
	status, msg := api.StatusOf(err)
	if status >= 500 {
		w.log().Error("request failed", "method", r.Method, "path", r.URL.Path, "request_id", requestID(r), "err", err)
	}
	return msg
}

func (w *Web) log() *slog.Logger {
	if w.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return w.Log
}

// requestID is the ID reqlog gave the request ("" in tests without it).
func requestID(r *http.Request) string { return reqlog.ID(r.Context()) }
