package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	// maxReadFailures is how many reads of a reference may fail in a row
	// before inference gives it up for the daemon's run.
	maxReadFailures = 5
	// maxRetryGap is the most rounds a failed reference waits for its next
	// read.
	maxRetryGap = 32
	// maxWarned bounds the problems inference remembers having logged; past
	// it, a new problem is logged at debug only.
	maxWarned = 10000
	// maxWarnedKey caps the length of a remembered problem's key.
	maxWarnedKey = 256

	readFailedMsg = "reading a created pull request failed; trying again later"
)

// inference is what the inference rounds carry from one round to the next
// through the daemon's run: the answers reached and the reads made.
// d.cycleMu guards it.
type inference struct {
	// round counts the rounds run.
	round int
	// settled holds the references inference has its answer for.
	settled map[refKey]bool
	// refused holds the references the created and committed rules refused
	// a session for a reason of that session's own, its opt-out or its own
	// binding: the session is not tried again for the reference, which
	// stays open to the others.
	refused map[pairKey]bool
	// retries holds the references whose last read failed.
	retries map[refKey]retry
	// reads counts the reads made for each winning session.
	reads map[string]int
	// atCap and atReadBound hold the sessions last found at their cap or
	// their read bound, so each is logged once.
	atCap, atReadBound map[string]bool
	// warned holds the problems already logged at warn.
	warned map[string]bool

	// backports holds the backports discovery has its answer for.
	backports map[refKey]bool
	// forkGaveUp holds the subjects the fork rule gave up after failed reads,
	// and forkJudged the sessions it has its answer for of each subject: a
	// subject is read again only for a session it has none for.
	forkGaveUp map[refKey]bool
	forkJudged map[pairKey]bool
	// searches counts the backport searches made on each host, by its key;
	// it picks each search's first group.
	searches map[string]int

	// touched holds what the committed rule remembers of each linked pull
	// request it has looked at, at most touchedCap.
	touched    map[refKey]touched
	touchedCap int
	// gitChecks counts the reflog checks of the round under way.
	gitChecks int
	// originals holds what was read of the originals of backports assigned
	// to the account that no session is subscribed to, at most originalsCap.
	originals    map[refKey]originalRead
	originalsCap int
}

// touched is a linked pull request the committed rule has looked at: the
// round it was last read in, and whether the rule has its answer.
type touched struct {
	read    int
	settled bool
	// resume is the last linking session a pass of reflog checks not yet
	// finished checked, when resuming is set; the pass goes on after it.
	resume   claimant
	resuming bool
}

func newInference() inference {
	return inference{
		settled:      map[refKey]bool{},
		refused:      map[pairKey]bool{},
		retries:      map[refKey]retry{},
		reads:        map[string]int{},
		atCap:        map[string]bool{},
		atReadBound:  map[string]bool{},
		warned:       map[string]bool{},
		backports:    map[refKey]bool{},
		forkGaveUp:   map[refKey]bool{},
		forkJudged:   map[pairKey]bool{},
		searches:     map[string]int{},
		touched:      map[refKey]touched{},
		touchedCap:   maxTouched,
		originals:    map[refKey]originalRead{},
		originalsCap: maxOriginals,
	}
}

// retry is a reference whose reads have failed fails times in a row, to be
// read again at round next.
type retry struct{ fails, next int }

// refKey is a transcript's reference as inference remembers it, host and
// repository case-folded as GitHub compares them, space, number and
// identifier exact.
type refKey struct {
	host, repo, space string
	number            int
	ident             string
}

func keyOf(r forge.ThreadRef) refKey {
	return refKey{strings.ToLower(r.Host), strings.ToLower(r.Repo), r.Space, r.Number, r.Ident}
}

// pairKey is a reference as inference remembers it, for one session.
type pairKey struct {
	key     refKey
	session string
}

// scope is whom an automatic path's answer about a thread holds for through
// the daemon's run.
type scope int

const (
	// scopeNone: nobody; the thread is judged again.
	scopeNone scope = iota
	// scopeSession: the session judged, whose own reason it is; the thread
	// stays open to every other session.
	scopeSession
	// scopeThread: every session; the thread is settled.
	scopeThread
)

func compareKeys(a, b refKey) int {
	return cmp.Or(strings.Compare(a.host, b.host), strings.Compare(a.repo, b.repo),
		strings.Compare(a.space, b.space), cmp.Compare(a.number, b.number), strings.Compare(a.ident, b.ident))
}

// claimant is a registered session that created or links a pull request.
type claimant struct {
	session      string
	registeredAt time.Time
}

// candidate is one pull request the transcripts name, with the registered
// sessions that created it or, for the committed rule, link it.
type candidate struct {
	key       refKey
	ref       forge.ThreadRef // as the first claimant's transcript spells it
	host      *hostState      // ref's host
	claimants []claimant
	retried   bool // an earlier read of it failed
	// lastRead is the round the committed rule read it in before this one.
	lastRead int
}

// moreRecent orders claimants by when they registered, the most recent
// last; the lowest id breaks a tie as the more recent.
func moreRecent(a, b claimant) int {
	return cmp.Or(a.registeredAt.Compare(b.registeredAt), strings.Compare(b.session, a.session))
}

// winner is the claimant that registered most recently.
func (c *candidate) winner() string {
	return slices.MaxFunc(c.claimants, moreRecent).session
}

// byRecency returns the claimants, the one that registered most recently
// first.
func (c *candidate) byRecency() []claimant {
	out := slices.Clone(c.claimants)
	slices.SortFunc(out, func(a, b claimant) int { return moreRecent(b, a) })
	return out
}

// inferIfDue runs an inference round when a lookup is wired and a round is
// due: a session first registered or started since the last one, none has
// run, or Config.InferEvery has passed. A round runs within
// Config.SweepTimeout. d.cycleMu must be held.
func (d *Daemon) inferIfDue(ctx context.Context) {
	if d.deps.Lookup == nil || d.cfg.InferOff || !d.takeInferDue() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.SweepTimeout)
	defer cancel()
	d.infer(ctx)
}

// takeInferDue reports whether a round is due and, if it is, starts it, so a
// registration during the round makes the next one due.
func (d *Daemon) takeInferDue() bool {
	now := d.deps.Clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.inferDue && !d.inferredAt.IsZero() && now.Sub(d.inferredAt) < d.cfg.InferEvery {
		return false
	}
	d.inferDue, d.inferredAt = false, now
	return true
}

// infer runs one round: it reads the transcripts, binds the pull requests
// the sessions created (inferCreated), then those the account committed to
// in a linking session's directory (inferCommitted), then the backports of
// the account's bound pull requests (inferBackports), then the subjects
// whose private forks hold bound pull requests (inferForks), each link
// through its own host. A round whose transcript read ran out of time still
// looks for backports and private forks. d.cycleMu must be held.
func (d *Daemon) infer(ctx context.Context) {
	d.inf.round++
	d.inf.gitChecks = 0
	rd := d.newRound()
	links, ok := d.readLinked(ctx)
	if ok {
		d.inferCreated(ctx, created(links), rd)
		if ctx.Err() != nil {
			return
		}
		d.inferCommitted(ctx, links, rd)
	}
	if ctx.Err() != nil {
		return
	}
	d.inferBackports(ctx, links, rd)
	if ctx.Err() != nil {
		return
	}
	d.inferForks(ctx, rd)
}

// inferRound counts the reads one round makes: in all, which created-subject
// and original reads are bounded by, and on each host, which that host's
// budget floor is judged against. It holds each host's account and
// availability as they stood when the round began, so a host that becomes
// available during a round is read from the next one.
type inferRound struct {
	reads int
	// forkReads counts the reads of the fork rule, which maxForkReads bounds.
	forkReads int
	byHost    map[*hostState]int
	accounts  map[*hostState]string
	down      map[*hostState]bool
}

// newRound starts a round's count of reads, with each host's account and
// availability copied out under d.mu.
func (d *Daemon) newRound() *inferRound {
	rd := &inferRound{
		byHost: map[*hostState]int{}, accounts: map[*hostState]string{}, down: map[*hostState]bool{},
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, h := range d.hosts {
		rd.accounts[h], rd.down[h] = h.account, h.unavailable
	}
	return rd
}

// read counts one read on h.
func (r *inferRound) read(h *hostState) {
	r.reads++
	r.byHost[h]++
}

// belowFloor returns h's budget as its last sweep found it, and reports
// whether, less the reads the round has made on h, it is known to be below
// the floor.
func (d *Daemon) belowFloor(h *hostState, rd *inferRound) (remaining int, below bool) {
	now := d.deps.Clock.Now()
	d.mu.Lock()
	b := h.budget
	d.mu.Unlock()
	return b.Remaining, now.Before(b.ResetAt) && b.Remaining-rd.byHost[h] < d.cfg.BudgetFloor
}

// created returns, by session, the references in links the session created.
func created(links map[string][]lookup.Reference) map[string][]forge.ThreadRef {
	out := map[string][]forge.ThreadRef{}
	for id, refs := range links {
		for _, r := range refs {
			if r.Created {
				out[id] = append(out[id], r.Ref)
			}
		}
	}
	return out
}

// inferCreated binds as subscriber each open pull request no session is
// subscribed to automatically that the account authored, to the registered
// session that created it, reading each through its host's reader, and
// counts its reads in rd. The round's reads go to the winning sessions in
// turn, one each per pass; a host found below its budget floor is read no
// more this round. Transcript text reaches a log line above debug only as a
// validated reference; the provider's error text not at all. d.cycleMu must
// be held.
func (d *Daemon) inferCreated(ctx context.Context, created map[string][]forge.ThreadRef, rd *inferRound) {
	bs := d.deps.Store.Bindings()
	queues := d.queues(ctx, created, rd.down, bs)
	if len(queues) == 0 {
		return
	}
	for active := slices.Sorted(maps.Keys(queues)); len(active) > 0; {
		var next []string
		for _, s := range active {
			c := d.nextCandidate(ctx, s, queues, bs)
			if c == nil {
				continue
			}
			if rd.reads >= d.cfg.MaxInferReads {
				d.log.DebugContext(ctx, "inference reads for this round spent")
				return
			}
			if remaining, below := d.belowFloor(c.host, rd); below {
				d.log.WarnContext(ctx, "github budget below the floor; no inference reads this round",
					slog.Int("remaining", remaining), slog.Int("floor", d.cfg.BudgetFloor), slog.String("host", c.host.Name))
				for id, q := range queues {
					queues[id] = slices.DeleteFunc(q, func(o *candidate) bool { return o.host == c.host })
				}
				next = append(next, s)
				continue
			}
			rd.read(c.host)
			d.inf.reads[s]++
			if det, ok := d.inferRead(ctx, c); ok && d.bindInferred(ctx, c, det) {
				bs = d.deps.Store.Bindings()
			}
			if ctx.Err() != nil {
				return
			}
			next = append(next, s)
		}
		active = next
	}
}

// readLinked reads the transcripts within Config.LookupTimeout and reports
// whether the round goes on: a read that ran out of time skips it, while
// one that read only some of them goes on with what it read.
func (d *Daemon) readLinked(ctx context.Context) (map[string][]lookup.Reference, bool) {
	lctx, cancel := context.WithTimeout(ctx, d.cfg.LookupTimeout)
	defer cancel()
	links, err := d.deps.Lookup.Linked(lctx)
	if err == nil {
		return links, true
	}
	d.log.DebugContext(ctx, "reading session transcripts", slog.Any("error", err))
	if lctx.Err() != nil {
		d.log.WarnContext(ctx, "reading session transcripts ran out of time; inference round skipped",
			slog.Duration("timeout", d.cfg.LookupTimeout))
		return nil, false
	}
	if d.warnOnce("transcripts") {
		d.log.WarnContext(ctx, "some session transcripts could not be read; binding from the rest")
	}
	return links, true
}

// queues returns, by winning session, the references the registered
// sessions created that are due a read and that their host's provider finds
// valid: those never read first, then those being retried, each in
// reference order. A session the reference refused, that opted out of it
// under the transcript's name or that boundByName finds bound to it is not
// among its claimants. A reference on a host in down is left for a later
// round, neither read nor counted. It logs how many invalid references,
// those on a host not in the table among them, the transcripts name.
func (d *Daemon) queues(ctx context.Context, created map[string][]forge.ThreadRef, down map[*hostState]bool,
	bs []registry.Binding,
) map[string][]*candidate {
	byKey := map[refKey]*candidate{}
	invalid, newInvalid := 0, 0
	for _, id := range slices.Sorted(maps.Keys(created)) {
		reg, ok := d.deps.Sessions.Get(id)
		if !ok {
			continue
		}
		for _, r := range created[id] {
			h := d.host(r.Host)
			if h == nil || !h.validRef(ctx, r) {
				invalid++
				if d.warnOnce(fmt.Sprintf("invalid %s %s", id, r)) {
					newInvalid++
				}
				continue
			}
			if down[h] {
				continue
			}
			k := keyOf(r)
			if d.inf.settled[k] || d.inf.refused[pairKey{k, id}] || d.optedOut(id, r) != scopeNone ||
				boundByName(bs, r, id) {
				continue
			}
			rt, retried := d.inf.retries[k]
			if retried && rt.next > d.inf.round {
				continue
			}
			c := byKey[k]
			if c == nil {
				c = &candidate{key: k, ref: r, host: h, retried: retried}
				byKey[k] = c
			}
			c.claimants = append(c.claimants, claimant{session: id, registeredAt: reg.RegisteredAt})
		}
	}
	if newInvalid > 0 {
		d.log.WarnContext(ctx, "invalid pull request references in session transcripts skipped", slog.Int("count", newInvalid))
	} else if invalid > 0 {
		d.log.DebugContext(ctx, "invalid pull request references in session transcripts skipped", slog.Int("count", invalid))
	}
	queues := map[string][]*candidate{}
	for _, c := range byKey {
		w := c.winner()
		queues[w] = append(queues[w], c)
	}
	for _, q := range queues {
		slices.SortFunc(q, func(a, b *candidate) int {
			if a.retried != b.retried {
				if b.retried {
					return -1
				}
				return 1
			}
			return compareKeys(a.key, b.key)
		})
	}
	return queues
}

// nextCandidate takes from session's queue the next reference to read, settling
// those autoBoundByName finds bound automatically on the way; nil when the
// queue is spent or the session is at its cap or its read bound, which
// empties it.
func (d *Daemon) nextCandidate(ctx context.Context, session string, queues map[string][]*candidate,
	bs []registry.Binding,
) *candidate {
	for len(queues[session]) > 0 {
		if d.atCap(ctx, bs, session) || d.atReadBound(ctx, session) {
			queues[session] = nil
			return nil
		}
		c := queues[session][0]
		queues[session] = queues[session][1:]
		if autoBoundByName(bs, c.ref) {
			d.settle(c.key)
			continue
		}
		return c
	}
	return nil
}

// settle records that inference has its answer for k.
func (d *Daemon) settle(k refKey) {
	d.inf.settled[k] = true
	delete(d.inf.retries, k)
}

// warnOnce reports whether the problem named key is to be logged at warn:
// the first time it is seen in the daemon's run, while fewer than maxWarned
// problems are remembered.
func (d *Daemon) warnOnce(key string) bool {
	key = key[:min(len(key), maxWarnedKey)]
	if d.inf.warned[key] || len(d.inf.warned) >= maxWarned {
		return false
	}
	d.inf.warned[key] = true
	return true
}

// automaticSubscriber reports whether b is a subscriber binding made without
// a command, which refuses every session an automatic binding of its thread.
// A watcher never is, whatever its origin.
func automaticSubscriber(b *registry.Binding) bool {
	return b.Role == registry.Subscriber && !b.Explicit()
}

// autoBound reports whether bs holds an automatic subscriber binding of
// node, by any session, under any name.
func autoBound(bs []registry.Binding, node nodeKey) bool {
	return slices.ContainsFunc(bs, func(b registry.Binding) bool {
		return automaticSubscriber(&b) && boundNode(&b) == node
	})
}

// boundTo reports whether session has a binding in bs, of either role, to
// node, under any name.
func boundTo(bs []registry.Binding, node nodeKey, session string) bool {
	return slices.ContainsFunc(bs, func(b registry.Binding) bool {
		return b.Session == session && boundNode(&b) == node
	})
}

// namedNodes returns the nodes the bindings in bs hold under the name t
// (forge.SameThread): what is known of t's node without a read.
func namedNodes(bs []registry.Binding, t forge.ThreadRef) []nodeKey {
	var out []nodeKey
	for i := range bs {
		if forge.SameThread(bs[i].Thread, t) {
			out = append(out, boundNode(&bs[i]))
		}
	}
	return out
}

// autoBoundByName reports whether bs holds an automatic subscriber binding,
// by any session and under any name, of a node some binding in bs holds
// under the name t.
func autoBoundByName(bs []registry.Binding, t forge.ThreadRef) bool {
	return slices.ContainsFunc(namedNodes(bs, t), func(k nodeKey) bool { return autoBound(bs, k) })
}

// boundByName reports whether session has a binding in bs, of either role
// and under any name, to a node some binding in bs holds under the name t.
func boundByName(bs []registry.Binding, t forge.ThreadRef, session string) bool {
	return slices.ContainsFunc(namedNodes(bs, t), func(k nodeKey) bool { return boundTo(bs, k, session) })
}

// atCap reports whether session holds Config.MaxInferredPerSession inferred
// subscriber bindings in bs, as automaticBindings counts them, logging it
// once each time the session reaches the cap. d.cycleMu must be held.
func (d *Daemon) atCap(ctx context.Context, bs []registry.Binding, session string) bool {
	if automaticBindings(bs, session) < d.cfg.MaxInferredPerSession {
		delete(d.inf.atCap, session)
		return false
	}
	if !d.inf.atCap[session] {
		d.inf.atCap[session] = true
		d.log.WarnContext(ctx, "session holds as many inferred bindings as allowed; inferring no more for it",
			slog.String("session", session), slog.Int("cap", d.cfg.MaxInferredPerSession))
		d.noteCap(session)
	}
	return true
}

// automaticBindings counts the subscriber bindings made for session in bs
// without a command, backports and those made from a private fork aside,
// binding at creation's included: what Config.MaxInferredPerSession caps.
func automaticBindings(bs []registry.Binding, session string) int {
	n := 0
	for _, b := range bs {
		if b.Session == session && automaticSubscriber(&b) && !b.IsBackport() && b.Origin != registry.OriginFork {
			n++
		}
	}
	return n
}

// atReadBound reports whether inference has made Config.MaxReadsPerSession
// reads for session in this run, logging it once. d.cycleMu must be held.
func (d *Daemon) atReadBound(ctx context.Context, session string) bool {
	if d.inf.reads[session] < d.cfg.MaxReadsPerSession {
		return false
	}
	if !d.inf.atReadBound[session] {
		d.inf.atReadBound[session] = true
		d.log.WarnContext(ctx, "session's pull requests took as many inference reads as allowed; "+
			"reading no more of them until the daemon restarts",
			slog.String("session", session), slog.Int("reads", d.cfg.MaxReadsPerSession))
	}
	return true
}

// inferRead reads c through its host's reader, as a binding command's
// reference is resolved, and reports whether it is an open subject of the
// kind its host's declaration marks a change that the account authored, on
// the reference's host and in its space. Any other answer settles c; a
// failed read is tried again after a gap that doubles with each failure in
// a row, and the maxReadFailures-th settles c.
func (d *Daemon) inferRead(ctx context.Context, c *candidate) (forge.Detection, bool) {
	rctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	defer cancel()
	det, err := c.host.Reader.Resolve(rctx, c.ref)
	thread := slog.String("thread", d.threadName(c.ref))
	if err != nil {
		d.log.DebugContext(ctx, "reading a created pull request", thread, slog.Any("error", err))
		if errors.Is(err, forge.ErrNotFound) {
			d.settle(c.key)
			return forge.Detection{}, false
		}
		d.readFailed(ctx, c, thread)
		return forge.Detection{}, false
	}
	delete(d.inf.retries, c.key)
	var reason string
	switch {
	case !strings.EqualFold(det.Ref.Host, c.ref.Host):
		reason = "another host"
	case det.Ref.Space != c.ref.Space:
		reason = "another space"
	case !changeKind(&c.host.decl, det.Kind):
		reason = "not a pull request"
	case !det.ViewerIsAuthor:
		reason = "not the account's"
	case !openState(&c.host.decl, det.State):
		reason = "not open"
	}
	if reason != "" {
		d.settle(c.key)
		d.log.DebugContext(ctx, "created pull request not inferred", thread, slog.String("reason", reason))
		return forge.Detection{}, false
	}
	return det, true
}

// readFailed counts a failed read of c and sets when it is read again.
func (d *Daemon) readFailed(ctx context.Context, c *candidate, thread slog.Attr) {
	fails, again := d.failRead(c.key)
	if !again {
		d.settle(c.key)
		d.log.WarnContext(ctx, "reading a created pull request failed too often; not tried again until the daemon restarts",
			thread, slog.Int("failures", fails))
		return
	}
	if d.warnOnce("read " + thread.Value.String()) {
		d.log.WarnContext(ctx, readFailedMsg, thread)
	} else {
		d.log.DebugContext(ctx, readFailedMsg, thread, slog.Int("failures", fails))
	}
}

// failRead counts a failed read of k, the fails-th in a row, and sets the
// round it is read again in, after a gap that doubles with each failure up
// to maxRetryGap; again is false at the maxReadFailures-th, which forgets
// the count, for the caller to settle k.
func (d *Daemon) failRead(k refKey) (fails int, again bool) {
	rt := d.inf.retries[k]
	rt.fails++
	if rt.fails >= maxReadFailures {
		delete(d.inf.retries, k)
		return rt.fails, false
	}
	rt.next = d.inf.round + min(1<<(rt.fails-1), maxRetryGap)
	d.inf.retries[k] = rt
	return rt.fails, true
}

// bindInferred binds det, under the binding lock and the provider's name, as
// a subscriber to the first of c's claimants, the most recent first, that
// claim and the store do not refuse, with the one read already made. A
// refusal that holds for the thread settles c; one that holds for a claimant
// alone is remembered for it, and c goes to the next claimant; a claimant at
// its cap ends the pass, since its pull request is offered to no other
// session. It reports whether it bound. d.cycleMu must be held.
func (d *Daemon) bindInferred(ctx context.Context, c *candidate, det forge.Detection) bool {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	for _, cl := range c.byRecency() {
		switch d.claim(bs, det, c.ref, cl.session) {
		case scopeThread:
			d.settle(c.key)
			return false
		case scopeSession:
			d.inf.refused[pairKey{c.key, cl.session}] = true
			continue
		}
		if d.atCap(ctx, bs, cl.session) {
			return false
		}
		attrs := []any{slog.String("session", cl.session), slog.String("thread", d.threadName(det.Ref))}
		b := registry.Binding{
			Thread:  det.Ref,
			NodeID:  det.NodeID,
			RepoID:  det.RepoID,
			Kind:    det.Kind,
			Own:     true,
			Session: cl.session,
			Role:    registry.Subscriber,
			Origin:  registry.OriginTranscript,
		}
		stored, holds := d.storeInferred(ctx, b, attrs)
		switch holds {
		case scopeThread:
			d.settle(c.key)
		case scopeSession:
			d.inf.refused[pairKey{c.key, cl.session}] = true
			continue
		}
		if stored {
			d.log.InfoContext(ctx, "session subscribed automatically",
				append(attrs, slog.String("origin", b.Origin.String()))...)
		}
		return stored
	}
	return false
}

// claim returns whom a refusal to bind session automatically, as a
// subscriber, to det holds for: the thread when a session is subscribed to
// it automatically; session alone when it has another binding to it; else
// whom optedOut finds an opt-out under the provider's name or ref, the
// transcript's, holds for; scopeNone when nothing refuses it. bs is the
// bindings under d.bindMu.
func (d *Daemon) claim(bs []registry.Binding, det forge.Detection, ref forge.ThreadRef, session string) scope {
	k := keyNode(det.Ref.Host, det.NodeID)
	switch {
	case autoBound(bs, k):
		return scopeThread
	case boundTo(bs, k, session):
		return scopeSession
	}
	return d.optedOut(session, det.Ref, ref)
}

// optedOut returns whom an opt-out recorded under any of names holds for:
// every session, when one of every session is; session alone, when only its
// own is; scopeNone when neither is.
func (d *Daemon) optedOut(session string, names ...forge.ThreadRef) scope {
	switch {
	case slices.ContainsFunc(names, func(t forge.ThreadRef) bool { return d.deps.Store.OptedOut("", t) }):
		return scopeThread
	case slices.ContainsFunc(names, func(t forge.ThreadRef) bool { return d.deps.Store.OptedOut(session, t) }):
		return scopeSession
	}
	return scopeNone
}

// storeInferred stores b, a binding an automatic path made, and logs every
// answer but success. It reports whether b took effect, and whom the answer
// holds for: the thread once b is stored; b's session alone when its opt-out
// refused b; nobody when the store failed to write it, which is tried again.
func (d *Daemon) storeInferred(ctx context.Context, b registry.Binding, attrs []any) (stored bool, holds scope) {
	defer func() { d.noteBound(stored, b) }()
	err := d.deps.Store.Bind(b)
	switch {
	case err == nil:
		return true, scopeThread
	case errors.Is(err, registry.ErrNotDurable):
		d.log.WarnContext(ctx, "inferred binding written but not synced", attrs...)
		return true, scopeThread
	case errors.Is(err, registry.ErrOptedOut):
		d.log.DebugContext(ctx, "inferred binding refused", append(attrs, slog.Any("error", err))...)
		return false, scopeSession
	}
	d.log.ErrorContext(ctx, "storing an inferred binding failed; trying again next round", attrs...)
	d.log.DebugContext(ctx, "storing an inferred binding", append(attrs, slog.Any("error", err))...)
	return false, scopeNone
}
