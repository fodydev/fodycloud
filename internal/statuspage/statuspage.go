// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package statuspage renders the public status page (status.<domain>) from
// a Snapshot. The control plane computes the snapshot every 30 s
// (service.ComputeStatus); the other servers' agents keep a copy and serve
// it at <node>.status.apps.<domain>, with a banner when it is stale, so the
// status stays readable when the control plane is down. Plain HTML and CSS:
// no JavaScript, nothing from other sites.
package statuspage

import (
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"time"
)

// Every is how often the control plane computes the snapshot, and how often
// the agents refresh their copies.
const Every = 30 * time.Second

// ErrUnknown is the answer before the first snapshot.
var ErrUnknown = errors.New("the status isn't known yet; try again in a minute")

// Level is a component's state.
type Level string

const (
	Operational Level = "operational"
	Degraded    Level = "degraded"
	Down        Level = "down"
	Maintenance Level = "maintenance"
	Unknown     Level = "unknown" // no data yet
)

var severity = map[Level]int{Unknown: 0, Operational: 1, Maintenance: 2, Degraded: 3, Down: 4}

// Worst returns the most severe of the levels (Unknown when none is known).
func Worst(levels ...Level) Level {
	w := Unknown
	for _, l := range levels {
		if severity[l] > severity[w] {
			w = l
		}
	}
	return w
}

// Label is the words shown for a level.
func (l Level) Label() string {
	switch l {
	case Operational:
		return "Operational"
	case Degraded:
		return "Degraded"
	case Down:
		return "Down"
	case Maintenance:
		return "Maintenance"
	}
	return "No data"
}

// Snapshot is the public status: no app names, no student data.
type Snapshot struct {
	GeneratedAt time.Time   `json:"generated_at"`
	Status      Level       `json:"status"` // the worst component
	Regions     []Region    `json:"regions"`
	Platform    []Component `json:"platform"` // platform-wide: Dashboard & API, Email
	Incidents   []Incident  `json:"incidents"`
	// Copies are the other servers' copies of this page.
	Copies []Copy `json:"copies,omitempty"`
}

// Region is one place apps run in.
type Region struct {
	Name       string      `json:"name"`
	Label      string      `json:"label"`
	Status     Level       `json:"status"`
	Components []Component `json:"components"`
}

// Component is one part of the service.
type Component struct {
	ID     string `json:"id"` // hosting, builds, databases, backups, web, email
	Name   string `json:"name"`
	Status Level  `json:"status"`
	Detail string `json:"detail,omitempty"`
	// History is the last 90 days, oldest first.
	History []Day `json:"history,omitempty"`
}

// Day is one day of a component's history.
type Day struct {
	Date   string  `json:"date"` // 2006-01-02, UTC
	Status Level   `json:"status"`
	Uptime float64 `json:"uptime"` // percent of the day's snapshots not down (up, degraded or in maintenance)
}

// Incident is an incident or a maintenance window, with its updates
// (newest first).
type Incident struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"` // incident | maintenance
	Title      string     `json:"title"`
	Impact     Level      `json:"impact"`
	Regions    []string   `json:"regions"` // labels; empty: the whole platform
	Status     string     `json:"status"`  // of the latest update
	StartsAt   time.Time  `json:"starts_at"`
	EndsAt     *time.Time `json:"ends_at,omitempty"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	Updates    []Update   `json:"updates"`
}

// Resolved says whether the incident is over.
func (i Incident) Resolved() bool { return i.ResolvedAt != nil }

// Update is a message about an incident.
type Update struct {
	Status string    `json:"status"`
	Body   string    `json:"body"`
	At     time.Time `json:"at"`
}

// StatusLabel is the words shown for an update status.
func StatusLabel(s string) string {
	switch s {
	case "investigating":
		return "Investigating"
	case "identified":
		return "Identified"
	case "monitoring":
		return "Monitoring"
	case "resolved":
		return "Resolved"
	case "scheduled":
		return "Scheduled"
	case "in_progress":
		return "In progress"
	case "completed":
		return "Completed"
	}
	return s
}

// Copy is the address of another server's copy of the page.
type Copy struct {
	Region string `json:"region"` // label
	URL    string `json:"url"`
}

// Options describe where the page is served.
type Options struct {
	// Region is the region (name) of the server serving a copy; "" on the
	// control plane (the live page). The banner names its label.
	Region string
	// StaleAfter: a copy older than this gets the banner (default 2 min).
	StaleAfter time.Duration
	Now        func() time.Time
}

// View is what the templates and status.json get.
type View struct {
	*Snapshot
	// Stale: the control plane hasn't published for a while (copies only).
	Stale    bool   `json:"stale,omitempty"`
	ServedBy string `json:"served_by,omitempty"`
}

//go:embed templates/status.html static/status.css
var files embed.FS

var page = template.Must(template.New("status.html").Funcs(template.FuncMap{
	"statuslabel": StatusLabel,
	"utc":         func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	"hhmm":        func(t time.Time) string { return t.UTC().Format("15:04 UTC, 2 Jan") },
	"multi":       func(s *Snapshot) bool { return len(s.Regions) > 1 },
}).ParseFS(files, "templates/status.html"))

// Handler serves the page (/), its JSON (/status.json) and its stylesheet
// (/status.css). get returns the current snapshot (nil: not known yet).
func Handler(get func() *Snapshot, o Options) http.Handler {
	if o.StaleAfter == 0 {
		o.StaleAfter = 2 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	css, _ := files.ReadFile("static/status.css")
	view := func() (View, bool) {
		s := get()
		if s == nil {
			return View{}, false
		}
		v := View{Snapshot: s}
		if o.Region != "" {
			v.ServedBy = o.Region
			for _, g := range s.Regions {
				if g.Name == o.Region {
					v.ServedBy = g.Label
				}
			}
			v.Stale = o.Now().Sub(s.GeneratedAt) > o.StaleAfter
		}
		return v, true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		v, ok := view()
		cache(w, ok)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Its own stylesheet, nothing else (the copies on nodes get no
		// other security headers than Traefik's).
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("<!doctype html><title>FodyCloud status</title><p>The status isn't known yet. Try again in a minute.</p>\n")) //nolint:errcheck
			return
		}
		page.Execute(w, v) //nolint:errcheck
	})
	mux.HandleFunc("GET /status.json", func(w http.ResponseWriter, r *http.Request) {
		v, ok := view()
		cache(w, ok)
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"error": ErrUnknown.Error()}) //nolint:errcheck
			return
		}
		json.NewEncoder(w).Encode(v) //nolint:errcheck
	})
	mux.HandleFunc("GET /status.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(css) //nolint:errcheck
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	return mux
}

func cache(w http.ResponseWriter, ok bool) {
	if ok {
		w.Header().Set("Cache-Control", "public, max-age=30")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
}
