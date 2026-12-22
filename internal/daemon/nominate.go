package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	// MaxNominated is the most threads one nominate request may name.
	MaxNominated = 10
	// CreatedWithin is how long before its nomination was received a thread
	// may have been created and still be bound to the session that
	// nominated it.
	CreatedWithin = 10 * time.Minute

	// maxNominationQueue bounds the nominations waiting to be judged,
	// retries included, and maxWaitingPerSession those of one session.
	maxNominationQueue   = 100
	maxWaitingPerSession = 20
	// defaultNominatedReadsPerHour is Config.MaxNominatedReadsPerHour's
	// default.
	defaultNominatedReadsPerHour = 60
	// maxJudged bounds the nominated references remembered as judged; past
	// it, the oldest is forgotten.
	maxJudged = 10000
	// nominationRetryAfter is how long a nomination whose read failed, or
	// found no thread, waits for its one more read.
	nominationRetryAfter = 30 * time.Second
	// maxHoldWait bounds how long after it was received a nomination whose
	// read a 429's hold refused may wait for that hold to end.
	maxHoldWait = time.Hour
	// maxTranscriptPath and maxAgentID bound a nominate request's transcript
	// path and its agent's id and type.
	maxTranscriptPath = 4096
	maxAgentID        = 256
	// maxLoggedID caps an id a nominate request carries in a debug line.
	maxLoggedID = 128

	// notBoundReason is why a nominated thread is not bound when claim, or
	// notRead before any read, refuses it: an automatic subscriber binding,
	// the session's own binding, or an opt-out.
	notBoundReason = "bound automatically or opted out"
)

// NominateBody is the body of a nominate request: the threads a tool's
// output named, which only nominates them; the daemon binds one to the
// session only once it has judged it. Request.Session is the session id the
// hook was given; Transcript is its transcript path, which names the session
// when that id is not one the daemon knows. Agent and AgentType are the
// subagent the tool ran in, logged at debug only.
type NominateBody struct {
	Threads    []ThreadBody `json:"threads"`
	Agent      string       `json:"agent,omitzero"`
	AgentType  string       `json:"agent_type,omitzero"`
	Transcript string       `json:"transcript,omitzero"`
}

// valid reports whether b names 1 to MaxNominated threads, each with a host,
// a path, and a number or an identifier, and carries no field over its
// bound.
func (b NominateBody) valid() bool {
	if len(b.Threads) == 0 || len(b.Threads) > MaxNominated || len(b.Transcript) > maxTranscriptPath ||
		len(b.Agent) > maxAgentID || len(b.AgentType) > maxAgentID {
		return false
	}
	return !slices.ContainsFunc(b.Threads, func(t ThreadBody) bool {
		return t.Host == "" || t.Repo == "" || t.Number < 1 && t.Ident == ""
	})
}

// nomination is one nominated reference waiting to be judged.
type nomination struct {
	session string
	ref     forge.ThreadRef
	host    *hostState
	key     refKey
	// received is when the request that nominated it was answered.
	received time.Time
	// failed is set once its read has failed; due is when it is read again.
	failed bool
	due    time.Time
	// waited is set once it has waited for its host's hold to end.
	waited bool
}

// nominations are the references waiting to be judged and those judged. Its
// own lock guards it, so a request never waits on a judgement.
type nominations struct {
	mu sync.Mutex
	// queue is the nominations waiting, in arrival order; queued holds the
	// reference and session of each and of the one being judged.
	queue  []nomination
	queued map[pairKey]bool
	// waiting counts, by session, the nominations queue holds and the one
	// being judged.
	waiting map[string]int
	// judged holds the references judged, order the same, oldest first: for
	// every session under the empty session, and for one session, refused
	// for its own reason, under that session.
	judged    map[pairKey]bool
	order     []pairKey
	maxJudged int
	// reads holds, by session, when each read of the last hour was made.
	reads map[string][]time.Time
	// spent holds, by host, the reads made since the budget it holds was
	// observed.
	spent map[*hostState]spentReads
	// wake tells the worker a nomination arrived.
	wake chan struct{}
}

// spentReads is n reads made on a host since its budget was last seen to be
// budget.
type spentReads struct {
	budget forge.Budget
	n      int
}

func newNominations() *nominations {
	return &nominations{
		queued: map[pairKey]bool{}, waiting: map[string]int{}, judged: map[pairKey]bool{}, maxJudged: maxJudged,
		reads: map[string][]time.Time{}, spent: map[*hostState]spentReads{}, wake: make(chan struct{}, 1),
	}
}

// pair is n's reference for n's session.
func (n *nomination) pair() pairKey { return pairKey{n.key, n.session} }

// add queues n unless its reference is queued for its session, or judged
// for every session or for its session, and reports whether it was dropped
// for the queue's bound or its session's.
func (q *nominations) add(n nomination) (full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.queued[n.pair()] || q.judged[pairKey{key: n.key}] || q.judged[n.pair()] {
		return false
	}
	if len(q.queue) >= maxNominationQueue || q.waiting[n.session] >= maxWaitingPerSession {
		return true
	}
	q.queue = append(q.queue, n)
	q.queued[n.pair()] = true
	q.waiting[n.session]++
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return false
}

// next takes the first nomination due at now, first dropping each waiting
// one whose reference was judged, for every session or for its own, since
// it was queued. With none, wait is how long until the first retry is due,
// zero when none waits.
func (q *nominations) next(now time.Time) (n nomination, ok bool, wait time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.queue = slices.DeleteFunc(q.queue, func(m nomination) bool {
		if !q.judged[pairKey{key: m.key}] && !q.judged[m.pair()] {
			return false
		}
		q.done(&m)
		return true
	})
	for i := range q.queue {
		due := q.queue[i].due
		if !due.After(now) {
			n = q.queue[i]
			q.queue = slices.Delete(q.queue, i, i+1)
			return n, true, 0
		}
		if until := due.Sub(now); wait == 0 || until < wait {
			wait = until
		}
	}
	return nomination{}, false, wait
}

// settle remembers n's reference as judged for every session when whom is
// scopeThread, and for n's session alone when it is scopeSession.
func (q *nominations) settle(n *nomination, whom scope) {
	k := pairKey{key: n.key}
	if whom == scopeSession {
		k = n.pair()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done(n)
	q.remember(k)
}

// remember records k as judged, forgetting the oldest judged reference when
// the memory is full. q.mu must be held.
func (q *nominations) remember(k pairKey) {
	if q.judged[k] {
		return
	}
	if len(q.order) >= q.maxJudged {
		delete(q.judged, q.order[0])
		q.order = q.order[1:]
	}
	q.judged[k] = true
	q.order = append(q.order, k)
}

// drop forgets n without judging it, so a later nomination is queued.
func (q *nominations) drop(n *nomination) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done(n)
}

// done takes n out of what waits. q.mu must be held.
func (q *nominations) done(n *nomination) {
	delete(q.queued, n.pair())
	q.waiting[n.session]--
	if q.waiting[n.session] <= 0 {
		delete(q.waiting, n.session)
	}
}

// readsSpent reports whether session has made max reads in the hour before
// now, forgetting every session's reads made earlier.
func (q *nominations) readsSpent(session string, now time.Time, maxReads int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id, times := range q.reads {
		recent := slices.DeleteFunc(times, func(t time.Time) bool { return !t.After(now.Add(-time.Hour)) })
		if len(recent) == 0 {
			delete(q.reads, id)
		} else {
			q.reads[id] = recent
		}
	}
	return len(q.reads[session]) >= maxReads
}

// spentOn returns the reads made on h since its budget was last seen to be
// budget.
func (q *nominations) spentOn(h *hostState, budget forge.Budget) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if s := q.spent[h]; s.budget == budget {
		return s.n
	}
	return 0
}

// read counts a read for session on h, whose budget was last seen to be
// budget, at now.
func (q *nominations) read(session string, h *hostState, budget forge.Budget, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reads[session] = append(q.reads[session], now)
	s := q.spent[h]
	if s.budget != budget {
		s = spentReads{budget: budget}
	}
	s.n++
	q.spent[h] = s
}

// retry queues n again, due at due, its read marked failed.
func (q *nominations) retry(n nomination, due time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	n.failed, n.due = true, due
	q.queue = append(q.queue, n)
}

// holdOver queues n again, due at due, when its host's hold ends, and
// forgets the read the hold refused from session's reads.
func (q *nominations) holdOver(n nomination, due time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if times := q.reads[n.session]; len(times) > 0 {
		q.reads[n.session] = times[:len(times)-1]
	}
	n.waited, n.due = true, due
	q.queue = append(q.queue, n)
}

// nominate queues each thread body names on a host the table holds, in a
// number space that holds a change and that its provider finds valid, for
// the session the request is from, and answers at once: no forge is read
// here, and a reference in any other space, which could never be bound at
// its creation, is never read. A session the daemon does not know, under
// the request's id or the one its transcript path names, has nothing
// queued.
func (d *Daemon) nominate(ctx context.Context, r control.Request) control.Response {
	if d.cfg.InferOff {
		d.log.DebugContext(ctx, "binding at creation is off; nominated threads not judged")
		return reply(OutcomeOK, nil)
	}
	var body NominateBody
	if err := json.Unmarshal(r.Body, &body); err != nil || !body.valid() {
		return refuse(OutcomeBadBody)
	}
	if r.Session == "" && body.Transcript == "" {
		return refuse(OutcomeNoSession)
	}
	session, known := d.nominatingSession(r.Session, body.Transcript)
	d.log.DebugContext(ctx, "threads nominated",
		slog.String("session", digest.ReduceOrEmpty(r.Session, maxLoggedID)),
		slog.String("transcript_session", digest.ReduceOrEmpty(strings.Join(transcriptSessions(body.Transcript), ","), maxLoggedID)),
		slog.String("agent", digest.ReduceOrEmpty(body.Agent, maxLoggedID)),
		slog.String("agent_type", digest.ReduceOrEmpty(body.AgentType, maxLoggedID)),
		slog.Int("threads", len(body.Threads)))
	if !known {
		d.log.DebugContext(ctx, "threads nominated by a session the daemon does not know; none judged")
		return reply(OutcomeOK, nil)
	}
	if session != r.Session {
		d.log.DebugContext(ctx, "nominating session taken from the transcript path", slog.String("session", session))
	}
	invalid, dropped := 0, 0
	received := d.deps.Clock.Now()
	for _, t := range body.Threads {
		ref := t.ref(t.Host)
		h := d.host(t.Host)
		if h == nil || !h.decl.WellFormed(ref) || !h.decl.HoldsChange(ref.Space) || !h.validRef(ctx, ref) {
			invalid++
			continue
		}
		ref.Host = h.Name
		if d.noms.add(nomination{session: session, ref: ref, host: h, key: keyOf(ref), received: received}) {
			dropped++
		}
	}
	if invalid > 0 {
		d.log.DebugContext(ctx, "nominated threads not on a configured host or not valid there", slog.Int("count", invalid))
	}
	if dropped > 0 {
		d.log.DebugContext(ctx, "nominations waiting to be judged at their bound; dropped", slog.Int("count", dropped))
	}
	return reply(OutcomeOK, nil)
}

// nominatingSession returns the session a nomination is from: id when the
// directory knows it, else the first known one the transcript path names.
func (d *Daemon) nominatingSession(id, transcript string) (string, bool) {
	if id != "" {
		if _, ok := d.deps.Sessions.Get(id); ok {
			return id, true
		}
	}
	for _, c := range transcriptSessions(transcript) {
		if _, ok := d.deps.Sessions.Get(c); ok {
			return c, true
		}
	}
	return "", false
}

// transcriptSessions returns the session ids a transcript path names: for a
// subagent's transcript, <session>/subagents/<agent>.jsonl, the session
// whose directory holds it; then the transcript file's own name without its
// extension, which is a session's id for a session's own transcript.
func transcriptSessions(p string) []string {
	if p == "" {
		return nil
	}
	var out []string
	if dir := filepath.Dir(p); filepath.Base(dir) == "subagents" {
		out = append(out, filepath.Base(filepath.Dir(dir)))
	}
	out = append(out, strings.TrimSuffix(filepath.Base(p), ".jsonl"))
	return slices.DeleteFunc(out, func(s string) bool { return s == "" || s == "." || s == string(filepath.Separator) })
}

// judgeNominations judges the nominations as they arrive, one at a time,
// until ctx ends.
func (d *Daemon) judgeNominations(ctx context.Context) {
	for {
		var timer <-chan time.Time
		if wait := d.judgeDue(ctx); wait > 0 {
			timer = d.after(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.noms.wake:
		case <-timer:
		}
	}
}

// judgeDue judges every nomination due now and returns how long until the
// next retry is due, zero when none waits.
func (d *Daemon) judgeDue(ctx context.Context) time.Duration {
	for ctx.Err() == nil {
		n, ok, wait := d.noms.next(d.deps.Clock.Now())
		if !ok {
			return wait
		}
		d.judge(ctx, &n)
	}
	return 0
}

// judge reads n's thread through its host's reader, holding no lock of the
// daemon's, and binds it to n's session when the account created it within
// CreatedWithin before n was received and n was the first to name it of the
// sessions not refused it for their own reason. What needs no read is
// checked first, the cheapest first. A nomination that cannot be read now is
// dropped unjudged; one whose read a 429's hold refused may wait for the hold
// (waitForHold); an answer, and a second failed read, settles it, for n's
// session alone when the answer is its own.
func (d *Daemon) judge(ctx context.Context, n *nomination) {
	thread := slog.String("thread", d.threadName(n.ref))
	settles, reason := d.notRead(n)
	switch {
	case settles != scopeNone:
		d.noms.settle(n, settles)
		d.log.DebugContext(ctx, "nominated thread not bound", thread, slog.String("reason", reason))
		return
	case reason != "":
		d.noms.drop(n)
		d.log.DebugContext(ctx, "nominated thread not read", thread, slog.String("reason", reason))
		return
	}
	rctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	det, err := n.host.Reader.Resolve(rctx, n.ref)
	cancel()
	if err != nil {
		d.log.DebugContext(ctx, "reading a nominated thread", thread, slog.Any("error", err))
		if d.waitForHold(ctx, n, err) {
			d.log.DebugContext(ctx, "nominated thread waits for its host's hold", thread)
			return
		}
		d.readAgain(ctx, n, errors.Is(err, forge.ErrNotFound))
		return
	}
	if reason := d.notCreated(n, det); reason != "" {
		d.noms.settle(n, scopeThread)
		d.log.DebugContext(ctx, "nominated thread not bound", thread, slog.String("reason", reason))
		return
	}
	d.bindNominated(ctx, n, det)
}

// waitForHold queues n to be read when its host's hold ends, and reports
// whether it did: when err is the refusal of a host held back after a 429,
// the daemon is not stopping, n has not waited for a hold before, and the
// hold ends at most maxHoldWait after n was received. The refused read is
// not counted against the session's reads, and n is not marked failed.
func (d *Daemon) waitForHold(ctx context.Context, n *nomination, err error) bool {
	if n.waited || ctx.Err() != nil || n.host.pace == nil || !errors.Is(err, pace.ErrHeldBack) {
		return false
	}
	due := d.deps.Clock.Now()
	if until := n.host.pace.HeldUntil(); until.After(due) {
		due = until
	}
	if due.Sub(n.received) > maxHoldWait {
		return false
	}
	d.noms.holdOver(*n, due)
	return true
}

// readAgain queues n for one more read after its first failed or empty one,
// unless the daemon is stopping, and settles it after its second, or, when
// the second found no thread, drops it unjudged: a thread read just after
// its creation can be missing for a moment, and one named before it exists
// can be named again once it does.
func (d *Daemon) readAgain(ctx context.Context, n *nomination, notFound bool) {
	switch {
	case ctx.Err() != nil, n.failed && notFound:
		d.noms.drop(n)
	case n.failed:
		d.noms.settle(n, scopeThread)
	default:
		d.noms.retry(*n, d.deps.Clock.Now().Add(nominationRetryAfter))
	}
}

// notRead returns why n is not read now, "" when it is, and whom that settles
// it for: its session is no longer known; its host is unavailable; under the
// nominated name a session is subscribed to the thread automatically, which
// settles it, or n's session is bound to it, which settles it for that
// session, or it is opted out, which settles it for whom optedOut finds the
// opt-out holds; the session holds as many inferred subscriber bindings as
// allowed, or has made its nominated reads for the hour; or the host's
// budget, less the reads made since the last sweep observed it, is below the
// floor. A read it lets through is counted.
func (d *Daemon) notRead(n *nomination) (settles scope, reason string) {
	if _, ok := d.deps.Sessions.Get(n.session); !ok {
		return scopeNone, "session unknown"
	}
	now := d.deps.Clock.Now()
	d.mu.Lock()
	down, budget := n.host.unavailable, n.host.budget
	d.mu.Unlock()
	if down {
		return scopeNone, "host unavailable"
	}
	bs := d.deps.Store.Bindings()
	switch {
	case autoBoundByName(bs, n.ref):
		return scopeThread, notBoundReason
	case boundByName(bs, n.ref, n.session):
		return scopeSession, notBoundReason
	}
	if whom := d.optedOut(n.session, n.ref); whom != scopeNone {
		return whom, notBoundReason
	}
	switch {
	case automaticBindings(bs, n.session) >= d.cfg.MaxInferredPerSession:
		return scopeNone, "session at its cap"
	case d.noms.readsSpent(n.session, now, d.cfg.MaxNominatedReadsPerHour):
		return scopeNone, "session's reads this hour spent"
	case now.Before(budget.ResetAt) && budget.Remaining-d.noms.spentOn(n.host, budget) < d.cfg.BudgetFloor:
		return scopeNone, "budget below the floor"
	}
	d.noms.read(n.session, n.host, budget, now)
	return scopeNone, ""
}

// notCreated returns why det, n's thread as its host answered, was not
// created by the account within CreatedWithin before n was received, "" when
// it was: as inference judges a created pull request, and with a creation
// time known and recent. A creation time ahead of the daemon's clock passes
// by as much.
func (d *Daemon) notCreated(n *nomination, det forge.Detection) string {
	age := n.received.Sub(det.CreatedAt)
	switch {
	case !strings.EqualFold(det.Ref.Host, n.ref.Host):
		return "another host"
	case det.Ref.Space != n.ref.Space:
		return "another space"
	case !changeKind(&n.host.decl, det.Kind):
		return "not a pull request"
	case !det.ViewerIsAuthor:
		return "not the account's"
	case !openState(&n.host.decl, det.State):
		return "not open"
	case det.CreatedAt.IsZero():
		return "creation time unknown"
	case age > CreatedWithin || age < -CreatedWithin:
		return "not created recently"
	}
	return ""
}

// bindNominated binds n's session as a subscriber to det, under the binding
// lock, as inference binds a created pull request: unless claim or the store
// refuses it, which settles n for whom the refusal holds, or the session is
// at its cap. A binding in a path its host's provider reads as a subject's
// private fork makes the next inference round due, for the fork rule.
func (d *Daemon) bindNominated(ctx context.Context, n *nomination, det forge.Detection) {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	thread := slog.String("thread", d.threadName(det.Ref))
	if whom := d.claim(bs, det, n.ref, n.session); whom != scopeNone {
		d.noms.settle(n, whom)
		d.log.DebugContext(ctx, "nominated thread not bound", thread, slog.String("reason", notBoundReason))
		return
	}
	if automaticBindings(bs, n.session) >= d.cfg.MaxInferredPerSession {
		d.noms.drop(n)
		d.log.DebugContext(ctx, "nominated thread not bound", thread, slog.String("reason", "session at its cap"))
		return
	}
	attrs := []any{slog.String("session", n.session), thread}
	b := registry.Binding{
		Thread:  det.Ref,
		NodeID:  det.NodeID,
		RepoID:  det.RepoID,
		Kind:    det.Kind,
		Own:     true,
		Session: n.session,
		Role:    registry.Subscriber,
		Origin:  registry.OriginCreation,
	}
	stored, holds := d.storeInferred(ctx, b, attrs)
	if holds == scopeNone {
		d.readAgain(ctx, n, false)
		return
	}
	d.noms.settle(n, holds)
	if !stored {
		return
	}
	d.log.InfoContext(ctx, "session subscribed automatically",
		append(attrs, slog.String("origin", b.Origin.String()))...)
	if _, inFork := n.host.forkSubject(ctx, det.Ref.Repo); inFork {
		d.mu.Lock()
		d.inferDue = true
		d.mu.Unlock()
	}
}
