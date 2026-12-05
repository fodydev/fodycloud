// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package nodeapi connects the control plane to the agents of its other
// nodes. The control plane never calls a node: each agent long-polls the
// control plane over HTTPS (nodes.<domain>, a per-node bearer token), runs
// the operations it receives on its own server (node.Local), and posts
// their output and result back. So a node behind NAT or on a slow, lossy
// intercontinental link works, and only control messages cross regions.
//
// The control plane side is Hub, whose Runtime(node) is a node.Runtime like
// the local one: the worker, the monitor and the service don't know where
// an operation runs. The node side is Agent.
package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/plans"
)

// Command is one operation sent to an agent.
type Command struct {
	ID   string          `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

// PollRequest is what an agent sends when it asks for work.
type PollRequest struct {
	Version string   `json:"version"`
	Running []string `json:"running"` // IDs of the commands it is still executing
}

// PollResponse is the work for an agent: new commands, and commands to
// cancel (their caller gave up).
type PollResponse struct {
	Commands []Command `json:"commands"`
	Cancel   []string  `json:"cancel"`
}

// Result is the outcome of a command.
type Result struct {
	Value json.RawMessage `json:"value,omitempty"`
	Error string          `json:"error,omitempty"`
}

// Arguments of the operations (one struct for all: unused fields are empty).
type args struct {
	App      string         `json:"app,omitempty"`
	AppID    int64          `json:"app_id,omitempty"`
	Size     string         `json:"size,omitempty"`
	Password string         `json:"password,omitempty"`
	Plan     *plans.Plan    `json:"plan,omitempty"`
	N        int            `json:"n,omitempty"`
	Flag     bool           `json:"flag,omitempty"`
	Build    *builder.Spec  `json:"build,omitempty"`
	Deploy   *deployer.Spec `json:"deploy,omitempty"`
	// Transfer is the control plane's transfer of a streaming operation
	// (transfer.go).
	Transfer string `json:"transfer,omitempty"`
}

type buildResult struct {
	Image  string `json:"image"`
	Commit string `json:"commit"`
}

// Operation names.
const (
	opDetect        = "detect"
	opBuild         = "build"
	opDeploy        = "deploy"
	opStop          = "stop"
	opStart         = "start"
	opRemove        = "remove"
	opApplyLimits   = "apply_limits"
	opLogs          = "logs"
	opRunning       = "running"
	opCreateVolume  = "create_volume"
	opRemoveVolume  = "remove_volume"
	opVolumeUsage   = "volume_usage"
	opVolumeMissing = "volume_missing"
	opStartValkey   = "start_valkey"
	opResizeValkey  = "resize_valkey"
	opStopValkey    = "stop_valkey"
	opRemoveValkey  = "remove_valkey"
	opValkeyRunning = "valkey_running"
	opCreateDB      = "create_db"
	opDropDB        = "drop_db"
	opDBSize        = "db_size"
	opDBReadOnly    = "db_read_only"
	opDBConnLimit   = "db_connection_limit"
	opSample        = "sample"
	opExportVolume  = "export_volume"
	opImportVolume  = "import_volume"
	opDumpDB        = "dump_db"
	opRestoreDB     = "restore_db"
)

// longOps run as long as their caller allows: builds and deploys, which
// stream their output, and the copies of a move. The others get
// shortOpTimeout when their caller set no deadline.
var longOps = map[string]bool{opDetect: true, opBuild: true, opDeploy: true,
	opExportVolume: true, opImportVolume: true, opDumpDB: true, opRestoreDB: true}

func plan(a args) plans.Plan {
	if a.Plan == nil {
		return plans.Plan{}
	}
	return *a.Plan
}

// execute runs one command on the node's Runtime and returns its result
// value. Output (builds, deploys) goes to out.
func execute(ctx context.Context, rt node.Runtime, op string, raw json.RawMessage, out io.Writer) (any, error) {
	var a args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("%s: bad arguments: %w", op, err)
		}
	}
	switch op {
	case opDetect:
		if a.Build == nil {
			return nil, fmt.Errorf("%s: no build spec", op)
		}
		return rt.Detect(ctx, *a.Build, out)
	case opBuild:
		if a.Build == nil {
			return nil, fmt.Errorf("%s: no build spec", op)
		}
		img, commit, err := rt.Build(ctx, *a.Build, out)
		return buildResult{img, commit}, err
	case opDeploy:
		if a.Deploy == nil {
			return nil, fmt.Errorf("%s: no deploy spec", op)
		}
		return nil, rt.Deploy(ctx, *a.Deploy, out)
	case opStop:
		return nil, rt.Stop(ctx, a.App)
	case opStart:
		return rt.Start(ctx, a.App)
	case opRemove:
		return nil, rt.Remove(ctx, a.App)
	case opApplyLimits:
		return nil, rt.ApplyLimits(ctx, a.App, plan(a))
	case opLogs:
		return rt.Logs(ctx, a.App, a.N)
	case opRunning:
		return rt.Running(ctx, a.App), nil
	case opCreateVolume:
		return nil, rt.CreateVolume(ctx, a.App, a.Size)
	case opRemoveVolume:
		return nil, rt.RemoveVolume(ctx, a.App)
	case opVolumeUsage:
		return rt.VolumeUsage(ctx, a.App)
	case opVolumeMissing:
		return rt.VolumeMissing(ctx, a.App), nil
	case opStartValkey:
		return nil, rt.StartValkey(ctx, a.App, a.Password, plan(a))
	case opResizeValkey:
		return nil, rt.ResizeValkey(ctx, a.App, a.Password, plan(a))
	case opStopValkey:
		return nil, rt.StopValkey(ctx, a.App)
	case opRemoveValkey:
		return nil, rt.RemoveValkey(ctx, a.App)
	case opValkeyRunning:
		return rt.ValkeyRunning(ctx, a.App), nil
	case opCreateDB:
		return nil, rt.CreateDB(ctx, a.AppID, a.Password, a.N)
	case opDropDB:
		return nil, rt.DropDB(ctx, a.AppID)
	case opDBSize:
		return rt.DBSize(ctx, a.AppID)
	case opDBReadOnly:
		return nil, rt.SetDBReadOnly(ctx, a.AppID, a.Flag)
	case opDBConnLimit:
		return nil, rt.SetDBConnectionLimit(ctx, a.AppID, a.N)
	case opSample:
		return rt.Sample(ctx)
	}
	return nil, fmt.Errorf("unknown operation %q (agent older than the control plane?)", op)
}
