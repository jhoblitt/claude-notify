package registry

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// deliveredKey names one binding's cursor: an owner and a watcher of the
// same thread each have their own.
type deliveredKey struct {
	Session string
	Thread  forge.ThreadRef
}

// encodeState is delivered, pending and what the daemon learned as
// state.yaml holds them, from one snapshot. s.mu must be held once Open has
// returned.
func (s *Store) encodeState(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) storedState {
	doc, u := s.snapshotState(delivered, pending)
	u.sign(&doc)
	return doc
}

// snapshotState is encodeState but for the read memory's checks, which the
// caller signs once it has released s.mu, so that the lock is held only
// while the state is copied. s.mu must be held once Open has returned.
func (s *Store) snapshotState(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact,
) (storedState, unsigned) {
	doc := storedState{
		Delivered: make([]storedDeliveredRecord, 0, len(delivered)),
		Pending:   make(map[string][]storedFact, len(pending)),
	}
	for k := range delivered {
		d := delivered[k]
		doc.Delivered = append(doc.Delivered, storedDeliveredRecord{
			Session:   k.Session,
			Thread:    storeThread(k.Thread),
			Delivered: storeDelivered(&d),
		})
	}
	slices.SortFunc(doc.Delivered, compareRecords)
	for session, facts := range pending {
		doc.Pending[session] = storeFacts(facts)
	}
	u := s.encodeLearned(&doc)
	return doc, u
}

// Delivered returns what session was last told about t, and false when
// there is no record: a new binding, or state that was lost and must be
// baselined.
func (s *Store) Delivered(session string, t forge.ThreadRef) (differ.Delivered, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.delivered[deliveredKey{session, t}]
	if !ok {
		return differ.Delivered{}, false
	}
	return d.Clone(), true
}

// SetDelivered records what session was last told about t, unsaved until
// the next flush. It refuses a session that is not bound to t, and a record
// state.yaml could not hold, leaving the store as it was.
func (s *Store) SetDelivered(session string, t forge.ThreadRef, d differ.Delivered) error {
	d = d.Clone()
	encErr := encodable(storeDelivered(&d))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bindings.find(session, t) < 0 {
		return fmt.Errorf("recording delivered state of %s for %q: %w", t, session, ErrNotBound)
	}
	if encErr != nil {
		return encErr
	}
	s.delivered[deliveredKey{session, t}] = d
	s.gen++
	return nil
}

// Pending returns the facts waiting to be told to session.
func (s *Store) Pending(session string) []differ.Fact {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneFacts(s.pending[session])
}

// PendingSessions returns, sorted, every session with facts waiting.
func (s *Store) PendingSessions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.pending))
}

// SetPending replaces the facts waiting to be told to session, unsaved
// until the next flush; none clears them, and the session's digests in
// flight (SetInFlight) are dropped. It refuses facts state.yaml could not
// hold, leaving the store as it was.
func (s *Store) SetPending(session string, facts []differ.Fact) error {
	if session == "" {
		return fmt.Errorf("recording pending facts: %w", ErrInvalid)
	}
	facts = cloneFacts(facts)
	if err := encodable(storeFacts(facts)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropInFlight(session)
	if len(facts) == 0 {
		delete(s.pending, session)
	} else {
		s.pending[session] = facts
	}
	s.gen++
	return nil
}

// encodable refuses v, a part of the stored state, when state.yaml could
// not hold it, as the write of the whole state would.
func encodable(v any) error {
	if _, err := toNode(reflect.ValueOf(v)); err != nil {
		return fmt.Errorf("encoding state: %w", err)
	}
	return nil
}

func cloneFacts(facts []differ.Fact) []differ.Fact {
	out := slices.Clone(facts)
	for i := range out {
		out[i].Names = slices.Clone(out[i].Names)
	}
	return out
}
