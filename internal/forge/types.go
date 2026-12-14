// Package forge holds the neutral types every provider returns: threads,
// their items, events and checks, and the errors that classify a failed
// read; and the seam a provider plugs into: its Declaration, the Provider
// and Client interfaces, and the Registry of providers. Some of GitHub's
// own rules still live here until no neutral package uses them:
// Associations, the ValidLogin, ValidOwner, ValidRepoName and ValidRef
// checks, the backport grouping and its bound (BackportGroups,
// BackportSearchQuery, AssignedSearchQuery, MaxSearchQuery,
// MaxBackportRequests and BackportPageSize), and CommitBatchSize and
// CommitWindow.
package forge

import (
	"fmt"
	"time"
)

// Unknown is the value an item's, a review's or a check's enum field takes
// when the provider sent a value outside the set its declaration gives that
// field.
const Unknown = "UNKNOWN"

// MaxWindow is the largest window a content read takes: GitHub returns at
// most 100 entries per GraphQL connection or REST page.
const MaxWindow = 100

// ThreadRef names one pull request or issue on one GitHub host.
type ThreadRef struct {
	Host string
	Repo string // the subject's path on its host
	// Space is the number space Number belongs to on its path, one the
	// host's declaration names; GitHub has one, the empty space.
	Space  string
	Number int
}

// String renders the reference as host/owner/name#number.
func (r ThreadRef) String() string {
	return fmt.Sprintf("%s/%s#%d", r.Host, r.Repo, r.Number)
}

// ThreadKind tells a pull request from an issue. The zero value is unknown.
type ThreadKind int

// The kinds of thread.
const (
	Change ThreadKind = iota + 1
	Issue
)

// Detection is the cheap per-thread state the sweep compares between
// cycles. State, ReviewDecision and Rollup each hold a value the provider
// declares or Unknown; ReviewDecision and Rollup are empty when there is
// none.
type Detection struct {
	Ref            ThreadRef
	NodeID, RepoID string
	Kind           ThreadKind
	State          string // GitHub's: OPEN, CLOSED, MERGED
	Draft          bool
	UpdatedAt      time.Time
	HeadOID        string
	ReviewDecision string // GitHub's: APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED
	Rollup         string // GitHub's: SUCCESS, FAILURE, PENDING, ERROR, EXPECTED
	ViewerIsAuthor bool
	Labels         []string // names as the provider returns them
	// LabelsTruncated is set when the thread has more labels than Labels
	// holds, so a label missing from Labels may still be on the thread.
	LabelsTruncated bool
	Err             error // set when this thread alone failed
}

// Associations is GitHub's closed vocabulary of author associations: an
// item's Actor.Standing is one of them, or Unknown outside it. It is
// shared; never modify it.
var Associations = []string{
	"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "MANNEQUIN", "NONE",
}

// Actor is the author of an item or event.
type Actor struct {
	Login    string
	IsViewer bool
	IsBot    bool
	// Standing is a value of the provider's declared standing set, Unknown,
	// or empty when none was reported.
	Standing     string
	CanPush      bool // known only for review authors
	CanPushKnown bool
}

// ItemKind is the kind of a thread item. The zero value is unknown.
type ItemKind int

// The kinds of item.
const (
	Comment ItemKind = iota + 1
	Review
	InlineComment
)

// Item is one comment, review or inline review comment.
type Item struct {
	ID          string
	Kind        ItemKind
	Actor       Actor
	CreatedAt   time.Time // a review's submission time once it has one
	EditedAt    time.Time // zero when never edited
	ReviewState string    // reviews only; Unknown outside the vocabulary
	InlineCount int       // reviews only
}

// EventKind is the kind of a timeline event. The zero value is unknown,
// and is what an event of a type the client does not know decodes as.
type EventKind int

// The kinds of timeline event.
const (
	Labeled EventKind = iota + 1
	Unlabeled
	Closed
	Merged
	Reopened
	ReadyForReview
	ConvertedToDraft
	ForcePushed
	Committed
)

// Event is one timeline entry that names who changed a label, the state or
// the head. Of the head changes, only ForcePushed names who pushed: GitHub
// records no pusher for an ordinary push, so a Committed event's Actor is
// always zero.
type Event struct {
	Kind  EventKind
	Actor Actor
	Name  string // label name; commit oid for Committed
	After string // new head oid for ForcePushed
}

// Content is the recent activity on one thread.
type Content struct {
	Items    []Item           // oldest first, by creation time
	Totals   map[ItemKind]int // every item of each kind the thread has
	Events   []Event          // oldest first
	Overflow bool             // some kind has more items than Items holds
}

// Check is one CI check or commit status on a head commit. Status holds one
// of the provider's declared statuses, and Conclusion one of its declared
// conclusions or is empty while the check has none; a value outside the
// declaration becomes Unknown.
type Check struct{ Name, Status, Conclusion string }

// HeadChecks is the checks of the commit that was a pull request's head
// when they were read.
type HeadChecks struct {
	HeadOID string
	Checks  []Check
	// Incomplete is set when the head has checks Checks lacks: more than
	// were read, or of a type the client does not know.
	Incomplete bool
	Err        error // set when this pull request alone failed
}

// Budget is the rate-limit state the provider last reported.
type Budget struct {
	Remaining int
	ResetAt   time.Time
}
