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
	// maxBackportsPerOriginal bounds the backport bindings one pull request
	// is given.
	maxBackportsPerOriginal = 10
	// maxOriginals bounds the reads of backports' originals remembered in
	// the daemon's run.
	maxOriginals = 10000

	searchFailedMsg         = "a backport search request failed; its repositories are searched again next round"
	assignedSearchFailedMsg = "the search for backports assigned to the account failed; it is made again next round"
	originalReadFailedMsg   = "reading the original of a backport assigned to the account failed; trying again next round"
)

// original is a backport's original as a binding rule found it: the
// session the backport goes to, how the original is the account's (a
// registry basis word, empty when the account opened it), and the
// original's node and name.
type original struct {
	session string
	basis   string
	node    string
	thread  forge.ThreadRef
	// assigned is set when the rule for backports assigned to the account
	// found it, rather than the rule for the account's own originals.
	assigned bool
	// linked is set when only a transcript's link connects the session with
	// it; a refusal then is not remembered, as what refused it can change.
	linked bool
}

// originalRead is what one read of a backport's original found: its
// repository's and its own node id, whether the account opened it, and
// whether it merged or approved it; missing when GitHub does not show it as
// the pull request asked for.
type originalRead struct {
	repoID, node string
	thread       forge.ThreadRef
	own, missing bool
	// acted is set when GitHub records the account as having opened,
	// merged or approved the original.
	acted bool
}

// backportRound is what one host's backport discovery shares in a round:
// the host and its account, the transcripts' links, and the reads the round
// has made.
type backportRound struct {
	host             *hostState
	account          string
	links            map[string][]lookup.Reference
	round            *inferRound
	readsSpentLogged bool
}

// inferBackports runs backport discovery on each host whose declaration
// has derived subjects and which was available when the round began, in
// host order, each through its own reader. links are the transcripts'
// links, nil when they could not be read; rd holds the reads the round has
// made. d.cycleMu must be held.
func (d *Daemon) inferBackports(ctx context.Context, links map[string][]lookup.Reference, rd *inferRound) {
	for _, h := range d.hosts {
		if ctx.Err() != nil {
			return
		}
		if h.decl.Derived != nil && !rd.down[h] {
			d.inferBackportsOn(ctx, h, links, rd)
		}
	}
}

// inferBackportsOn searches h, once per round and not while its budget is
// below the floor, for the Mergify app's open pull requests assigned to h's
// account in any repository and for those in the repositories of the
// account's bound pull requests on h, and binds each backport found: to the
// session subscribed to its original when the original is bound as one the
// account opened or committed to, and otherwise, when it is assigned to the
// account, to the session connected with its original. Each request has
// Config.ResolveTimeout within the round's deadline, and the hits of every
// request that succeeded are used. The first group searched moves on by one
// each round, so that every group's first page is read in turn under the
// request bound; later pages beyond it are not. Only the groups made wholly
// of repositories the daemon gave are searched, so a search never asks
// about a path the daemon did not choose. A hit on another host than h is
// left out. The search's branch names and logins never leave the
// provider; a log line above debug names a backport only by its reduced
// thread name and the number it backports.
func (d *Daemon) inferBackportsOn(ctx context.Context, h *hostState, links map[string][]lookup.Reference,
	rd *inferRound,
) {
	bs := d.deps.Store.Bindings()
	repos := searchable(ctx, h, bs)
	assignee := ""
	if len(bs) > 0 || len(links) > 0 {
		assignee = rd.accounts[h]
	}
	if len(repos) == 0 && assignee == "" {
		return
	}
	if remaining, below := d.belowFloor(h, rd); below {
		d.log.DebugContext(ctx, "github budget below the floor; no backport search this round",
			slog.Int("remaining", remaining), slog.Int("floor", d.cfg.BudgetFloor), slog.String("host", h.Name))
		return
	}
	groups := slices.DeleteFunc(h.derivedGroups(ctx, repos), func(g []string) bool {
		return len(g) == 0 || slices.ContainsFunc(g, func(p string) bool { return !slices.Contains(repos, p) })
	})
	if len(groups) > 0 {
		start := d.inf.searches[h.key] % len(groups)
		d.inf.searches[h.key]++
		groups = slices.Concat(groups[start:], groups[:start])
	}
	res, err := h.Reader.Derived(ctx, groups, assignee, d.cfg.ResolveTimeout)
	if err != nil {
		d.log.DebugContext(ctx, "searching for backports", slog.Any("error", err))
		return
	}
	d.noteSearch(ctx, h, res)
	slices.SortFunc(res.Found, func(a, b forge.Derived) int { return compareKeys(keyOf(a.Ref), keyOf(b.Ref)) })
	brd := &backportRound{host: h, account: rd.accounts[h], links: links, round: rd}
	for _, bp := range res.Found {
		if ctx.Err() != nil {
			return
		}
		if !strings.EqualFold(bp.Ref.Host, h.Name) {
			d.log.DebugContext(ctx, "backport not bound: found on another host than the one searched",
				slog.String("thread", d.threadName(bp.Ref)))
			continue
		}
		d.bindBackport(ctx, bp, brd)
	}
}

// isOriginal reports whether b is one whose backports are searched for on
// h: a subscriber binding on h to a subject of the kind h's declaration marks a
// change, that the account opened or is recorded as having committed to,
// under a name h's provider could give it.
func isOriginal(ctx context.Context, h *hostState, b *registry.Binding) bool {
	return b.Role == registry.Subscriber && changeKind(&h.decl, b.Kind) && (b.Own || b.IsCommitted()) &&
		strings.EqualFold(b.Thread.Host, h.Name) && h.validRef(ctx, b.Thread)
}

// searchable returns the repositories of the originals on h in bs, each
// once, in order.
func searchable(ctx context.Context, h *hostState, bs []registry.Binding) []string {
	seen := map[string]bool{}
	var repos []string
	for i := range bs {
		b := &bs[i]
		k := strings.ToLower(b.Thread.Repo)
		if isOriginal(ctx, h, b) && !seen[k] {
			seen[k] = true
			repos = append(repos, b.Thread.Repo)
		}
	}
	slices.SortFunc(repos, func(a, b string) int { return cmp.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return repos
}

// noteSearch logs what h's search left out: a failed request at warn once
// per host in the daemon's run and at debug after that, searches the
// round's own end cut off at debug, as no request of theirs failed, and
// results left unread at warn once per host, in the words and with the
// bound h's declaration gives.
func (d *Daemon) noteSearch(ctx context.Context, h *hostState, res forge.DerivedSearch) {
	if len(res.Failed) > 0 {
		repos := slog.Int("repositories", len(res.Failed))
		if d.warnOnce("backport search failed " + h.key) {
			d.log.WarnContext(ctx, searchFailedMsg, repos)
		} else {
			d.log.DebugContext(ctx, searchFailedMsg, repos)
		}
	}
	if res.AssignedFailed {
		if d.warnOnce("assigned backport search failed " + h.key) {
			d.log.WarnContext(ctx, assignedSearchFailedMsg)
		} else {
			d.log.DebugContext(ctx, assignedSearchFailedMsg)
		}
	}
	if len(res.Cut) > 0 || res.AssignedCut {
		d.log.DebugContext(ctx, "the round ended before the backport search was read in full",
			slog.Int("repositories", len(res.Cut)), slog.Bool("assigned", res.AssignedCut))
	}
	if (len(res.Unread) > 0 || res.AssignedUnread) && d.warnOnce("backport search unread "+h.key) {
		words := h.decl.Derived
		d.log.WarnContext(ctx, words.Unread, //nolint:sloglint // the host's declared sentence, its words checked when its provider was registered
			slog.Int("repositories", len(res.Unread)), slog.Int("requests", words.Requests),
			slog.Int("per_request", words.PerRequest), slog.Bool("assigned", res.AssignedUnread))
	}
}

// bindBackport binds bp, under the binding lock, as subscriber to the session
// its original's rule names, recording the original's number and basis, unless
// leftAlone gives a reason, it is its original's own node, or the original
// has maxBackportsPerOriginal backports bound; the session's own subscriber
// binding of bp gains the record and keeps its flags. Settled answers are not
// reconsidered in this run; a backport no session is connected with, or
// one refused for a session only a link connects with it, is reconsidered
// each round. d.cycleMu must be held.
func (d *Daemon) bindBackport(ctx context.Context, bp forge.Derived, rd *backportRound) {
	k := keyOf(bp.Ref)
	if d.inf.backports[k] {
		return
	}
	thread := slog.String("thread", d.threadName(bp.Ref))
	of := slog.Int("backport_of", bp.Of)
	h := rd.host
	var linked *original
	if bp.Assigned {
		var stop bool
		if linked, stop = d.linkedOriginal(ctx, bp, rd); stop {
			return
		}
	}
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	orig := subscribedOriginal(ctx, h, bs, bp)
	if orig == nil && bp.Assigned {
		orig = boundOriginal(h, bs, bp)
		if orig == nil {
			orig = linked
		}
	}
	switch {
	case orig == nil && bp.Assigned:
		d.log.DebugContext(ctx, "backport not bound: no session is connected with its original", thread, of)
		return
	case orig == nil:
		d.log.DebugContext(ctx, "backport not bound: no session is subscribed to its original as a pull request "+
			"the account opened or committed to", thread, of)
		return
	case orig.node == bp.NodeID:
		d.inf.backports[k] = true
		d.log.DebugContext(ctx, "backport not bound: it names itself", thread, of)
		return
	}
	attrs := []any{slog.String("session", orig.session), thread, of}
	existing, reason := d.leftAlone(bs, bp, orig.session)
	if reason != "" {
		if !orig.linked {
			d.inf.backports[k] = true
		}
		d.log.DebugContext(ctx, "backport not bound", append(attrs, slog.String("reason", reason))...)
		return
	}
	if backportsOf(bs, bp) >= maxBackportsPerOriginal {
		if d.warnOnce("backports of " + d.threadName(orig.thread)) {
			d.log.WarnContext(ctx, "pull request has as many backports bound as allowed; binding no more of them",
				slog.String("thread", d.threadName(orig.thread)), slog.Int("bound", maxBackportsPerOriginal))
		}
		return
	}
	b := registry.Binding{
		Thread:     bp.Ref,
		NodeID:     bp.NodeID,
		RepoID:     bp.RepoID,
		Kind:       changeKindOf(&h.decl),
		Own:        bp.ViewerIsAuthor,
		Session:    orig.session,
		Role:       registry.Subscriber,
		Origin:     registry.OriginBackport,
		BackportOf: bp.Of,
		Basis:      orig.basis,
	}
	if existing != nil {
		b = *existing
		b.BackportOf, b.Basis = bp.Of, orig.basis
	}
	stored, holds := d.storeInferred(ctx, b, attrs)
	if holds != scopeNone {
		d.inf.backports[k] = true
	}
	switch {
	case !stored:
	case existing != nil:
		d.log.InfoContext(ctx, "backport recorded on the session's binding to it", attrs...)
	case orig.assigned:
		d.log.InfoContext(ctx, "backport assigned to the account bound to the session connected with its original", attrs...)
	default:
		d.log.InfoContext(ctx, "backport bound to a session subscribed to its original", attrs...)
	}
}

// leftAlone returns, in fixed words, why bp is not bound to session given
// bs: another session is subscribed to it, the session has another binding
// to it, or an opt-out of it holds for the session; "" when none holds.
// existing is the session's own subscriber binding to bp with no backport
// record, which gains one and is not refused for an opt-out.
func (d *Daemon) leftAlone(bs []registry.Binding, bp forge.Derived, session string) (
	existing *registry.Binding, reason string,
) {
	k := keyNode(bp.Ref.Host, bp.NodeID)
	for i := range bs {
		b := &bs[i]
		if boundNode(b) != k {
			continue
		}
		if b.Role == registry.Subscriber && b.Session == session && b.BackportOf == 0 {
			existing = b
			continue
		}
		if b.Role == registry.Subscriber || b.Session == session {
			return nil, "a session is subscribed to it or the session has a binding to it"
		}
	}
	if existing == nil && d.deps.Store.OptedOut(session, bp.Ref) {
		return nil, "it was unsubscribed"
	}
	return existing, ""
}

// sameRepo reports whether b's thread is in bp's repository and number
// space on bp's host: the repository by the provider's id as well as by
// name, since a binding keeps the name it was made under, which a rename
// can hand to another repository.
func sameRepo(b *registry.Binding, bp forge.Derived) bool {
	return b.RepoID == bp.RepoID && b.Thread.Space == bp.Ref.Space &&
		strings.EqualFold(b.Thread.Repo, bp.Ref.Repo) && strings.EqualFold(b.Thread.Host, bp.Ref.Host)
}

// subscribedOriginal returns bp's original when its binding in bs is an
// original on h as isOriginal counts one, or nil.
func subscribedOriginal(ctx context.Context, h *hostState, bs []registry.Binding, bp forge.Derived) *original {
	for i := range bs {
		b := &bs[i]
		if isOriginal(ctx, h, b) && b.Thread.Number == bp.Of && sameRepo(b, bp) {
			basis := ""
			if !b.Own {
				basis = registry.BasisCommitted
			}
			return &original{session: b.Session, basis: basis, node: b.NodeID, thread: b.Thread}
		}
	}
	return nil
}

// boundOriginal returns bp's original when a session holds a subscriber binding
// to it of any kind, or nil; the original is of the kind h's declaration marks
// a change.
func boundOriginal(h *hostState, bs []registry.Binding, bp forge.Derived) *original {
	for i := range bs {
		b := &bs[i]
		if b.Role == registry.Subscriber && changeKind(&h.decl, b.Kind) && b.Thread.Number == bp.Of && sameRepo(b, bp) {
			return &original{session: b.Session, basis: basisOf(b), node: b.NodeID, thread: b.Thread, assigned: true}
		}
	}
	return nil
}

// basisOf is the basis a backport of b's thread is recorded with.
func basisOf(b *registry.Binding) string {
	switch {
	case b.Own:
		return ""
	case b.IsCommitted():
		return registry.BasisCommitted
	}
	return registry.BasisAssigned
}

// linkedOriginal returns bp's original when no session holds a subscriber
// binding to it and a registered session's transcript links it on bp's host,
// for the most recently registered of those sessions, and the provider records
// the host's account as having opened, merged or approved the original: a link
// alone can be stale or arise without the session acting, and an owner of some
// repository must not get a backport bound to a session that merely linked
// their pull request. The original is read through bp's host, as a round's
// read, only when the host has an account and the backport would not be left
// alone anyway, and must come back as the pull request asked for, in bp's
// repository by the provider's id. stop is set when bp is left alone this
// round, which needs no read and is not remembered: another session's
// subscriber binding, the session's watch and an opt-out can each change.
func (d *Daemon) linkedOriginal(ctx context.Context, bp forge.Derived, rd *backportRound) (
	orig *original, stop bool,
) {
	bs := d.deps.Store.Bindings()
	if rd.account == "" || subscribedOriginal(ctx, rd.host, bs, bp) != nil || boundOriginal(rd.host, bs, bp) != nil {
		return nil, false
	}
	ref := forge.ThreadRef{Host: bp.Ref.Host, Repo: bp.Ref.Repo, Space: bp.Ref.Space, Number: bp.Of}
	c := candidate{key: keyOf(ref), ref: ref}
	for _, id := range slices.Sorted(maps.Keys(rd.links)) {
		reg, ok := d.deps.Sessions.Get(id)
		if !ok {
			continue
		}
		if slices.ContainsFunc(rd.links[id], func(l lookup.Reference) bool { return keyOf(l.Ref) == c.key }) {
			c.claimants = append(c.claimants, claimant{session: id, registeredAt: reg.RegisteredAt})
		}
	}
	if len(c.claimants) == 0 {
		return nil, false
	}
	session := c.winner()
	thread, of := slog.String("thread", d.threadName(bp.Ref)), slog.Int("backport_of", bp.Of)
	if _, reason := d.leftAlone(bs, bp, session); reason != "" {
		d.log.DebugContext(ctx, "backport not bound", slog.String("session", session), thread, of, slog.String("reason", reason))
		return nil, true
	}
	read, ok := d.readOriginal(ctx, ref, rd)
	switch {
	case !ok:
		return nil, false
	case read.missing:
		d.log.DebugContext(ctx, "backport not bound: GitHub does not show its original as the pull request asked for",
			thread, of)
		return nil, false
	case read.repoID != bp.RepoID:
		d.log.DebugContext(ctx, "backport not bound: its original is in another repository", thread, of)
		return nil, false
	case !read.acted:
		d.log.DebugContext(ctx, "backport not bound: the account neither opened, merged nor approved its original",
			thread, of)
		return nil, false
	}
	basis := registry.BasisAssigned
	if read.own {
		basis = ""
	}
	return &original{
		session: session, basis: basis, node: read.node, thread: read.thread, assigned: true, linked: true,
	}, false
}

// readOriginal returns what rd's host says of ref, read through its reader
// with its account within Config.ResolveTimeout, and whether it is known. A
// read is made only while the round has reads left and the host's budget is
// above the floor, and fewer than originalsCap reads are remembered. A read
// is remembered for the daemon's run when the original is missing, is not
// open, or shows the account opened, merged or approved it; an open
// original the account has not acted on is read again on a later round, as
// it can still be. A read that fails is made again on a later round.
func (d *Daemon) readOriginal(ctx context.Context, ref forge.ThreadRef, rd *backportRound) (originalRead, bool) {
	h := rd.host
	k := keyOf(ref)
	if read, ok := d.inf.originals[k]; ok {
		return read, true
	}
	if len(d.inf.originals) >= d.inf.originalsCap {
		if d.warnOnce("originals full") {
			d.log.WarnContext(ctx, "as many backports' originals are remembered as allowed; "+
				"backports of others are not bound until the daemon restarts", slog.Int("remembered", d.inf.originalsCap))
		}
		return originalRead{}, false
	}
	if _, below := d.belowFloor(h, rd.round); rd.round.reads >= d.cfg.MaxInferReads || below {
		if !rd.readsSpentLogged {
			rd.readsSpentLogged = true
			d.log.DebugContext(ctx, "no reads left this round for backports' originals")
		}
		return originalRead{}, false
	}
	rd.round.read(h)
	rctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	defer cancel()
	o, err := h.Reader.OriginalBy(rctx, ref, rd.account)
	thread := slog.String("thread", d.threadName(ref))
	det := o.Detection
	var read originalRead
	switch {
	case errors.Is(err, forge.ErrNotFound):
		d.log.DebugContext(ctx, "reading a backport's original", thread, slog.Any("error", err))
		read = originalRead{missing: true}
	case err != nil:
		d.log.DebugContext(ctx, "reading a backport's original", thread, slog.Any("error", err))
		if d.warnOnce("original read failed " + h.key) {
			d.log.WarnContext(ctx, originalReadFailedMsg, thread)
		}
		return originalRead{}, false
	case !changeKind(&h.decl, det.Kind) || det.Ref.Number != ref.Number || det.Ref.Space != ref.Space ||
		!strings.EqualFold(det.Ref.Host, ref.Host):
		read = originalRead{missing: true}
	default:
		read = originalRead{
			repoID: det.RepoID, node: det.NodeID, thread: det.Ref, own: det.ViewerIsAuthor,
			acted: det.ViewerIsAuthor || o.MergedByAccount || o.ApprovedByAccount,
		}
	}
	if read.missing || read.acted || !openState(&h.decl, det.State) {
		d.inf.originals[k] = read
	}
	return read, true
}

// backportsOf counts the subscriber bindings in bs recorded as backports of
// bp's original.
func backportsOf(bs []registry.Binding, bp forge.Derived) int {
	n := 0
	for i := range bs {
		b := &bs[i]
		if b.Role == registry.Subscriber && b.IsBackport() && b.BackportOf == bp.Of && sameRepo(b, bp) {
			n++
		}
	}
	return n
}
