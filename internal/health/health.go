// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package health collects a server's health report: disk, memory and load,
// whether the apps' PostgreSQL and DNS answer, restart-looping apps, and
// what the host scripts recorded (certificate expiry, last backup). The
// control plane collects its own; agents send theirs every minute. The
// status page and the admins' diagnostics are computed from these reports.
package health

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Report is one server's health.
type Report struct {
	At            time.Time `json:"at"`
	DiskPercent   float64   `json:"disk_percent"`   // used, on the Docker data disk
	MemoryPercent float64   `json:"memory_percent"` // used (MemAvailable), host-wide
	Load1         float64   `json:"load1"`
	CPUs          int       `json:"cpus"`
	// Nil: not checked (no apps' PostgreSQL, no apps' DNS on this server).
	AppsDB *bool `json:"apps_db,omitempty"`
	DNS    *bool `json:"dns,omitempty"`
	// Restarting lists apps whose container is in a restart loop.
	Restarting []string `json:"restarting,omitempty"`
	// From the host scripts (HostDir): nil when not recorded yet.
	CertExpiry *time.Time `json:"cert_expiry,omitempty"` // the earliest
	BackupOK   *time.Time `json:"backup_ok,omitempty"`   // the last success
	// BackupOffsite is the last success that copied the backup off-site
	// (nil: never, the server keeps its backups locally only).
	BackupOffsite *time.Time `json:"backup_offsite,omitempty"`
	// RTTMillis is an agent's round trip to the control plane (its last
	// status fetch); 0 on the control plane.
	RTTMillis int `json:"rtt_ms,omitempty"`
	// Errors are the checks that couldn't run.
	Errors []string `json:"errors,omitempty"`
}

// Offsite reports whether the last backup was also copied off-site.
func (r *Report) Offsite() bool {
	return r.BackupOK != nil && r.BackupOffsite != nil && !r.BackupOffsite.Before(*r.BackupOK)
}

// Every is how often each server sends its health report.
const Every = time.Minute

// Files the host scripts write in HostDir (Unix times, one line each).
const (
	BackupFile        = "backup-ok"         // backup.sh, after a successful run
	BackupOffsiteFile = "backup-offsite-ok" // backup.sh, after a successful off-site copy
	CertFile          = "cert-expiry"       // health.sh: the earliest certificate expiry
)

// Config tells Collect where to look. Nil checks are skipped.
type Config struct {
	DiskPath   string // a directory on the Docker data disk
	HostDir    string // the host scripts' files ("" = none)
	ProcDir    string // default /proc
	AppsDB     func(ctx context.Context) error
	DNS        func(ctx context.Context) error
	Restarting func(ctx context.Context) ([]string, error)
	Now        func() time.Time
}

// Collect builds the report; checks that fail are listed in Errors.
func Collect(ctx context.Context, c Config) Report {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	proc := c.ProcDir
	if proc == "" {
		proc = "/proc"
	}
	r := Report{At: now().UTC(), CPUs: runtime.NumCPU()}
	fail := func(what string, err error) { r.Errors = append(r.Errors, what+": "+err.Error()) }
	if c.DiskPath != "" {
		if p, err := DiskPercent(c.DiskPath); err != nil {
			fail("disk", err)
		} else {
			r.DiskPercent = p
		}
	}
	if p, err := memoryPercent(filepath.Join(proc, "meminfo")); err != nil {
		fail("memory", err)
	} else {
		r.MemoryPercent = p
	}
	if l, err := load1(filepath.Join(proc, "loadavg")); err != nil {
		fail("load", err)
	} else {
		r.Load1 = l
	}
	check := func(f func(context.Context) error) *bool {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ok := f(cctx) == nil
		return &ok
	}
	if c.AppsDB != nil {
		r.AppsDB = check(c.AppsDB)
	}
	if c.DNS != nil {
		r.DNS = check(c.DNS)
	}
	if c.Restarting != nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if list, err := c.Restarting(cctx); err != nil {
			fail("containers", err)
		} else {
			r.Restarting = list
		}
		cancel()
	}
	if c.HostDir != "" {
		r.BackupOK = readTime(filepath.Join(c.HostDir, BackupFile))
		r.BackupOffsite = readTime(filepath.Join(c.HostDir, BackupOffsiteFile))
		r.CertExpiry = readTime(filepath.Join(c.HostDir, CertFile))
	}
	return r
}

// DiskPercent is the used share of the file system holding path.
func DiskPercent(path string) (float64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	total := float64(st.Blocks) * float64(st.Bsize)
	if total == 0 {
		return 0, errors.New("empty file system")
	}
	// As df: used / (used + available to users).
	used := float64(st.Blocks-st.Bfree) * float64(st.Bsize)
	avail := float64(st.Bavail) * float64(st.Bsize)
	return round1(100 * used / (used + avail)), nil
}

func memoryPercent(meminfo string) (float64, error) {
	f, err := os.Open(meminfo)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var total, avail float64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 64)
		switch k {
		case "MemTotal":
			total = n
		case "MemAvailable":
			avail = n
		}
	}
	if total == 0 {
		return 0, errors.New("no MemTotal")
	}
	return round1(100 * (total - avail) / total), nil
}

func load1(loadavg string) (float64, error) {
	b, err := os.ReadFile(loadavg)
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, errors.New("empty loadavg")
	}
	return strconv.ParseFloat(f[0], 64)
}

// readTime reads a Unix time written by a host script (nil if missing or
// invalid).
func readTime(path string) *time.Time {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	t := time.Unix(n, 0).UTC()
	return &t
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }
