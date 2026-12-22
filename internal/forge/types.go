// Package forge holds the neutral types every provider returns: threads,
// their items, events and checks, and the errors that classify a failed
// read; and the seam a provider plugs into: its Declaration, the Provider
// and Client interfaces, and the Registry of providers.
package forge

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Unknown is the value an item's, a review's or a check's enum field takes
// when the provider sent a value outside the set its declaration gives that
// field.
const Unknown = "UNKNOWN"

// MaxWindow is the largest window a content read takes: GitHub returns at
// most 100 entries per GraphQL connection or REST page.
const MaxWindow = 100

// ThreadRef names one subject on one host. Two references name the same
// subject when host and path match without regard to case, and space,
// number and identifier match exactly (SameThread).
type ThreadRef struct {
	Host string
	Repo string // the subject's path on its host: two or more segments
	// Space is the space Number or Ident belongs to on its path, one the
	// host's declaration names; GitHub has one, the empty space.
	Space  string
	Number int
	// Ident names the subject in place of Number in a space its host's
	// declaration marks Named; empty in a numbered space.
	Ident string
}

// String renders the reference as host/path#number, or host/path#ident
// when it has an identifier, followed by the space in parentheses when it
// is not empty.
func (r ThreadRef) String() string {
	if r.Space == "" {
		return fmt.Sprintf("%s/%s#%s", r.Host, r.Repo, r.Subject())
	}
	return fmt.Sprintf("%s/%s#%s (%s)", r.Host, r.Repo, r.Subject(), r.Space)
}

// Subject returns what names r's subject within its space: its identifier
// when it has one, else its number in decimal. An identifier ValidIdent
// refuses is written "?", so that no caller prints one.
func (r ThreadRef) Subject() string {
	switch {
	case r.Ident == "":
		return strconv.Itoa(r.Number)
	case ValidIdent(r.Ident):
		return r.Ident
	}
	return "?"
}

// Known reports whether r names a subject Subject can write: by an
// identifier ValidIdent accepts, or, with no identifier, by a number above
// zero.
func (r ThreadRef) Known() bool {
	if r.Ident != "" {
		return ValidIdent(r.Ident)
	}
	return r.Number > 0
}

// SameThread reports whether a and b name the same subject: host and path
// without regard to case, space, number and identifier exactly.
func SameThread(a, b ThreadRef) bool {
	return a.Number == b.Number && a.Ident == b.Ident && a.Space == b.Space &&
		strings.EqualFold(a.Host, b.Host) && strings.EqualFold(a.Repo, b.Repo)
}

var identPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidIdent reports whether s is a subject's identifier: 1 to 64 letters,
// digits and "-", which digest.Reduce leaves unchanged.
func ValidIdent(s string) bool { return identPattern.MatchString(s) }

// maxPath is the longest path ValidPath accepts, in bytes.
const maxPath = 1024

// pathSegment is one segment of a path.
var pathSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidPath reports whether p is a subject's path: two or more
// "/"-separated segments of letters, digits, ".", "_" and "-", none of them
// "." or "..", at most 1024 bytes in all.
func ValidPath(p string) bool {
	if len(p) > maxPath {
		return false
	}
	segments := strings.Split(p, "/")
	if len(segments) < 2 {
		return false
	}
	for _, s := range segments {
		if !pathSegment.MatchString(s) || s == "." || s == ".." {
			return false
		}
	}
	return true
}

// ThreadKind tells a pull request from an issue or an advisory. The zero
// value is unknown.
type ThreadKind int

// The kinds of thread.
const (
	Change ThreadKind = iota + 1
	Issue
	// Advisory is a repository's security advisory.
	Advisory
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
	// Fingerprint is an opaque hash, in lower-case hex of at most 64
	// characters, of what the subject's content depends on; "" for a
	// provider that reports none. Content is due when it moves.
	Fingerprint string
	// CreatedAt is when the subject was created; only a resolve reports it,
	// and it is zero when the provider did not.
	CreatedAt time.Time
	// ForkRepoID is the repository id of the subject's private fork; empty
	// when it has none.
	ForkRepoID string
	// Partial is set when the read holds fewer items than the subject
	// counts.
	Partial bool
	Err     error // set when this thread alone failed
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
	// BotUnknown is set when whether the actor is a bot is not known, so
	// IsBot says nothing. It is held in memory only.
	BotUnknown bool
}

// Membership is an actor's standing on a path and whether it is a bot, as
// a member lookup answers them.
type Membership struct {
	Standing string
	Bot      bool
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
	// ReviewsComplete is set when Items holds every review the subject has,
	// so a review missing from them is gone.
	ReviewsComplete bool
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
