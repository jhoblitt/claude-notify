// Package monitor is the daemon's record of what it does, for a person to
// watch: a bounded log of recent events, in memory only, and the monitors
// attached to it, each fed the events that follow its attach through a
// bounded buffer the daemon never waits on.
package monitor

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// The defaults Options takes for a zero field.
const (
	// Keep is how many events the log keeps.
	Keep = 1000
	// MaxMonitors is how many monitors may be attached at once.
	MaxMonitors = 8
	// Buffer is how many events wait for one monitor before it misses some.
	Buffer = 256
)

// ErrFull reports an attach refused because MaxMonitors are attached.
var ErrFull = errors.New("as many monitors are attached as allowed")

// Kind is what an Event records.
type Kind int

// The kinds of event.
const (
	// Sweep: a sweep ended with Outcome, having read Count threads.
	Sweep Kind = iota + 1
	// Fact: Fact was generated for Binding, at Index among the Batch of
	// facts decided with it.
	Fact
	// Decided: Fact, at Index in Batch, was decided for Binding as
	// Disposition, for Reason, and queued; Note is NoteNotRegistered when
	// the session is not registered.
	Decided
	// Waiting: Count wake facts wait for Session for Note; with Thread set,
	// that thread's wait for the wake budget.
	Waiting
	// Sent: a digest carrying Count facts went to Session Via a path.
	Sent
	// Done: Count digests of Session completed.
	Done
	// Bound: inference made or recorded Binding.
	Bound
	// Cap: Session holds Count inferred bindings, the cap.
	Cap
	// Host: Host became Available, or unavailable.
	Host
)

// Note is why wake facts wait for a session instead of going to it now.
type Note int

// The notes.
const (
	NoteNone Note = iota
	NoteNotRegistered
	NoteBypass
	NoteInFlight
	// NoteUndelivered and NoteIncompleteTurn: one more frame may go at
	// Event.Until; with Until zero, none until a hook, or a stop.
	NoteUndelivered
	NoteIncompleteTurn
	NoteNotListed
	NoteNoListing
	NoteBudget
	NoteWriteFailed
)

// Event is one thing the daemon did. Only the fields its Kind names are set.
type Event struct {
	// At is when it was emitted, by the log's clock.
	At      time.Time
	Kind    Kind
	Session string
	Thread  forge.ThreadRef
	Binding registry.Binding
	Fact    differ.Fact
	// Batch is shared by the events of one batch; it is never changed.
	Batch       []differ.Fact
	Index       int
	Disposition policy.Disposition
	Reason      policy.Reason
	Note        Note
	Until       time.Time
	Outcome     string
	Count       int
	// Via is the deliverer's name for the path a digest took.
	Via       string
	Host      string
	Available bool
}

// Item is what a monitor receives: Missed events it was not given, then
// Event, when there is one.
type Item struct {
	Missed int
	Event  *Event
}

// Options size a log; a zero field takes its default.
type Options struct {
	Keep, Monitors, Buffer int
}

// Log keeps the newest events and feeds the attached monitors. Its lock is
// a leaf: nothing else is locked while it is held, and nothing is written
// to a connection under it. A nil *Log records nothing.
type Log struct {
	now func() time.Time
	o   Options

	mu sync.Mutex
	// ring holds the newest events, ring[head] the oldest once it is full.
	ring     []Event
	head     int
	monitors map[*Monitor]struct{}
}

// New returns an empty log stamping events with now.
func New(now func() time.Time, o Options) *Log {
	if o.Keep <= 0 {
		o.Keep = Keep
	}
	if o.Monitors <= 0 {
		o.Monitors = MaxMonitors
	}
	if o.Buffer <= 0 {
		o.Buffer = Buffer
	}
	return &Log{now: now, o: o, ring: make([]Event, 0, o.Keep), monitors: map[*Monitor]struct{}{}}
}

// Emit stamps e, keeps it, dropping the oldest event at the bound, and
// offers it to every attached monitor that matches it, without waiting: a
// monitor whose buffer is full misses it, and is told how many it missed.
func (l *Log) Emit(e Event) {
	if l == nil {
		return
	}
	e.Fact.Names = slices.Clone(e.Fact.Names)
	e.At = l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ring) < cap(l.ring) {
		l.ring = append(l.ring, e)
	} else {
		l.ring[l.head] = e
		l.head = (l.head + 1) % len(l.ring)
	}
	for m := range l.monitors {
		if m.match != nil && !m.match(&e) {
			continue
		}
		select {
		case m.ch <- Item{Missed: m.missed, Event: &e}:
			m.missed = 0
		default:
			m.missed++
		}
	}
}

// Attach attaches a monitor that receives every event emitted from now on
// that match accepts, nil accepting all, and returns it with the newest
// replay events kept that match accepts, oldest first. It fails with
// ErrFull when the log's limit of monitors is attached.
func (l *Log) Attach(replay int, match func(*Event) bool) (*Monitor, []Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.monitors) >= l.o.Monitors {
		return nil, nil, ErrFull
	}
	var kept []Event
	for i := range len(l.ring) {
		if replay <= 0 {
			break
		}
		e := &l.ring[(l.head+len(l.ring)-1-i)%len(l.ring)]
		if match == nil || match(e) {
			kept = append(kept, *e)
			replay--
		}
	}
	slices.Reverse(kept)
	m := &Monitor{l: l, ch: make(chan Item, l.o.Buffer), match: match}
	l.monitors[m] = struct{}{}
	return m, kept, nil
}

// Attached counts the monitors attached.
func (l *Log) Attached() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.monitors)
}

// Monitor is one attached reader of the log.
type Monitor struct {
	l     *Log
	ch    chan Item
	match func(*Event) bool
	// missed is guarded by l.mu.
	missed int
}

// Next returns the next item for m, waiting until there is one or ctx ends,
// when ok is false. Once m has taken every event waiting for it, the events
// it missed since are told as an item of their own.
func (m *Monitor) Next(ctx context.Context) (it Item, ok bool) {
	select {
	case it = <-m.ch:
		return it, true
	default:
	}
	m.l.mu.Lock()
	n := m.missed
	m.missed = 0
	m.l.mu.Unlock()
	if n > 0 {
		return Item{Missed: n}, true
	}
	select {
	case it = <-m.ch:
		return it, true
	case <-ctx.Done():
		return Item{}, false
	}
}

// Close detaches m; it receives nothing more. Closing again does nothing.
func (m *Monitor) Close() {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	delete(m.l.monitors, m)
}
