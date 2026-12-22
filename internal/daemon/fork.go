package daemon

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	// maxForkReads bounds the subjects the fork rule reads in a round, on
	// every host.
	maxForkReads = 5

	forkReadFailedMsg = "reading a subject a private fork names failed; trying again later"
	forkGaveUpMsg     = "reading a subject a private fork names failed too often; not tried again until the daemon restarts"
	forkNotBoundMsg   = "subject from a private fork not bound"
)

// forkCandidate is a subject that the paths of bound threads name as its
// private fork: its key and name as the provider read them from a path,
// and the sessions holding a subscriber binding to a change in such a path.
type forkCandidate struct {
	key      refKey
	subject  forge.ThreadRef
	sessions []string
}

// namesFork reports whether det names, as its private fork, the repository
// whose id is one of repoIDs: the proof that a thread bound in a path its
// provider reads as det's private fork is in that fork, which a path's name
// alone, anyone's to choose, is not.
func namesFork(det forge.Detection, repoIDs []string) bool {
	return det.ForkRepoID != "" && slices.Contains(repoIDs, det.ForkRepoID)
}

// inferForks binds, on each host whose provider knows a subject's private
// fork and which was available when the round began, in host order, each
// subject that private forks name to the sessions subscribed to a change in
// its fork (bindForks), once a read of the subject proves the fork is its
// own. It reads at most maxForkReads subjects in the round, each counted in
// rd, and none on a host below its budget floor; a read the provider put off
// is not counted and ends the round's reads on its host. d.cycleMu must be
// held.
func (d *Daemon) inferForks(ctx context.Context, rd *inferRound) {
	for _, h := range d.hosts {
		if ctx.Err() != nil {
			return
		}
		if h.forking() && !rd.down[h] {
			d.inferForksOn(ctx, h, rd)
		}
	}
}

// inferForksOn judges h's candidates in reference order. It passes over one
// given up for the daemon's run, one whose last read failed and is not yet
// due again, and one holding no session the rule lacks an answer for once
// refuseUnread has judged those it refuses without a read; any other it
// reads afresh, whatever an earlier read of it found.
func (d *Daemon) inferForksOn(ctx context.Context, h *hostState, rd *inferRound) {
	bs := d.deps.Store.Bindings()
	for _, c := range d.forkCandidates(ctx, h, bs) {
		if ctx.Err() != nil {
			return
		}
		if rt, retried := d.inf.retries[c.key]; d.inf.forkGaveUp[c.key] || retried && rt.next > d.inf.round {
			continue
		}
		d.refuseUnread(ctx, bs, c)
		if !slices.ContainsFunc(c.sessions, func(s string) bool { return !d.inf.forkJudged[pairKey{c.key, s}] }) {
			continue
		}
		if rd.forkReads >= maxForkReads {
			d.log.DebugContext(ctx, "private fork reads for this round spent")
			return
		}
		if remaining, below := d.belowFloor(h, rd); below {
			d.log.DebugContext(ctx, "github budget below the floor; no private fork reads this round",
				slog.Int("remaining", remaining), slog.Int("floor", d.cfg.BudgetFloor), slog.String("host", h.Name))
			return
		}
		det, ok, putOff := d.readForkSubject(ctx, h, c)
		if putOff {
			// The provider puts off every read of the host while it holds
			// them, and the answer that set the hold made its requests.
			return
		}
		rd.forkReads++
		rd.read(h)
		if ok {
			d.bindForks(ctx, h, c, det)
		}
	}
}

// forkSubjectOf returns the subject whose private fork h's provider reads
// b's path as, when b is a subscriber binding on h to a change; ok is false
// otherwise, and for a subject h's provider could not give.
func forkSubjectOf(ctx context.Context, h *hostState, b *registry.Binding) (forge.ThreadRef, bool) {
	if b.Role != registry.Subscriber || !changeKind(&h.decl, b.Kind) || !strings.EqualFold(b.Thread.Host, h.Name) {
		return forge.ThreadRef{}, false
	}
	subject, ok := h.forkSubject(ctx, b.Thread.Repo)
	if !ok || !h.decl.WellFormed(subject) || !h.validRef(ctx, subject) {
		return forge.ThreadRef{}, false
	}
	return subject, true
}

// forkCandidates returns, in reference order, the subjects the paths of
// h's subscriber bindings in bs to a change name as their private fork,
// each with the sessions holding such a binding, in bs's order.
func (d *Daemon) forkCandidates(ctx context.Context, h *hostState, bs []registry.Binding) []*forkCandidate {
	byKey := map[refKey]*forkCandidate{}
	for i := range bs {
		subject, ok := forkSubjectOf(ctx, h, &bs[i])
		if !ok {
			continue
		}
		k := keyOf(subject)
		c := byKey[k]
		if c == nil {
			c = &forkCandidate{key: k, subject: subject}
			byKey[k] = c
		}
		if !slices.Contains(c.sessions, bs[i].Session) {
			c.sessions = append(c.sessions, bs[i].Session)
		}
	}
	out := slices.Collect(maps.Values(byKey))
	slices.SortFunc(out, func(a, b *forkCandidate) int { return compareKeys(a.key, b.key) })
	return out
}

// readForkSubject reads c's subject through h's reader within
// Config.ResolveTimeout, and reports whether it is a subject of the kind
// forge.Advisory, in the space and under the identifier asked for, on its
// host, in a state h's declaration marks open, that names as its private
// fork the repository of one of the subscriber bindings in a path naming it.
// Any other answer, and a subject its host does not show, is the rule's
// answer for c's sessions; a failed read is tried again after a gap that
// doubles with each failure in a row, and at the maxReadFailures-th c is
// given up. A read the provider put off (forge.ErrDeferred) is neither: it
// reports putOff, counts no failure, and c is read again the next round.
// The provider's error text reaches only a debug line.
func (d *Daemon) readForkSubject(ctx context.Context, h *hostState, c *forkCandidate) (
	det forge.Detection, ok, putOff bool,
) {
	rctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	defer cancel()
	det, err := h.Reader.Resolve(rctx, c.subject)
	thread := slog.String("thread", d.threadName(c.subject))
	if err != nil {
		d.log.DebugContext(ctx, "reading a subject a private fork names", thread, slog.Any("error", err))
	}
	var reason string
	switch {
	case errors.Is(err, forge.ErrDeferred):
		d.log.DebugContext(ctx, "reading a subject a private fork names was put off; read again next round", thread)
		return forge.Detection{}, false, true
	case errors.Is(err, forge.ErrNotFound):
		reason = "it was not found"
	case err != nil:
		d.forkReadFailed(ctx, c.key, thread, err)
		return forge.Detection{}, false, false
	case det.Kind != forge.Advisory || det.Ref.Space != c.subject.Space || det.Ref.Ident != c.subject.Ident ||
		!strings.EqualFold(det.Ref.Host, c.subject.Host):
		reason = "it is not in the space the fork names"
	case !openState(&h.decl, det.State):
		reason = "it is not open"
	case !namesFork(det, d.forkRepoIDs(ctx, h, c.key)):
		reason = "it does not name the fork as its private fork"
	}
	delete(d.inf.retries, c.key)
	if reason != "" {
		d.judgeFork(c.key, c.sessions...)
		d.log.DebugContext(ctx, forkNotBoundMsg, thread, slog.String("reason", reason))
		return forge.Detection{}, false, false
	}
	return det, true, false
}

// forkRepoIDs returns the repository ids of h's subscriber bindings to a
// change whose path names the subject keyed k as its private fork.
func (d *Daemon) forkRepoIDs(ctx context.Context, h *hostState, k refKey) []string {
	var ids []string
	for _, b := range d.deps.Store.Bindings() {
		if subject, ok := forkSubjectOf(ctx, h, &b); ok && keyOf(subject) == k {
			ids = append(ids, b.RepoID)
		}
	}
	return ids
}

// forkReadFailed counts a failed read of the subject keyed k, warning of
// the first failure of each subject in the daemon's run by its name and
// its failure's reason, and gives it up for the run at the
// maxReadFailures-th, warning that it is given up, as a created pull
// request's read is.
func (d *Daemon) forkReadFailed(ctx context.Context, k refKey, thread slog.Attr, err error) {
	fails, again := d.failRead(k)
	switch {
	case !again:
		d.inf.forkGaveUp[k] = true
		d.log.WarnContext(ctx, forkGaveUpMsg, thread, slog.Int("failures", fails), forge.Classify(err).Attr())
	case d.warnOnce("fork read " + thread.Value.String()):
		d.log.WarnContext(ctx, forkReadFailedMsg, thread, forge.Classify(err).Attr())
	default:
		d.log.DebugContext(ctx, forkReadFailedMsg, thread, slog.Int("failures", fails))
	}
}

// judgeFork records that the fork rule has its answer for the subject keyed
// k for each of sessions.
func (d *Daemon) judgeFork(k refKey, sessions ...string) {
	for _, s := range sessions {
		d.inf.forkJudged[pairKey{k, s}] = true
	}
}

// refuseUnread records, without a read, the rule's answer for each session
// of c it has none for that forkLeftAlone refuses c's subject under the
// name c's path gives, judged by bs. d.cycleMu must be held.
func (d *Daemon) refuseUnread(ctx context.Context, bs []registry.Binding, c *forkCandidate) {
	named := func(b *registry.Binding) bool { return keyOf(b.Thread) == c.key }
	for _, session := range c.sessions {
		if d.inf.forkJudged[pairKey{c.key, session}] {
			continue
		}
		if _, reason := d.forkLeftAlone(bs, named, session, c.subject); reason != "" {
			d.judgeFork(c.key, session)
			d.log.DebugContext(ctx, forkNotBoundMsg, slog.String("session", session),
				slog.String("thread", d.threadName(c.subject)), slog.String("reason", reason))
		}
	}
}

// bindForks binds det, under the binding lock, as subscriber to every
// session of its set: those holding a subscriber binding to a change on h
// in a path that names c's subject as its private fork, in the repository
// det names as that fork, exited sessions included. It binds none while a
// session outside the set holds an automatic subscriber binding to det
// that does not record the private fork, and passes over a session for
// whom forkLeftAlone gives a reason; a session's own subscriber binding to
// det that records no basis gains the basis and keeps its origin and flags.
// What it does is the rule's answer for every session of c and of the set
// but one whose binding a store failed to write, which is tried again the
// next round. d.cycleMu must be held.
func (d *Daemon) bindForks(ctx context.Context, h *hostState, c *forkCandidate, det forge.Detection) {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	thread := slog.String("thread", d.threadName(det.Ref))
	node := keyNode(det.Ref.Host, det.NodeID)
	var set []string
	for i := range bs {
		b := &bs[i]
		if subject, ok := forkSubjectOf(ctx, h, b); ok && keyOf(subject) == c.key && b.RepoID == det.ForkRepoID &&
			!slices.Contains(set, b.Session) {
			set = append(set, b.Session)
		}
	}
	judged := slices.Concat(c.sessions, set)
	if slices.ContainsFunc(bs, func(b registry.Binding) bool {
		return boundNode(&b) == node && automaticSubscriber(&b) && b.Basis != registry.BasisFork &&
			!slices.Contains(set, b.Session)
	}) {
		d.judgeFork(c.key, judged...)
		d.log.DebugContext(ctx, forkNotBoundMsg, thread, slog.String("reason", boundToItMsg))
		return
	}
	onNode := func(b *registry.Binding) bool { return boundNode(b) == node }
	for _, session := range set {
		existing, reason := d.forkLeftAlone(bs, onNode, session, det.Ref, c.subject)
		if reason != "" {
			d.log.DebugContext(ctx, forkNotBoundMsg, slog.String("session", session), thread, slog.String("reason", reason))
			continue
		}
		attrs := []any{slog.String("session", session), thread}
		b := registry.Binding{
			Thread: det.Ref, NodeID: det.NodeID, RepoID: det.RepoID, Kind: det.Kind, Own: det.ViewerIsAuthor,
			Session: session, Role: registry.Subscriber, Origin: registry.OriginFork, Basis: registry.BasisFork,
		}
		if existing != nil {
			b = *existing
			b.Basis = registry.BasisFork
		}
		stored, holds := d.storeInferred(ctx, b, attrs)
		switch {
		case holds == scopeNone:
			judged = slices.DeleteFunc(judged, func(s string) bool { return s == session })
		case !stored:
		case existing != nil:
			d.log.InfoContext(ctx, "private fork recorded on the session's binding to the subject", attrs...)
		default:
			d.log.InfoContext(ctx, "subject bound to a session subscribed to a thread in its private fork",
				append(attrs, slog.String("origin", b.Origin.String()))...)
		}
	}
	d.judgeFork(c.key, judged...)
}

// forkLeftAlone returns, in fixed words, why the subject is not bound to
// session, given bs, in which on picks the bindings to it: the session has
// another binding to it, of either role, one recording the private fork
// included; or an opt-out of it under names holds for the session. "" when
// none holds. existing is the session's own subscriber binding to it that
// records no basis, which gains the private fork and is not refused for an
// opt-out.
func (d *Daemon) forkLeftAlone(bs []registry.Binding, on func(*registry.Binding) bool, session string,
	names ...forge.ThreadRef,
) (existing *registry.Binding, reason string) {
	for i := range bs {
		b := &bs[i]
		switch {
		case !on(b) || b.Session != session:
		case b.Role == registry.Subscriber && b.Basis == "":
			existing = b
		default:
			return nil, boundToItMsg
		}
	}
	if existing == nil && d.optedOut(session, names...) != scopeNone {
		return nil, "it was unsubscribed"
	}
	return existing, ""
}
