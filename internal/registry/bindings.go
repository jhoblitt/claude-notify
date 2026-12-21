package registry

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Role is a session's part in a thread. The zero value is unknown.
type Role int

// The roles. A thread has at most one subscriber and any number of watchers.
const (
	Subscriber Role = iota + 1
	Watcher
)

// Basis is how a recorded backport's original, the subject on the same
// host, path and space that it derives from, is the account's. The zero
// value, BasisOpened, is what every backport recorded before the others
// existed has.
type Basis uint8

// The bases.
const (
	// BasisOpened: the account opened the original.
	BasisOpened Basis = iota
	// BasisCommitted: the original is bound as a subject the account
	// committed to.
	BasisCommitted
	// BasisAssigned: the provider reported the backport assigned to the
	// account, and the original is neither of the above.
	BasisAssigned
)

// Binding ties one thread to one session. The flags and the basis sit
// together so the struct stays under the size gocritic's rangeValCopy
// reports for the many loops that copy a binding.
type Binding struct {
	Thread         forge.ThreadRef
	NodeID, RepoID string
	Kind           forge.ThreadKind
	Session        string
	Role           Role
	Own            bool // the account opened the thread
	Explicit       bool
	Muted          bool
	// Committed is set on a subscriber binding to a subject of the Change kind
	// the account did not open but committed to, in the session's own
	// working directory, when the binding was made.
	Committed bool
	// BackportBasis is how the original of a recorded backport is the
	// account's; BasisOpened for any other binding.
	BackportBasis Basis
	// BackportOf is the number of the subject, on the same host, path and
	// space, that this one derives from, recorded on a subscriber binding; zero
	// for any other binding.
	BackportOf int
}

// IsBackport reports whether b records a backport: a subject of the Change
// kind with a BackportOf in the thread-number range.
func (b Binding) IsBackport() bool {
	return b.Kind == forge.Change && b.BackportOf > 0 && b.BackportOf <= math.MaxInt32
}

// IsCommitted reports whether b is recorded as a subject of the Change kind
// the account committed to.
func (b Binding) IsCommitted() bool {
	return b.Kind == forge.Change && b.Committed
}

// TreatedAsOwn reports whether every decision that asks whether the
// account opened the thread treats it as the account's: it did, the thread
// is a subject of the Change kind the account committed to, or it is a
// recorded backport. Own alone still says who opened it.
func (b Binding) TreatedAsOwn() bool {
	return b.Own || b.IsCommitted() || b.IsBackport()
}

func (b Binding) valid() bool { return b.problem() == "" }

// problem returns, in fixed words, the first rule b breaks that every
// binding keeps, or "" when it breaks none.
func (b Binding) problem() string {
	switch {
	case b.Session == "":
		return "the session is empty"
	case !validSessionID(b.Session):
		return "the session is not a session id"
	case b.Role != Subscriber && b.Role != Watcher:
		return "the role is neither owner nor watcher"
	case b.Thread.Host == "":
		return "the thread has no host"
	case b.Thread.Repo == "":
		return "the thread has no repo"
	case b.Thread.Number <= 0:
		return "the thread's number is not above zero"
	case b.NodeID == "":
		return "node_id is empty"
	case b.RepoID == "":
		return "repo_id is empty"
	case b.BackportOf != 0 && b.Kind != forge.Change:
		return "backport_of is set on a thread that is not a change"
	case b.BackportOf != 0 && !b.IsBackport():
		return "backport_of is outside the thread-number range"
	case b.BackportOf != 0 && b.Role != Subscriber:
		return "backport_of is set on a watcher binding"
	case b.BackportBasis > BasisAssigned:
		return "backport_basis is not a basis this build knows"
	case b.BackportBasis != BasisOpened && !b.IsBackport():
		return "backport_basis is set without backport_of"
	case b.Committed && b.Kind != forge.Change:
		return "committed is set on a thread that is not a change"
	case b.Committed && b.Role != Subscriber:
		return "committed is set on a watcher binding"
	case b.Committed && b.Own:
		return "committed is set on a thread the account opened"
	}
	return ""
}

// foreign reports whether b's session is not empty but not a session id:
// a binding an earlier release wrote under an id it took as given,
// which a load drops rather than refuses, since this program wrote it.
func (b Binding) foreign() bool { return b.Session != "" && !validSessionID(b.Session) }

// bindingsDoc is the bindings and opt-outs the bindings file holds.
type bindingsDoc struct {
	Bindings []Binding
	OptOuts  []forge.ThreadRef
	// dropped counts the foreign bindings a decode left out; never written.
	dropped int
}

// withoutForeign returns d without its foreign bindings, counted in
// dropped.
func (d bindingsDoc) withoutForeign() bindingsDoc {
	kept := slices.DeleteFunc(slices.Clone(d.Bindings), Binding.foreign)
	d.dropped += len(d.Bindings) - len(kept)
	d.Bindings = kept
	return d
}

func (d bindingsDoc) clone() bindingsDoc {
	return bindingsDoc{Bindings: slices.Clone(d.Bindings), OptOuts: slices.Clone(d.OptOuts)}
}

// find returns the index of session's binding to t, or -1.
func (d bindingsDoc) find(session string, t forge.ThreadRef) int {
	return slices.IndexFunc(d.Bindings, func(b Binding) bool {
		return b.Session == session && b.Thread == t
	})
}

// subscriber returns the index of t's subscriber binding, or -1.
func (d bindingsDoc) subscriber(t forge.ThreadRef) int {
	return slices.IndexFunc(d.Bindings, func(b Binding) bool {
		return b.Role == Subscriber && b.Thread == t
	})
}

// validate checks the invariants Bind enforces, so a file that breaks them
// is not used. It returns the index of the first binding that breaks one
// and, in fixed words, what it breaks; -1 when none does. A foreign
// binding is passed over, whatever other rule it breaks, and the decode
// drops it once the rest is valid: no session can ever hold it, so it is
// dead either way, and refusing the start over it would keep the daemon
// down for a binding nothing could use.
func (d bindingsDoc) validate() (index int, reason string) {
	type pair struct {
		session string
		thread  forge.ThreadRef
	}
	seen := map[pair]bool{}
	subscribed := map[forge.ThreadRef]bool{}
	for i, b := range d.Bindings {
		if b.foreign() {
			continue
		}
		if p := b.problem(); p != "" {
			return i, p
		}
		p := pair{b.Session, b.Thread}
		if seen[p] {
			return i, "the session is bound to the thread twice"
		}
		seen[p] = true
		if b.Role == Subscriber {
			if subscribed[b.Thread] {
				return i, "a second owner binding of the thread"
			}
			subscribed[b.Thread] = true
		}
	}
	return -1, ""
}

// Bindings returns every binding.
func (s *Store) Bindings() []Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bindings.Bindings)
}

// Bind adds b, or replaces the binding b.Session already has to b.Thread.
// It refuses a subscriber binding for a thread another session is subscribed
// to, and an inferred binding for a thread with an opt-out; an explicit
// subscriber binding clears the opt-out. A new binding has no delivered record.
func (s *Store) Bind(b Binding) error {
	if !b.valid() {
		return fmt.Errorf("binding a thread: %w", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := s.bindings.clone()
	i := doc.find(b.Session, b.Thread)
	if b.Role == Subscriber {
		if o := doc.subscriber(b.Thread); o >= 0 && o != i {
			return fmt.Errorf("binding a thread: %w", ErrOwned)
		}
	}
	if o := slices.Index(doc.OptOuts, b.Thread); o >= 0 {
		if !b.Explicit {
			return fmt.Errorf("binding a thread: %w", ErrOptedOut)
		}
		if b.Role == Subscriber {
			doc.OptOuts = slices.Delete(doc.OptOuts, o, o+1)
		}
	}
	if i >= 0 {
		doc.Bindings[i] = b
	} else {
		doc.Bindings = append(doc.Bindings, b)
	}
	_, err := s.saveBindings(doc)
	return err
}

// Unbind removes session's binding to t and, when that binding was a
// subscriber's, records an opt-out for t. The session's pending facts are kept;
// its delivered record for t is dropped.
// If the bindings are saved but the state is not, the error says so and
// the binding stays removed.
func (s *Store) Unbind(session string, t forge.ThreadRef) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := s.bindings.clone()
	i := doc.find(session, t)
	if i < 0 {
		return fmt.Errorf("unbinding a thread: %w", ErrNotBound)
	}
	if doc.Bindings[i].Role == Subscriber && !slices.Contains(doc.OptOuts, t) {
		doc.OptOuts = append(doc.OptOuts, t)
	}
	doc.Bindings = slices.Delete(doc.Bindings, i, i+1)
	written, err := s.saveBindings(doc)
	if !written {
		return err
	}
	delivered := maps.Clone(s.delivered)
	delete(delivered, deliveredKey{session, t})
	return errors.Join(err, s.followBindings(delivered, s.pending))
}

// OptedOut reports whether an opt-out is recorded for t.
func (s *Store) OptedOut(t forge.ThreadRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.bindings.OptOuts, t)
}

// Rebind moves t's subscriber binding from session from to session to. It fails
// unless from is subscribed to t. The moved binding is explicit and unmuted; a
// watcher binding to already has is replaced, keeping its delivered record, and
// from's delivered record for t is dropped. If the bindings are saved but the
// state is not, the error says so and the move stands.
func (s *Store) Rebind(t forge.ThreadRef, from, to string) error {
	if !validSessionID(to) || to == from {
		return fmt.Errorf("moving a thread: %w", ErrInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := s.bindings.clone()
	i := doc.subscriber(t)
	if i < 0 || doc.Bindings[i].Session != from {
		return fmt.Errorf("moving a thread: %w", ErrNotOwner)
	}
	watcher := doc.find(to, t)
	doc.Bindings[i].Session = to
	doc.Bindings[i].Explicit = true
	doc.Bindings[i].Muted = false
	if watcher >= 0 {
		doc.Bindings = slices.Delete(doc.Bindings, watcher, watcher+1)
	}
	written, err := s.saveBindings(doc)
	if !written {
		return err
	}
	delivered := maps.Clone(s.delivered)
	delete(delivered, deliveredKey{from, t})
	return errors.Join(err, s.followBindings(delivered, s.pending))
}

// MoveSession re-keys every binding, delivered record and pending fact of
// session from to session to; pending facts already under to come first.
// It is refused when both sessions have bindings of their own, and does
// nothing when from has nothing.
//
// bindings.yaml is written first and is the commit point. A crash before
// state.yaml is written costs the session its delivered records for the
// moved bindings, which are then baselined, and leaves its pending facts
// under from. Calling MoveSession again completes the move: with no
// bindings left under from, it moves what state remains there.
func (s *Store) MoveSession(from, to string) error {
	if from == "" || !validSessionID(to) || from == to {
		return fmt.Errorf("moving session records: %w", ErrInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	fromBound, toBound := s.hasBindings(from), s.hasBindings(to)
	if fromBound && toBound {
		return fmt.Errorf("moving session records: %w", ErrSessionInUse)
	}
	s.dropInFlight(from, to)

	delivered := make(map[deliveredKey]differ.Delivered, len(s.delivered))
	stateMoved := false
	for k := range s.delivered {
		if k.Session == from {
			stateMoved = true
			continue
		}
		delivered[k] = s.delivered[k]
	}
	for k := range s.delivered {
		if k.Session != from {
			continue
		}
		moved := deliveredKey{to, k.Thread}
		if _, ok := delivered[moved]; !ok {
			delivered[moved] = s.delivered[k]
		}
	}
	pending := maps.Clone(s.pending)
	if facts := pending[from]; len(facts) > 0 {
		stateMoved = true
		delete(pending, from)
		pending[to] = slices.Concat(pending[to], facts)
	}

	if !fromBound {
		if !stateMoved {
			return nil
		}
		_, err := s.saveState(delivered, pending)
		return err
	}
	doc := s.bindings.clone()
	for i := range doc.Bindings {
		if doc.Bindings[i].Session == from {
			doc.Bindings[i].Session = to
		}
	}
	written, err := s.saveBindings(doc)
	if !written {
		return err
	}
	return errors.Join(err, s.followBindings(delivered, pending))
}

func (s *Store) hasBindings(session string) bool {
	return slices.ContainsFunc(s.bindings.Bindings, func(b Binding) bool { return b.Session == session })
}
