// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"

	"github.com/fodydev/fodycloud/internal/service"
)

// regionInfo is what the students' pages show of the regions: nothing on
// a platform with one region.
type regionInfo struct {
	Open   []service.Region  // offered for a new app; the picker shows with 2 or more
	Labels map[string]string // name → label, for the apps' region
	Multi  bool              // the platform has several regions
}

func (w *Web) regions(ctx context.Context) regionInfo {
	ri := regionInfo{Labels: map[string]string{}}
	all, err := w.Svc.Regions(ctx)
	if err != nil {
		w.Log.Error("regions", "err", err)
		return ri
	}
	for _, g := range all {
		ri.Labels[g.Name] = g.Label
	}
	ri.Multi = len(all) > 1
	if ri.Open, err = w.Svc.OpenRegions(ctx); err != nil {
		w.Log.Error("open regions", "err", err)
	}
	return ri
}
