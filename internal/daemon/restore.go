package daemon

import (
	"context"
	"log/slog"

	"github.com/jhoblitt/claude-notify/internal/session"
)

// confirmRestored reads the live listing, within liveTimeout, when the
// directory holds registrations restored at start that wait for one, and
// settles them against it; or when it holds registrations a listing read
// through it could forget (Directory.Gone), which that read forgets, so
// the registrations kept are bounded whether or not anything else reads a
// listing. A listing that cannot be read leaves them for the next sweep;
// for restored ones that is logged when the reads start to fail and when
// one succeeds again, not at every sweep between.
func (d *Daemon) confirmRestored(ctx context.Context) {
	if d.deps.Lister == nil {
		return
	}
	waiting := d.deps.Sessions.Unconfirmed() > 0
	if !waiting && d.deps.Sessions.Gone() == 0 {
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	live, err := d.deps.Lister.Live(listCtx)
	if err != nil && !waiting {
		d.log.DebugContext(ctx, "reading the live listing to forget ended sessions' registrations failed",
			slog.String("reason", session.ListingFailure(err)))
		return
	}
	if err != nil {
		if !d.confirmFailing.Swap(true) {
			d.log.WarnContext(ctx, "reading the live listing to confirm restored session registrations failed; "+
				"tried again each sweep", slog.String("reason", session.ListingFailure(err)))
		}
		return
	}
	if d.confirmFailing.Swap(false) {
		d.log.InfoContext(ctx, "reading the live listing to confirm restored session registrations succeeded again")
	}
	d.confirm(ctx, live)
}

// confirm settles the restored registrations, if any wait, against live, a
// listing just read. A session it confirms is taken as registered as its
// first hook since start would make it, so one inference round is made due
// for all it confirms, and none again at their next hooks.
func (d *Daemon) confirm(ctx context.Context, live []session.Live) {
	if d.deps.Sessions.Unconfirmed() == 0 {
		return
	}
	confirmed, dropped := d.deps.Sessions.Confirm(live)
	d.mu.Lock()
	for _, id := range confirmed {
		d.log.DebugContext(ctx, "restored session registration confirmed", slog.String("session", id))
		if !d.registered[id] {
			d.registered[id] = true
			d.inferDue = true
		}
	}
	d.mu.Unlock()
	// A sweep and a status request may both settle; the second finds none.
	if len(confirmed) > 0 || dropped > 0 {
		d.log.InfoContext(ctx, "restored session registrations settled against the live listing",
			slog.Int("confirmed", len(confirmed)), slog.Int("dropped", dropped))
	}
}
