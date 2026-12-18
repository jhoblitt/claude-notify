package daemon

import (
	"context"
	"time"
)

// SameRecord exposes sameRecord to the specs.
var SameRecord = sameRecord

// LimitTouched lowers how many linked pull requests the committed rule
// remembers, so the specs can reach the cap.
func (d *Daemon) LimitTouched(n int) { d.inf.touchedCap = n }

// LimitOriginals lowers how many reads of backports' originals are
// remembered, so the specs can reach the cap.
func (d *Daemon) LimitOriginals(n int) { d.inf.originalsCap = n }

// ReadsPerSession is the bound New set on the reads inference makes for one
// session's pull requests in a run.
func (d *Daemon) ReadsPerSession() int { return d.cfg.MaxReadsPerSession }

// SetAfter replaces the timer the retry loops wait on.
func (d *Daemon) SetAfter(after func(time.Duration) <-chan time.Time) { d.after = after }

// RetryUnavailable runs the retry loops Run runs, until ctx ends or every
// host they retry is available.
func (d *Daemon) RetryUnavailable(ctx context.Context) { d.retryUnavailable(ctx) }

// SweepOnce is one turn of the loop Run runs every Config.Interval.
func (d *Daemon) SweepOnce(ctx context.Context) { d.sweepOnce(ctx) }

// Tick is one turn of the loop Run runs every Config.TickInterval.
func (d *Daemon) Tick(ctx context.Context) { d.tick(ctx) }

// Stopped is what Run does once its loops have ended, before the store is
// closed.
func (d *Daemon) Stopped() { d.stopped(context.Background()) }
