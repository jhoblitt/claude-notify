package daemon

import (
	"context"
	"log/slog"
	"slices"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// writeMemories writes to events.yaml what every host's memory holds of the
// nodes still bound, once one of the memories changed since the last write
// that succeeded: their counts of changes tell, so a sweep that changed
// nothing neither copies nor compares them. It is the daemon's own step,
// made after the state flush at a sweep's end and when the daemon stops,
// and never on a hook's or a control request's path. A write that fails
// changes no outcome: it is tried again at the next sweep, and logged once
// when writes start to fail and once when one succeeds again. d.cycleMu
// must be held.
func (d *Daemon) writeMemories(ctx context.Context) {
	counts := map[*hostState]uint64{}
	changed := false
	for _, h := range d.hosts {
		if h.memory != nil {
			counts[h] = h.memory.Changes()
			changed = changed || counts[h] != h.memoryKept
		}
	}
	if !changed {
		return
	}
	bound := d.boundNodes()
	byHost := make(map[string][]forge.Remembered, len(counts))
	for h := range counts {
		byHost[h.key] = h.memory.Export(func(node string) bool { return bound[nodeKey{h.key, node}] })
	}
	if err := d.deps.Store.WriteEventMemory(byHost); err != nil {
		if !d.memoriesFailing {
			d.memoriesFailing = true
			d.log.WarnContext(ctx, "storing the event memory failed; it is tried again at each sweep, and until it "+
				"succeeds a restart may read events again", slog.String("state_dir", d.deps.Store.Dir()), slog.Any("error", err))
		}
		return
	}
	for h, n := range counts {
		h.memoryKept = n
	}
	if d.memoriesFailing {
		d.memoriesFailing = false
		d.log.InfoContext(ctx, "storing the event memory succeeded again", slog.String("state_dir", d.deps.Store.Dir()))
	}
}

// restoreMemories gives each host's memory what the store kept of the nodes
// in bound on it; what it kept of a host that is not in the table or keeps
// no memory is not used, and the next write leaves it out.
func (d *Daemon) restoreMemories(bound map[nodeKey]bool) {
	for host, entries := range d.deps.Store.TakeEventMemory() {
		h := d.host(host)
		if h == nil || h.memory == nil {
			continue
		}
		h.memory.Import(slices.DeleteFunc(slices.Clone(entries), func(e forge.Remembered) bool {
			return !bound[nodeKey{h.key, e.NodeID}]
		}))
	}
	for _, h := range d.hosts {
		if h.memory != nil {
			h.memoryKept = h.memory.Changes()
		}
	}
}
