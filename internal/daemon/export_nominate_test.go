package daemon

import (
	"context"
	"maps"
	"slices"
	"time"
)

// JudgeDue judges every nomination due now, as the worker Run starts does,
// and returns how long until the next retry is due.
func (d *Daemon) JudgeDue(ctx context.Context) time.Duration { return d.judgeDue(ctx) }

// JudgeNominations runs the worker Run starts until ctx ends.
func (d *Daemon) JudgeNominations(ctx context.Context) { d.judgeNominations(ctx) }

// ReadTimesHeld returns the sessions whose nominated read times are held.
func (d *Daemon) ReadTimesHeld() []string {
	d.noms.mu.Lock()
	defer d.noms.mu.Unlock()
	return slices.Sorted(maps.Keys(d.noms.reads))
}

// Queued returns how many nominations wait to be judged.
func (d *Daemon) Queued() int {
	d.noms.mu.Lock()
	defer d.noms.mu.Unlock()
	return len(d.noms.queue)
}

// LimitJudged lowers how many judged references are remembered, so the
// specs can reach the bound.
func (d *Daemon) LimitJudged(n int) { d.noms.maxJudged = n }
