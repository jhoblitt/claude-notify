package daemon

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// flushState writes what the store holds unsaved, and reports whether it
// is saved. A write that failed is left for the next flush and logged at
// error level when writes start to fail and, while they go on failing, at
// the end of each sweep (sweep set); its other repeats go to debug. The
// first write that succeeds after a failure is logged at info. One that
// took effect but was not synced is logged and counts as saved.
func (d *Daemon) flushState(ctx context.Context, sweep bool) bool {
	err := d.deps.Store.Flush()
	if err == nil || errors.Is(err, registry.ErrNotDurable) {
		if err != nil {
			d.log.WarnContext(ctx, "record written but not synced", slog.Any("error", err))
		}
		if d.flushFailing.Swap(false) {
			d.log.InfoContext(ctx, "storing records succeeded again")
		}
		return true
	}
	level := slog.LevelDebug
	if !d.flushFailing.Swap(true) || sweep {
		level = slog.LevelError
	}
	d.log.Log(ctx, level, "storing record failed", slog.Any("error", err))
	return false
}

// flushedAfter runs op, a control request, and flushes the store before
// answering when the store changed meanwhile, so that what the request
// changed is written before its answer goes out; a request that changed
// nothing does not wait on a write in progress. The answer is op's whatever
// the flush did: changes not written are logged and left for the next
// flush, as a failed write of them was.
func (d *Daemon) flushedAfter(ctx context.Context, op func() control.Response) control.Response {
	before := d.deps.Store.Changes()
	resp := op()
	if d.deps.Store.Changes() != before {
		d.flushState(ctx, false)
	}
	return resp
}

// tick is one turn of the deliverer's clock, and a flush of what it
// changed.
func (d *Daemon) tick(ctx context.Context) {
	before := d.deps.Store.Changes()
	d.deps.Deliverer.Tick(ctx)
	if d.deps.Store.Changes() != before {
		d.flushState(ctx, false)
	}
}

// unsaved makes the outcome status shows for the last sweep at least
// partial, as a failed write of a record did, and so that of each host it
// read one of whose threads' records it set: the state could not be
// written.
func (d *Daemon) unsaved(sweeps map[*hostState]*hostSweep, threads []*thread) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweep.Outcome = worse(d.sweep.Outcome, SweepPartial)
	for _, t := range threads {
		if t.stored && t.host != nil && !sweeps[t.host].unavailable {
			t.host.outcome = worse(t.host.outcome, SweepPartial)
		}
	}
}
