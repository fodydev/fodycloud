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
	"io"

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
	Deploy(ctx context.Context, s deployer.Spec, log io.Writer) error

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

// Sample reads the node's apps.
func (l *Local) Sample(ctx context.Context) (sample.Sample, error) {
	return sample.Take(ctx, l.Docker, l.MetricsURL)
}
