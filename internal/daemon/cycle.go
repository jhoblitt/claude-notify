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
	// overdue: the thread has gone Config.UnreadableAfter sweeps, this one
	// included, without a usable read.
	overdue bool

	baseline          bool // some binding needs a baseline
	contentDue, ciDue bool
	content           *forge.Content
	checks            *forge.HeadChecks // a CI read for det's head; nil when none

	// incomplete is set when a binding was skipped or its result was not
	// kept, so the reads are made again next sweep.
	incomplete bool
	// reread is set when a binding the sweep listed was gone by its turn:
	// nothing failed, but the reads are made again next sweep.
	reread bool
}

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
}

// outcome is the host's sweep outcome.
func (s *hostSweep) outcome() string {
	switch {
	case len(s.threads) == 0:
		return SweepOK
	case s.unavailable:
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

// Cycle is one sweep, preceded by an owner inference round when one is due
// (infer.go): it detects every bound thread through its host's reader,
// makes the content and CI reads that are due, diffs each binding against
// its observed record, has the policy decide the facts, offers them to the
// deliverer and then stores the new record, and finally flushes the
// deliverer. It fails when a host's detection read failed as a whole, that
// host's threads left alone and every other host's read; per-thread
// failures are logged. A sweep ends at Config.SweepTimeout whatever it is
// waiting on; the flush runs under ctx, with the deliverer's own deadlines,
// so a sweep that ran out of time still sends what waits.
func (d *Daemon) Cycle(ctx context.Context) error {
	d.cycleMu.Lock()
	defer d.cycleMu.Unlock()
	d.inferIfDue(ctx)
	sweepCtx, cancel := context.WithTimeout(ctx, d.cfg.SweepTimeout)
	err := d.sweepAll(sweepCtx)
	cancel()
	d.deps.Deliverer.Flush(ctx)
	return err
}

// sweepAll is Cycle up to the flush.
func (d *Daemon) sweepAll(ctx context.Context) error {
	now := d.deps.Clock.Now()
	d.deps.Policy.Expire(now)
	d.retryMoves(ctx)

	threads := d.threads(d.deps.Store.Bindings())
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
	for _, h := range d.hosts {
		if sweeps[h].unavailable {
			notRead(sweeps[h].threads)
			d.countMisses(sweeps[h].threads)
			continue
		}
		if err := d.sweepHost(ctx, h, sweeps[h], now); err != nil {
			errs = append(errs, err)
		}
	}
	d.unknownHosts(ctx, unknown)
	d.rememberPushes(threads, now)

	byNode := map[nodeKey]*thread{}
	for _, t := range threads {
		if !t.skipped {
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
	}
	for _, h := range d.hosts {
		outcome = worse(outcome, sweeps[h].outcome())
	}
	d.recordSweep(now, outcome, sweeps)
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
// reads that are due unless h's budget is below the floor. A detection read
// that fails as a whole leaves every thread of h skipped, and is returned.
func (d *Daemon) sweepHost(ctx context.Context, h *hostState, s *hostSweep, now time.Time) error {
	if len(s.threads) == 0 {
		return nil
	}
	ids := make([]string, len(s.threads))
	for i, t := range s.threads {
		ids[i] = t.key.node
	}
	dets, budget, err := h.Reader.Detect(ctx, ids)
	if err != nil {
		for _, t := range s.threads {
			t.skipped = true
		}
		return err
	}
	s.detected, s.budget = true, budget
	d.deps.Deliverer.Swept(h.Name, now)

	s.reads = budget.Remaining >= d.cfg.BudgetFloor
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
		d.detected(ctx, t, det, now)
	}
	if s.reads {
		d.readContent(ctx, h, s.threads)
		d.readChecks(ctx, h, s.threads)
		d.countMisses(s.threads)
	}
	return nil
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
// appears, so a thread with an owner and watchers is read once.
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
// which reads are due from the daemon's memory and the bindings' records.
func (d *Daemon) detected(ctx context.Context, t *thread, det forge.Detection, now time.Time) {
	t.det = det
	switch {
	case errors.Is(det.Err, forge.ErrBatchFailed):
		d.log.WarnContext(ctx, "detection batch failed; thread skipped this sweep",
			slog.String("thread", t.bindings[0].Thread.String()), slog.Any("error", det.Err))
		t.batchFailed = true
		return
	case det.Err != nil:
		d.log.WarnContext(ctx, "thread unreadable",
			slog.String("thread", t.bindings[0].Thread.String()), slog.Any("error", det.Err))
		return
	case !matchesBindings(det, t.bindings):
		d.log.WarnContext(ctx, "thread no longer matches its binding",
			slog.String("thread", t.bindings[0].Thread.String()))
		t.det.Err = errMoved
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
	t.contentDue = m.contentDue(det, t.baseline)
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

func (d *Daemon) readContent(ctx context.Context, h *hostState, threads []*thread) {
	for _, t := range threads {
		if !t.readable || !t.contentDue {
			continue
		}
		c, err := h.Reader.Content(ctx, t.det, d.cfg.ContentWindow)
		if err != nil {
			d.log.WarnContext(ctx, "content read failed; thread skipped this sweep",
				slog.String("thread", t.bindings[0].Thread.String()), slog.Any("error", err))
			continue
		}
		t.content = &c
	}
}

// readChecks makes the sweep's one CI read of h. A result for another head
// than the detection's counts as no read: the differ would discard it, and
// a baseline needs checks for the current head.
func (d *Daemon) readChecks(ctx context.Context, h *hostState, threads []*thread) {
	var ds []forge.Detection
	for _, t := range threads {
		if t.readable && t.ciDue {
			ds = append(ds, t.det)
		}
	}
	if len(ds) == 0 {
		return
	}
	res, err := h.Reader.Checks(ctx, ds)
	if err != nil {
		d.log.WarnContext(ctx, "ci read failed", slog.Int("threads", len(ds)), slog.Any("error", err))
		return
	}
	for _, t := range threads {
		if !t.readable || !t.ciDue {
			continue
		}
		hc, ok := res[t.key.node]
		switch {
		case !ok:
			d.log.WarnContext(ctx, "ci read returned nothing for thread",
				slog.String("thread", t.bindings[0].Thread.String()))
		case hc.Err != nil:
			d.log.WarnContext(ctx, "ci read failed for thread",
				slog.String("thread", t.bindings[0].Thread.String()), slog.Any("error", hc.Err))
		case hc.HeadOID != t.det.HeadOID:
			d.log.InfoContext(ctx, "head moved between reads; ci read discarded",
				slog.String("thread", t.bindings[0].Thread.String()))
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
// clears the count. It runs only for a host whose sweep makes its reads,
// and every sweep for a thread on a host not in the table or unavailable.
func (d *Daemon) countMisses(threads []*thread) {
	for _, t := range threads {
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

// rememberPushes records the push access every review in the sweep's content
// reads reported, under the host and path as bound, which are the names the
// policy judges the thread's facts by.
func (d *Daemon) rememberPushes(threads []*thread, now time.Time) {
	for _, t := range threads {
		if t.content == nil {
			continue
		}
		for i := range t.content.Items {
			it := &t.content.Items[i]
			if it.Kind == forge.Review && it.Actor.CanPushKnown {
				bound := t.bindings[0].Thread
				d.deps.Policy.RememberPush(bound.Host, bound.Repo, it.Actor.Login, it.Actor.CanPush, now)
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

// process diffs one binding, has its facts decided and offered, and then
// stores its new record. A binding whose reads are missing is skipped and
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
	facts, next := differ.Diff(in, d.cfg.Grace, d.cfg.FewerChecksWait)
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
				slog.String("session", b.Session), slog.String("thread", b.Thread.String()), slog.Any("error", err))
			t.incomplete = true
			return
		}
	}
	if ok && sameRecord(prev, next) {
		return
	}
	err := d.deps.Store.SetDelivered(b.Session, b.Thread, next)
	switch {
	case err == nil:
	case errors.Is(err, registry.ErrNotDurable):
		d.log.WarnContext(ctx, "record written but not synced",
			slog.String("session", b.Session), slog.String("thread", b.Thread.String()), slog.Any("error", err))
	default:
		d.log.ErrorContext(ctx, "storing record failed",
			slog.String("session", b.Session), slog.String("thread", b.Thread.String()), slog.Any("error", err))
		t.incomplete = true
	}
}

// remember commits what the sweep read of t to the daemon's memory, but only
// when every binding of t kept its result, so a skipped or failed binding is
// read again next sweep.
func (d *Daemon) remember(t *thread, now time.Time) {
	if !t.readable || t.incomplete || t.reread {
		return
	}
	m := d.memory[t.key]
	if t.content != nil {
		m.contentRead, m.updatedAt = true, t.det.UpdatedAt
	}
	if t.checks != nil {
		m.readChecks(t.decl, t.det, t.checks.Checks, now)
	}
	d.memory[t.key] = m
}

// recordSweep keeps the last sweep and each host's outcome for status. A
// host whose detection read did not succeed keeps the last budget it
// reported, and one that was unavailable keeps its outcome too, which is
// none until a sweep reads it. The sweep's budget is the legacy host's
// while it is available.
func (d *Daemon) recordSweep(at time.Time, outcome string, sweeps map[*hostState]*hostSweep) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for h, s := range sweeps {
		if s.unavailable {
			continue
		}
		h.outcome = s.outcome()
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
