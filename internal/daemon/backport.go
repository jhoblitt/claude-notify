package daemon

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	// githubHost is the only host whose pull requests' backports are
	// searched for.
	githubHost = "github.com"
	// maxBackportsPerOriginal bounds the backport bindings one pull request
	// is given.
	maxBackportsPerOriginal = 10

	searchFailedMsg = "a backport search request failed; its repositories are searched again next round"
)

// inferBackports searches the repositories of the account's bound pull
// requests for the Mergify app's backports of them, once per round and not
// while the budget is below the floor, and binds each backport to the
// session that owns its original. Each request has Config.ResolveTimeout
// within the round's deadline, and the hits of every request that
// succeeded are used. The first group searched moves on by one each round,
// so that every group's first page is read in turn under the request
// bound; later pages beyond it are not. reads
// is how many reads the round has made. The search's branch names and
// author login never leave the forge client; a log line above debug names
// a backport only by its reduced thread name and the number it backports.
// d.cycleMu must be held.
func (d *Daemon) inferBackports(ctx context.Context, reads int) {
	repos := searchable(d.deps.Store.Bindings())
	if len(repos) == 0 {
		return
	}
	remaining, known := d.inferBudget()
	if known && remaining-reads < d.cfg.BudgetFloor {
		d.log.DebugContext(ctx, "github budget below the floor; no backport search this round",
			slog.Int("remaining", remaining), slog.Int("floor", d.cfg.BudgetFloor))
		return
	}
	groups := forge.BackportGroups(repos)
	start := d.inf.searches % len(groups)
	d.inf.searches++
	res, err := d.deps.Forge.Backports(ctx, slices.Concat(groups[start:], groups[:start]), "", d.cfg.ResolveTimeout)
	if err != nil {
		d.log.DebugContext(ctx, "searching for backports", slog.Any("error", err))
		return
	}
	d.noteSearch(ctx, res)
	slices.SortFunc(res.Backports, func(a, b forge.Backport) int { return compareKeys(keyOf(a.Ref), keyOf(b.Ref)) })
	for _, bp := range res.Backports {
		if ctx.Err() != nil {
			return
		}
		d.bindBackport(ctx, bp)
	}
}

// isOriginal reports whether b is one whose backports are searched for: an
// owner binding to a pull request on github.com the account opened, under
// a name GitHub could give it.
func isOriginal(b *registry.Binding) bool {
	return b.Role == registry.Owner && b.Kind == forge.PullRequest && b.Own &&
		strings.EqualFold(b.Thread.Host, githubHost) && forge.ValidRef(b.Thread.Repo, b.Thread.Number)
}

// searchable returns the repositories of the originals in bs, each once,
// in order.
func searchable(bs []registry.Binding) []string {
	seen := map[string]bool{}
	var repos []string
	for i := range bs {
		b := &bs[i]
		k := strings.ToLower(b.Thread.Repo)
		if isOriginal(b) && !seen[k] {
			seen[k] = true
			repos = append(repos, b.Thread.Repo)
		}
	}
	slices.SortFunc(repos, func(a, b string) int { return cmp.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return repos
}

// noteSearch logs what the search left out: a failed request at warn once
// in the daemon's run and at debug after that, groups the round's own end
// cut off at debug, as no request of theirs failed, and results left
// unread at warn once.
func (d *Daemon) noteSearch(ctx context.Context, res forge.BackportSearch) {
	if len(res.Failed) > 0 {
		repos := slog.Int("repositories", len(res.Failed))
		if d.warnOnce("backport search failed") {
			d.log.WarnContext(ctx, searchFailedMsg, repos)
		} else {
			d.log.DebugContext(ctx, searchFailedMsg, repos)
		}
	}
	if len(res.Cut) > 0 {
		d.log.DebugContext(ctx, "the round ended before the backport search was read in full",
			slog.Int("repositories", len(res.Cut)))
	}
	if len(res.Unread) > 0 && d.warnOnce("backport search unread") {
		d.log.WarnContext(ctx, "a round makes at most 5 backport search requests of up to 100 pull requests each; "+
			"open Mergify pull requests beyond what a round reads may not be found",
			slog.Int("repositories", len(res.Unread)), slog.Int("requests", forge.MaxBackportRequests),
			slog.Int("per_request", forge.BackportPageSize))
	}
}

// bindBackport binds bp, under the binding lock, as owner to the session
// that owns its original, recording the original's number, unless another
// session owns it, the session has another binding to it, an opt-out is
// recorded for it, or the original has maxBackportsPerOriginal backports
// bound; a binding of the session as its owner gains the record and keeps
// its flags. Settled answers are not reconsidered in this run; a backport
// whose original is not bound to a session is reconsidered each round.
// d.cycleMu must be held.
func (d *Daemon) bindBackport(ctx context.Context, bp forge.Backport) {
	k := keyOf(bp.Ref)
	if d.inf.backports[k] {
		return
	}
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	bs := d.deps.Store.Bindings()
	thread := slog.String("thread", threadName(bp.Ref))
	of := slog.Int("backport_of", bp.Of)
	orig := original(bs, bp)
	switch {
	case orig == nil:
		d.log.DebugContext(ctx, "backport not bound: its original is not an owned pull request the account opened", thread, of)
		return
	case orig.NodeID == bp.NodeID:
		d.inf.backports[k] = true
		d.log.DebugContext(ctx, "backport not bound: it names itself", thread, of)
		return
	}
	attrs := []any{slog.String("session", orig.Session), thread, of}
	var existing *registry.Binding
	for i := range bs {
		b := &bs[i]
		if b.NodeID != bp.NodeID {
			continue
		}
		if b.Role == registry.Owner && b.Session == orig.Session && b.BackportOf == 0 {
			existing = b
			continue
		}
		if b.Role == registry.Owner || b.Session == orig.Session {
			d.inf.backports[k] = true
			d.log.DebugContext(ctx, "backport not bound: it has an owner or the session has a binding to it", attrs...)
			return
		}
	}
	if existing == nil && d.deps.Store.OptedOut(bp.Ref) {
		d.inf.backports[k] = true
		d.log.DebugContext(ctx, "backport not bound: it was unsubscribed", attrs...)
		return
	}
	if backportsOf(bs, bp) >= maxBackportsPerOriginal {
		if d.warnOnce("backports of " + threadName(orig.Thread)) {
			d.log.WarnContext(ctx, "pull request has as many backports bound as allowed; binding no more of them",
				slog.String("thread", threadName(orig.Thread)), slog.Int("bound", maxBackportsPerOriginal))
		}
		return
	}
	b := registry.Binding{
		Thread:     bp.Ref,
		NodeID:     bp.NodeID,
		RepoID:     bp.RepoID,
		Kind:       forge.PullRequest,
		Own:        bp.ViewerIsAuthor,
		Session:    orig.Session,
		Role:       registry.Owner,
		BackportOf: bp.Of,
	}
	if existing != nil {
		b = *existing
		b.BackportOf = bp.Of
	}
	stored, final := d.storeInferred(ctx, b, attrs)
	if final {
		d.inf.backports[k] = true
	}
	switch {
	case !stored:
	case existing != nil:
		d.log.InfoContext(ctx, "backport recorded on the session's binding to it", attrs...)
	default:
		d.log.InfoContext(ctx, "backport bound to the session that owns its original", attrs...)
	}
}

// original returns the binding in bs of bp's original as isOriginal
// counts one, or nil. The repository must be the same one, by GitHub's id
// as well as by name: a binding keeps the name it was made under, which a
// rename can hand to another repository.
func original(bs []registry.Binding, bp forge.Backport) *registry.Binding {
	for i := range bs {
		b := &bs[i]
		if isOriginal(b) && b.Thread.Number == bp.Of && b.RepoID == bp.RepoID &&
			strings.EqualFold(b.Thread.Repo, bp.Ref.Repo) && strings.EqualFold(b.Thread.Host, bp.Ref.Host) {
			return b
		}
	}
	return nil
}

// backportsOf counts the owner bindings in bs recorded as backports of
// bp's original.
func backportsOf(bs []registry.Binding, bp forge.Backport) int {
	n := 0
	for i := range bs {
		b := &bs[i]
		if b.Role == registry.Owner && b.IsBackport() && b.BackportOf == bp.Of && b.RepoID == bp.RepoID &&
			strings.EqualFold(b.Thread.Repo, bp.Ref.Repo) && strings.EqualFold(b.Thread.Host, bp.Ref.Host) {
			n++
		}
	}
	return n
}
