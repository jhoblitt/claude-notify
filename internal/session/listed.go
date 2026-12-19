package session

import (
	"context"
	"slices"
	"time"
)

// Lister reads the live listing.
//
//counterfeiter:generate . Lister
type Lister interface {
	Live(ctx context.Context) ([]Live, error)
}

// ListedThrough returns a Lister that reads through l and, after each
// listing it reads, tells d of it (Listed), as read from the time now gave
// just before the read began. A read that fails tells d nothing.
func (d *Directory) ListedThrough(l Lister, now func() time.Time) Lister {
	return listedThrough{d: d, l: l, now: now}
}

type listedThrough struct {
	d   *Directory
	l   Lister
	now func() time.Time
}

func (t listedThrough) Live(ctx context.Context) ([]Live, error) {
	readAt := t.now()
	live, err := t.l.Live(ctx)
	if err == nil {
		t.d.Listed(live, readAt)
	}
	return live, err
}

// Gone counts the registrations Listed could forget, as the last write of
// the file found them: those with a socket path where there was no socket
// of the user's own. It reads no file system, and is zero for a directory
// kept in memory only.
func (d *Directory) Gone() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gone
}

// Listed forgets, in memory and so in the file, each registration whose
// last hook was before readAt, the time a read of live began, that has a
// socket path where there is no longer a socket of the user's own named for
// its pid, as Confirm checks it, and whose session live does not list. Such
// a registration can be given no frame, and its session, if it still runs,
// registers again at its next hook, as a session the daemon had never seen
// does; so the registrations kept, and the sockets each write of the file
// checks, are those of the sessions still running rather than of every
// session that ever registered. A registration with no socket path, one the
// listing shows, and one whose hook came after readAt are kept.
func (d *Directory) Listed(live []Live, readAt time.Time) {
	d.mu.Lock()
	var stale []Registration
	for id, r := range d.byID {
		if r.Socket != "" && r.RegisteredAt.Before(readAt) &&
			!slices.ContainsFunc(live, func(l Live) bool { return l.SessionID == id }) {
			stale = append(stale, r)
		}
	}
	d.mu.Unlock()
	// Checked outside d.mu, so a lookup never waits on the file system.
	stale = slices.DeleteFunc(stale, func(r Registration) bool { return ownSocket(r.Socket, r.PID) })
	if len(stale) == 0 {
		return
	}
	d.mu.Lock()
	for _, r := range stale {
		// A hook since the check replaced it, and is kept.
		if cur, ok := d.byID[r.ID]; ok && cur == r {
			delete(d.byID, r.ID)
		}
	}
	d.mu.Unlock()
	d.save()
}
