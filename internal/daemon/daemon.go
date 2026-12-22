// Package daemon is claude-notify's sweep loop and control-socket handler: it
// reads every bound thread through its host's reader, diffs it against what
// was last observed, has the policy decide each fact, hands the decisions to
// the deliverer, and answers the hook and the human's commands.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

//go:generate go tool counterfeiter -generate

// Forge reads the threads of one host: a forge.Client.
//
//counterfeiter:generate . Forge
type Forge interface {
	Account(ctx context.Context) (forge.Account, error)
	Detect(ctx context.Context, nodeIDs []string) ([]forge.Detection, forge.Budget, error)
	Content(ctx context.Context, d forge.Detection, window int) (forge.Content, error)
	Checks(ctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error)
	Resolve(ctx context.Context, ref forge.ThreadRef) (forge.Detection, error)
	Derived(ctx context.Context, groups [][]string, assignee string, requestTimeout time.Duration) (
		forge.DerivedSearch, error)
	CommitsBy(ctx context.Context, refs []forge.ThreadRef, login string) ([]forge.Commits, error)
	OriginalBy(ctx context.Context, ref forge.ThreadRef, login string) (forge.Original, error)
	Member(ctx context.Context, path, login string) (forge.Membership, error)
}

// Store holds the bindings and the observed records: *registry.Store. The
// daemon is its only writer. SetDelivered, like the deliverer's SetPending,
// changes the store's memory; Flush writes what changed, and Changes counts
// the changes.
//
//counterfeiter:generate . Store
type Store interface {
	Bindings() []registry.Binding
	Delivered(session string, t forge.ThreadRef) (differ.Delivered, bool)
	SetDelivered(session string, t forge.ThreadRef, d differ.Delivered) error
	Flush() error
	Changes() uint64
	Pending(session string) []differ.Fact
	PendingSessions() []string
	Bind(b registry.Binding) error
	Unbind(session string, t forge.ThreadRef) error
	Rebind(t forge.ThreadRef, from, to string) error
	OptedOut(session string, t forge.ThreadRef) bool
	MoveSession(from, to string) error
	// The rest hold what a restart keeps (learned.go): the read memory,
	// the policy's memory and the paced hosts' holds.
	ReadMemory() []registry.ThreadMemory
	SetReadMemory(entries []registry.ThreadMemory)
	PolicyMemory() registry.PolicyMemory
	SetPolicyMemory(m registry.PolicyMemory)
	Holds() map[string]time.Time
	SetHolds(holds map[string]time.Time)
	// TakeEventMemory, WriteEventMemory and Dir are the hosts' memories'
	// own file, events.yaml, a cache no flush writes (memories.go).
	TakeEventMemory() map[string][]forge.Remembered
	WriteEventMemory(byHost map[string][]forge.Remembered) error
	Dir() string
}

// Policy decides facts and remembers push access: *policy.Policy.
//
//counterfeiter:generate . Policy
type Policy interface {
	Expire(now time.Time)
	RememberPush(host, path, login string, canPush bool, now time.Time)
	// SetViewer records login as the account on host.
	SetViewer(host, login string)
	DecideAll(ctx context.Context, facts []differ.Fact, b registry.Binding, dir string) []policy.Decision
	// WakeAssociations returns the legacy host's wake list;
	// status shows it.
	WakeAssociations() []string
	// Explain says why each of decided, b's facts as DecideAll decided
	// them, was decided so; a monitor shows it.
	Explain(decided []policy.Decision, b registry.Binding) []policy.Reason
	// Trusted reports whether path on host is trusted, and the rest are
	// what a monitor's fact lines are worded with, as a digest's are.
	Trusted(host, path string) bool
	digest.Authors
	// Memory and Restore are what a restart keeps of the wake budgets and
	// the push memory.
	Memory() registry.PolicyMemory
	Restore(m registry.PolicyMemory, now time.Time, bound func(session string, t forge.ThreadRef) bool)
	// MoveWakes gives a session's budgets on a thread, or on every thread
	// when t is nil, to the session its bindings moved to. The deliverer
	// commits a wake after its frame is written, outside d.bindMu, so a
	// frame being written while an assign or a clear moves its session
	// commits under the session moved from, after the move: the session
	// moved to is counted one wake short on each moved thread that frame
	// carries. Holding the move until each frame in flight commits would
	// stall the request on a session's socket, to save one wake for each
	// moved thread a frame in flight carries.
	MoveWakes(from, to string, t *forge.ThreadRef)
}

// Deliverer queues decided facts and gets them to sessions:
// *deliver.Deliverer.
//
//counterfeiter:generate . Deliverer
type Deliverer interface {
	Swept(host string, at time.Time)
	Offer(ctx context.Context, sessionID string, decided []policy.Decision) error
	Flush(ctx context.Context)
	Tick(ctx context.Context)
	OnHook(ctx context.Context, e deliver.HookEvent) deliver.HookReply
	Hold(ctx context.Context, sessionID string, t forge.ThreadRef) error
	Drop(ctx context.Context, sessionID string, t forge.ThreadRef) error
	Moved(from, to string)
	Status() []deliver.SessionStatus
	StatusPreviewing(previewed func(id string) bool) []deliver.SessionStatus
	// ListedName is the name the deliverer's last live listing gave a
	// session; a monitor shows it, and reads no listing of its own.
	ListedName(id string) string
	// KeepInFlight gives the store the digests in flight, once the daemon
	// has stopped, for the next start to take back.
	KeepInFlight(ctx context.Context)
}

// Directory holds the sessions registered through their hooks:
// *session.Directory. Unconfirmed counts the registrations it restored at
// start that wait for a live listing; Confirm settles them against one
// that was read, and returns the ids it made registrations and how many it
// dropped. Gone counts the registrations a live listing read through it
// could forget (session.Directory.Listed).
//
//counterfeiter:generate . Directory
type Directory interface {
	Register(r session.Registration, source string) (movedFrom string)
	Get(id string) (session.Registration, bool)
	Unconfirmed() int
	Gone() int
	Confirm(live []session.Live) (confirmed []string, dropped int)
}

// Lister reads the live-session listing: deliver.LiveLister.
//
//counterfeiter:generate . Lister
type Lister interface {
	Live(ctx context.Context) ([]session.Live, error)
}

// Lookup reads, from the sessions' transcripts, the GitHub pull requests
// each live session links, those it created marked, by session id and
// unvalidated, within ctx: *lookup.Transcripts.
//
//counterfeiter:generate . Lookup
type Lookup interface {
	Linked(ctx context.Context) (map[string][]lookup.Reference, error)
}

// Reflog tells whether one of the commits oids was made in the git working
// directory dir, not merely fetched or checked out there: GitReflog.
//
//counterfeiter:generate . Reflog
type Reflog interface {
	MadeHere(ctx context.Context, dir string, oids []string) (bool, error)
}

// Clock tells the time.
//
//counterfeiter:generate . Clock
type Clock interface {
	Now() time.Time
}

// Listener is the control socket, already held: *control.Listener. Serve
// closes it when it returns.
//
//counterfeiter:generate . Listener
type Listener interface {
	Serve(ctx context.Context, h control.Handler) error
}

// Pacer is the request pace of a host that reports no budget:
// *pace.Limiter.
//
//counterfeiter:generate . Pacer
type Pacer interface {
	// PerMinute is how many requests start in any minute.
	PerMinute() int
	// HeldUntil is when the hold a 429 set ends; zero when not held.
	HeldUntil() time.Time
	// HoldUntil holds the host until until, as a 429 would, unless it has
	// passed.
	HoldUntil(until time.Time)
}

// Host is one host the daemon reads, through Reader.
type Host struct {
	// Name is compared without regard to case.
	Name string
	// Provider's declaration is read once, in New.
	Provider forge.Provider
	// Reader is read only through the boundary, which New puts it behind
	// unless it already is.
	Reader Forge
	// Account is the login read at start, which the reads that name the
	// account send; with none, this host makes none of them.
	Account string
	// Unavailable marks a host whose account could not be read at start:
	// its Account is ignored, its threads are not read, and its account is
	// read again apart from the sweep until it can be. An empty Account
	// alone does not make a host unavailable.
	Unavailable bool
	// Legacy marks the host the top-level configuration keys configure; it
	// supplies the status fields that predate hosts.
	Legacy bool
	// Pace is the pace the host's requests go through; nil for a host that
	// is not paced. A paced host's reads are taken least recently read
	// first, and status shows its pace and hold.
	Pace Pacer
	// Prepare, when set, readies the host's reads, looking its token up, in
	// a daemon of more than one host: it runs once in each sweep that has
	// reads of the host due, before them. When it fails, the host is not
	// read that sweep and its threads count a miss. A daemon of one host
	// never calls it.
	Prepare func(ctx context.Context) error
	// Memory is the memory the host's client keeps of what it read, which a
	// restart keeps; nil for a client that keeps none.
	Memory forge.Memory
}

// Deps are the daemon's collaborators. Hosts are the hosts it reads, in order;
// the first is the one a control request naming no host means. A nil Clock
// reads the system clock; a nil Logger is slog.Default(). Recovery is what
// registry.Open repaired. Lister is the live listing status reads; with none,
// status reports it unread. Lookup is what inference reads; with none, no
// inference round runs. With no Reflog, no subject is bound
// as one the account committed to. Events is the log a monitor reads, shared
// with the deliverer; with none, the daemon keeps one of its own. StateDir is
// the directory Store holds, which status reports.
type Deps struct {
	Hosts     []Host
	Store     Store
	Policy    Policy
	Deliverer Deliverer
	Sessions  Directory
	Lister    Lister
	Lookup    Lookup
	Reflog    Reflog
	Clock     Clock
	Logger    *slog.Logger
	Recovery  registry.Recovery
	Events    *monitor.Log
	StateDir  string
}

// Config is the daemon's cadence and limits.
type Config struct {
	// Interval is the time between sweeps.
	Interval time.Duration
	// SweepTimeout bounds one sweep, every read and command in it included;
	// zero takes twice Interval.
	SweepTimeout time.Duration
	// ResolveTimeout bounds each read of a host that is not part of the
	// sweep: the one a control request makes, from whichever host it is
	// routed to, to resolve a thread's name, and each of inference's reads
	// and searches. It stays below the control connection's own deadline, so
	// a request is answered.
	ResolveTimeout time.Duration
	// TickInterval is the time between the deliverer's ticks.
	TickInterval time.Duration
	// Grace is how long a head must hold green before it is reported.
	Grace time.Duration
	// FewerChecksWait is how long a settled head missing some of the
	// previous head's checks waits before it is reported green.
	FewerChecksWait time.Duration
	// ContentWindow is how many of each kind of item a content read takes.
	ContentWindow int
	// BudgetFloor is the budget left on each host for the sessions' own use,
	// judged per host: a sweep makes no content or CI reads on a host whose
	// budget is below it.
	BudgetFloor int
	// FastCIWindow is how long a pull request's checks are read every sweep
	// after its head or rollup was seen to change.
	FastCIWindow time.Duration
	// RunningBound is how long checks are read every sweep while one runs,
	// counted from when one was first seen running on the head.
	RunningBound time.Duration
	// SlowCI is the gap between reads of a head that is not reported green
	// and has nothing else calling for a read.
	SlowCI time.Duration
	// UnreadableAfter is how many consecutive sweeps a thread may go without
	// a usable read, its detection batch or a due read failing, before its
	// sessions are told it could not be read; until then it is skipped.
	UnreadableAfter int
	// SkippedWarnAfter is how many consecutive sweeps a host's due reads may
	// be skipped, for its pace, a hold or its share of the sweep, before the
	// daemon warns, once a run.
	SkippedWarnAfter int
	// SkippedUnreadableAfter is how many consecutive sweeps a thread's reads
	// may be skipped or deferred before its sessions are told it could not
	// be read.
	SkippedUnreadableAfter int
	// MemberTTL is how long a member lookup's answer is used before the
	// actor is looked up again.
	MemberTTL time.Duration
	// MaxMemberLookups bounds the member lookups one sweep makes of each
	// host; a thread that needs one more is read again next sweep.
	MaxMemberLookups int
	// InferEvery is the longest time between inference rounds; a
	// session's registration makes one due at the next sweep sooner.
	InferEvery time.Duration
	// MaxInferReads bounds the reads one inference round makes, on every
	// host together.
	MaxInferReads int
	// MaxInferredPerSession caps the subscriber bindings inference makes for
	// one session; at the cap it makes no more for it.
	MaxInferredPerSession int
	// MaxReadsPerSession bounds the reads inference makes, on every host
	// together, in one daemon run, for the pull requests one session
	// created; zero takes four times MaxInferredPerSession.
	MaxReadsPerSession int
	// LookupTimeout bounds one read of the sessions' transcripts; a round
	// whose read runs out of time is skipped.
	LookupTimeout time.Duration
	// AccountTimeout bounds each read of an unavailable host's account.
	AccountTimeout time.Duration
	// InferOff turns off binding a session without a command: the inference
	// rounds, which bind created pull requests, committed ones, backports and
	// subjects from their private forks, and binding at creation from what a
	// tool's output names.
	InferOff bool
	// RegisterNoteOff leaves the standing note out of what the session-start
	// hook gives a session.
	RegisterNoteOff bool
	// MaxNominatedReadsPerHour bounds the reads judging the threads one
	// session's tools nominated makes in any hour; zero takes 60.
	MaxNominatedReadsPerHour int
}

// Defaults returns the design's starting values.
func Defaults() Config {
	return Config{
		Interval:        time.Minute,
		ResolveTimeout:  8 * time.Second,
		TickInterval:    5 * time.Second,
		Grace:           2 * time.Minute,
		FewerChecksWait: 15 * time.Minute,
		ContentWindow:   50,
		BudgetFloor:     2000,
		FastCIWindow:    5 * time.Minute,
		RunningBound:    2 * time.Hour,
		SlowCI:          15 * time.Minute,
		UnreadableAfter: 5,

		SkippedWarnAfter:       5,
		SkippedUnreadableAfter: 10,

		MemberTTL:        10 * time.Minute,
		MaxMemberLookups: 30,

		InferEvery:            2 * time.Minute,
		MaxInferReads:         20,
		MaxInferredPerSession: 1000,
		LookupTimeout:         10 * time.Second,
		AccountTimeout:        30 * time.Second,

		MaxNominatedReadsPerHour: defaultNominatedReadsPerHour,
	}
}

// ErrInvalidConfig reports a Config that cannot be run.
var ErrInvalidConfig = errors.New("invalid daemon configuration")

// Validate rejects a configuration the daemon cannot run with.
func (c Config) Validate() error {
	var errs []error
	positive := func(name string, d time.Duration) {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s %v is not positive: %w", name, d, ErrInvalidConfig))
		}
	}
	positive("interval", c.Interval)
	if c.SweepTimeout != 0 && c.SweepTimeout < c.Interval {
		errs = append(errs, fmt.Errorf("sweep timeout %v is shorter than the interval %v: %w",
			c.SweepTimeout, c.Interval, ErrInvalidConfig))
	}
	positive("resolve timeout", c.ResolveTimeout)
	positive("tick interval", c.TickInterval)
	positive("grace", c.Grace)
	positive("fewer-checks wait", c.FewerChecksWait)
	positive("fast CI window", c.FastCIWindow)
	positive("running bound", c.RunningBound)
	positive("slow CI period", c.SlowCI)
	positive("infer period", c.InferEvery)
	positive("lookup timeout", c.LookupTimeout)
	positive("account timeout", c.AccountTimeout)
	positive("member ttl", c.MemberTTL)
	if c.FewerChecksWait < c.Grace {
		errs = append(errs, fmt.Errorf("fewer-checks wait %v is shorter than grace %v: %w",
			c.FewerChecksWait, c.Grace, ErrInvalidConfig))
	}
	if c.ContentWindow < 1 || c.ContentWindow > forge.MaxWindow {
		errs = append(errs, fmt.Errorf("content window %d is not in 1..%d: %w",
			c.ContentWindow, forge.MaxWindow, ErrInvalidConfig))
	}
	if c.UnreadableAfter < 1 {
		errs = append(errs, fmt.Errorf("unreadable-after %d is not positive: %w", c.UnreadableAfter, ErrInvalidConfig))
	}
	if c.SkippedWarnAfter < 1 {
		errs = append(errs, fmt.Errorf("skipped-warn-after %d is not positive: %w", c.SkippedWarnAfter, ErrInvalidConfig))
	}
	if c.SkippedUnreadableAfter < 1 {
		errs = append(errs, fmt.Errorf("skipped-unreadable-after %d is not positive: %w",
			c.SkippedUnreadableAfter, ErrInvalidConfig))
	}
	if c.MaxMemberLookups < 1 {
		errs = append(errs, fmt.Errorf("member lookups per sweep %d is not positive: %w", c.MaxMemberLookups, ErrInvalidConfig))
	}
	if c.MaxInferReads < 1 {
		errs = append(errs, fmt.Errorf("inference reads per round %d is not positive: %w", c.MaxInferReads, ErrInvalidConfig))
	}
	if c.MaxInferredPerSession < 1 {
		errs = append(errs, fmt.Errorf("inferred bindings per session %d is not positive: %w",
			c.MaxInferredPerSession, ErrInvalidConfig))
	}
	if c.MaxReadsPerSession < 0 {
		errs = append(errs, fmt.Errorf("inference reads per session %d is negative: %w", c.MaxReadsPerSession, ErrInvalidConfig))
	}
	if c.MaxNominatedReadsPerHour < 0 {
		errs = append(errs, fmt.Errorf("nominated reads per session an hour %d is negative: %w",
			c.MaxNominatedReadsPerHour, ErrInvalidConfig))
	}
	if c.BudgetFloor < 0 {
		errs = append(errs, fmt.Errorf("budget floor %d is negative: %w", c.BudgetFloor, ErrInvalidConfig))
	}
	return errors.Join(errs...)
}

// Daemon runs the sweep and answers control requests.
type Daemon struct {
	deps Deps
	cfg  Config
	log  *slog.Logger

	// hosts are Deps.Hosts with their declarations, in order.
	hosts []*hostState
	// after is time.After; specs replace it to drive the retry loops.
	after func(time.Duration) <-chan time.Time

	// cycleMu runs one Cycle at a time and guards memory, inf, members and
	// memoriesFailing, which is set while writes of the hosts' memories fail.
	cycleMu         sync.Mutex
	memory          map[nodeKey]threadMemory
	inf             inference
	members         map[memberKey]memberEntry
	memoriesFailing bool

	// bindMu orders binding changes against a cycle's writes, so a cycle
	// never offers or stores for a binding a request has just changed.
	bindMu sync.Mutex

	// noms are the threads tools' output nominated, judged apart from the
	// sweep.
	noms *nominations

	// flushFailing is set while writes of the state fail.
	flushFailing atomic.Bool
	// confirmFailing is set while the listing read to confirm restored
	// registrations fails.
	confirmFailing atomic.Bool

	mu         sync.Mutex
	registered map[string]bool
	sweep      SweepStatus
	started    RecoveryStatus
	// moves are the cleared sessions' moves that failed, oldest first,
	// tried again at the start of each sweep.
	moves []move
	// inferDue is set by a session's first registration or its start;
	// inferredAt is when the last inference round began.
	inferDue   bool
	inferredAt time.Time
}

// move is one cleared session's move of records from one id to another.
type move struct{ from, to string }

// New returns a daemon over deps, or an error for a cfg that fails Validate
// or hosts it cannot read: none, one without a reader or a provider or
// whose declaration fails Validate, two of one name, or more than one
// legacy host, each ErrInvalidDeps.
func New(deps Deps, cfg Config) (*Daemon, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	if deps.Clock == nil {
		deps.Clock = SystemClock{}
	}
	hosts, err := newHosts(deps.Hosts, log, deps.Clock.Now())
	if err != nil {
		return nil, err
	}
	if cfg.SweepTimeout == 0 {
		cfg.SweepTimeout = 2 * cfg.Interval
	}
	if cfg.MaxReadsPerSession == 0 {
		cfg.MaxReadsPerSession = 4 * cfg.MaxInferredPerSession
	}
	if cfg.MaxNominatedReadsPerHour == 0 {
		cfg.MaxNominatedReadsPerHour = defaultNominatedReadsPerHour
	}
	if deps.Events == nil {
		deps.Events = monitor.New(deps.Clock.Now, monitor.Options{})
	}
	d := &Daemon{
		deps:       deps,
		cfg:        cfg,
		log:        log,
		hosts:      hosts,
		after:      time.After,
		memory:     map[nodeKey]threadMemory{},
		members:    map[memberKey]memberEntry{},
		inf:        newInference(),
		noms:       newNominations(),
		registered: map[string]bool{},
		sweep:      SweepStatus{Outcome: SweepNone},
	}
	d.noteUnavailable()
	d.restoreLearned(deps.Clock.Now())
	return d, nil
}

// Run serves the control socket l, which the caller took with
// control.Listen before opening the store, so a second daemon fails there
// having written nothing. It then logs what the registry repaired and runs
// the sweep, the deliverer's ticks and the retries of each unavailable
// host's account until ctx ends.
func (d *Daemon) Run(ctx context.Context, l Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	// Serve returns when ctx ends, or early on an accept failure.
	go func() { served <- l.Serve(ctx, d) }()
	d.reportStart(ctx)

	var wg sync.WaitGroup
	wg.Go(func() { d.every(ctx, d.cfg.Interval, d.sweepOnce) })
	wg.Go(func() { d.every(ctx, d.cfg.TickInterval, d.tick) })
	wg.Go(func() { d.retryUnavailable(ctx) })
	wg.Go(func() { d.judgeNominations(ctx) })
	err := <-served
	cancel()
	wg.Wait()
	d.stopped(context.WithoutCancel(ctx))
	if err != nil {
		return fmt.Errorf("serving control socket: %w", err)
	}
	return nil
}

// every runs fn at once and then every interval until ctx ends.
func (d *Daemon) every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// sweepOnce is one sweep of Run's: the restored registrations that wait,
// settled first, so the sweep's inference and flush see those confirmed,
// then Cycle.
func (d *Daemon) sweepOnce(ctx context.Context) {
	d.confirmRestored(ctx)
	if err := d.Cycle(ctx); err != nil && ctx.Err() == nil {
		d.log.DebugContext(ctx, "sweeping", slog.Any("error", err))
		d.log.ErrorContext(ctx, "sweep failed", forge.Classify(err).Attr())
	}
}

// reportStart logs, at error level, what the registry repaired at open and
// the sessions holding facts with no binding, and keeps both for status.
func (d *Daemon) reportStart(ctx context.Context) {
	rec := RecoveryStatus{
		BindingsRestored: d.deps.Recovery.BindingsRestored,
		StateReset:       d.deps.Recovery.StateReset,
	}
	rec.Orphaned, rec.OrphanedUnnamed = d.orphaned(d.deps.Store.Bindings())
	if rec.BindingsRestored {
		d.log.ErrorContext(ctx, "bindings were restored from their backup")
	}
	if rec.StateReset {
		d.log.ErrorContext(ctx, "observed state and pending facts were lost; every binding will be baselined")
	}
	if n := d.deps.Recovery.DroppedBindings; n > 0 {
		d.log.WarnContext(ctx, "bindings under a session id no Claude Code session has were dropped; "+
			"an earlier release took the id as given", slog.Int("bindings", n))
	}
	for _, o := range rec.Orphaned {
		d.log.ErrorContext(ctx, "session holds pending facts and no binding",
			slog.String("session", o.Session), slog.Int("facts", o.Facts))
	}
	if u := rec.OrphanedUnnamed; u.Sessions > 0 {
		d.log.ErrorContext(ctx, "sessions whose ids are not session ids hold pending facts and no binding",
			slog.Int("sessions", u.Sessions), slog.Int("facts", u.Facts))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.started = rec
}
