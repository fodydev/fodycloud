// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package node is what runs on a server that hosts apps: everything the
// control plane needs done next to the apps (build, deploy, stop, logs,
// volumes, caches, databases, resource samples). Runtime is that set of
// operations; Local performs them on this server. The control plane uses
// Local for its own server and a remote Runtime (internal/nodeapi) for the
// other nodes, whose agents run Local. Business rules stay in
// internal/service: a Runtime only executes.
package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/fodydev/fodycloud/internal/appsdb"
	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/dockercli"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/sample"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// ErrUnreachable means the server of an app can't be reached: its agent
// didn't take the operation in time (offline, or cut off from the control
// plane).
var ErrUnreachable = errors.New("the server is unreachable")

// Runtime performs operations on one node's apps.
type Runtime interface {
	// Builds; output goes to log.
	Detect(ctx context.Context, s builder.Spec, log io.Writer) (stacks.Detection, error)
	Build(ctx context.Context, s builder.Spec, log io.Writer) (image, commit string, err error)
	// Deploy returns the versions it replaced, with their last output.
	Deploy(ctx context.Context, s deployer.Spec, log io.Writer) ([]deployer.Replaced, error)

	// App containers.
	Stop(ctx context.Context, app string) error
	Start(ctx context.Context, app string) (bool, error)
	Remove(ctx context.Context, app string) error
	ApplyLimits(ctx context.Context, app string, p plans.Plan) error
	Logs(ctx context.Context, app string, tail int) (string, error)
	Running(ctx context.Context, app string) bool

	// Volumes and caches.
	CreateVolume(ctx context.Context, app, size string) error
	RemoveVolume(ctx context.Context, app string) error
	VolumeUsage(ctx context.Context, app string) (int64, error)
	VolumeMissing(ctx context.Context, app string) bool
	StartValkey(ctx context.Context, app, password string, p plans.Plan) error
	ResizeValkey(ctx context.Context, app, password string, p plans.Plan) error
	StopValkey(ctx context.Context, app string) error
	RemoveValkey(ctx context.Context, app string) error
	ValkeyRunning(ctx context.Context, app string) bool

	// The apps' databases on the node's apps-postgres.
	CreateDB(ctx context.Context, appID int64, password string, connections int) error
	DropDB(ctx context.Context, appID int64) error
	DBSize(ctx context.Context, appID int64) (int64, error)
	SetDBReadOnly(ctx context.Context, appID int64, readOnly bool) error
	SetDBConnectionLimit(ctx context.Context, appID int64, n int) error

	// Moving an app to another server: its volume (a gzipped tar) and its
	// database (pg_dump's custom format), streamed out of the old server
	// and into the new one's empty volume and database.
	ExportVolume(ctx context.Context, app string, w io.Writer) error
	ImportVolume(ctx context.Context, app string, r io.Reader) error
	DumpDB(ctx context.Context, appID int64, w io.Writer) error
	RestoreDB(ctx context.Context, appID int64, r io.Reader) error

	// Sample reads the resource use and request counters of the node's apps.
	Sample(ctx context.Context) (sample.Sample, error)
}

// Local is the Runtime of this server.
type Local struct {
	*deployer.Deployer
	Builder    *builder.Builder
	AppsDB     *appsdb.Server // nil: no managed databases
	Docker     *dockercli.Docker
	MetricsURL string // Traefik's Prometheus endpoint ("" = off)
}

var _ Runtime = (*Local)(nil)

// RestartingApps lists the apps whose container restarts in a loop (the
// server's health report).
func (l *Local) RestartingApps(ctx context.Context) ([]string, error) {
	out, err := l.Docker.Run(ctx, "ps", "--filter", "label=fodycloud.app", "--filter", "status=restarting",
		"--format", `{{.Label "fodycloud.app"}}`)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// Detect analyses a repository.
func (l *Local) Detect(ctx context.Context, s builder.Spec, log io.Writer) (stacks.Detection, error) {
	return l.Builder.Detect(ctx, s, log)
}

// Build builds an app's image.
func (l *Local) Build(ctx context.Context, s builder.Spec, log io.Writer) (string, string, error) {
	return l.Builder.Build(ctx, s, log)
}

// CreateDB creates an app's database and role.
func (l *Local) CreateDB(ctx context.Context, appID int64, password string, connections int) error {
	return l.AppsDB.Create(ctx, appID, password, connections)
}

// DropDB deletes an app's database and role.
func (l *Local) DropDB(ctx context.Context, appID int64) error { return l.AppsDB.Drop(ctx, appID) }

// DBSize returns the size of an app's database.
func (l *Local) DBSize(ctx context.Context, appID int64) (int64, error) {
	return l.AppsDB.Size(ctx, appID)
}

// SetDBReadOnly makes an app's database read-only, or writable again.
func (l *Local) SetDBReadOnly(ctx context.Context, appID int64, readOnly bool) error {
	return l.AppsDB.SetReadOnly(ctx, appID, readOnly)
}

// SetDBConnectionLimit sets the connection limit of an app's role.
func (l *Local) SetDBConnectionLimit(ctx context.Context, appID int64, n int) error {
	return l.AppsDB.SetConnectionLimit(ctx, appID, n)
}

// appsPostgres is the container of this server's apps-postgres (compose).
func (l *Local) appsPostgres(ctx context.Context) (string, error) {
	out, err := l.Docker.Run(ctx, "ps", "-q", "--filter", "label=com.docker.compose.service=apps-postgres", "--filter", "status=running")
	if err != nil {
		return "", err
	}
	ids := dockercli.Lines(out)
	if len(ids) == 0 {
		return "", errors.New("the apps' PostgreSQL server isn't running")
	}
	return ids[0], nil
}

// DumpDB writes an app's database to w (pg_dump's custom format, run in
// apps-postgres as its superuser over the local socket).
func (l *Local) DumpDB(ctx context.Context, appID int64, w io.Writer) error {
	c, err := l.appsPostgres(ctx)
	if err != nil {
		return err
	}
	return l.Docker.Pipe(ctx, nil, w, "exec", c, "sh", "-c", `exec pg_dump -U "$POSTGRES_USER" -Fc --no-owner --no-privileges -d "$1"`, "sh", appsdb.Name(appID))
}

// RestoreDB loads a DumpDB into the app's new, empty database, in one
// transaction, its objects owned by the app's role.
func (l *Local) RestoreDB(ctx context.Context, appID int64, r io.Reader) error {
	c, err := l.appsPostgres(ctx)
	if err != nil {
		return err
	}
	name := appsdb.Name(appID)
	if err := l.Docker.Pipe(ctx, r, nil, "exec", "-i", c, "sh", "-c",
		`exec pg_restore -U "$POSTGRES_USER" --no-owner --no-privileges --role="$1" --single-transaction --exit-on-error -d "$1"`, "sh", name); err != nil {
		return fmt.Errorf("restore database: %w", err)
	}
	_, err = io.Copy(io.Discard, r) // pg_restore may stop before the end
	return err
}

// Sample reads the node's apps.
func (l *Local) Sample(ctx context.Context) (sample.Sample, error) {
	return sample.Take(ctx, l.Docker, l.MetricsURL)
}
