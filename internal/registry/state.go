package registry

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// deliveredKey names one binding's cursor: an owner and a watcher of the
// same thread each have their own.
type deliveredKey struct {
	Session string
	Thread  forge.ThreadRef
}

func encodeState(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) storedState {
	doc := storedState{
		Version:   versionFor(stateThreads(delivered, pending)),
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
	slices.SortFunc(doc.Delivered, func(a, b storedDeliveredRecord) int {
		return cmp.Or(
			strings.Compare(a.Session, b.Session),
			strings.Compare(a.Thread.Host, b.Thread.Host),
			strings.Compare(a.Thread.Repo, b.Thread.Repo),
			strings.Compare(a.Thread.Space, b.Thread.Space),
			cmp.Compare(a.Thread.Number, b.Thread.Number),
		)
	})
	for session, facts := range pending {
		doc.Pending[session] = storeFacts(facts)
	}
	return doc
}

// stateThreads yields the thread of every delivered record and pending
// fact.
func stateThreads(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) iter.Seq[forge.ThreadRef] {
	return func(yield func(forge.ThreadRef) bool) {
		for k := range delivered {
			if !yield(k.Thread) {
				return
			}
		}
		for _, facts := range pending {
			for i := range facts {
				if !yield(facts[i].Thread) {
					return
				}
			}
		}
	}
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

// SetDelivered records what session was last told about t. It refuses a
// session that is not bound to t.
func (s *Store) SetDelivered(session string, t forge.ThreadRef, d differ.Delivered) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bindings.find(session, t) < 0 {
		return fmt.Errorf("recording delivered state of %s for %q: %w", t, session, ErrNotBound)
	}
	delivered := maps.Clone(s.delivered)
	delivered[deliveredKey{session, t}] = d.Clone()
	_, err := s.saveState(delivered, s.pending)
	return err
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

// SetPending replaces the facts waiting to be told to session; none clears
// them.
func (s *Store) SetPending(session string, facts []differ.Fact) error {
	if session == "" {
		return fmt.Errorf("recording pending facts: %w", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := maps.Clone(s.pending)
	if len(facts) == 0 {
		delete(pending, session)
	} else {
		pending[session] = cloneFacts(facts)
	}
	_, err := s.saveState(s.delivered, pending)
	return err
}

func cloneFacts(facts []differ.Fact) []differ.Fact {
	out := slices.Clone(facts)
	for i := range out {
		out[i].Names = slices.Clone(out[i].Names)
	}
	return out
}
