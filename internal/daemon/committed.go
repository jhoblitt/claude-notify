package daemon

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	// maxCommitRequests bounds the requests one round makes on each host to
	// read linked pull requests' commits, each of up to the host's declared
	// batch.
	maxCommitRequests = 2
	// maxGitChecks bounds the reflog checks one round makes, each within the
	// checker's own timeout, so a slow directory cannot hold a round for
	// long.
	maxGitChecks = 10
	// maxChecksPerCandidate bounds the reflog checks one pull request is
	// given in a round, so one linked by many sessions cannot take the
	// round's every check.
	maxChecksPerCandidate = 3
	// maxTouched bounds the linked pull requests the committed rule
	// remembers in the daemon's run.
	maxTouched = 10000

	commitReadFailedMsg = "reading the account's commits on linked pull requests failed; trying again next round"
)

// inferCommitted binds as subscriber each open pull request the account did not
// open but committed to, in the working directory of a registered session
// whose transcript links it, to that session, the one that registered most
// recently when several qualify, counting its reads in rd. Each host whose
// declaration has commit reports, which was available when the round began
// and which has an account is read on its own, in host order, through its
// reader and with its account. It reads the host's linked pull requests no
// session is subscribed to automatically in batches of the host's declared
// size, at most maxCommitRequests a round and none below the host's budget
// floor, those read longest ago first, so a pull request still open and not
// bound automatically is read again on a later round: a session links a
// pull request before it pushes to it. Commit ids and logins reach no log
// line; a pull request is named only by its reduced thread name. d.cycleMu
// must be held.
func (d *Daemon) inferCommitted(ctx context.Context, links map[string][]lookup.Reference, rd *inferRound) {
	if d.deps.Reflog == nil {
		return
	}
	for _, h := range d.hosts {
		if h.decl.Commits == nil || rd.down[h] || rd.accounts[h] == "" {
			continue
		}
		if !d.inferCommittedOn(ctx, h, links, rd) {
			return
		}
	}
}

// inferCommittedOn is inferCommitted on h; it reports false once ctx has
// ended.
func (d *Daemon) inferCommittedOn(ctx context.Context, h *hostState, links map[string][]lookup.Reference,
	rd *inferRound,
) bool {
	cands := d.linkedCandidates(ctx, h, links)
	size := h.decl.Commits.Batch
	cands = cands[:min(len(cands), maxCommitRequests*size)]
	for batch := range slices.Chunk(cands, size) {
		if ctx.Err() != nil {
			return false
		}
		if remaining, below := d.belowFloor(h, rd); below {
			d.log.DebugContext(ctx, "github budget below the floor; no commit reads this round",
				slog.Int("remaining", remaining), slog.Int("floor", d.cfg.BudgetFloor), slog.String("host", h.Name))
			return true
		}
		rd.read(h)
		d.readCommits(ctx, h, rd.accounts[h], batch)
	}
	return ctx.Err() == nil
}

// linkedCandidates returns the subjects on h, valid by its provider, that
// the registered sessions' transcripts link and the committed rule has no
// answer for, with the sessions that link them, those read longest ago
// first. A session refused the subject for its own reason, that opted out of
// it under the transcript's name or that boundByName finds bound to it is not
// among its sessions. One autoBoundByName finds bound automatically is
// settled on the way. Once the rule remembers maxTouched subjects, on every
// host together, one it has not seen is left out until the daemon restarts.
func (d *Daemon) linkedCandidates(ctx context.Context, h *hostState, links map[string][]lookup.Reference) []*candidate {
	bs := d.deps.Store.Bindings()
	byKey := map[refKey]*candidate{}
	fresh, full := 0, false
	for _, id := range slices.Sorted(maps.Keys(links)) {
		reg, ok := d.deps.Sessions.Get(id)
		if !ok {
			continue
		}
		for _, l := range links[id] {
			r := l.Ref
			k := keyOf(r)
			if !strings.EqualFold(r.Host, h.Name) || !h.validRef(ctx, r) || d.inf.touched[k].settled ||
				d.inf.refused[pairKey{k, id}] || d.optedOut(id, r) != scopeNone || boundByName(bs, r, id) {
				continue
			}
			c := byKey[k]
			if c == nil {
				if _, seen := d.inf.touched[k]; !seen {
					if len(d.inf.touched)+fresh >= d.inf.touchedCap {
						full = true
						continue
					}
					fresh++
				}
				if autoBoundByName(bs, r) {
					d.settleTouched(k)
					continue
				}
				c = &candidate{key: k, ref: r, host: h}
				byKey[k] = c
			}
			if !slices.ContainsFunc(c.claimants, func(cl claimant) bool { return cl.session == id }) {
				c.claimants = append(c.claimants, claimant{session: id, registeredAt: reg.RegisteredAt})
			}
		}
	}
	if full && d.warnOnce("touched full "+h.key) {
		d.log.WarnContext(ctx, "the committed rule remembers as many linked pull requests as allowed; "+
			"new ones are not looked at until the daemon restarts", slog.Int("remembered", d.inf.touchedCap))
	}
	cands := slices.Collect(maps.Values(byKey))
	slices.SortFunc(cands, func(a, b *candidate) int {
		return cmp.Or(cmp.Compare(d.inf.touched[a.key].read, d.inf.touched[b.key].read), compareKeys(a.key, b.key))
	})
	return cands
}

// readCommits reads one batch's commits through h's reader, with h's
// account, within Config.ResolveTimeout, and judges each pull request in
// it. A request that fails leaves the batch to a later round.
func (d *Daemon) readCommits(ctx context.Context, h *hostState, account string, batch []*candidate) {
	refs := make([]forge.ThreadRef, len(batch))
	for i, c := range batch {
		refs[i] = c.ref
		t := d.inf.touched[c.key]
		c.lastRead, t.read = t.read, d.inf.round
		d.inf.touched[c.key] = t
	}
	rctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	defer cancel()
	res, err := h.Reader.CommitsBy(rctx, refs, account)
	if err == nil && len(res) != len(batch) {
		err = forge.ErrMalformed
	}
	if err != nil {
		d.log.DebugContext(ctx, "reading commits of linked pull requests", slog.Any("error", err))
		if d.warnOnce("commit read failed " + h.key) {
			d.log.WarnContext(ctx, commitReadFailedMsg, slog.Int("pull_requests", len(batch)))
		} else {
			d.log.DebugContext(ctx, commitReadFailedMsg, slog.Int("pull_requests", len(batch)))
		}
		return
	}
	for i := range res {
		if ctx.Err() != nil {
			return
		}
		d.judgeCommits(ctx, batch[i], &res[i])
	}
}

// judgeCommits settles c when the provider's answer rules it out for good:
// not shown, not of the kind its host's declaration marks a change, on
// another host or in another space, opened by the account, or not open.
// Otherwise, when the account committed to it, it binds c to the most
// recently registered of its linking sessions whose working directory's
// reflog shows one of those commits made there; with none, c is left to be
// read again. An automatic subscriber binding of it, under any name,
// settles c before any reflog check. A session bound to it under any name,
// or that opted out of it under the provider's name, is passed over, its
// directory unchecked, and so is one bindCommitted refuses alone; an opt-out
// of every session settles c. The sessions are checked in
// a pass, most recently registered first, at most maxChecksPerCandidate a
// round and maxGitChecks in all; a pass cut short resumes the next round
// after the last session it checked, with c keeping its place in line, so
// every linking session is checked after
// ceil(sessions / maxChecksPerCandidate) rounds that give c checks.
func (d *Daemon) judgeCommits(ctx context.Context, c *candidate, r *forge.Commits) {
	thread := slog.String("thread", d.threadName(c.ref))
	if r.Err != nil {
		d.log.DebugContext(ctx, "reading the commits of a linked pull request", thread, slog.Any("error", r.Err))
		if errors.Is(r.Err, forge.ErrNotFound) {
			d.settleTouched(c.key)
		}
		return
	}
	det := r.Detection
	var reason string
	switch {
	case !strings.EqualFold(det.Ref.Host, c.ref.Host):
		reason = "another host"
	case det.Ref.Space != c.ref.Space:
		reason = "another space"
	case !changeKind(&c.host.decl, det.Kind):
		reason = "not a pull request"
	case det.ViewerIsAuthor:
		reason = "the account's own"
	case !openState(&c.host.decl, det.State):
		reason = "not open"
	}
	if reason != "" {
		d.settleTouched(c.key)
		d.log.DebugContext(ctx, "linked pull request not bound", thread, slog.String("reason", reason))
		return
	}
	bs, node := d.deps.Store.Bindings(), keyNode(det.Ref.Host, det.NodeID)
	if autoBound(bs, node) {
		d.settleTouched(c.key)
		d.log.DebugContext(ctx, "linked pull request not bound", thread, slog.String("reason", "bound automatically"))
		return
	}
	if len(r.OIDs) == 0 {
		d.log.DebugContext(ctx, "linked pull request not bound", thread, slog.String("reason", "no commit by the account"))
		return
	}
	t := d.inf.touched[c.key]
	checks := 0
	for _, cl := range c.byRecency() {
		if t.resuming && moreRecent(cl, t.resume) >= 0 || d.inf.refused[pairKey{c.key, cl.session}] {
			continue
		}
		if boundTo(bs, node, cl.session) {
			d.inf.refused[pairKey{c.key, cl.session}] = true
			continue
		}
		switch d.optedOut(cl.session, det.Ref) {
		case scopeThread:
			d.settleTouched(c.key)
			d.log.DebugContext(ctx, "linked pull request not bound", thread, slog.String("reason", "opted out"))
			return
		case scopeSession:
			d.inf.refused[pairKey{c.key, cl.session}] = true
			continue
		}
		reg, ok := d.deps.Sessions.Get(cl.session)
		if !ok || reg.Cwd == "" {
			continue
		}
		if d.inf.gitChecks >= maxGitChecks || checks >= maxChecksPerCandidate {
			t.read = c.lastRead
			d.inf.touched[c.key] = t
			d.log.DebugContext(ctx, "reflog checks for this pull request spent this round; resumed next round", thread)
			return
		}
		d.inf.gitChecks++
		checks++
		t.resume, t.resuming = cl, true
		made, err := d.deps.Reflog.MadeHere(ctx, reg.Cwd, r.OIDs)
		if err != nil {
			d.log.DebugContext(ctx, "checking where the account's commits were made",
				slog.String("session", cl.session), thread, slog.Any("error", err))
			continue
		}
		if made && !d.bindCommitted(ctx, c, cl.session, det) {
			return
		}
	}
	t.resuming = false
	d.inf.touched[c.key] = t
	d.log.DebugContext(ctx, "linked pull request not bound", thread,
		slog.String("reason", "the account's commits were not made in a linking session's directory"))
}

// bindCommitted binds session as a subscriber to det, under the binding lock
// and the provider's name, recorded as a subject of its host's change kind the
// account committed to, unless claim or the store refuses it or the session
// is at its cap. A refusal that holds for the thread settles c; it reports
// whether c goes on to the next linking session, as it does when the refusal
// holds for session alone, which is remembered for it. d.cycleMu must be held.
func (d *Daemon) bindCommitted(ctx context.Context, c *candidate, session string, det forge.Detection) (passOn bool) {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	switch d.claim(bs, det, c.ref, session) {
	case scopeThread:
		d.settleTouched(c.key)
		return false
	case scopeSession:
		d.inf.refused[pairKey{c.key, session}] = true
		return true
	}
	if d.atCap(ctx, bs, session) {
		return false
	}
	attrs := []any{slog.String("session", session), slog.String("thread", d.threadName(det.Ref))}
	stored, holds := d.storeInferred(ctx, registry.Binding{
		Thread:    det.Ref,
		NodeID:    det.NodeID,
		RepoID:    det.RepoID,
		Kind:      changeKindOf(&c.host.decl),
		Committed: true,
		Session:   session,
		Role:      registry.Subscriber,
		Origin:    registry.OriginCommitted,
	}, attrs)
	switch holds {
	case scopeThread:
		d.settleTouched(c.key)
	case scopeSession:
		d.inf.refused[pairKey{c.key, session}] = true
		return true
	}
	if stored {
		d.log.InfoContext(ctx, "pull request the account committed to bound to the session it was committed in", attrs...)
	}
	return false
}

// settleTouched records that the committed rule has its answer for k. Past
// maxTouched a pull request not yet remembered is not recorded, and is
// looked at again.
func (d *Daemon) settleTouched(k refKey) {
	if _, seen := d.inf.touched[k]; seen || len(d.inf.touched) < d.inf.touchedCap {
		d.inf.touched[k] = touched{settled: true}
	}
}
