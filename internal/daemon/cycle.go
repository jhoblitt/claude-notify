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
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var (
	// errMoved stands in for a detection whose thread is no longer the one
	// bound: another repository, or an own thread the account no longer
	// authored. The differ reports it as unreadable.
	errMoved = errors.New("thread no longer matches its binding")
	// errDetectCount reports a detection read that did not answer for every
	// thread asked about.
	errDetectCount = errors.New("detections do not match the threads asked for")
	// errNoRead stands in for a thread that went Config.UnreadableAfter
	// sweeps without a usable read. The differ reports it as unreadable.
	errNoRead = errors.New("thread not read for too many sweeps")
)

// thread is one bound thread in one sweep, with what was read of it.
type thread struct {
	nodeID   string
	bindings []registry.Binding // as listed when the sweep began
	det      forge.Detection
	readable bool
	// batchFailed: the detection read of the thread's batch failed as a
	// whole, which says nothing about the thread itself.
	batchFailed bool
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

// Cycle is one sweep, preceded by an owner inference round when one is due
// (infer.go): it detects every bound thread, makes the content and
// CI reads that are due, diffs each binding against its observed record,
// has the policy decide the facts, offers them to the deliverer and then
// stores the new record, and finally flushes the deliverer. It fails only
// when the detection read failed as a whole; per-thread failures are logged.
// A sweep ends at Config.SweepTimeout whatever it is waiting on; the flush
// runs under ctx, with the deliverer's own deadlines, so a sweep that ran
// out of time still sends what waits.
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
	if len(threads) == 0 {
		d.recordSweep(SweepStatus{At: now, Outcome: SweepOK}, false)
		return nil
	}
	ids := make([]string, len(threads))
	for i, t := range threads {
		ids[i] = t.nodeID
	}
	dets, budget, err := d.deps.Forge.Detect(ctx, ids)
	if err == nil && len(dets) != len(ids) {
		err = fmt.Errorf("%w: asked for %d, got %d", errDetectCount, len(ids), len(dets))
	}
	if err != nil {
		d.recordSweep(SweepStatus{At: now, Outcome: SweepDetectFailed}, false)
		return fmt.Errorf("detecting bound threads: %w", err)
	}
	d.deps.Deliverer.Swept(now)

	reads := budget.Remaining >= d.cfg.BudgetFloor
	if !reads {
		d.log.WarnContext(ctx, "github budget below the floor; no content or ci reads this sweep",
			slog.Int("remaining", budget.Remaining), slog.Int("floor", d.cfg.BudgetFloor))
	}
	for i, t := range threads {
		d.detected(ctx, t, dets[i], now)
	}
	if reads {
		d.readContent(ctx, threads)
		d.readChecks(ctx, threads)
		d.countMisses(threads)
	}
	d.rememberPushes(threads, now)

	byNode := map[string]*thread{}
	for _, t := range threads {
		byNode[t.nodeID] = t
	}
	for _, b := range d.deps.Store.Bindings() {
		if t := byNode[b.NodeID]; t != nil {
			d.processBound(ctx, t, b, now)
		}
	}

	outcome := SweepOK
	for _, t := range threads {
		if t.incomplete {
			outcome = SweepPartial
		}
		d.remember(t, now)
	}
	if !reads {
		outcome = SweepBudgetFloor
	}
	d.recordSweep(SweepStatus{
		At: now, Outcome: outcome, BudgetRemaining: budget.Remaining, BudgetResetAt: budget.ResetAt,
	}, true)
	return nil
}

// threads groups bs by node id, in the order each node first appears, so a
// thread with an owner and watchers is read once.
func (d *Daemon) threads(bs []registry.Binding) []*thread {
	var out []*thread
	byNode := map[string]*thread{}
	for _, b := range bs {
		t := byNode[b.NodeID]
		if t == nil {
			t = &thread{nodeID: b.NodeID}
			byNode[b.NodeID] = t
			out = append(out, t)
		}
		t.bindings = append(t.bindings, b)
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
	m := d.memory[t.nodeID]
	m.see(det, now)
	d.memory[t.nodeID] = m
	t.contentDue = m.contentDue(det, t.baseline)
	t.ciDue = m.ciDue(det, recs, now, d.cfg)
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

func (d *Daemon) readContent(ctx context.Context, threads []*thread) {
	for _, t := range threads {
		if !t.readable || !t.contentDue {
			continue
		}
		c, err := d.deps.Forge.Content(ctx, t.det, d.cfg.ContentWindow)
		if err != nil {
			d.log.WarnContext(ctx, "content read failed; thread skipped this sweep",
				slog.String("thread", t.bindings[0].Thread.String()), slog.Any("error", err))
			continue
		}
		t.content = &c
	}
}

// readChecks makes the sweep's one CI read. A result for another head than
// the detection's counts as no read: the differ would discard it, and a
// baseline needs checks for the current head.
func (d *Daemon) readChecks(ctx context.Context, threads []*thread) {
	var ds []forge.Detection
	for _, t := range threads {
		if t.readable && t.ciDue {
			ds = append(ds, t.det)
		}
	}
	if len(ds) == 0 {
		return
	}
	res, err := d.deps.Forge.Checks(ctx, ds)
	if err != nil {
		d.log.WarnContext(ctx, "ci read failed", slog.Int("threads", len(ds)), slog.Any("error", err))
		return
	}
	for _, t := range threads {
		if !t.readable || !t.ciDue {
			continue
		}
		hc, ok := res[t.nodeID]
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
// clears the count. It runs only in a sweep that makes its reads.
func (d *Daemon) countMisses(threads []*thread) {
	for _, t := range threads {
		missed := t.batchFailed || t.readable && (t.contentDue && t.content == nil ||
			t.baseline && (t.content == nil || hasHead(t.det) && t.checks == nil))
		if !missed && !t.readable {
			continue
		}
		m := d.memory[t.nodeID]
		if missed {
			m.misses++
		} else {
			m.misses = 0
		}
		d.memory[t.nodeID] = m
		t.overdue = m.misses >= d.cfg.UnreadableAfter
	}
}

// rememberPushes records the push access every review in the sweep's content
// reads reported, under the repository as bound, which is the name the
// policy judges the thread's facts by.
func (d *Daemon) rememberPushes(threads []*thread, now time.Time) {
	for _, t := range threads {
		if t.content == nil {
			continue
		}
		for i := range t.content.Items {
			it := &t.content.Items[i]
			if it.Kind == forge.Review && it.Actor.CanPushKnown {
				d.deps.Policy.RememberPush(t.bindings[0].Thread.Repo, it.Actor.Login, it.Actor.CanPush, now)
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
	cur, ok := d.bindingTo(b.Session, b.NodeID)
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
	in := differ.Input{Prev: prev, HavePrev: ok, Cur: t.det, Now: now}
	switch {
	case t.batchFailed:
		t.incomplete = true
		if !t.overdue {
			return
		}
	case t.readable:
		base := needsBaseline(prev, ok)
		noContent := t.contentDue && t.content == nil || base && t.content == nil
		noChecks := base && hasHead(t.det) && t.checks == nil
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
		// whatever GitHub now calls it.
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
	m := d.memory[t.nodeID]
	if t.content != nil {
		m.contentRead, m.updatedAt = true, t.det.UpdatedAt
	}
	if t.checks != nil {
		m.readChecks(t.det, t.checks.Checks, now)
	}
	d.memory[t.nodeID] = m
}

// recordSweep keeps the last sweep for status; budget is false when the sweep
// made no detection read and the last budget seen still stands.
func (d *Daemon) recordSweep(s SweepStatus, budget bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !budget {
		s.BudgetRemaining, s.BudgetResetAt = d.sweep.BudgetRemaining, d.sweep.BudgetResetAt
	}
	d.sweep = s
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
