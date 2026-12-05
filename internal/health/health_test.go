// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCollect(t *testing.T) {
	proc, host := t.TempDir(), t.TempDir()
	write := func(dir, name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(proc, "meminfo", "MemTotal:        4000000 kB\nMemFree:          100000 kB\nMemAvailable:    1000000 kB\n")
	write(proc, "loadavg", "0.52 0.40 0.31 1/123 4567\n")
	write(host, BackupFile, "1764806400\n")
	write(host, BackupOffsiteFile, "1764806300\n")
	write(host, CertFile, "garbage")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	r := Collect(context.Background(), Config{
		DiskPath: t.TempDir(), HostDir: host, ProcDir: proc, Now: func() time.Time { return now },
		AppsDB:     func(context.Context) error { return nil },
		DNS:        func(context.Context) error { return errors.New("no answer") },
		Restarting: func(context.Context) ([]string, error) { return []string{"shop"}, nil },
	})
	if r.MemoryPercent != 75 || r.Load1 != 0.52 || r.CPUs < 1 || !r.At.Equal(now) {
		t.Errorf("memory %v, load %v, cpus %d, at %v", r.MemoryPercent, r.Load1, r.CPUs, r.At)
	}
	if r.DiskPercent <= 0 || r.DiskPercent > 100 {
		t.Errorf("disk %v%%", r.DiskPercent)
	}
	if r.AppsDB == nil || !*r.AppsDB || r.DNS == nil || *r.DNS {
		t.Errorf("apps DB %v, DNS %v: want true, false", r.AppsDB, r.DNS)
	}
	if len(r.Restarting) != 1 || r.Restarting[0] != "shop" {
		t.Errorf("restarting %v", r.Restarting)
	}
	if r.BackupOK == nil || r.BackupOK.Unix() != 1764806400 || r.BackupOffsite == nil || r.BackupOffsite.Unix() != 1764806300 {
		t.Errorf("backup %v, off-site %v", r.BackupOK, r.BackupOffsite)
	}
	if r.CertExpiry != nil {
		t.Errorf("an invalid cert-expiry file was read: %v", r.CertExpiry)
	}
	// The last run kept its backup locally (off-site before it): not off-site.
	if r.Offsite() {
		t.Error("a backup newer than the last off-site copy counts as off-site")
	}
	off := r.BackupOK.Add(time.Second)
	if r.BackupOffsite = &off; !r.Offsite() {
		t.Error("a backup copied off-site doesn't count as off-site")
	}
	if len(r.Errors) != 0 {
		t.Errorf("errors: %v", r.Errors)
	}

	// Checks that aren't configured are absent, missing files are errors.
	r = Collect(context.Background(), Config{ProcDir: t.TempDir()})
	if r.AppsDB != nil || r.DNS != nil || r.BackupOK != nil || r.BackupOffsite != nil || len(r.Errors) != 2 {
		t.Errorf("unconfigured: %+v", r)
	}
}
