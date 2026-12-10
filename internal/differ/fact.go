// Package differ compares what a session was last told about a thread with
// the thread's current state and produces facts. It reports what changed
// and who did it; whether a fact wakes, holds or is suppressed is decided
// elsewhere. It performs no I/O and reads no clock.
package differ

import "github.com/jhoblitt/claude-notify/internal/forge"

// FactKind is the kind of a change. The zero value is unknown.
type FactKind int

// The kinds of fact, one per change the spec's change model names.
const (
	// LevelStated is the whole current level of a newly bound thread:
	// Value is the state, with Draft, ReviewDecision, HeadOID, and CI the
	// CI summary (Names the failing checks when CIStateFailing).
	LevelStated FactKind = iota + 1
	// StateChanged: closed, merged or reopened. Value is the new state.
	StateChanged
	// DraftChanged: marked draft or ready. Value is ValueDraft or ValueReady.
	DraftChanged
	// ReviewDecisionChanged: Value is the new review decision.
	ReviewDecisionChanged
	// ReviewStateChanged: one reviewer's latest review state changed.
	// Actor is the reviewer, Value the state, Count the review's inline
	// comments.
	ReviewStateChanged
	// ItemsAdded: Count new items of ItemKind by Actor.
	ItemsAdded
	// ItemsEdited: Count items of ItemKind by Actor edited since last told.
	ItemsEdited
	// ItemsDeleted: Count items of ItemKind gone; no actor is known.
	ItemsDeleted
	// LabelsAdded: Names were added, by Actor when a timeline event names
	// one.
	LabelsAdded
	// LabelsRemoved: Names were removed, by Actor when a timeline event
	// names one.
	LabelsRemoved
	// HeadChanged: HeadOID is the new head. Value is ValueForcePushed with
	// Actor the recorded pusher, or ValuePushed when no pusher is recorded.
	HeadChanged
	// CIFailing: the failing set on HeadOID changed and is not empty, or
	// GitHub's rollup for HeadOID fails while no check read fails, when
	// Names is empty. Names is the failing set, Count the checks in
	// progress. Value is ValueIncomplete when the head has checks that were
	// not read.
	CIFailing
	// CIPassed: at least one check on HeadOID passed and nothing failed,
	// is running or is queued; Count is the checks still awaiting
	// approval. Value is ValueFewerChecks, with Names the previous head's
	// checks that never appeared, when fewer checks ran than on the
	// previous head; that report also covers a head with no checks at all.
	CIPassed
	// ThreadUnreadable: the thread could not be read.
	ThreadUnreadable
	// ActivityUnexamined: Count items arrived that the content read's
	// window did not hold.
	ActivityUnexamined
	// BindingChanged: the session's own bindings changed. The daemon
	// produces it; Diff never does.
	BindingChanged
)

// The differ's own closed-vocabulary values for Fact.Value.
const (
	ValueDraft       = "DRAFT"
	ValueReady       = "READY"
	ValueForcePushed = "FORCE_PUSHED"
	ValuePushed      = "PUSHED"
	ValueFewerChecks = "FEWER_CHECKS"
	ValueIncomplete  = "INCOMPLETE"
)

// The CI summaries a LevelStated fact carries in Fact.CI. A thread with no
// head commit carries none.
const (
	CIStateUnknown = "UNKNOWN" // no CI read was supplied
	// CIStateFailing: Names the failing checks, or none when GitHub's
	// rollup fails and no check read does.
	CIStateFailing = "FAILING"
	CIStateGreen   = "GREEN"
	// CIStatePending: nothing failed and a check is queued, running or
	// awaiting approval, or none has passed.
	CIStatePending = "PENDING"
	// CIStateNoChecks: the head was read and no check has reported on it.
	CIStateNoChecks = "NO_CHECKS"
)

// Fact is one change on one thread.
type Fact struct {
	Kind     FactKind
	Thread   forge.ThreadRef
	Actor    forge.Actor // zero when no single actor
	Count    int
	Names    []string // raw; the digest builder reduces them
	Value    string   // closed-vocabulary value
	HeadOID  string
	ItemKind forge.ItemKind // item facts only
	// Wake is set when the fact may wake its session: the policy decided
	// so. Diff never sets it.
	Wake bool

	// LevelStated only.
	Draft          bool
	ReviewDecision string
	CI             string
}
