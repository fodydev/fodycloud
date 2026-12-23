// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/docs"
	"github.com/fodydev/fodycloud/internal/api"
	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/service"
)

// adminHandler serves the admin panel and the admin guide on admin.<domain>,
// behind their own sign-in. Only admin accounts (a separate kind of account
// from students) can sign in; sessions last 8 hours.
func (w *Web) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", w.staticHandler())
	loginPage := func(rw http.ResponseWriter, r *http.Request) {
		w.render(rw, r, "login", "Admin sign-in", nil, map[string]any{"Admin": true})
	}
	// admin wraps pages that need an admin session; others see the sign-in form.
	admin := func(fn func(http.ResponseWriter, *http.Request, *auth.Admin)) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Cache-Control", "no-store")
			ad, err := w.sessionAdmin(r)
			if sessionUnavailable(rw, err) {
				return
			}
			if err != nil {
				if r.Method != http.MethodGet {
					http.Redirect(rw, r, "/login", http.StatusSeeOther)
					return
				}
				loginPage(rw, r)
				return
			}
			reqlog.SetAdmin(r.Context(), ad.ID)
			if r.Method == http.MethodPost && !api.SameOrigin(r) {
				w.log().Info("cross-origin request refused", "admin_id", ad.ID, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "request_id", requestID(r))
				http.Error(rw, "cross-origin request refused", http.StatusForbidden)
				return
			}
			fn(rw, r, ad)
		}
	}
	mux.HandleFunc("GET /login", loginPage)
	mux.HandleFunc("POST /login", func(rw http.ResponseWriter, r *http.Request) {
		var ad *auth.Admin
		ok := w.checkLogin(rw, r, "admin:", func(email, password string) (err error) {
			ad, err = w.Auth.AuthenticateAdmin(r.Context(), email, password)
			return err
		})
		if !ok {
			return
		}
		tok, err := w.Auth.CreateAdminSession(r.Context(), ad.ID)
		if err != nil {
			w.redirect(rw, r, "/login", "error", "could not start a session")
			return
		}
		w.setSessionCookie(rw, adminSession, tok)
		http.Redirect(rw, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /logout", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		if c, err := r.Cookie(w.cookieName(adminSession)); err == nil {
			w.Auth.DeleteAdminSession(r.Context(), c.Value) //nolint:errcheck
		}
		w.clearSessionCookie(rw, adminSession)
		w.redirect(rw, r, "/login", "ok", "Signed out of the admin panel.")
	}))
	// The panel's pages: Users (/), Abuse, Servers and Platform; Status
	// below. Each loads only what it shows: the user list is searched and
	// paged, never sent whole.
	mux.HandleFunc("GET /{$}", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		q := strings.TrimSpace(r.FormValue("q"))
		n, _ := strconv.Atoi(r.FormValue("page"))
		users, err := w.Svc.FindUsers(r.Context(), ad, q, n)
		if err != nil {
			http.Error(rw, w.errText(r, err), http.StatusInternalServerError)
			return
		}
		// Manage (?email=) opens one account's forms above the list.
		email := strings.TrimSpace(r.FormValue("email"))
		var user *service.UserSummary
		if email != "" {
			user, err = w.Svc.UserByEmail(r.Context(), ad, email)
			if err != nil && !errors.Is(err, service.ErrNotFound) {
				http.Error(rw, w.errText(r, err), http.StatusInternalServerError)
				return
			}
		}
		w.renderAdmin(rw, r, "admin", "Users", ad, map[string]any{"Users": users, "Query": q, "Prev": users.Page - 1, "Next": users.Page + 1,
			"Email": email, "User": user, "Plans": w.Svc.Plans.Names()})
	}))
	mux.HandleFunc("GET /abuse", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		repos, _ := w.Svc.ListBannedRepos(r.Context(), ad)
		flags, _ := w.Svc.ListAbuseFlags(r.Context(), ad)
		w.renderAdmin(rw, r, "admin_abuse", "Abuse", ad, map[string]any{"Repos": repos, "Flags": flags})
	}))
	mux.HandleFunc("GET /servers", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		regions, _ := w.Svc.Regions(r.Context())
		nodes, _ := w.Svc.Nodes(r.Context(), ad)
		w.renderAdmin(rw, r, "admin_servers", "Regions and servers", ad, map[string]any{"Regions": regions, "RegionLabels": regionLabels(regions), "Nodes": nodes})
	}))
	// platform renders the Platform page; a new token or grant code is shown
	// once, in the POST's answer, never put in a URL.
	platform := func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin, newToken string, newGrant *service.Grant) {
		tokens, _ := w.Auth.ListAdminTokens(r.Context(), ad.ID)
		admins, _ := w.Auth.ListAdmins(r.Context())
		storage, _ := w.Svc.StorageTotals(r.Context(), ad)
		grants, _ := w.Svc.ListGrants(r.Context(), ad)
		var grantPlans []string
		for _, n := range w.Svc.Plans.Names() {
			if n != plans.Default {
				grantPlans = append(grantPlans, n)
			}
		}
		w.renderAdmin(rw, r, "admin_platform", "Platform", ad, map[string]any{"Tokens": tokens, "NewToken": newToken, "Admins": admins,
			"Storage": storage, "Grants": grants, "NewGrant": newGrant, "GrantPlans": grantPlans, "Now": time.Now(),
			"DomainGrants": w.Svc.RequireVerification})
	}
	mux.HandleFunc("GET /platform", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) { platform(rw, r, ad, "", nil) }))
	mux.HandleFunc("POST /tokens", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		tok, err := w.Auth.CreateAdminToken(r.Context(), ad.ID, r.FormValue("name"))
		if err != nil {
			w.redirect(rw, r, "/platform", "error", err.Error())
			return
		}
		platform(rw, r, ad, tok, nil)
	}))
	mux.HandleFunc("POST /grants", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		in := service.NewGrant{Kind: r.FormValue("kind"), Domain: r.FormValue("domain"), Plan: r.FormValue("plan"), Note: r.FormValue("note")}
		until, err := time.Parse(time.DateOnly, r.FormValue("valid_until"))
		if err != nil {
			w.redirect(rw, r, "/platform", "error", "Choose the date the plan ends.")
			return
		}
		in.ValidUntil = until.Add(24*time.Hour - time.Second) // the end of that day, UTC
		if v := strings.TrimSpace(r.FormValue("max_uses")); v != "" {
			if in.MaxUses, err = strconv.Atoi(v); err != nil {
				w.redirect(rw, r, "/platform", "error", "The number of uses must be a whole number.")
				return
			}
		}
		g, err := w.Svc.CreateGrant(r.Context(), ad, in)
		if err != nil {
			w.redirect(rw, r, "/platform", "error", w.errText(r, err))
			return
		}
		if g.Kind == "domain" {
			w.redirect(rw, r, "/platform", "ok", "Grant created: accounts that confirm an address at "+g.Domain+" get the "+g.Plan+" plan.")
			return
		}
		platform(rw, r, ad, "", g)
	}))
	mux.HandleFunc("POST /grants/{id}/disable", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err := w.Svc.DisableGrant(r.Context(), ad, id); err != nil {
			w.redirect(rw, r, "/platform", "error", w.errText(r, err))
			return
		}
		w.redirect(rw, r, "/platform", "ok", "Grant disabled. Plans it gave keep their end date.")
	}))
	mux.HandleFunc("POST /tokens/{id}/revoke", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err := w.Auth.RevokeAdminToken(r.Context(), ad.ID, id); err != nil {
			w.redirect(rw, r, "/platform", "error", w.errText(r, err))
			return
		}
		w.redirect(rw, r, "/platform", "ok", "Admin token revoked.")
	}))
	mux.HandleFunc("GET /status", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		d, err := w.Svc.AdminStatus(r.Context(), ad)
		if err != nil {
			http.Error(rw, w.errText(r, err), http.StatusInternalServerError)
			return
		}
		incidents, _ := w.Svc.Incidents(r.Context(), ad)
		regions, _ := w.Svc.Regions(r.Context())
		w.renderAdmin(rw, r, "status_admin", "Platform status", ad, map[string]any{"Diag": d, "Incidents": incidents, "Regions": regions,
			"RegionLabels": regionLabels(regions)})
	}))
	// actionTo handles a form posted to path: fn's message, or its error,
	// is shown on the page back.
	actionTo := func(back, path string, fn func(r *http.Request, ad *auth.Admin) (string, error)) {
		mux.HandleFunc("POST "+path, admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
			msg, err := fn(r, ad)
			if err != nil {
				w.redirect(rw, r, back, "error", w.errText(r, err))
				return
			}
			w.redirect(rw, r, back, "ok", msg)
		}))
	}
	statusAction := func(path string, fn func(r *http.Request, ad *auth.Admin) (string, error)) {
		actionTo("/status", path, fn)
	}
	statusAction("/incidents", func(r *http.Request, ad *auth.Admin) (string, error) {
		if err := r.ParseForm(); err != nil {
			return "", err
		}
		n := service.NewIncident{Kind: r.FormValue("kind"), Title: r.FormValue("title"), Impact: r.FormValue("impact"),
			Regions: r.Form["regions"], Body: r.FormValue("body")}
		for _, f := range []struct {
			name string
			dst  **time.Time
		}{{"starts_at", &n.StartsAt}, {"ends_at", &n.EndsAt}} {
			if v := strings.TrimSpace(r.FormValue(f.name)); v != "" {
				t, err := time.Parse("2006-01-02T15:04", v)
				if err != nil {
					return "", &service.InvalidError{Msg: "invalid date and time"}
				}
				*f.dst = &t
			}
		}
		_, err := w.Svc.CreateIncident(r.Context(), ad, n)
		if n.Kind == "maintenance" {
			return "Maintenance planned: it is on the status page.", err
		}
		return "Incident posted: it is on the status page.", err
	})
	statusAction("/incidents/{id}/updates", func(r *http.Request, ad *auth.Admin) (string, error) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		return "Update posted.", w.Svc.AddIncidentUpdate(r.Context(), ad, id, r.FormValue("status"), r.FormValue("body"))
	})
	mux.HandleFunc("GET /docs", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		w.serveAdminDocs(rw, r, docs.AdminNav[0].Pages[0].Slug, ad)
	}))
	mux.HandleFunc("GET /docs/{page}", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) {
		w.serveAdminDocs(rw, r, "admin/"+r.PathValue("page"), ad)
	}))
	// action handles a form of a panel page; the page is shown again after.
	action := func(path string, fn func(r *http.Request, ad *auth.Admin) (string, error)) {
		back := "/"
		switch path {
		case "repos/ban", "repos/unban", "abuse/resolve":
			back = "/abuse"
		case "regions/status", "nodes/status", "apps/move":
			back = "/servers"
		}
		actionTo(back, "/"+path, fn)
	}
	action("ban", func(r *http.Request, ad *auth.Admin) (string, error) {
		return r.FormValue("email") + " suspended.", w.Svc.Ban(r.Context(), ad, w.Auth, r.FormValue("email"), r.FormValue("reason"))
	})
	action("unban", func(r *http.Request, ad *auth.Admin) (string, error) {
		return r.FormValue("email") + " reinstated.", w.Svc.Unban(r.Context(), ad, r.FormValue("email"))
	})
	action("repos/ban", func(r *http.Request, ad *auth.Admin) (string, error) {
		url, err := w.Svc.BanRepo(r.Context(), ad, r.FormValue("repo_url"), r.FormValue("reason"))
		return url + " banned.", err
	})
	action("repos/unban", func(r *http.Request, ad *auth.Admin) (string, error) {
		return "Repository allowed again.", w.Svc.UnbanRepo(r.Context(), ad, r.FormValue("repo_url"))
	})
	action("abuse/resolve", func(r *http.Request, ad *auth.Admin) (string, error) {
		id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
		return "Flag resolved.", w.Svc.ResolveAbuseFlag(r.Context(), ad, id)
	})
	action("regions/status", func(r *http.Request, ad *auth.Admin) (string, error) {
		name, status := r.FormValue("name"), r.FormValue("status")
		msg := "Region " + name + " closed to new apps; its apps keep running."
		if status == "open" {
			msg = "Region " + name + " open to new apps."
		}
		return msg, w.Svc.SetRegionStatus(r.Context(), ad, name, status)
	})
	action("nodes/status", func(r *http.Request, ad *auth.Admin) (string, error) {
		name, status := r.FormValue("name"), r.FormValue("status")
		msg := "Server " + name + " drained: it gets no new apps; its apps keep running."
		if status == "active" {
			msg = "Server " + name + " takes new apps again."
		}
		return msg, w.Svc.SetNodeStatus(r.Context(), ad, name, status)
	})
	action("apps/move", func(r *http.Request, ad *auth.Admin) (string, error) {
		app, node := strings.TrimSpace(r.FormValue("app")), r.FormValue("node")
		_, err := w.Svc.AdminMoveApp(r.Context(), ad, app, node)
		return "Moving " + app + " to " + node + ": it stops briefly while its data is copied.", err
	})
	action("plan", func(r *http.Request, ad *auth.Admin) (string, error) {
		var until *time.Time
		if v := strings.TrimSpace(r.FormValue("valid_until")); v != "" {
			t, err := time.Parse(time.DateOnly, v)
			if err != nil {
				return "", &service.InvalidError{Msg: "invalid date"}
			}
			t = t.Add(24*time.Hour - time.Second) // valid through the end of that day
			until = &t
		}
		email := r.FormValue("email")
		_, err := w.Svc.SetPlan(r.Context(), ad, email, r.FormValue("plan"), until, r.FormValue("note"))
		return "Plan updated for " + email + ".", err
	})
	mux.HandleFunc("/", admin(func(rw http.ResponseWriter, r *http.Request, ad *auth.Admin) { w.notFound(rw, r) }))
	return mux
}
