// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package monitor watches running apps once a minute: it records their
// metrics (CPU, memory, requests), flags sustained CPU abuse, puts idle apps
// to sleep (they wake on the next request) and applies the abandoned-app rule.
package monitor

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/sample"
	"github.com/fodydev/fodycloud/internal/service"
)

// Monitor samples app containers on every node (through each node's
// Runtime) and applies the rules on the control plane.
type Monitor struct {
	Svc *service.Service
	Log *slog.Logger
	// CPUMinutes is how many consecutive samples at >= 90% of the CPU limit
	// raise an abuse flag.
	CPUMinutes int
	Interval   time.Duration
	// AbandonInterval is how often the abandoned-app rule runs (default 1h).
	AbandonInterval time.Duration
	Now             func() time.Time

	high         map[string]int
	idle         map[string]idleState
	prevRequests map[string]float64 // Traefik counter per app at the last tick
	lastRollup   time.Time
	lastAbandon  time.Time
}

type idleState struct {
	requests float64
	since    time.Time
}

// Run samples until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context) {
	if m.Interval == 0 {
		m.Interval = time.Minute
	}
	if m.AbandonInterval == 0 {
		m.AbandonInterval = time.Hour
	}
	if m.Now == nil {
		m.Now = time.Now
	}
	m.high, m.idle, m.prevRequests = map[string]int{}, map[string]idleState{}, map[string]float64{}
	periodic.Sleep(ctx, m.Interval)
	periodic.Every(ctx, m.Interval, func(ctx context.Context) {
		if err := m.Tick(ctx); err != nil && ctx.Err() == nil {
			m.Log.Error("monitor", "err", err)
		}
	})
}

// Tick takes one sample and runs every rule that depends on it.
func (m *Monitor) Tick(ctx context.Context) error {
	apps, err := m.Svc.RunningApps(ctx)
	if err != nil {
		return err
	}
	m.forgetStopped(apps)
	now := m.Now()
	byNode := map[string][]service.RunningApp{}
	for _, a := range apps {
		byNode[a.Node] = append(byNode[a.Node], a)
	}
	samples := m.sampleNodes(ctx, byNode)
	for n, group := range byNode {
		smp, ok := samples[n]
		if !ok { // node unreachable: its apps keep their state until the next tick
			continue
		}
		m.checkCPU(ctx, group, smp.Stats)
		m.checkIdle(ctx, group, smp.Requests, now)
		m.recordMetrics(ctx, group, smp.Stats, smp.Requests, now)
	}
	if now.Sub(m.lastRollup) >= time.Hour {
		m.lastRollup = now
		if err := m.Svc.RollupMetrics(ctx, now); err != nil {
			m.Log.Error("metrics rollup", "err", err)
		}
	}
	if now.Sub(m.lastAbandon) >= m.AbandonInterval {
		m.lastAbandon = now
		if warned, stopped, err := m.Svc.CheckAbandoned(ctx); err != nil {
			m.Log.Error("abandoned apps", "err", err)
		} else if warned+stopped > 0 {
			m.Log.Info("abandoned apps", "warned", warned, "stopped", stopped)
		}
	}
	return nil
}

// forgetStopped drops the CPU and idle state of apps that no longer run.
// prevRequests is kept, so an app that wakes up counts its requests from
// the counter it had (RequestDelta handles a counter that started again).
func (m *Monitor) forgetStopped(apps []service.RunningApp) {
	seen := map[string]bool{}
	for _, a := range apps {
		seen[a.Name] = true
	}
	for name := range m.high {
		if !seen[name] {
			delete(m.high, name)
		}
	}
	for name := range m.idle {
		if !seen[name] {
			delete(m.idle, name)
		}
	}
}

// sampleTimeout bounds a tick's sampling of the servers, within the
// minute between ticks.
const sampleTimeout = 40 * time.Second

// sampleNodes reads every node that runs apps, in parallel. A node that
// can't be read is left out (logged).
func (m *Monitor) sampleNodes(ctx context.Context, byNode map[string][]service.RunningApp) map[string]sample.Sample {
	ctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[string]sample.Sample{}
	for n := range byNode {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt, err := m.Svc.Runtime(n)
			var smp sample.Sample
			if err == nil {
				smp, err = rt.Sample(ctx)
			}
			if err != nil {
				m.Log.Error("sample node", "node", n, "err", err)
				return
			}
			if smp.RequestsError != "" {
				m.Log.Error("traefik metrics", "node", n, "err", smp.RequestsError)
			}
			mu.Lock()
			out[n] = smp
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func serviceOf(app string) string { return "app-" + app + "@docker" }

func (m *Monitor) checkCPU(ctx context.Context, apps []service.RunningApp, stats map[string]sample.AppStats) {
	if stats == nil {
		return
	}
	for _, a := range apps {
		st, ok := stats[a.Name]
		limit := a.Plan.CPUs * 100
		if !ok || limit <= 0 || st.CPUPercent < 0.9*limit {
			m.high[a.Name] = 0
			continue
		}
		m.high[a.Name]++
		if m.high[a.Name] >= max(1, m.CPUMinutes) {
			m.high[a.Name] = 0
			detail := fmt.Sprintf("CPU at %.0f%% (limit %.0f%%) for %d consecutive minutes", st.CPUPercent, limit, max(1, m.CPUMinutes))
			if err := m.Svc.FlagAbuse(ctx, a.Name, "cpu", detail); err != nil {
				m.Log.Error("flag abuse", "app", a.Name, "err", err)
			}
		}
	}
}

func (m *Monitor) checkIdle(ctx context.Context, apps []service.RunningApp, counts map[string]float64, now time.Time) {
	if counts == nil {
		return
	}
	for _, a := range apps {
		if a.SleepAfterMinutes <= 0 {
			continue
		}
		c := counts[serviceOf(a.Name)]
		st, ok := m.idle[a.Name]
		if !ok || c != st.requests {
			m.idle[a.Name] = idleState{requests: c, since: now}
			continue
		}
		if now.Sub(st.since) >= time.Duration(a.SleepAfterMinutes)*time.Minute {
			delete(m.idle, a.Name)
			if err := m.Svc.SleepApp(ctx, a.Name); err != nil {
				m.Log.Error("sleep app", "app", a.Name, "err", err)
			}
		}
	}
}

// recordMetrics stores one minute per running app. Requests are the growth
// of Traefik's counter since the previous tick.
func (m *Monitor) recordMetrics(ctx context.Context, apps []service.RunningApp, stats map[string]sample.AppStats, counts map[string]float64, now time.Time) {
	samples := make([]service.MetricSample, 0, len(apps))
	for _, a := range apps {
		st := stats[a.Name]
		reqs := 0
		if counts != nil {
			c := counts[serviceOf(a.Name)]
			if prev, ok := m.prevRequests[a.Name]; ok {
				reqs = RequestDelta(prev, c)
			}
			m.prevRequests[a.Name] = c
		}
		samples = append(samples, service.MetricSample{App: a.Name, CPUPercent: st.CPUPercent, MemoryBytes: st.MemoryBytes, Requests: reqs})
	}
	if len(samples) == 0 {
		return
	}
	if err := m.Svc.RecordMetrics(ctx, now, samples); err != nil {
		m.Log.Error("record metrics", "err", err)
	}
}

// RequestDelta is the number of requests between two readings of a
// counter. A counter that went down was reset (Traefik restarted): the new
// value is all we know.
func RequestDelta(prev, cur float64) int {
	if cur < prev {
		return int(cur)
	}
	return int(cur - prev)
}
