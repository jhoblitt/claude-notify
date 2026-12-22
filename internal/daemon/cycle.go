package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var (
	// errMoved stands in for a detection whose thread is no longer the one
	// bound: another repository, or an own thread the account no longer
	// authored. The differ reports it as unreadable.
	errMoved = errors.New("thread no longer matches its binding")
	// errNotDetected stands in for the detection of a thread its host's
	// detection read did not answer for; the thread is skipped as when its
	// batch failed.
	errNotDetected = fmt.Errorf("%w: the detection read did not answer for the thread", forge.ErrBatchFailed)
	// errNoRead stands in for a thread that went Config.UnreadableAfter
	// sweeps without a usable read. The differ reports it as unreadable.
	errNoRead = errors.New("thread not read for too many sweeps")
)

// thread is one bound thread in one sweep, with what was read of it.
type thread struct {
	key nodeKey
	// host is the thread's host; nil when the table has none of its name.
	host *hostState
	// decl is host's declaration, or forge.Unconfigured() when host is nil;
	// never nil.
	decl     *forge.Declaration
	bindings []registry.Binding // as listed when the sweep began
	det      forge.Detection
	readable bool
	// batchFailed: the detection read of the thread's batch failed as a
	// whole, which says nothing about the thread itself, or the thread's
	// host is not in the table or unavailable.
	batchFailed bool
	// skipped: the detection read of the thread's host failed as a whole,
	// so the sweep leaves the thread alone.
	skipped bool
	// postponed is set when one of the thread's due reads was skipped or
	// deferred: the thread is then neither processed, remembered nor counted
	// a miss, and is read again next sweep.
	postponed postponement
	// overdue: the thread has gone Config.UnreadableAfter sweeps, this one
	// included, without a usable read, or Config.SkippedUnreadableAfter with
	// its reads postponed.
	overdue bool

	baseline          bool // some binding needs a baseline
	contentDue, ciDue bool
	content           *forge.Content
	checks            *forge.HeadChecks // a CI read for det's head; nil when none
	// members are the member lookups' answers for the actors of content,
	// by login in lower case; nil when none was wanted.
	members map[string]memberAnswer

	// incomplete is set when a binding was skipped or its result was not
	// kept, so the reads are made again next sweep.
	incomplete bool
	// reread is set when a binding the sweep listed was gone by its turn:
	// nothing failed, but the reads are made again next sweep.
	reread bool
	// stored is set when the sweep set a binding's record.
	stored bool
	// unread is set when the sweep left the thread unreadable: its own
	// detection or its content read failed, it no longer matches its
	// binding, or a binding was diffed with an error; failure is the first
	// such error's.
	unread  bool
	failure forge.Failure
}

// postponement is why a thread's reads were put off for a sweep.
type postponement int

const (
	notPostponed postponement = iota
	// skippedRead: a read was skipped (postponement says when for a
	// detection, content or CI read, answer for a member lookup), or was not
	// made after one was.
	skippedRead
	// deferredRead: the provider deferred a read.
	deferredRead
)

// sweepRank orders sweep outcomes, the worst last.
var sweepRank = map[string]int{SweepOK: 0, SweepPartial: 1, SweepBudgetFloor: 2, SweepDetectFailed: 3}

// worse returns whichever of a and b ranks worse.
func worse(a, b string) string {
	if sweepRank[b] > sweepRank[a] {
		return b
	}
	return a
}

// hostSweep is what one sweep did on one host.
type hostSweep struct {
	threads []*thread
	// unavailable is set when the host was unavailable as the sweep began,
	// so none of its threads was read.
	unavailable bool
	// detected is set when the host's detection read succeeded, and budget
	// is then the budget it reported.
	detected bool
	budget   forge.Budget
	// reads is set when the budget allowed the content and CI reads.
	reads bool

	// detectPostponed is set when the detection read as a whole was skipped
	// or deferred.
	detectPostponed bool
	// cut reports whether the host's read context has ended while the
	// sweep's is still live; set once the host's reads begin.
	cut func() bool
	// late reports whether the sweep's read context has ended while the
	// daemon runs on: the sweep ran out of time.
	late func() bool
	// ended is set once a read of the host was skipped: what refused or cut
	// it refuses the rest, so the host's other due reads are skipped unmade.
	ended bool
	// skipped and deferred count the threads whose due reads were skipped,
	// or deferred.
	skipped, deferred int
	// lookups counts the member lookups made; failed holds those that were
	// made and failed, each counted no membership for the rest of the sweep;
	// notLookedUp counts the threads postponed for a lookup not made.
	lookups     int
	failed      map[memberKey]bool
	notLookedUp int
}

// postponement judges a failed detection, content or CI read of the host,
// and is the one place that says when such a read is skipped: the host's
// pace or a hold refused it; it was cut short (cutShort) once the host's
// share of the sweep ended while the sweep's time is still live; or it was
// cut short once the sweep ran out of time, the daemon not stopping, after
// the host's detection read succeeded, unless the provider deferred it. A
// read the provider deferred is deferred; any other is not postponed, a
// failed read. So a detection read the sweep's deadline cuts as a whole
// fails the host's detection read, and such a read cut because the daemon
// is stopping fails. A member lookup has its own rule (answer).
func (s *hostSweep) postponement(err error) postponement {
	switch {
	case errors.Is(err, pace.ErrNoSlot), errors.Is(err, pace.ErrHeldBack), cutShort(err) && s.cut():
		return skippedRead
	case errors.Is(err, forge.ErrDeferred):
		return deferredRead
	case cutShort(err) && s.detected && s.late():
		return skippedRead
	}
	return notPostponed
}

// cutShort reports whether err is a context's: the read was cut short.
func cutShort(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// postpone puts t's reads off for p, counting t once; a skip ends the host's
// reads for the sweep.
func (s *hostSweep) postpone(t *thread, p postponement) {
	if t.postponed == notPostponed {
		t.postponed, t.incomplete = p, true
		if p == skippedRead {
			s.skipped++
		} else {
			s.deferred++
		}
	}
	if p == skippedRead {
		s.ended = true
	}
}

// outcome is the host's sweep outcome.
func (s *hostSweep) outcome() string {
	switch {
	case len(s.threads) == 0:
		return SweepOK
	case s.unavailable, s.detectPostponed:
		return SweepPartial
	case !s.detected:
		return SweepDetectFailed
	case !s.reads:
		return SweepBudgetFloor
	}
	out := SweepOK
	for _, t := range s.threads {
		if t.incomplete {
			out = SweepPartial
		}
	}
	return out
}

// Cycle is one sweep, preceded by an inference round when one is due
// (infer.go): it detects every bound thread through its host's reader,
// makes the content and CI reads that are due, diffs each binding against
// its observed record, has the policy decide the facts, offers them to the
// deliverer and then stores the new record, and finally flushes the
// deliverer. It fails when a host's detection read failed as a whole, that
// host's threads left alone and every other host's read; per-thread
// failures are logged. A sweep's reads end at Config.SweepTimeout whatever
// they are waiting on, and with more than one host each host's reads end at
// its own share of it. The bindings are then processed, and the deliverer
// flushed with its own deadlines, under a fresh Config.SweepTimeout from
// ctx, so no read can use up the time a sweep decides and sends in.
func (d *Daemon) Cycle(ctx context.Context) error {
	d.cycleMu.Lock()
	defer d.cycleMu.Unlock()
	for _, h := range d.hosts {
		h.newSweep()
	}
	d.inferIfDue(ctx)
	sweepCtx, cancel := context.WithTimeout(ctx, d.cfg.SweepTimeout)
	defer cancel()
	return d.sweepAll(ctx, sweepCtx)
}

// sweepAll is Cycle after inference: the reads under sweepCtx, then the
// processing and the flush under a context of their own from ctx.
func (d *Daemon) sweepAll(ctx, sweepCtx context.Context) error {
	now := d.deps.Clock.Now()
	d.deps.Policy.Expire(now)
	d.expireMembers(now)
	d.retryMoves(sweepCtx)

	threads := d.threads(d.deps.Store.Bindings())
	d.forgetUnbound(threads)
	sweeps := d.hostSweeps()
	var unknown []*thread
	for _, t := range threads {
		if t.host == nil {
			unknown = append(unknown, t)
			continue
		}
		sweeps[t.host].threads = append(sweeps[t.host].threads, t)
	}
	var errs []error
	// run is the daemon's context; ctx is reassigned below.
	run := ctx
	for _, h := range d.hosts {
		s := sweeps[h]
		if s.unavailable {
			notRead(s.threads)
			d.countMisses(s.threads)
			continue
		}
		s.late = func() bool { return ended(sweepCtx) && run.Err() == nil }
		if err := d.sweepHost(sweepCtx, h, s, now); err != nil {
			errs = append(errs, err)
		}
		d.notePostponed(sweepCtx, h, s)
	}
	d.unknownHosts(sweepCtx, unknown)
	d.countPostponed(threads)
	d.rememberPushes(threads, now)

	ctx, cancel := context.WithTimeout(ctx, d.cfg.SweepTimeout)
	defer cancel()
	byNode := map[nodeKey]*thread{}
	for _, t := range threads {
		if !t.skipped && t.postponed == notPostponed {
			byNode[t.key] = t
		}
	}
	for _, b := range d.deps.Store.Bindings() {
		if t := byNode[boundNode(&b)]; t != nil {
			d.processBound(ctx, t, b, now)
		}
	}

	outcome := SweepOK
	for _, t := range threads {
		if t.skipped {
			continue
		}
		if t.host == nil && t.incomplete {
			outcome = worse(outcome, SweepPartial)
		}
		d.remember(t, now)
		d.noteReadability(t)
	}
	for _, h := range d.hosts {
		outcome = worse(outcome, sweeps[h].outcome())
	}
	d.recordSweep(now, outcome, sweeps, d.kindCounts(sweeps))
	d.noteSwept(outcome, threads)
	d.deps.Deliverer.Flush(ctx)
	d.keep()
	if !d.flushState(ctx, true) {
		d.unsaved(sweeps, threads)
	}
	d.writeMemories(ctx)
	if len(errs) > 0 {
		return fmt.Errorf("detecting bound threads: %w", errors.Join(errs...))
	}
	return nil
}

// hostSweeps returns an empty sweep of each host, each marked unavailable
// as the host stands now, copied out under d.mu.
func (d *Daemon) hostSweeps() map[*hostState]*hostSweep {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[*hostState]*hostSweep, len(d.hosts))
	for _, h := range d.hosts {
		out[h] = &hostSweep{unavailable: h.unavailable}
	}
	return out
}

// sweepHost makes the detection read of s's threads through h's reader,
// matching each detection to its thread by node id, and the content and CI
// reads that are due unless h's budget is below the floor, which an unmetered
// host never is judged against, each content read with the member lookups
// its facts need (readContent). The reads run under h's read context
// (readContext), after h is prepared (prepare); one that fails to prepare is
// not read, its threads count a miss, and its error is returned. A detection
// read that fails as a whole leaves every thread of h skipped, and is
// returned; one skipped or deferred as a whole postpones every thread.
func (d *Daemon) sweepHost(ctx context.Context, h *hostState, s *hostSweep, now time.Time) error {
	if len(s.threads) == 0 {
		return nil
	}
	if err := d.prepare(ctx, h); err != nil {
		notRead(s.threads)
		d.countMisses(s.threads)
		return err
	}
	ctx, cancel := d.readContext(ctx, s)
	defer cancel()
	ids := make([]string, len(s.threads))
	for i, t := range s.threads {
		ids[i] = t.key.node
	}
	dets, budget, err := h.Reader.Detect(ctx, ids)
	if err != nil {
		if p := s.postponement(err); p != notPostponed {
			s.detectPostponed = true
			for _, t := range s.threads {
				s.postpone(t, p)
			}
			return nil
		}
		for _, t := range s.threads {
			t.skipped = true
		}
		return err
	}
	s.detected, s.budget = true, budget
	d.deps.Deliverer.Swept(h.Name, now)

	s.reads = h.decl.Unmetered || budget.Remaining >= d.cfg.BudgetFloor
	if !s.reads {
		d.log.WarnContext(ctx, "github budget below the floor; no content or ci reads this sweep",
			slog.Int("remaining", budget.Remaining), slog.Int("floor", d.cfg.BudgetFloor), slog.String("host", h.Name))
	}
	byID := make(map[string]forge.Detection, len(dets))
	for i := range dets {
		id := dets[i].NodeID
		if _, seen := byID[id]; !seen && slices.Contains(ids, id) {
			byID[id] = dets[i]
		}
	}
	for _, t := range s.threads {
		det, ok := byID[t.key.node]
		if !ok {
			det = forge.Detection{NodeID: t.key.node, Err: errNotDetected}
		}
		d.detected(ctx, s, t, det, now)
	}
	if s.reads {
		// The CI read first: one batch serves every thread due, so the
		// threads read before the content reads are cut off are read in
		// full.
		d.readChecks(ctx, h, s, now)
		d.readContent(ctx, h, s, now)
		d.countMisses(s.threads)
	}
	return nil
}

// prepare runs h's Prepare, in a daemon of more than one host, within
// min(Config.AccountTimeout, Config.SweepTimeout / 4H), so all hosts'
// together take at most a quarter of the sweep. A Prepare that panics fails
// as boundary.Recover fails a provider's call.
func (d *Daemon) prepare(ctx context.Context, h *hostState) (err error) {
	if len(d.hosts) == 1 || h.prepare == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, min(d.cfg.AccountTimeout, d.cfg.SweepTimeout/time.Duration(4*len(d.hosts))))
	defer cancel()
	defer boundary.Recover(ctx, d.log, h.Name, "Prepare", &err)
	if err := h.prepare(ctx); err != nil {
		return fmt.Errorf("preparing the reads of %s: %w", h.Name, err)
	}
	return nil
}

// readContext returns the context every read of h in this sweep runs under,
// and sets s.cut. In a daemon of one host it is ctx, the sweep's own; with H
// hosts it ends Config.SweepTimeout / 2H from now, so all hosts' reads
// together take at most half the sweep and a slow host costs another none of
// its share.
func (d *Daemon) readContext(ctx context.Context, s *hostSweep) (context.Context, context.CancelFunc) {
	if len(d.hosts) == 1 {
		s.cut = func() bool { return false }
		return ctx, func() {}
	}
	rctx, cancel := context.WithTimeout(ctx, d.cfg.SweepTimeout/time.Duration(2*len(d.hosts)))
	s.cut = func() bool { return rctx.Err() != nil && !ended(ctx) }
	return rctx, cancel
}

// ended reports whether ctx has ended: it reports an error, or its deadline
// has passed, which a context made with a timeout reports only once its
// timer has fired.
func ended(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

// inReadOrder returns threads in the order a host's due reads take them:
// least recently read first by the first of lasts, ties broken by the next, a
// thread never read (zero) first and remaining ties in the order given, so
// the reads a sweep did not reach are the first the next one makes.
func (d *Daemon) inReadOrder(threads []*thread, lasts ...func(threadMemory) time.Time) []*thread {
	out := slices.Clone(threads)
	slices.SortStableFunc(out, func(a, b *thread) int {
		for _, last := range lasts {
			if c := last(d.memory[a.key]).Compare(last(d.memory[b.key])); c != 0 {
				return c
			}
		}
		return 0
	})
	return out
}

// notePostponed logs at debug the threads whose reads of h this sweep
// skipped or deferred, and warns, once a run, when a due read of h has been
// skipped Config.SkippedWarnAfter sweeps in a row.
func (d *Daemon) notePostponed(ctx context.Context, h *hostState, s *hostSweep) {
	host := digest.Reduce(h.Name, maxNameLen)
	if s.skipped+s.deferred > 0 {
		d.log.DebugContext(ctx, "reads skipped or deferred this sweep",
			slog.String("host", host), slog.Int("skipped", s.skipped), slog.Int("deferred", s.deferred))
	}
	if s.skipped == 0 {
		h.skipStreak = 0
		return
	}
	h.skipStreak++
	if h.skipStreak >= d.cfg.SkippedWarnAfter && d.warnOnce("skipped reads "+h.key) {
		attrs := []any{slog.String("host", host), slog.Int("skipped", s.skipped)}
		if h.pace == nil {
			// requests-per-minute does not apply to a host that is not paced.
			d.log.WarnContext(ctx, "reads were skipped when the sweep's time for the host ran out in 5 sweeps in a row; "+
				"bind fewer threads, raise sweep-timeout, or check that the host answers promptly", attrs...)
			return
		}
		d.log.WarnContext(ctx, "reads were skipped for the host's pace or its share of the sweep in 5 sweeps in a row; "+
			"raise its requests-per-minute, bind fewer threads, or check that it answers promptly", attrs...)
	}
}

// unknownHosts counts a miss for each of threads, whose hosts are not in the
// table, so that each is told unreadable once it is overdue, and logs each
// such host once.
func (d *Daemon) unknownHosts(ctx context.Context, threads []*thread) {
	notRead(threads)
	for _, t := range threads {
		if d.warnOnce("unknown host " + t.key.host) {
			d.log.WarnContext(ctx, "bound threads on a host that is not configured are not read",
				slog.String("host", digest.Reduce(t.key.host, maxNameLen)))
		}
	}
	d.countMisses(threads)
}

// notRead marks each of threads as not read this sweep, as when its
// detection batch failed, so it is diffed as unreadable once overdue.
func notRead(threads []*thread) {
	for _, t := range threads {
		t.det = forge.Detection{NodeID: t.key.node, Err: errNoRead}
		t.batchFailed = true
	}
}

// threads groups bs by host and node id, in the order each node first
// appears, so a thread with a subscriber and watchers is read once.
func (d *Daemon) threads(bs []registry.Binding) []*thread {
	var out []*thread
	byNode := map[nodeKey]*thread{}
	unconfigured := forge.Unconfigured()
	for i := range bs {
		b := &bs[i]
		k := boundNode(b)
		t := byNode[k]
		if t == nil {
			t = &thread{key: k, host: d.host(b.Thread.Host), decl: &unconfigured}
			if t.host != nil {
				t.decl = &t.host.decl
			}
			byNode[k] = t
			out = append(out, t)
		}
		t.bindings = append(t.bindings, *b)
	}
	return out
}

// detected takes t's detection, decides whether it is readable, and works out
// which reads are due from the daemon's memory and the bindings' records. A
// detection skipped or deferred postpones t.
func (d *Daemon) detected(ctx context.Context, s *hostSweep, t *thread, det forge.Detection, now time.Time) {
	t.det = det
	if det.Err != nil {
		if p := s.postponement(det.Err); p != notPostponed {
			s.postpone(t, p)
			return
		}
	}
	thread := slog.String("thread", d.threadName(t.bindings[0].Thread))
	if det.Err != nil {
		d.log.DebugContext(ctx, "detecting a thread", thread, slog.Any("error", det.Err))
	}
	switch {
	case errors.Is(det.Err, forge.ErrBatchFailed):
		d.log.WarnContext(ctx, "detection batch failed; thread skipped this sweep", thread, forge.Classify(det.Err).Attr())
		t.batchFailed = true
		return
	case det.Err != nil:
		d.log.WarnContext(ctx, "thread unreadable", thread, forge.Classify(det.Err).Attr())
		t.unreadBy(det.Err)
		return
	case !matchesBindings(det, t.bindings):
		d.log.WarnContext(ctx, "thread no longer matches its binding", thread)
		t.det.Err = errMoved
		t.unreadBy(errMoved)
		return
	}
	t.readable = true
	recs := records{green: true}
	for _, b := range t.bindings {
		rec, ok := d.deps.Store.Delivered(b.Session, b.Thread)
		recs.note(rec, ok, det, d.cfg)
	}
	t.baseline = recs.baseline
	m := d.memory[t.key]
	m.see(det, now)
	d.memory[t.key] = m
	t.contentDue = m.contentDue(det, t.baseline, t.decl.Reread, now)
	t.ciDue = m.ciDue(t.decl, det, recs, now, d.cfg)
}

// matchesBindings: det is still in the bound repository and, for a thread
// bound as the account's own, still the account's.
func matchesBindings(det forge.Detection, bs []registry.Binding) bool {
	for _, b := range bs {
		if b.RepoID != det.RepoID || b.Own && !det.ViewerIsAuthor {
			return false
		}
	}
	return true
}

// readContent makes the content reads due of s's threads not postponed, in
// read order (inReadOrder), each followed by the member lookups its facts need
// (lookUpMembers), so a thread whose content was read within the host's pace
// has its lookups within it too or is the one postponed; once a read of h
// was skipped, the rest are skipped unmade. Threads read equally recently
// are taken least recently looked up first.
func (d *Daemon) readContent(ctx context.Context, h *hostState, s *hostSweep, now time.Time) {
	var account string
	if h.decl.Lookup != nil {
		d.mu.Lock()
		account = h.account
		d.mu.Unlock()
	}
	order := d.inReadOrder(s.threads,
		func(m threadMemory) time.Time { return m.contentReadAt }, func(m threadMemory) time.Time { return m.membersAt })
	for _, t := range order {
		if !t.readable || !t.contentDue || t.postponed != notPostponed {
			continue
		}
		if s.ended {
			s.postpone(t, skippedRead)
			continue
		}
		c, err := h.Reader.Content(ctx, t.det, d.cfg.ContentWindow)
		if err != nil {
			if p := s.postponement(err); p != notPostponed {
				if p == skippedRead && cutShort(err) {
					// Tried and cut: the threads this sweep did not reach go
					// first next sweep, so one slow thread cannot hold them off.
					m := d.memory[t.key]
					m.contentReadAt = now
					d.memory[t.key] = m
				}
				s.postpone(t, p)
				continue
			}
			thread := slog.String("thread", d.threadName(t.bindings[0].Thread))
			d.log.DebugContext(ctx, "reading a thread's content", thread, slog.Any("error", err))
			d.log.WarnContext(ctx, "content read failed; thread skipped this sweep", thread, forge.Classify(err).Attr())
			t.unreadBy(err)
			continue
		}
		t.content = &c
		m := d.memory[t.key]
		m.contentReadAt = now
		d.memory[t.key] = m
		if h.decl.Lookup != nil {
			d.lookUpMembers(ctx, h, s, t, account, now)
		}
	}
	if s.notLookedUp > 0 {
		d.log.DebugContext(ctx, "member lookups not made; their threads are read again next sweep",
			slog.String("host", digest.Reduce(h.Name, maxNameLen)), slog.Int("threads", s.notLookedUp))
	}
}

// readChecks makes the sweep's one CI read of h, of the threads due one and
// not postponed, in read order (inReadOrder). A result for another head than the
// detection's counts as no read: the differ would discard it, and a
// baseline needs checks for the current head.
func (d *Daemon) readChecks(ctx context.Context, h *hostState, s *hostSweep, now time.Time) {
	var due []*thread
	for _, t := range d.inReadOrder(s.threads, func(m threadMemory) time.Time { return m.ciReadAt }) {
		if t.readable && t.ciDue && t.postponed == notPostponed {
			due = append(due, t)
		}
	}
	if len(due) == 0 {
		return
	}
	if s.ended {
		for _, t := range due {
			s.postpone(t, skippedRead)
		}
		return
	}
	ds := make([]forge.Detection, len(due))
	for i, t := range due {
		ds[i] = t.det
	}
	res, err := h.Reader.Checks(ctx, ds)
	if err != nil {
		if p := s.postponement(err); p != notPostponed {
			for _, t := range due {
				s.postpone(t, p)
			}
			return
		}
		d.log.DebugContext(ctx, "reading the threads' ci", slog.Int("threads", len(ds)), slog.Any("error", err))
		d.log.WarnContext(ctx, "ci read failed", slog.Int("threads", len(ds)), forge.Classify(err).Attr())
		return
	}
	for _, t := range due {
		hc, ok := res[t.key.node]
		if ok && hc.Err != nil {
			if p := s.postponement(hc.Err); p != notPostponed {
				s.postpone(t, p)
				continue
			}
		}
		if ok && hc.Err == nil {
			m := d.memory[t.key]
			m.ciReadAt = now
			d.memory[t.key] = m
		}
		switch {
		case !ok:
			d.log.WarnContext(ctx, "ci read returned nothing for thread",
				slog.String("thread", d.threadName(t.bindings[0].Thread)))
		case hc.Err != nil:
			thread := slog.String("thread", d.threadName(t.bindings[0].Thread))
			d.log.DebugContext(ctx, "reading a thread's ci", thread, slog.Any("error", hc.Err))
			d.log.WarnContext(ctx, "ci read failed for thread", thread, forge.Classify(hc.Err).Attr())
		case hc.HeadOID != t.det.HeadOID:
			d.log.InfoContext(ctx, "head moved between reads; ci read discarded",
				slog.String("thread", d.threadName(t.bindings[0].Thread)))
		default:
			if hc.Checks == nil {
				// The differ takes nil for no CI read; a head with no
				// checks is a read.
				hc.Checks = []forge.Check{}
			}
			t.checks = &hc
		}
	}
}

// countMisses counts, for each thread, the consecutive sweeps without a
// usable read: its detection batch failed, a due content read failed, or a
// binding's baseline lacks the content or CI read it needs. A usable read
// clears the count, and a thread whose reads were postponed leaves it as it
// is. It runs only for a host whose sweep makes its reads, and every sweep
// for a thread on a host not in the table, unavailable or not prepared.
func (d *Daemon) countMisses(threads []*thread) {
	for _, t := range threads {
		if t.postponed != notPostponed {
			continue
		}
		missed := t.batchFailed || t.readable && (t.contentDue && t.content == nil ||
			t.baseline && (t.content == nil || hasHead(t.decl, t.det) && t.checks == nil))
		if !missed && !t.readable {
			continue
		}
		m := d.memory[t.key]
		if missed {
			m.misses++
		} else {
			m.misses = 0
		}
		d.memory[t.key] = m
		t.overdue = m.misses >= d.cfg.UnreadableAfter
	}
}

// countPostponed counts, for each of threads, the consecutive sweeps whose
// reads of it were postponed; a sweep that read it, or failed to, ends the
// run. A thread postponed Config.SkippedUnreadableAfter sweeps in a row is
// diffed as unreadable, as one whose reads keep failing is, so its sessions
// learn that its state is stale.
func (d *Daemon) countPostponed(threads []*thread) {
	for _, t := range threads {
		if t.skipped {
			continue
		}
		m, ok := d.memory[t.key]
		switch {
		case t.postponed != notPostponed:
			m.postponed++
		case !ok || m.postponed == 0:
			continue
		default:
			m.postponed = 0
		}
		d.memory[t.key] = m
		if m.postponed >= d.cfg.SkippedUnreadableAfter {
			t.postponed, t.readable, t.overdue = notPostponed, false, true
			t.content, t.checks = nil, nil
			notRead([]*thread{t})
		}
	}
}

// rememberPushes records the push access every review in the sweep's content
// reads reported, under each host and path the thread's bindings hold it by,
// which are the names the policy judges each binding's facts by: after a
// rename two subscribers can hold one thread under two names. A postponed
// thread's content is not used.
func (d *Daemon) rememberPushes(threads []*thread, now time.Time) {
	type place struct{ host, path string }
	for _, t := range threads {
		if t.content == nil || t.postponed != notPostponed {
			continue
		}
		var places []place
		for i := range t.bindings {
			p := place{t.bindings[i].Thread.Host, t.bindings[i].Thread.Repo}
			if !slices.Contains(places, p) {
				places = append(places, p)
			}
		}
		for i := range t.content.Items {
			it := &t.content.Items[i]
			if it.Kind != forge.Review || !it.Actor.CanPushKnown {
				continue
			}
			for _, p := range places {
				d.deps.Policy.RememberPush(p.host, p.path, it.Actor.Login, it.Actor.CanPush, now)
			}
		}
	}
}

// processBound processes, under the binding lock, b's session's binding to
// b's node as it stands now, which a request may have changed since the
// sweep listed it. A binding a request removed is skipped, and its thread
// read again next sweep in case the change was a move to another session.
// The lock is held for one binding at a time, so a request waits for one
// binding, not the sweep.
func (d *Daemon) processBound(ctx context.Context, t *thread, b registry.Binding, now time.Time) {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	cur, ok := d.bindingTo(b.Session, boundNode(&b))
	if !ok {
		t.reread = true
		return
	}
	d.process(ctx, t, cur, now)
}

// process diffs one binding, fills its facts' actors from the thread's member
// lookups (fillFacts), has its facts decided and offered, and then stores its
// new record. A binding whose reads are missing is skipped and
// its record left alone, until the thread is overdue: then a missing content
// read, or a failed detection batch, is diffed as unreadable, and a baseline
// missing only its CI read is made without it. A thread diffed as
// unreadable leaves the sweep incomplete: it was not read.
func (d *Daemon) process(ctx context.Context, t *thread, b registry.Binding, now time.Time) {
	prev, ok := d.deps.Store.Delivered(b.Session, b.Thread)
	in := differ.Input{Decl: t.decl, Prev: prev, HavePrev: ok, Cur: t.det, Now: now}
	switch {
	case t.batchFailed:
		t.incomplete = true
		if !t.overdue {
			return
		}
	case t.readable:
		base := needsBaseline(prev, ok)
		noContent := t.contentDue && t.content == nil || base && t.content == nil
		noChecks := base && hasHead(t.decl, t.det) && t.checks == nil
		switch {
		case (noContent || noChecks) && !t.overdue:
			t.incomplete = true
			return
		case noContent:
			in.Cur.Err = errNoRead
			t.incomplete = true
		default:
			in.Content = t.content
			if t.checks != nil {
				in.Checks, in.ChecksHeadOID = t.checks.Checks, t.checks.HeadOID
				in.ChecksIncomplete = t.checks.Incomplete
			}
		}
	}
	if in.Cur.Err != nil {
		t.unreadBy(in.Cur.Err)
	}
	facts, next := differ.Diff(in, d.cfg.Grace, d.cfg.FewerChecksWait)
	fillFacts(t, facts)
	if len(facts) > 0 {
		// The deliverer and the budgets key facts by the binding's thread,
		// whatever the provider now calls it.
		for i := range facts {
			facts[i].Thread = b.Thread
		}
		dir := ""
		if reg, found := d.deps.Sessions.Get(b.Session); found {
			dir = reg.Cwd
		}
		decided := d.deps.Policy.DecideAll(ctx, facts, b, dir)
		if err := d.deps.Deliverer.Offer(ctx, b.Session, decided); err != nil {
			d.log.ErrorContext(ctx, "offering facts failed; record not advanced",
				slog.String("session", b.Session), slog.String("thread", d.threadName(b.Thread)), slog.Any("error", err))
			t.incomplete = true
			return
		}
		d.noteDecided(b, decided)
	}
	if ok && sameRecord(prev, next) {
		return
	}
	if err := d.deps.Store.SetDelivered(b.Session, b.Thread, next); err != nil {
		d.log.ErrorContext(ctx, "storing record failed",
			slog.String("session", b.Session), slog.String("thread", d.threadName(b.Thread)), slog.Any("error", err))
		t.incomplete = true
		return
	}
	t.stored = true
}

// remember commits what the sweep read of t to the daemon's memory, but only
// when every binding of t kept its result and none of its reads was
// postponed, so a skipped, deferred or failed binding is read again next
// sweep.
func (d *Daemon) remember(t *thread, now time.Time) {
	if !t.readable || t.incomplete || t.reread || t.postponed != notPostponed {
		return
	}
	m := d.memory[t.key]
	if t.content != nil {
		m.contentRead, m.updatedAt, m.fingerprint, m.contentAt = true, t.det.UpdatedAt, t.det.Fingerprint, now
	}
	if t.checks != nil {
		m.readChecks(t.decl, t.det, t.checks.Checks, now)
	}
	d.memory[t.key] = m
}

// recordSweep keeps the last sweep and each host's outcome and kinds for
// status. A host whose detection read did not succeed keeps the last budget
// it reported, and one that was unavailable keeps its outcome too, which is
// none until a sweep reads it. The sweep's budget is the legacy host's
// while it is available.
func (d *Daemon) recordSweep(at time.Time, outcome string, sweeps map[*hostState]*hostSweep,
	kinds map[*hostState][]KindStatus,
) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for h, s := range sweeps {
		h.kinds = kinds[h]
		if s.unavailable {
			continue
		}
		h.outcome, h.skipped = s.outcome(), s.skipped
		if s.detected {
			h.budget = s.budget
		}
	}
	st := SweepStatus{At: at, Outcome: outcome}
	if l := d.legacy(); l != nil && !l.unavailable {
		st.BudgetRemaining, st.BudgetResetAt = l.budget.Remaining, l.budget.ResetAt
	}
	d.sweep = st
}

// sameRecord reports whether a and b would be stored alike: an empty map or
// slice equals a missing one, and times compare by instant.
func sameRecord(a, b differ.Delivered) bool {
	return reflect.DeepEqual(normalRecord(a), normalRecord(b))
}

func normalRecord(d differ.Delivered) differ.Delivered {
	d = d.Clone()
	d.SeenItems = normalMap(d.SeenItems)
	for k, v := range d.SeenItems {
		d.SeenItems[k] = normalTime(v)
	}
	d.Totals = normalMap(d.Totals)
	d.ReviewStates = normalMap(d.ReviewStates)
	d.Labels = normalSlice(d.Labels)
	d.FailingChecks = normalSlice(d.FailingChecks)
	d.HeadChecks = normalSlice(d.HeadChecks)
	d.PrevHeadChecks = normalSlice(d.PrevHeadChecks)
	d.NewestItemAt = normalTime(d.NewestItemAt)
	d.GreenSince = normalTime(d.GreenSince)
	d.SettledSince = normalTime(d.SettledSince)
	return d
}

func normalMap[K comparable, V any](m map[K]V) map[K]V {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func normalSlice[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}

func normalTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Round(0)
}
