// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// The home page shows what a student checks before signing up: the plans'
// limits, the languages FodyCloud builds, and where apps can run. It is
// public, so it is computed at most once a minute, not once per visitor.

type homePlan struct {
	Name     string
	Features []string
}

type homeStack struct {
	Language   string
	Frameworks []string
}

type homeData struct {
	Plans   []homePlan
	Stacks  []homeStack
	Regions []service.Region // open ones; shown when there are several
}

type homeCache struct {
	mu   sync.Mutex
	at   time.Time
	data *homeData
}

func (w *Web) home(ctx context.Context) *homeData {
	w.homeCache.mu.Lock()
	defer w.homeCache.mu.Unlock()
	if w.homeCache.data != nil && time.Since(w.homeCache.at) < time.Minute {
		return w.homeCache.data
	}
	d := &homeData{Stacks: homeStacks()}
	if w.Svc != nil {
		d.Plans = homePlans(w.Svc.Plans)
		if w.Svc.DB != nil { // (tests have none)
			if ri := w.regions(ctx); len(ri.Open) > 1 {
				d.Regions = ri.Open
			}
		}
	}
	w.homeCache.data, w.homeCache.at = d, time.Now()
	return d
}

func homePlans(c *plans.Catalog) []homePlan {
	if c == nil {
		return nil
	}
	var out []homePlan
	for _, n := range c.Names() {
		p, _ := c.Get(n)
		apps := "1 app"
		if p.MaxApps != 1 {
			apps = strconv.Itoa(p.MaxApps) + " apps"
		}
		f := []string{apps, fmt.Sprintf("%s of memory for all your apps, up to %s and %s vCPU each", service.HumanBytes(p.MemoryTotalBytes()),
			humanSize(p.Memory), strconv.FormatFloat(p.CPUs, 'f', -1, 64))}
		if p.MaxCustomDomains > 0 {
			f = append(f, fmt.Sprintf("%d custom domains per app", p.MaxCustomDomains))
		}
		if p.VolumeSize != "" {
			f = append(f, humanSize(p.VolumeSize)+" of files kept")
		}
		if p.DBSize != "" {
			f = append(f, humanSize(p.DBSize)+" PostgreSQL database")
		}
		if p.CacheMemory != "" {
			f = append(f, humanSize(p.CacheMemory)+" cache")
		}
		if p.BandwidthMonthly != "" {
			f = append(f, humanSize(p.BandwidthMonthly)+" of bandwidth a month per app")
		}
		if p.SleepAfterMinutes > 0 {
			f = append(f, fmt.Sprintf("Sleeps after %d minutes without visits", p.SleepAfterMinutes))
		} else {
			f = append(f, "Always on")
		}
		out = append(out, homePlan{Name: n, Features: f})
	}
	return out
}

func homeStacks() []homeStack {
	var out []homeStack
	for _, l := range stacks.Catalog {
		s := homeStack{Language: l.Label}
		for _, p := range l.Presets {
			if p.Custom {
				continue
			}
			s.Frameworks = append(s.Frameworks, p.Label)
		}
		out = append(out, s)
	}
	return out
}
