package registry

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// ThreadMemory is what the daemon remembers of reading one bound thread,
// named by Host, the binding's host in lower case, and NodeID. The store
// keeps it with the records, and at Open gives back only the memory of a
// node still bound whose records and memory are as the store wrote them.
type ThreadMemory struct {
	Host, NodeID string
	// ContentRead is set once content was read; UpdatedAt and Fingerprint
	// are the thread's at that read, and ContentAt when it was made.
	ContentRead bool
	UpdatedAt   time.Time
	Fingerprint string
	ContentAt   time.Time
	// Seen is set once the thread was detected; SeenHead and SeenRollup are
	// what the last detection showed, and ChangedAt when either changed.
	Seen                 bool
	SeenHead, SeenRollup string
	ChangedAt            time.Time
	// CIRead is set once checks were read; CIHead and CIRollup are the
	// detection's at that read, CIAt when it was made, and RunningSince when
	// a check was first seen running on CIHead.
	CIRead           bool
	CIHead, CIRollup string
	CIAt             time.Time
	RunningSince     time.Time
}

// Wake is one wake a session was allowed.
type Wake struct {
	At     time.Time
	Exempt bool
}

// WakeKey names one session's wakes on one thread, the thread as the
// session's binding names it.
type WakeKey struct {
	Thread  forge.ThreadRef
	Session string
}

// Wakes are the wake budgets' memory: each session's wakes, its wakes on
// each thread, and its last exempt wake on each thread.
type Wakes struct {
	Sessions map[string][]Wake
	Threads  map[WakeKey][]time.Time
	Exempt   map[WakeKey]time.Time
}

// Push names an author reported able to push to a path on a host.
type Push struct{ Host, Path, Login string }

// PolicyMemory is what the policy learned: its wake budgets and when each
// author was last reported able to push.
type PolicyMemory struct {
	Wakes  Wakes
	Pushes map[Push]time.Time
}

// OpenDigest is a digest in flight as a clean stop left it: its token, the
// path it took and its state, in the deliverer's words, when it entered its
// state, whether a turn began after it, and the positions in the session's
// pending facts of the facts it carries.
type OpenDigest struct {
	Token, Via, State string
	At                time.Time
	TurnBegun         bool
	Facts             []int
}

// SetReadMemory replaces the read memory, leaving out an entry state.yaml
// could not hold. Like every change to what the daemon learned, it makes
// the next flush write only when it learns something: a new entry, or one
// that changed besides the time of a read (ContentAt, CIAt). A change that
// only forgets or moves the time of a read is written by the next write,
// and by Close.
func (s *Store) SetReadMemory(entries []ThreadMemory) {
	next := make(map[memoryKey]ThreadMemory, len(entries))
	for i := range entries {
		m := normalMemory(entries[i])
		if encodable(storeMemory(&m, "")) == nil {
			next[memoryKey{m.Host, m.NodeID}] = m
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	learns := false
	for k := range next {
		m := next[k]
		old, ok := s.memory[k]
		old.ContentAt, old.CIAt = m.ContentAt, m.CIAt
		learns = learns || !ok || old != m
	}
	s.learned(learns, !maps.Equal(s.memory, next))
	s.memory = next
}

// ReadMemory returns the read memory.
func (s *Store) ReadMemory() []ThreadMemory {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.memory))
}

// pushRenewal is how far a push's time must move past the time state.yaml
// holds for the move to be written at once. Within it, an older time a crash
// keeps ages the entry out at most this much early, against a memory of
// months; beyond it, the entry could age out at a restart while the host
// still reports the access.
const pushRenewal = 24 * time.Hour

// SetPolicyMemory replaces what the policy learned, leaving out what
// state.yaml could not hold and the wakes and exemptions of a session whose
// id is not a session id (session.ValidID). A new wake, exemption or push,
// a push gone (revoked, or aged out: the store cannot tell, and a crash
// must not bring back a revoked access) and a push seen again more than
// pushRenewal after the time state.yaml holds make the next flush write
// it; a wake or exemption forgotten, or a push seen again sooner, is
// written by the next write.
func (s *Store) SetPolicyMemory(m PolicyMemory) {
	next := clonePolicyMemory(m, func(t time.Time) bool { return encodable(t) == nil })
	maps.DeleteFunc(next.Wakes.Sessions, func(id string, _ []Wake) bool { return !validSessionID(id) })
	maps.DeleteFunc(next.Wakes.Threads, func(k WakeKey, _ []time.Time) bool { return !validSessionID(k.Session) })
	maps.DeleteFunc(next.Wakes.Exempt, func(k WakeKey, _ time.Time) bool { return !validSessionID(k.Session) })
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.policy
	learns := false
	for id, ws := range next.Wakes.Sessions {
		learns = learns || slices.ContainsFunc(ws, func(w Wake) bool { return !slices.Contains(old.Wakes.Sessions[id], w) })
	}
	for t, ts := range next.Wakes.Threads {
		learns = learns || slices.ContainsFunc(ts, func(at time.Time) bool { return !slices.Contains(old.Wakes.Threads[t], at) })
	}
	for t, at := range next.Wakes.Exempt {
		was, ok := old.Wakes.Exempt[t]
		learns = learns || !ok || was != at
	}
	for p, at := range next.Pushes {
		_, ok := old.Pushes[p]
		written, saved := s.savedPushes[p]
		learns = learns || !ok || saved && at.Sub(written) > pushRenewal
	}
	for p := range old.Pushes {
		_, kept := next.Pushes[p]
		learns = learns || !kept
	}
	s.learned(learns, !samePolicyMemory(old, next))
	s.policy = next
}

// PolicyMemory returns what the policy learned.
func (s *Store) PolicyMemory() PolicyMemory {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clonePolicyMemory(s.policy, func(time.Time) bool { return true })
}

// SetHolds replaces the holds of paced hosts, the time each ends by host.
// A new or changed hold makes the next flush write it; a hold gone is
// written by the next write.
func (s *Store) SetHolds(holds map[string]time.Time) {
	next := map[string]time.Time{}
	for h, until := range holds {
		if encodable(until) == nil {
			next[h] = normalTime(until)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	learns := false
	for h, until := range next {
		was, ok := s.holds[h]
		learns = learns || !ok || was != until
	}
	s.learned(learns, !maps.Equal(s.holds, next))
	s.holds = next
}

// Holds returns the holds of paced hosts.
func (s *Store) Holds() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.holds) == 0 {
		return nil
	}
	return maps.Clone(s.holds)
}

// SetInFlight replaces session's pending facts with facts and records the
// digests in flight that carry some of them, to be written with them. Open
// gives them back once, through TakeInFlight, and writes state.yaml without
// them, so they come back only after the stop that wrote them. Any later
// change to the session's pending facts, or a move of the session, drops
// them. It refuses digests that do not fit facts: a token empty or given
// twice, no facts, or a position outside facts or in two digests.
func (s *Store) SetInFlight(session string, facts []differ.Fact, open []OpenDigest) error {
	if !validSessionID(session) {
		return fmt.Errorf("recording digests in flight: %w", ErrInvalid)
	}
	tokens := map[string]bool{}
	carried := map[int]bool{}
	for _, od := range open {
		if od.Token == "" || tokens[od.Token] || len(od.Facts) == 0 {
			return fmt.Errorf("recording digests in flight: %w", ErrInvalid)
		}
		tokens[od.Token] = true
		for _, i := range od.Facts {
			if i < 0 || i >= len(facts) || carried[i] {
				return fmt.Errorf("recording digests in flight: %w", ErrInvalid)
			}
			carried[i] = true
		}
	}
	facts = cloneFacts(facts)
	if err := encodable(storeFacts(facts)); err != nil {
		return err
	}
	open = cloneDigests(open)
	for i := range open {
		if err := encodable(open[i].At); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(facts) == 0 {
		delete(s.pending, session)
	} else {
		s.pending[session] = facts
	}
	delete(s.restored, session)
	if len(open) == 0 {
		delete(s.inflight, session)
	} else {
		s.inflight[session] = open
	}
	s.gen++
	return nil
}

// TakeInFlight returns, once, the digests in flight Open read for session,
// their positions in its pending facts as Open read them.
func (s *Store) TakeInFlight(session string) []OpenDigest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.restored[session]
	delete(s.restored, session)
	return out
}

// dropInFlight forgets the digests in flight of sessions, whose pending
// facts are changing. s.mu must be held.
func (s *Store) dropInFlight(sessions ...string) {
	for _, id := range sessions {
		delete(s.inflight, id)
		delete(s.restored, id)
	}
}

// learned notes a change to what the daemon learned: one that learns
// something leaves the state unsaved, any other only waits for the next
// write. s.mu must be held.
func (s *Store) learned(learns, changed bool) {
	switch {
	case learns:
		s.gen++
	case changed:
		s.lazy++
	}
}

type memoryKey struct{ host, node string }

// normalTime is t as state.yaml gives it back: in UTC, with no monotonic
// reading, so times compare with ==.
func normalTime(t time.Time) time.Time { return t.UTC().Round(0) }

func normalMemory(m ThreadMemory) ThreadMemory {
	for _, t := range []*time.Time{&m.UpdatedAt, &m.ContentAt, &m.ChangedAt, &m.CIAt, &m.RunningSince} {
		*t = normalTime(*t)
	}
	return m
}

// clonePolicyMemory copies m with each time normalized, keeping only the
// times keep accepts; an empty map is nil.
func clonePolicyMemory(m PolicyMemory, keep func(time.Time) bool) PolicyMemory {
	var out PolicyMemory
	for id, ws := range m.Wakes.Sessions {
		var kept []Wake
		for _, w := range ws {
			if keep(w.At) {
				kept = append(kept, Wake{At: normalTime(w.At), Exempt: w.Exempt})
			}
		}
		if len(kept) > 0 {
			out.Wakes.Sessions = setIn(out.Wakes.Sessions, id, kept)
		}
	}
	for t, ts := range m.Wakes.Threads {
		var kept []time.Time
		for _, at := range ts {
			if keep(at) {
				kept = append(kept, normalTime(at))
			}
		}
		if len(kept) > 0 {
			out.Wakes.Threads = setIn(out.Wakes.Threads, t, kept)
		}
	}
	for t, at := range m.Wakes.Exempt {
		if keep(at) {
			out.Wakes.Exempt = setIn(out.Wakes.Exempt, t, normalTime(at))
		}
	}
	for p, at := range m.Pushes {
		if keep(at) {
			out.Pushes = setIn(out.Pushes, p, normalTime(at))
		}
	}
	return out
}

// setIn sets m[k] to v, making m first when it is nil.
func setIn[K comparable, V any](m map[K]V, k K, v V) map[K]V {
	if m == nil {
		m = map[K]V{}
	}
	m[k] = v
	return m
}

func samePolicyMemory(a, b PolicyMemory) bool {
	return maps.EqualFunc(a.Wakes.Sessions, b.Wakes.Sessions, slices.Equal) &&
		maps.EqualFunc(a.Wakes.Threads, b.Wakes.Threads, slices.Equal) &&
		maps.Equal(a.Wakes.Exempt, b.Wakes.Exempt) && maps.Equal(a.Pushes, b.Pushes)
}

func cloneDigests(open []OpenDigest) []OpenDigest {
	out := slices.Clone(open)
	for i := range out {
		out[i].At = normalTime(out[i].At)
		out[i].Facts = slices.Clone(out[i].Facts)
	}
	return out
}
