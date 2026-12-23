// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sample reads the resource use of a node's app containers (docker
// stats) and their request counters (Traefik's Prometheus metrics). The
// node agent runs it; the monitor applies the rules to the result.
package sample

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/dockercli"
)

// AppStats is one app's resource use from `docker stats`.
type AppStats struct {
	CPUPercent  float64
	MemoryBytes int64
	// TxBytes is what each of the app's containers sent since it started
	// (bytes, per container name): counters of different containers can't
	// be added, so the monitor takes the growth of each.
	TxBytes map[string]int64 `json:",omitempty"`
}

// Scrape reads Traefik's request counters from its Prometheus endpoint.
func Scrape(ctx context.Context, url string) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metrics: HTTP %d", resp.StatusCode)
	}
	return ParseServiceRequests(io.LimitReader(resp.Body, 32<<20))
}

// ParseServiceRequests sums traefik_service_requests_total per service label.
func ParseServiceRequests(r io.Reader) (map[string]float64, error) {
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	const metric = "traefik_service_requests_total{"
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, metric) {
			continue
		}
		end := strings.LastIndexByte(line, '}')
		if end < 0 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(line[end+1:]), 64)
		if err != nil {
			continue
		}
		if svc := label(line[len(metric):end], "service"); svc != "" {
			out[svc] += v
		}
	}
	return out, sc.Err()
}

func label(labels, key string) string {
	for _, part := range strings.Split(labels, ",") {
		k, v, ok := strings.Cut(part, "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// ParseStats maps app name -> CPU, memory and bytes sent from `docker stats`
// lines "<container> <cpu%> <used> / <limit> <received> / <sent>" (only
// FodyCloud app containers are kept; if an app briefly has two containers
// during a deploy, the highest CPU and memory win, and each container's
// bytes sent are kept).
func ParseStats(out string) map[string]AppStats {
	res := map[string]AppStats{}
	for _, line := range dockercli.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		app, ok := AppOfContainer(fields[0])
		if !ok {
			continue
		}
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(fields[1], "%"), 64)
		if err != nil {
			continue
		}
		var mem int64
		if len(fields) >= 3 {
			mem = ParseMemUsage(fields[2])
		}
		cur := res[app]
		next := AppStats{CPUPercent: max(cur.CPUPercent, cpu), MemoryBytes: max(cur.MemoryBytes, mem), TxBytes: cur.TxBytes}
		if len(fields) >= 8 && fields[6] == "/" {
			if next.TxBytes == nil {
				next.TxBytes = map[string]int64{}
			}
			next.TxBytes[fields[0]] = ParseMemUsage(fields[7])
		}
		res[app] = next
	}
	return res
}

// ParseMemUsage reads Docker's memory and network figures ("12.5MiB", "1.2GiB", "980kB",
// "0B") as bytes; unreadable values are 0.
func ParseMemUsage(s string) int64 {
	units := []struct {
		suffix string
		mult   float64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}, {"kB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"B", 1}}
	for _, u := range units {
		if num, ok := strings.CutSuffix(s, u.suffix); ok {
			v, err := strconv.ParseFloat(num, 64)
			if err != nil {
				return 0
			}
			return int64(v * u.mult)
		}
	}
	return 0
}

// AppOfContainer extracts the app name from "fc-app-<app>-<deployment>".
func AppOfContainer(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "fc-app-")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 {
		return "", false
	}
	if _, err := strconv.ParseInt(rest[i+1:], 10, 64); err != nil {
		return "", false
	}
	return rest[:i], true
}

// Sample is one reading of a node's apps.
type Sample struct {
	Stats map[string]AppStats `json:"stats"` // per app
	// Requests is Traefik's request counter per service (app-<name>@docker);
	// nil when metrics are off or unreachable (RequestsError says why).
	Requests      map[string]float64 `json:"requests,omitempty"`
	RequestsError string             `json:"requests_error,omitempty"`
}

// Take reads the stats of the node's containers, and its Traefik's request
// counters when metricsURL is set.
func Take(ctx context.Context, d *dockercli.Docker, metricsURL string) (Sample, error) {
	out, err := d.Run(ctx, "stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.MemUsage}} {{.NetIO}}")
	if err != nil {
		return Sample{}, err
	}
	s := Sample{Stats: ParseStats(out)}
	if metricsURL != "" {
		if s.Requests, err = Scrape(ctx, metricsURL); err != nil {
			s.Requests, s.RequestsError = nil, err.Error()
		}
	}
	return s, nil
}
