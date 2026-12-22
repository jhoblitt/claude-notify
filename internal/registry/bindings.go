package registry

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Role is a session's part in a thread. The zero value is unknown.
type Role int

// The roles. A thread has any number of subscribers and of watchers, and a
// session holds one role on it.
const (
	Subscriber Role = iota + 1
	Watcher
)

// The bases the daemon records on a subscriber binding and the digest
// names. On a recorded backport, a basis is how its original, the subject on
// the same host, path and space that it derives from, is the account's: no
// basis, the empty word, says the account opened the original. The registry
// judges a basis only by its form (forge.ValidBasis), so a file may hold a word
// this build does not know; the digest reads such a word on a backport as
// BasisAssigned, and on any other binding as no basis unless the kind's
// declaration lists it.
const (
	// BasisCommitted: the original is bound as a subject the account
	// committed to.
	BasisCommitted = "committed"
	// BasisAssigned: the provider reported the backport assigned to the
	// account, and the original is neither opened by it nor committed to.
	BasisAssigned = "assigned"
	// BasisFork: on a binding that records no backport, the session was
	// subscribed to a thread in the subject's private fork when the binding
	// was made or marked; it stays when that subscription ends.
	BasisFork = "fork"
)

// Origin is how a binding was made. The zero value, OriginUnknown, is a
// binding made without a command by a path the file did not record.
type Origin uint8

// The origins.
const (
	OriginUnknown Origin = iota
	// OriginCommand: subscribe, watch or assign.
	OriginCommand
	// OriginCreation: a session's tool created the thread.
	OriginCreation
	// OriginTranscript: the session's transcript shows it created the pull
	// request.
	OriginTranscript
	// OriginCommitted: the account committed to it from the session's
	// working directory.
	OriginCommitted
	// OriginBackport: it is a backport of a thread the session is
	// subscribed to.
	OriginBackport
	// OriginFork: it was bound from a private fork, to a session subscribed
	// to a thread in the subject's private fork.
	OriginFork
)

// Binding ties one thread to one session. The small fields sit together so
// the struct stays under the size gocritic's rangeValCopy reports for the
// many loops that copy a binding.
type Binding struct {
	Thread         forge.ThreadRef
	NodeID, RepoID string
	Kind           forge.ThreadKind
	Session        string
	Role           Role
	Origin         Origin
	Own            bool // the account opened the thread
	Muted          bool
	// Committed is set on a subscriber binding to a subject of the Change kind
	// the account did not open but committed to, in the session's own
	// working directory, when the binding was made.
	Committed bool
	// Basis is what a subscriber binding rests on, as its maker recorded
	// it; on a recorded backport, how its original is the account's
	// (BasisCommitted, BasisAssigned, or empty for opened). Empty when
	// unset.
	Basis string
	// BackportOf is the number of the subject, on the same host, path and
	// space, that this one derives from, recorded on a subscriber binding; zero
	// for any other binding.
	BackportOf int
}

// Explicit reports whether b was made by a command.
func (b Binding) Explicit() bool { return b.Origin == OriginCommand }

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

func (b Binding) valid() bool { return b.problem(currentKeys) == "" }

// problem returns, in fixed words, the first rule b breaks that every
// binding of a file holding keys keeps, or "" when it breaks none. A file
// of legacyKeys is held to the rules of the releases that wrote it.
func (b Binding) problem(keys keySet) string {
	older := keys == legacyKeys
	switch {
	case b.Session == "":
		return "the session is empty"
	case !validSessionID(b.Session):
		return "the session is not a session id"
	case b.Role != Subscriber && b.Role != Watcher && older:
		return "the role is not one this version of the file holds"
	case b.Role != Subscriber && b.Role != Watcher:
		return "the role is neither subscriber nor watcher"
	case b.Origin > OriginFork:
		return "the origin is not one this build knows"
	case b.Thread.Host == "":
		return "the thread has no host"
	case b.Thread.Repo == "":
		return "the thread has no repo"
	}
	if p := threadProblem(b.Thread, older); p != "" {
		return p
	}
	switch {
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
	case older && b.Basis != "" && b.Basis != BasisCommitted && b.Basis != BasisAssigned:
		return "backport_basis is not a basis this build knows"
	case older && b.Basis != "" && !b.IsBackport():
		return "backport_basis is set without backport_of"
	case b.Basis != "" && !forge.ValidBasis(b.Basis):
		return "the basis is not 1 to 32 lowercase letters and _"
	case b.Basis != "" && b.Role != Subscriber:
		return "basis is set on a watcher binding"
	case b.Committed && b.Kind != forge.Change:
		return "committed is set on a thread that is not a change"
	case b.Committed && b.Role != Subscriber:
		return "committed is set on a watcher binding"
	case b.Committed && b.Own:
		return "committed is set on a thread the account opened"
	}
	return ""
}

// threadProblem returns, in fixed words, how t fails to name its subject by
// exactly one of a number above zero and an identifier forge.ValidIdent
// accepts, or "" when it does not. The registry cannot tell a named space
// from a numbered one, so a thread with neither is named by what it lacks:
// a negative number is a number not above zero, and so, in a file of
// legacyKeys, which holds no identifiers, is zero.
func threadProblem(t forge.ThreadRef, older bool) string {
	switch {
	case t.Number != 0 && t.Ident != "":
		return "the thread has both a number and an identifier"
	case t.Ident != "" && !forge.ValidIdent(t.Ident):
		return "the thread's identifier is not 1 to 64 letters, digits and -"
	case t.Ident != "":
		return ""
	case t.Number < 0 || t.Number == 0 && older:
		return "the thread's number is not above zero"
	case t.Number == 0:
		return "the thread has neither a number nor an identifier"
	}
	return ""
}

// OptOut is a thread no session, or one session, is to be bound to without
// a command: an unsubscribe records one for the session that ran it.
type OptOut struct {
	Thread forge.ThreadRef
	// Session is the session the opt-out holds for; empty, every session.
	Session string
}

// problem returns, in fixed words, the first rule o breaks, or "" when it
// breaks none. An opt-out's thread is held only to the identifier's form,
// as the releases before identifiers held it to nothing.
func (o OptOut) problem() string {
	switch {
	case o.Session != "" && !validSessionID(o.Session):
		return "an opt-out's session is not a session id"
	case o.Thread.Ident != "":
		return threadProblem(o.Thread, false)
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
	OptOuts  []OptOut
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

// validate checks the invariants Bind enforces, so a file that breaks them
// is not used, holding a file of legacyKeys to the rules of the releases
// that wrote it. It returns the index of the first binding that breaks one
// and, in fixed words, what it breaks; -1 when none does. A foreign
// binding is passed over, whatever other rule it breaks, and the decode
// drops it once the rest is valid: no session can ever hold it, so it is
// dead either way, and refusing the start over it would keep the daemon
// down for a binding nothing could use.
func (d bindingsDoc) validate(keys keySet) (index int, reason string) {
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
		if p := b.problem(keys); p != "" {
			return i, p
		}
		p := pair{b.Session, b.Thread}
		if seen[p] {
			return i, "the session is bound to the thread twice"
		}
		seen[p] = true
		if b.Role == Subscriber && keys == legacyKeys {
			if subscribed[b.Thread] {
				return i, "a second subscriber binding of the thread"
			}
			subscribed[b.Thread] = true
		}
	}
	return -1, ""
}

// validateOptOuts returns the index of the first opt-out that breaks a rule
// and, in fixed words, what it breaks; -1 when none does.
func (d bindingsDoc) validateOptOuts() (index int, reason string) {
	for i, o := range d.OptOuts {
		if p := o.problem(); p != "" {
			return i, p
		}
	}
	return -1, ""
}

// optedOut returns whether an opt-out of t holds for session: one recorded
// for session or for every session.
func (d bindingsDoc) optedOut(session string, t forge.ThreadRef) bool {
	return slices.ContainsFunc(d.OptOuts, func(o OptOut) bool {
		return o.Thread == t && (o.Session == "" || o.Session == session)
	})
}

// Bindings returns every binding.
func (s *Store) Bindings() []Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bindings.Bindings)
}

// Bind adds b, or replaces the binding b.Session already has to b.Thread,
// whatever other sessions hold. While an opt-out of the thread holds for
// b.Session, it refuses to give the session a binding not made by a
// command, though one of the same node the session already holds can still
// be rewritten; an explicit subscriber binding clears b.Session's own
// opt-out of the thread, never another session's or one of every session.
// A new binding has no delivered record.
func (s *Store) Bind(b Binding) error {
	if !b.valid() {
		return fmt.Errorf("binding a thread: %w", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := s.bindings.clone()
	i := doc.find(b.Session, b.Thread)
	if doc.optedOut(b.Session, b.Thread) {
		switch {
		case !b.Explicit() && (i < 0 || !sameNode(&doc.Bindings[i], &b)):
			return fmt.Errorf("binding a thread: %w", ErrOptedOut)
		case b.Explicit() && b.Role == Subscriber:
			doc.OptOuts = slices.DeleteFunc(doc.OptOuts, func(o OptOut) bool {
				return o.Thread == b.Thread && o.Session == b.Session
			})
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
// subscriber's, records the session's opt-out of t, unless one of t for the
// session or for every session is already recorded. The session's pending
// facts are kept;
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
	if doc.Bindings[i].Role == Subscriber && !doc.optedOut(session, t) {
		doc.OptOuts = append(doc.OptOuts, OptOut{Thread: t, Session: session})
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

// OptedOut reports whether an opt-out of t holds for session: one its
// unsubscribe recorded, or one of every session, which a file of an earlier
// version holds. Asked for session "", it reports only the latter.
func (s *Store) OptedOut(session string, t forge.ThreadRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bindings.optedOut(session, t)
}

// sameNode reports whether a and b bind the same subject: the same node id
// on the same host, compared without case, whatever name each holds it by.
func sameNode(a, b *Binding) bool {
	return a.NodeID == b.NodeID && strings.EqualFold(a.Thread.Host, b.Thread.Host)
}

// Rebind moves session from's binding of t to session to as it is: its
// role, mute, origin, basis and records. It fails with ErrNotBound unless
// from is bound to t under that name. Every other binding either session
// has of the same node, under any name and in either role, is removed, so
// from is left no binding of the node; so is a binding to holds under t of
// another node, and its delivered record with it. When a subscriber's
// binding is moved or removed from from, from's own opt-out of t is
// recorded, as Unbind records one; a binding removed from to records none.
// to's delivered record of the node is kept, under t when it was under
// another name; from's delivered records of the node are dropped. If the
// bindings are saved but the state is not, the error says so and the move
// stands.
func (s *Store) Rebind(t forge.ThreadRef, from, to string) error {
	if !validSessionID(to) || to == from {
		return fmt.Errorf("moving a binding: %w", ErrInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := s.bindings.clone()
	i := doc.find(from, t)
	if i < 0 {
		return fmt.Errorf("moving a binding: %w", ErrNotBound)
	}
	moved := doc.Bindings[i]
	delivered := maps.Clone(s.delivered)
	kept := deliveredKey{to, t}
	var replaced []forge.ThreadRef
	subscribed := false
	doc.Bindings = slices.DeleteFunc(doc.Bindings, func(b Binding) bool {
		switch {
		case b.Session == to && b.Thread == t && !sameNode(&b, &moved):
			delete(delivered, kept)
			return true
		case !sameNode(&b, &moved):
			return false
		case b.Session == from:
			subscribed = subscribed || b.Role == Subscriber
			delete(delivered, deliveredKey{from, b.Thread})
			return b.Thread != t
		case b.Session == to:
			replaced = append(replaced, b.Thread)
			return true
		}
		return false
	})
	for _, name := range replaced {
		old := deliveredKey{to, name}
		if rec, ok := delivered[old]; ok && name != t {
			if _, has := delivered[kept]; !has {
				delivered[kept] = rec
			}
			delete(delivered, old)
		}
	}
	moved.Session = to
	doc.Bindings[doc.find(from, t)] = moved
	if subscribed && !doc.optedOut(from, t) {
		doc.OptOuts = append(doc.OptOuts, OptOut{Thread: t, Session: from})
	}
	written, err := s.saveBindings(doc)
	if !written {
		return err
	}
	return errors.Join(err, s.followBindings(delivered, s.pending))
}

// MoveSession re-keys every binding, opt-out, delivered record and pending
// fact of session from to session to; pending facts already under to come
// first, and an opt-out to already holds of the same thread stays one. It is
// refused when both sessions have bindings of their own, and does nothing
// when from has nothing.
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

	optedOut := slices.ContainsFunc(s.bindings.OptOuts, func(o OptOut) bool { return o.Session == from })
	if !fromBound && !optedOut {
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
	toHolds := map[forge.ThreadRef]bool{}
	for _, o := range doc.OptOuts {
		if o.Session == to {
			toHolds[o.Thread] = true
		}
	}
	doc.OptOuts = slices.DeleteFunc(doc.OptOuts, func(o OptOut) bool { return o.Session == from && toHolds[o.Thread] })
	for i := range doc.OptOuts {
		if doc.OptOuts[i].Session == from {
			doc.OptOuts[i].Session = to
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
