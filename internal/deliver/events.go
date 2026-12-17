package deliver

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// Events records what the deliverer does, for a person watching:
// *monitor.Log.
type Events interface {
	Emit(e monitor.Event)
}

// emit records e when the deliverer has somewhere to record it.
func (d *Deliverer) emit(e monitor.Event) {
	if d.deps.Events != nil {
		d.deps.Events.Emit(e)
	}
}

// noteSession records why s's wake facts get no frame when that differs
// from what was recorded last; NoteNone, the state having ended, records
// nothing and forgets it. d.mu must be held.
func (d *Deliverer) noteSession(id string, s *sessionState, note monitor.Note, until time.Time) {
	if note == s.noted && until.Equal(s.notedUntil) {
		return
	}
	s.noted, s.notedUntil = note, until
	if note != monitor.NoteNone {
		d.emit(monitor.Event{Kind: monitor.Waiting, Session: id, Note: note, Until: until})
	}
}

// noteHeldBack records why s's waiting wake facts get no frame now: a frame
// in flight, an undelivered frame, or a turn that ended without a stop. A
// session with none waiting has its reason forgotten. A wake budget refusal
// recorded before is forgotten once none wait and no frame is in flight, and
// after a turn that ended without a stop, which can hold the session back
// for long; not while a frame is in flight or undelivered, which follows
// the flush that recorded it. d.mu must be held.
func (d *Deliverer) noteHeldBack(id string, s *sessionState, now time.Time) {
	inFlight := slices.ContainsFunc(s.digests, func(od *openDigest) bool { return od.state == DigestWritten })
	if !slices.ContainsFunc(s.queue, func(e queued) bool { return e.waiting() && e.fact.Wake }) {
		if !inFlight {
			s.budgetNoted = nil
		}
		d.noteSession(id, s, monitor.NoteNone, time.Time{})
		return
	}
	note, until := monitor.NoteNone, time.Time{}
	switch {
	case inFlight:
		note = monitor.NoteInFlight
	case !s.undelivered.allows(now):
		note, until = monitor.NoteUndelivered, retryAt(s.undelivered)
	case !s.turns.allows(now):
		note, until = monitor.NoteIncompleteTurn, retryAt(s.turns)
		s.budgetNoted = nil
	}
	d.noteSession(id, s, note, until)
}

// retryAt is when r's one retry may go; zero when none may until the count
// is cleared.
func retryAt(r retry) time.Time {
	if r.faults == 1 {
		return r.at
	}
	return time.Time{}
}

// noteUnregistered records that s, which has waiting wake facts, gets no
// frame because it is not registered, or else because it is in bypass mode,
// and forgets a wake budget refusal recorded before. d.mu must be held.
func (d *Deliverer) noteUnregistered(id string, s *sessionState, registered bool) {
	s.budgetNoted = nil
	note := monitor.NoteNotRegistered
	if registered {
		note = monitor.NoteBypass
	}
	d.noteSession(id, s, note, time.Time{})
}

// noteFlushed records how id's flush ended: note, or NoteNone when nothing
// at the session's level held its frame back. A session not in the live
// listing was not asked about its wake budget, so a refusal recorded before
// is forgotten.
func (d *Deliverer) noteFlushed(id string, note monitor.Note) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.sessions[id]; s != nil {
		if note == monitor.NoteNotListed {
			s.budgetNoted = nil
		}
		d.noteSession(id, s, note, time.Time{})
	}
}

// noteBudget records each of asks' threads the wake budget refused, as
// allowed says, unless its refusal is recorded already, and forgets the
// others.
func (d *Deliverer) noteBudget(id string, asks []policy.ThreadWake, allowed map[forge.ThreadRef]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.sessions[id]
	if s == nil {
		return
	}
	refused := map[forge.ThreadRef]bool{}
	for i := range asks {
		t := asks[i].Thread
		if allowed[t] {
			continue
		}
		refused[t] = true
		if !s.budgetNoted[t] {
			d.emit(monitor.Event{Kind: monitor.Waiting, Session: id, Thread: t, Note: monitor.NoteBudget})
		}
	}
	s.budgetNoted = refused
}

// noteNoListing records that a flush could not read the live listing, for
// sessions sessions, unless that is recorded already.
func (d *Deliverer) noteNoListing(sessions int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.noListing {
		d.noListing = true
		d.emit(monitor.Event{Kind: monitor.Waiting, Note: monitor.NoteNoListing, Count: sessions})
	}
}

// listed keeps the names a live listing just read gives sessions, and
// forgets a failed read recorded before it.
func (d *Deliverer) listed(live []session.Live) {
	names := make(map[string]string, len(live))
	for _, l := range live {
		if names[l.SessionID] == "" {
			names[l.SessionID] = l.Name
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.names, d.noListing = names, false
}

// ListedName returns the name the last live listing the deliverer read gave
// session id, as the listing gave it; empty when it gave none or none was
// read. It reads no listing.
func (d *Deliverer) ListedName(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.names[id]
}
