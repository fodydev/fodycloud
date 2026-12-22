// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/sample"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// Runtimes gives the Runtime of each node: the control plane's own server
// runs operations itself, other nodes through their agent.
type Runtimes interface {
	// For returns a node's Runtime; "" is the primary node.
	For(node string) (node.Runtime, error)
}

// Runtime returns a node's Runtime ("" = the primary node).
func (s *Service) Runtime(name string) (node.Runtime, error) {
	if name == "" {
		name = s.primary.Node
	}
	return s.Runtimes.For(name)
}

// rt returns the Runtime of the node an app lives on. A failure (unknown
// node, database error) gives a Runtime whose operations all return it.
func (s *Service) rt(ctx context.Context, app string) node.Runtime {
	return s.rtWhere(ctx, `SELECT node FROM apps WHERE name=$1`, app)
}

// rtID is rt for an app ID.
func (s *Service) rtID(ctx context.Context, appID int64) node.Runtime {
	return s.rtWhere(ctx, `SELECT node FROM apps WHERE id=$1`, appID)
}

func (s *Service) rtWhere(ctx context.Context, q string, arg any) node.Runtime {
	var name *string
	err := s.DB.QueryRow(ctx, q, arg).Scan(&name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) { // a deleted app: its leftovers are on the primary node at worst
		return failing{fmt.Errorf("find the app's server: %w", err)}
	}
	n := ""
	if name != nil {
		n = *name
	}
	r, err := s.Runtime(n)
	if err != nil {
		return failing{err}
	}
	return r
}

// failing is a Runtime whose operations all fail with err.
type failing struct{ err error }

var _ node.Runtime = failing{}

func (f failing) Detect(context.Context, builder.Spec, io.Writer) (stacks.Detection, error) {
	return stacks.Detection{}, f.err
}
func (f failing) Build(context.Context, builder.Spec, io.Writer) (string, string, error) {
	return "", "", f.err
}
func (f failing) Deploy(context.Context, deployer.Spec, io.Writer) ([]deployer.Replaced, error) {
	return nil, f.err
}
func (f failing) Stop(context.Context, string) error                             { return f.err }
func (f failing) Start(context.Context, string) (bool, error)                    { return false, f.err }
func (f failing) Remove(context.Context, string) error                           { return f.err }
func (f failing) ApplyLimits(context.Context, string, plans.Plan) error          { return f.err }
func (f failing) Logs(context.Context, string, int) (string, error)              { return "", f.err }
func (f failing) Running(context.Context, string) bool                           { return false }
func (f failing) CreateVolume(context.Context, string, string) error             { return f.err }
func (f failing) RemoveVolume(context.Context, string) error                     { return f.err }
func (f failing) VolumeUsage(context.Context, string) (int64, error)             { return 0, f.err }
func (f failing) VolumeMissing(context.Context, string) bool                     { return false }
func (f failing) StartValkey(context.Context, string, string, plans.Plan) error  { return f.err }
func (f failing) ResizeValkey(context.Context, string, string, plans.Plan) error { return f.err }
func (f failing) StopValkey(context.Context, string) error                       { return f.err }
func (f failing) RemoveValkey(context.Context, string) error                     { return f.err }
func (f failing) ValkeyRunning(context.Context, string) bool                     { return false }
func (f failing) CreateDB(context.Context, int64, string, int) error             { return f.err }
func (f failing) DropDB(context.Context, int64) error                            { return f.err }
func (f failing) DBSize(context.Context, int64) (int64, error)                   { return 0, f.err }
func (f failing) SetDBReadOnly(context.Context, int64, bool) error               { return f.err }
func (f failing) SetDBConnectionLimit(context.Context, int64, int) error         { return f.err }
func (f failing) Sample(context.Context) (sample.Sample, error)                  { return sample.Sample{}, f.err }
func (f failing) ExportVolume(context.Context, string, io.Writer) error          { return f.err }
func (f failing) ImportVolume(context.Context, string, io.Reader) error          { return f.err }
func (f failing) DumpDB(context.Context, int64, io.Writer) error                 { return f.err }
func (f failing) RestoreDB(context.Context, int64, io.Reader) error              { return f.err }
