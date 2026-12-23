// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"io"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/sample"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// Runtime returns the Runtime of a remote node: each operation is sent to
// the node's agent.
func (h *Hub) Runtime(node string) node.Runtime { return remote{h, node} }

type remote struct {
	h    *Hub
	node string
}

var _ node.Runtime = remote{}

func (r remote) do(ctx context.Context, op string, a args, out io.Writer, res any) error {
	return r.h.call(ctx, r.node, op, a, out, res)
}

func (r remote) Detect(ctx context.Context, s builder.Spec, log io.Writer) (stacks.Detection, error) {
	var d stacks.Detection
	err := r.do(ctx, opDetect, args{Build: &s}, log, &d)
	return d, err
}

func (r remote) Build(ctx context.Context, s builder.Spec, log io.Writer) (string, string, error) {
	var b buildResult
	err := r.do(ctx, opBuild, args{Build: &s}, log, &b)
	return b.Image, b.Commit, err
}

func (r remote) Deploy(ctx context.Context, s deployer.Spec, log io.Writer) ([]deployer.Replaced, error) {
	var replaced []deployer.Replaced
	err := r.do(ctx, opDeploy, args{Deploy: &s}, log, &replaced)
	return replaced, err
}

func (r remote) Stop(ctx context.Context, app string) error {
	return r.do(ctx, opStop, args{App: app}, nil, nil)
}

func (r remote) Start(ctx context.Context, app string) (bool, error) {
	var ok bool
	err := r.do(ctx, opStart, args{App: app}, nil, &ok)
	return ok, err
}

func (r remote) Remove(ctx context.Context, app string) error {
	return r.do(ctx, opRemove, args{App: app}, nil, nil)
}

func (r remote) ApplyLimits(ctx context.Context, app string, p plans.Plan) error {
	return r.do(ctx, opApplyLimits, args{App: app, Plan: &p}, nil, nil)
}

func (r remote) Logs(ctx context.Context, app string, tail int) (string, error) {
	var s string
	err := r.do(ctx, opLogs, args{App: app, N: tail}, nil, &s)
	return s, err
}

func (r remote) Running(ctx context.Context, app string) bool {
	var ok bool
	return r.do(ctx, opRunning, args{App: app}, nil, &ok) == nil && ok
}

func (r remote) CreateVolume(ctx context.Context, app, size string) error {
	return r.do(ctx, opCreateVolume, args{App: app, Size: size}, nil, nil)
}

func (r remote) RemoveVolume(ctx context.Context, app string) error {
	return r.do(ctx, opRemoveVolume, args{App: app}, nil, nil)
}

func (r remote) VolumeUsage(ctx context.Context, app string) (int64, error) {
	var n int64
	err := r.do(ctx, opVolumeUsage, args{App: app}, nil, &n)
	return n, err
}

func (r remote) VolumeMissing(ctx context.Context, app string) bool {
	var ok bool
	return r.do(ctx, opVolumeMissing, args{App: app}, nil, &ok) == nil && ok
}

func (r remote) StartValkey(ctx context.Context, app, password string, p plans.Plan) error {
	return r.do(ctx, opStartValkey, args{App: app, Password: password, Plan: &p}, nil, nil)
}

func (r remote) ResizeValkey(ctx context.Context, app, password string, p plans.Plan) error {
	return r.do(ctx, opResizeValkey, args{App: app, Password: password, Plan: &p}, nil, nil)
}

func (r remote) StopValkey(ctx context.Context, app string) error {
	return r.do(ctx, opStopValkey, args{App: app}, nil, nil)
}

func (r remote) RemoveValkey(ctx context.Context, app string) error {
	return r.do(ctx, opRemoveValkey, args{App: app}, nil, nil)
}

func (r remote) ValkeyRunning(ctx context.Context, app string) bool {
	var ok bool
	return r.do(ctx, opValkeyRunning, args{App: app}, nil, &ok) == nil && ok
}

func (r remote) CreateDB(ctx context.Context, appID int64, password string, connections int) error {
	return r.do(ctx, opCreateDB, args{AppID: appID, Password: password, N: connections}, nil, nil)
}

func (r remote) DropDB(ctx context.Context, appID int64) error {
	return r.do(ctx, opDropDB, args{AppID: appID}, nil, nil)
}

func (r remote) DBSize(ctx context.Context, appID int64) (int64, error) {
	var n int64
	err := r.do(ctx, opDBSize, args{AppID: appID}, nil, &n)
	return n, err
}

func (r remote) SetDBReadOnly(ctx context.Context, appID int64, readOnly bool) error {
	return r.do(ctx, opDBReadOnly, args{AppID: appID, Flag: readOnly}, nil, nil)
}

func (r remote) SetDBConnectionLimit(ctx context.Context, appID int64, n int) error {
	return r.do(ctx, opDBConnLimit, args{AppID: appID, N: n}, nil, nil)
}

func (r remote) Sample(ctx context.Context) (sample.Sample, error) {
	var s sample.Sample
	err := r.do(ctx, opSample, args{}, nil, &s)
	return s, err
}

func (r remote) ExportVolume(ctx context.Context, app string, w io.Writer) error {
	return r.upload(ctx, opExportVolume, args{App: app}, w)
}

func (r remote) ImportVolume(ctx context.Context, app string, rd io.Reader) error {
	return r.download(ctx, opImportVolume, args{App: app}, rd)
}

func (r remote) DumpDB(ctx context.Context, appID int64, w io.Writer) error {
	return r.upload(ctx, opDumpDB, args{AppID: appID}, w)
}

func (r remote) RestoreDB(ctx context.Context, appID int64, rd io.Reader) error {
	return r.download(ctx, opRestoreDB, args{AppID: appID}, rd)
}
