package registry

import (
	"errors"
	"fmt"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// jsonVersion is the highest version of a JSON file this code reads:
// releases from v0.3.0 on wrote 1, and those that know number spaces wrote 2
// for a file holding a thread in one. Every YAML file is at least
// yamlVersion, which no release that wrote JSON reads: bindings.yaml is
// yamlVersion, and state.yaml stateVersion, which added what the daemon
// learned; a state.yaml at yamlVersion is read as one with nothing learned.
const (
	jsonVersion  = 2
	yamlVersion  = 3
	stateVersion = 4
)

// errCorrupt marks a file that was read but cannot be used: it does not
// decode, has no version, or breaks the bindings' invariants.
var errCorrupt = errors.New("corrupt")

// The stored types below are the on-disk format, JSON or YAML: a field's
// json name is its key in both. They name every field explicitly so that
// renaming a Go field in this package, forge or differ does not silently
// change or orphan what is on disk.

type storedBindings struct {
	Version  int             `json:"version"`
	Bindings []storedBinding `json:"bindings"`
	OptOuts  []storedThread  `json:"opt_outs"`
}

type storedThread struct {
	Host string `json:"host"`
	Repo string `json:"repo"`
	// Space is omitted when empty, as every GitHub thread's is.
	Space  string `json:"space,omitzero"`
	Number int    `json:"number"`
}

type storedBinding struct {
	Thread   storedThread `json:"thread"`
	NodeID   string       `json:"node_id"`
	RepoID   string       `json:"repo_id"`
	Kind     int          `json:"kind"`
	Own      bool         `json:"own"`
	Session  string       `json:"session"`
	Role     string       `json:"role"`
	Explicit bool         `json:"explicit"`
	Muted    bool         `json:"muted"`
	// BackportOf, Committed and BackportBasis are omitted when unset, as
	// they are on most bindings.
	BackportOf    int    `json:"backport_of,omitzero"`
	Committed     bool   `json:"committed,omitzero"`
	BackportBasis string `json:"backport_basis,omitzero"`
}

type storedState struct {
	Version   int                     `json:"version"`
	Delivered []storedDeliveredRecord `json:"delivered"`
	Pending   map[string][]storedFact `json:"pending"`
	// From version 4 on: what the daemon learned (learnedformat.go).
	Threads []storedThreadMemory      `json:"threads,omitzero"`
	Wakes   storedWakes               `json:"wakes,omitzero"`
	Pushes  []storedPush              `json:"pushes,omitzero"`
	Holds   []storedHold              `json:"holds,omitzero"`
	Digests map[string][]storedDigest `json:"digests,omitzero"`
}

type storedDeliveredRecord struct {
	Session   string          `json:"session"`
	Thread    storedThread    `json:"thread"`
	Delivered storedDelivered `json:"delivered"`
}

type storedDelivered struct {
	State          string                 `json:"state"`
	ReviewDecision string                 `json:"review_decision"`
	HeadOID        string                 `json:"head_oid"`
	Draft          bool                   `json:"draft"`
	SeenItems      map[string]time.Time   `json:"seen_items"`
	Totals         map[forge.ItemKind]int `json:"totals"`
	Labels         []string               `json:"labels"`
	FailingChecks  []string               `json:"failing_checks"`
	FailingRollup  string                 `json:"failing_rollup"`
	GreenReported  bool                   `json:"green_reported"`
	ReviewStates   map[string]string      `json:"review_states"`
	Unreadable     bool                   `json:"unreadable"`
	LabelsUnknown  bool                   `json:"labels_unknown"`
	NewestItemAt   time.Time              `json:"newest_item_at"`
	GreenSince     time.Time              `json:"green_since"`
	SettledSince   time.Time              `json:"settled_since"`
	HeadChecks     []string               `json:"head_checks"`
	PrevHeadChecks []string               `json:"prev_head_checks"`
}

type storedActor struct {
	Login        string `json:"login"`
	IsViewer     bool   `json:"is_viewer"`
	IsBot        bool   `json:"is_bot"`
	Association  string `json:"association"`
	CanPush      bool   `json:"can_push"`
	CanPushKnown bool   `json:"can_push_known"`
}

type storedFact struct {
	Kind           int          `json:"kind"`
	Thread         storedThread `json:"thread"`
	Actor          storedActor  `json:"actor"`
	Count          int          `json:"count"`
	Names          []string     `json:"names"`
	Value          string       `json:"value"`
	HeadOID        string       `json:"head_oid"`
	ItemKind       int          `json:"item_kind"`
	Draft          bool         `json:"draft"`
	ReviewDecision string       `json:"review_decision"`
	CI             string       `json:"ci"`
	Wake           bool         `json:"wake"`
	// In is the token of the digest in flight carrying the fact, from
	// version 4 on; empty while it waits.
	In string `json:"in,omitzero"`
}

// checkVersion refuses a JSON file written by newer code, and treats one
// with no version as corrupt.
func checkVersion(v int) error {
	switch {
	case v > jsonVersion:
		return fmt.Errorf("format version %d, this build reads %d: %w", v, jsonVersion, ErrNewerFormat)
	case v < 1:
		return fmt.Errorf("format version %d: %w", v, errCorrupt)
	}
	return nil
}

var roleWords = map[Role]string{Subscriber: "owner", Watcher: "watcher"}

func roleFromWord(w string) Role {
	for r, word := range roleWords {
		if word == w {
			return r
		}
	}
	return 0
}

// basisWords are the stored words of the bases; BasisOpened has none, so
// it is not written.
var basisWords = map[Basis]string{BasisCommitted: "committed", BasisAssigned: "assigned"}

// basisFromWord returns the basis w names, BasisOpened for none, and
// otherwise a basis no binding may hold, so the file is refused.
func basisFromWord(w string) Basis {
	if w == "" {
		return BasisOpened
	}
	for b, word := range basisWords {
		if word == w {
			return b
		}
	}
	return BasisAssigned + 1
}

func storeThread(t forge.ThreadRef) storedThread {
	return storedThread{Host: t.Host, Repo: t.Repo, Space: t.Space, Number: t.Number}
}

func (t storedThread) ref() forge.ThreadRef {
	return forge.ThreadRef{Host: t.Host, Repo: t.Repo, Space: t.Space, Number: t.Number}
}

func encodeBindings(doc bindingsDoc) storedBindings {
	out := storedBindings{
		Bindings: make([]storedBinding, 0, len(doc.Bindings)),
		OptOuts:  make([]storedThread, 0, len(doc.OptOuts)),
	}
	for _, b := range doc.Bindings {
		out.Bindings = append(out.Bindings, storedBinding{
			Thread:        storeThread(b.Thread),
			NodeID:        b.NodeID,
			RepoID:        b.RepoID,
			Kind:          int(b.Kind),
			Own:           b.Own,
			Session:       b.Session,
			Role:          roleWords[b.Role],
			Explicit:      b.Explicit,
			Muted:         b.Muted,
			BackportOf:    b.BackportOf,
			Committed:     b.Committed,
			BackportBasis: basisWords[b.BackportBasis],
		})
	}
	for _, t := range doc.OptOuts {
		out.OptOuts = append(out.OptOuts, storeThread(t))
	}
	return out
}

func (s storedBindings) doc() bindingsDoc {
	var doc bindingsDoc
	for i := range s.Bindings {
		b := &s.Bindings[i]
		doc.Bindings = append(doc.Bindings, Binding{
			Thread:        b.Thread.ref(),
			NodeID:        b.NodeID,
			RepoID:        b.RepoID,
			Kind:          forge.ThreadKind(b.Kind),
			Own:           b.Own,
			Session:       b.Session,
			Role:          roleFromWord(b.Role),
			Explicit:      b.Explicit,
			Muted:         b.Muted,
			BackportOf:    b.BackportOf,
			Committed:     b.Committed,
			BackportBasis: basisFromWord(b.BackportBasis),
		})
	}
	for _, t := range s.OptOuts {
		doc.OptOuts = append(doc.OptOuts, t.ref())
	}
	return doc
}

func storeDelivered(d *differ.Delivered) storedDelivered {
	return storedDelivered{
		State:          d.State,
		ReviewDecision: d.ReviewDecision,
		HeadOID:        d.HeadOID,
		Draft:          d.Draft,
		SeenItems:      d.SeenItems,
		Totals:         d.Totals,
		Labels:         d.Labels,
		FailingChecks:  d.FailingChecks,
		FailingRollup:  d.FailingRollup,
		GreenReported:  d.GreenReported,
		ReviewStates:   d.ReviewStates,
		Unreadable:     d.Unreadable,
		LabelsUnknown:  d.LabelsUnknown,
		NewestItemAt:   d.NewestItemAt,
		GreenSince:     d.GreenSince,
		SettledSince:   d.SettledSince,
		HeadChecks:     d.HeadChecks,
		PrevHeadChecks: d.PrevHeadChecks,
	}
}

func (s *storedDelivered) delivered() differ.Delivered {
	return differ.Delivered{
		State:          s.State,
		ReviewDecision: s.ReviewDecision,
		HeadOID:        s.HeadOID,
		Draft:          s.Draft,
		SeenItems:      s.SeenItems,
		Totals:         s.Totals,
		Labels:         s.Labels,
		FailingChecks:  s.FailingChecks,
		FailingRollup:  s.FailingRollup,
		GreenReported:  s.GreenReported,
		ReviewStates:   s.ReviewStates,
		Unreadable:     s.Unreadable,
		LabelsUnknown:  s.LabelsUnknown,
		NewestItemAt:   s.NewestItemAt,
		GreenSince:     s.GreenSince,
		SettledSince:   s.SettledSince,
		HeadChecks:     s.HeadChecks,
		PrevHeadChecks: s.PrevHeadChecks,
	}
}

func storeFacts(facts []differ.Fact) []storedFact {
	out := make([]storedFact, 0, len(facts))
	for i := range facts {
		f := &facts[i]
		out = append(out, storedFact{
			Kind:   int(f.Kind),
			Thread: storeThread(f.Thread),
			Actor: storedActor{
				Login:        f.Actor.Login,
				IsViewer:     f.Actor.IsViewer,
				IsBot:        f.Actor.IsBot,
				Association:  f.Actor.Standing,
				CanPush:      f.Actor.CanPush,
				CanPushKnown: f.Actor.CanPushKnown,
			},
			Count:          f.Count,
			Names:          f.Names,
			Value:          f.Value,
			HeadOID:        f.HeadOID,
			ItemKind:       int(f.ItemKind),
			Draft:          f.Draft,
			ReviewDecision: f.ReviewDecision,
			CI:             f.CI,
			Wake:           f.Wake,
		})
	}
	return out
}

func loadFacts(stored []storedFact) []differ.Fact {
	out := make([]differ.Fact, 0, len(stored))
	for i := range stored {
		f := &stored[i]
		out = append(out, differ.Fact{
			Kind:   differ.FactKind(f.Kind),
			Thread: f.Thread.ref(),
			Actor: forge.Actor{
				Login:        f.Actor.Login,
				IsViewer:     f.Actor.IsViewer,
				IsBot:        f.Actor.IsBot,
				Standing:     f.Actor.Association,
				CanPush:      f.Actor.CanPush,
				CanPushKnown: f.Actor.CanPushKnown,
			},
			Count:          f.Count,
			Names:          f.Names,
			Value:          f.Value,
			HeadOID:        f.HeadOID,
			ItemKind:       forge.ItemKind(f.ItemKind),
			Draft:          f.Draft,
			ReviewDecision: f.ReviewDecision,
			CI:             f.CI,
			Wake:           f.Wake,
		})
	}
	return out
}
