package daemon

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Outcomes a Response carries, besides control's own. Every response the
// daemon makes names one of these.
const (
	OutcomeOK = "ok"
	// OutcomeNoticeFailed: the binding changed, but the affected session's
	// binding-changed fact could not be queued.
	OutcomeNoticeFailed = "notice_failed"
	OutcomeNoSession    = "no_session"
	OutcomeBadBody      = "bad_body"
	OutcomeNotFound     = "not_found"
	OutcomeUnresolved   = "unresolved"
	OutcomeWrongHost    = "wrong_host"
	OutcomeNotBound     = "not_bound"
	// OutcomeSeveralBound: an assign naming no session to move from found
	// several sessions bound to the thread.
	OutcomeSeveralBound = "several_bound"
	// OutcomeNoBinding: an assign found no session bound to the thread.
	OutcomeNoBinding   = "no_binding"
	OutcomeInvalid     = "invalid"
	OutcomeStoreFailed = "store_failed"
	// OutcomeNoMatch: no session's id is or begins with the one a status
	// request named.
	OutcomeNoMatch = "no_match"
	// OutcomeAmbiguous: more than one session's id begins with the one a
	// status request named, and none is it.
	OutcomeAmbiguous = "ambiguous"
	// OutcomeNoRepository: a thread named by its identifier alone was not
	// completed: no bound thread is in a repository its host names as the
	// thread's private fork, or the thread, read, does not name that
	// repository as its private fork.
	OutcomeNoRepository = "no_repository"
	// OutcomeAmbiguousRepository: a thread named by its identifier alone
	// was not completed: bound threads are in repositories its host names
	// as private forks of the thread in more than one repository.
	OutcomeAmbiguousRepository = "ambiguous_repository"
)

// Words only a daemon of an earlier release sends, which allowed one
// subscriber a thread, kept so a command can word them: its refusals of a
// second subscriber and of an assign that found no subscriber where it
// looked, and its word for the subscriber's role. This release never sends
// them.
const (
	OutcomeEarlierSubscribed    = "owned"
	OutcomeEarlierNotSubscribed = "not_owner"
	OutcomeEarlierNoSubscriber  = "no_owner"
	RoleEarlierSubscriber       = "owner"
)

// Outcomes of a sweep, as status shows them.
const (
	SweepNone         = "none"
	SweepOK           = "ok"
	SweepPartial      = "partial"
	SweepBudgetFloor  = "budget_floor"
	SweepDetectFailed = "detect_failed"
	// HostUnavailable is the outcome of a host whose account has not been
	// read, whose threads are therefore not read.
	HostUnavailable = "unavailable"
)

// Roles as status shows them.
const (
	RoleSubscriber = "subscriber"
	RoleWatcher    = "watcher"
)

// HookBody is the body of a hook request; Request.Session is the session id.
// Token is the session's messaging token and goes only to the session
// directory: String, GoString and LogValue leave it out, and Prompt with it.
type HookBody struct {
	Event    string `json:"event"`
	Source   string `json:"source,omitzero"`
	Prompt   string `json:"prompt,omitzero"`
	Mode     string `json:"mode,omitzero"`
	Cwd      string `json:"cwd,omitzero"`
	Socket   string `json:"socket,omitzero"`
	Token    string `json:"token,omitzero"`
	AckToken string `json:"ack_token,omitzero"`
}

func (b HookBody) String() string {
	return fmt.Sprintf("HookBody{Event:%q Source:%q Mode:%q Cwd:%q Socket:%q AckToken:%q Prompt:%d bytes Token:%s}",
		b.Event, b.Source, b.Mode, b.Cwd, b.Socket, b.AckToken, len(b.Prompt), redacted(b.Token))
}

// GoString renders b for %#v without its token or prompt.
func (b HookBody) GoString() string { return b.String() }

// LogValue renders b for slog without its token or prompt.
func (b HookBody) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("event", b.Event),
		slog.String("source", b.Source),
		slog.String("mode", b.Mode),
		slog.String("cwd", b.Cwd),
		slog.String("socket", b.Socket),
		slog.String("ack_token", b.AckToken),
		slog.Int("prompt_bytes", len(b.Prompt)),
		slog.String("token", redacted(b.Token)),
	)
}

func redacted(secret string) string {
	if secret == "" {
		return "none"
	}
	return "redacted"
}

// HookResult is the body of a hook response: what the hook prints, and the
// token it acknowledges with once it has. RegisterNote asks the hook to add
// its standing note after Context; a daemon that predates the note never
// sets it, and a hook that predates it ignores it.
type HookResult struct {
	Context      string `json:"context,omitzero"`
	Token        string `json:"token,omitzero"`
	RegisterNote bool   `json:"register_note,omitzero"`
}

// ThreadBody is the body of a bind, watch, unbind, mute, unmute or assign
// request. Space is the space of the thread's number or identifier, empty
// for a GitHub pull request or issue; Ident names the thread in place of
// Number in a named space. Repo is empty only beside an Ident, for a thread
// the daemon completes from a bound thread in its private fork. Target is the session an assign moves a binding to; From,
// which only an assign_from carries, the session whose binding it moves.
type ThreadBody struct {
	Host   string `json:"host,omitzero"`
	Repo   string `json:"repo"`
	Space  string `json:"space,omitzero"`
	Number int    `json:"number"`
	Ident  string `json:"ident,omitzero"`
	Target string `json:"target,omitzero"`
	From   string `json:"from,omitzero"`
}

// ref returns the thread b names, on host.
func (b ThreadBody) ref(host string) forge.ThreadRef {
	return forge.ThreadRef{Host: host, Repo: b.Repo, Space: b.Space, Number: b.Number, Ident: b.Ident}
}

func (b ThreadBody) String() string { return b.ref(b.Host).String() }

// BindResult is the body of a successful bind, watch or assign response.
type BindResult struct {
	// NotRegistered is set when the session the binding is for is not
	// registered: the binding stands, and takes effect for that session
	// once it runs a hook or its kept registration is confirmed.
	NotRegistered bool `json:"not_registered,omitzero"`
	// Repo is the path the daemon completed a thread named by its
	// identifier alone with; empty for a request that named its path.
	Repo string `json:"repo,omitzero"`
}

// StatusBody is the body of a status request; a request with none asks for
// what status has always answered.
type StatusBody struct {
	// Pending asks for the preview of each listed session that has facts
	// waiting or in flight.
	Pending bool `json:"pending,omitzero"`
	// Session limits the answer to the session with this id, or else the
	// one session whose id begins with it.
	Session string `json:"session,omitzero"`
	// InListing asks whether the daemon's own live listing shows the
	// session with this id; LiveStatus's Asked and Listed answer it. An id
	// session.ValidID refuses is answered as if none were asked about.
	InListing string `json:"in_listing,omitzero"`
}

// StatusResult is the body of a status response. Thread names in it are
// reduced as a digest reduces them. Sessions lists only those with
// something to show: a binding, waiting or in-flight facts, an open digest,
// or a count that holds delivery back.
type StatusResult struct {
	Sessions []SessionStatus `json:"sessions"`
	// OtherRegistered counts the registered sessions not listed because
	// they have nothing to show.
	OtherRegistered int `json:"other_registered"`
	// OtherRegisteredIDs names up to maxOtherIDs of them, most recently
	// registered first, so a session just started can be found. They are
	// the first thing left out to keep the answer within the size limit.
	OtherRegisteredIDs []string `json:"other_registered_ids,omitzero"`
	// OtherRegisteredNames gives, by id, the name the live listing shows
	// for those of OtherRegisteredIDs it names, reduced as Name is; left
	// out with them.
	OtherRegisteredNames map[string]string `json:"other_registered_names,omitzero"`
	// LeftOut counts the sessions with something to show that were left
	// out, those with the least first, to keep the answer within the
	// control socket's size limit.
	LeftOut int         `json:"left_out,omitzero"`
	Live    LiveStatus  `json:"live"`
	Sweep   SweepStatus `json:"sweep"`
	// Recovery is what the daemon found when it started.
	Recovery RecoveryStatus `json:"recovery"`
	// Orphaned is every session known now to hold facts with no binding
	// whose id is a session id; OrphanedUnnamed counts the others.
	Orphaned        []OrphanedPending `json:"orphaned,omitzero"`
	OrphanedUnnamed OrphanedUnnamed   `json:"orphaned_unnamed,omitzero"`
	// WakeAssociations is the legacy host's wake list, never
	// null, and empty while that host is unavailable.
	WakeAssociations []string `json:"wake_associations"`
	// Pending is set when the request asked for previews; a daemon that
	// predates them never sets it.
	Pending bool `json:"pending,omitzero"`
	// Session is the id of the one session the answer is limited to, when
	// the request named one.
	Session string `json:"session,omitzero"`
	// Hosts lists every host the daemon reads, in order; a daemon that
	// predates hosts never sets it.
	Hosts []HostStatus `json:"hosts,omitzero"`
	// StateDir is the state directory the daemon holds, as its
	// configuration named it; a daemon that predates it never sets it.
	StateDir string `json:"state_dir,omitzero"`
}

// HostStatus is one host the daemon reads. Account is the host's account
// login, reduced as a digest reduces a name. Outcome is a sweep outcome,
// that of the host's own reads in the last sweep, and the budget is the one
// its last detection read reported. Pace is a paced host's requests a
// minute, and HeldUntil when the hold a 429 set on it ends, while it does.
// Skipped counts the threads whose due reads the host's last sweep skipped
// for its pace, a hold or its share of the sweep, each thread once. Kinds
// counts, for each kind the host declares in a named space, the nodes of it
// bound as of the last sweep; none when no such node is bound.
type HostStatus struct {
	Host            string       `json:"host"`
	Provider        string       `json:"provider"`
	Account         string       `json:"account,omitzero"`
	Available       bool         `json:"available"`
	Since           time.Time    `json:"since,omitzero"`
	Outcome         string       `json:"outcome"`
	BudgetRemaining int          `json:"budget_remaining,omitzero"`
	BudgetResetAt   time.Time    `json:"budget_reset_at,omitzero"`
	Pace            int          `json:"pace,omitzero"`
	HeldUntil       time.Time    `json:"held_until,omitzero"`
	Skipped         int          `json:"skipped,omitzero"`
	Kinds           []KindStatus `json:"kinds,omitzero"`
}

// KindStatus is one kind's bound nodes on a host: how many are bound, how
// many the last sweep that judged each left unreadable, Reason the
// forge.Failure most of those share, ties going to the first bound, and how
// many that sweep read with fewer items than the subject counts.
type KindStatus struct {
	Kind    int    `json:"kind"`
	Bound   int    `json:"bound"`
	Unread  int    `json:"unread,omitzero"`
	Reason  string `json:"reason,omitzero"`
	Partial int    `json:"partial,omitzero"`
}

// PendingPreview is a session's deliver.Preview: the thread sections of the
// digest its waiting facts would make now, as the next prompt hook would
// compose it, and of each digest it has in flight, the facts that digest
// carries rendered as they stand now; no token, frame line or constant
// line. Waiting is empty when the waiting facts would make no digest now;
// Omitted counts the waiting facts it does not carry.
type PendingPreview struct {
	Waiting  string            `json:"waiting,omitzero"`
	Omitted  int               `json:"omitted,omitzero"`
	InFlight []InFlightPreview `json:"in_flight,omitzero"`
}

// InFlightPreview is one open digest's preview.
type InFlightPreview struct {
	Via   string    `json:"via"`
	Since time.Time `json:"since"`
	Text  string    `json:"text"`
}

// LiveStatus is what the daemon's own live listing showed when status was
// asked for. It is the listing the deliverer confirms every frame against,
// read in the daemon's environment.
type LiveStatus struct {
	// Read is false when the listing could not be read; the daemon's log
	// has the cause.
	Read bool `json:"read"`
	// Interactive counts the interactive sessions the listing shows.
	Interactive int `json:"interactive"`
	// Missing lists the registered sessions holding bindings that the
	// listing does not show; no socket digest reaches them.
	Missing []string `json:"missing,omitzero"`
	// Asked is set when the request asked about a session's place in the
	// listing (StatusBody.InListing) and the listing was read; Listed then
	// says whether it shows that session. A daemon that predates the
	// question sets neither.
	Asked  bool `json:"asked,omitzero"`
	Listed bool `json:"listed,omitzero"`
}

// SessionStatus is one session's bindings, registration and delivery state.
// Name is the session's name in the live listing read for this answer,
// reduced as a digest reduces a name and capped at 64 characters. It is
// empty when the listing does not show the session, names it nothing, or
// names it with nothing that survives the reduction.
type SessionStatus struct {
	Session    string          `json:"session"`
	Name       string          `json:"name,omitzero"`
	Registered bool            `json:"registered"`
	PID        int             `json:"pid,omitzero"`
	Mode       string          `json:"mode,omitzero"`
	Bindings   []BindingStatus `json:"bindings,omitzero"`
	Delivery   DeliveryStatus  `json:"delivery"`
	// Preview is set, when a request asked for previews, for a session
	// with facts waiting or in flight, unless it was left out to keep the
	// answer within the size limit, which PreviewLeftOut then says.
	Preview        *PendingPreview `json:"preview,omitzero"`
	PreviewLeftOut bool            `json:"preview_left_out,omitzero"`
}

// BindingStatus is one binding. Host is the binding's host, empty for the
// legacy host, so that a command can find the words to show it in; it is
// compared, never shown. BackportOf is the number of the subject, on the
// same host, path and space, that a recorded backport derives from; zero
// for any other binding. Committed marks a subject of the Change kind bound
// as one the account committed to; a command that predates it shows such a
// binding as one the account did not open. Origin is the stored word for
// how the binding was made, empty when that was not recorded; Explicit, true
// for a binding a command made, stays beside it for a command that predates
// it.
type BindingStatus struct {
	Host       string `json:"host,omitzero"`
	Thread     string `json:"thread"`
	Role       string `json:"role"`
	Own        bool   `json:"own"`
	Explicit   bool   `json:"explicit"`
	Origin     string `json:"origin,omitzero"`
	Muted      bool   `json:"muted"`
	BackportOf int    `json:"backport_of,omitzero"`
	Committed  bool   `json:"committed,omitzero"`
}

// DeliveryStatus is a session's queue and open digests.
type DeliveryStatus struct {
	Waiting     int            `json:"waiting"`
	WaitingWake int            `json:"waiting_wake"`
	InFlight    int            `json:"in_flight"`
	Digests     []DigestStatus `json:"digests,omitzero"`
	Faults      int            `json:"faults,omitzero"`
	RetryAt     time.Time      `json:"retry_at,omitzero"`
	// IncompleteTurns counts consecutive turns that ended without a stop
	// while a digest was open in them: 1 while one more frame waits for
	// TurnRetryAt, 2 while no frame goes until the session completes a
	// turn.
	IncompleteTurns int       `json:"incomplete_turns,omitzero"`
	TurnRetryAt     time.Time `json:"turn_retry_at,omitzero"`
}

// DigestStatus is one open digest.
type DigestStatus struct {
	State string    `json:"state"`
	Via   string    `json:"via"`
	Facts int       `json:"facts"`
	Since time.Time `json:"since"`
}

// SweepStatus is the last sweep: when it ran, how it ended, and a budget.
// Outcome is the worst of every host's. The budget is the legacy host's,
// from its last detection read, and zero while that host is unavailable.
type SweepStatus struct {
	At              time.Time `json:"at,omitzero"`
	Outcome         string    `json:"outcome"`
	BudgetRemaining int       `json:"budget_remaining"`
	BudgetResetAt   time.Time `json:"budget_reset_at,omitzero"`
}

// RecoveryStatus is what the registry repaired at open, and the sessions
// found holding facts with no binding.
type RecoveryStatus struct {
	BindingsRestored bool              `json:"bindings_restored"`
	StateReset       bool              `json:"state_reset"`
	Orphaned         []OrphanedPending `json:"orphaned,omitzero"`
	OrphanedUnnamed  OrphanedUnnamed   `json:"orphaned_unnamed,omitzero"`
}

// OrphanedPending is a session holding facts with no binding left.
type OrphanedPending struct {
	Session string `json:"session"`
	Facts   int    `json:"facts"`
}

// OrphanedUnnamed counts the sessions holding facts with no binding whose
// ids are not session ids, which an earlier release kept facts under, and
// their facts in all; none is named.
type OrphanedUnnamed struct {
	Sessions int `json:"sessions"`
	Facts    int `json:"facts"`
}
