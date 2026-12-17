package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/digest"
)

// retryCap is the longest wait between two reads of an unavailable host's
// account. The first wait is Config.Interval, and each failure doubles it.
const retryCap = 30 * time.Minute

// retryUnavailable runs one retry loop for each host unavailable now, apart
// from the sweep, and returns once every loop has ended: its host became
// available, or ctx ended.
func (d *Daemon) retryUnavailable(ctx context.Context) {
	var wg sync.WaitGroup
	for _, h := range d.hosts {
		d.mu.Lock()
		down := h.unavailable
		d.mu.Unlock()
		if down {
			wg.Go(func() { d.retryAccount(ctx, h) })
		}
	}
	wg.Wait()
}

// retryAccount reads h's account, one attempt at a time, until it can or
// ctx ends, waiting Config.Interval before the first attempt and twice the
// last wait, at most retryCap, after each failure.
func (d *Daemon) retryAccount(ctx context.Context, h *hostState) {
	wait := min(d.cfg.Interval, retryCap)
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.after(wait):
		}
		if d.readAccount(ctx, h) {
			return
		}
		wait = min(2*wait, retryCap)
	}
}

// readAccount reads h's account through its reader within
// Config.AccountTimeout and reports whether it could. On success it gives
// the policy the login as h's viewer, and only then, under d.mu, records it
// as h's account and marks h available, so the first sweep that reads h
// already knows its viewer. A failure is logged at debug only: the log
// shows changes of state, not attempts.
func (d *Daemon) readAccount(ctx context.Context, h *hostState) bool {
	actx, cancel := context.WithTimeout(ctx, d.cfg.AccountTimeout)
	a, err := h.Reader.Account(actx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			d.log.DebugContext(ctx, "reading the host's account failed; trying again later",
				slog.String("host", h.Name), slog.Any("error", err))
		}
		return false
	}
	d.deps.Policy.SetViewer(h.Name, a.Login)
	d.mu.Lock()
	h.account, h.unavailable, h.since = a.Login, false, time.Time{}
	d.mu.Unlock()
	d.noteHost(h, true)
	d.log.InfoContext(ctx, "host available",
		slog.String("host", h.Name), slog.String("account", digest.Reduce(a.Login, h.decl.MaxLogin)))
	return true
}
