package daemon

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// memberKey names one member lookup by the host's key and the path and
// login in lower case.
type memberKey struct{ host, path, login string }

// memberEntry is a member lookup's answer and when it was made.
type memberEntry struct {
	m  forge.Membership
	at time.Time
}

// memberAnswer is what a sweep knows of one actor's membership: a lookup's
// answer, or failed when a lookup was made and failed.
type memberAnswer struct {
	m      forge.Membership
	failed bool
}

// expireMembers drops the cached answers Config.MemberTTL or more old at
// now, so every entry left is one a lookup may use.
func (d *Daemon) expireMembers(now time.Time) {
	maps.DeleteFunc(d.members, func(_ memberKey, e memberEntry) bool {
		return now.Sub(e.at) >= d.cfg.MemberTTL
	})
}

// lookUpMembers answers, on h, a host that declares a lookup, the actors
// with no standing that a fact of t, whose content was just read, can name
// (wanted), from the cache or by one Member read each under the thread's
// path as the detection reports it, at most Config.MaxMemberLookups reads a
// sweep of h. When one of t's lookups is not made, t is postponed: skipped
// when the pace or a hold refused it, its context had ended, or a read of
// the host was skipped before it; deferred beyond the cap or when it
// panicked. Otherwise t's content has its actors filled from the answers,
// which fillFacts later applies to its facts. account is h's.
func (d *Daemon) lookUpMembers(ctx context.Context, h *hostState, s *hostSweep, t *thread, account string, now time.Time) {
	logins := d.wanted(t, account)
	if len(logins) == 0 {
		return
	}
	answers, p := d.answer(ctx, h, s, t, logins, now)
	if p != notPostponed {
		s.postpone(t, p)
		s.notLookedUp++
		return
	}
	t.members = answers
	none := h.decl.Lookup.None
	// The boundary returned slices of its own, so this cannot reach what the provider keeps.
	for i := range t.content.Items {
		fill(&t.content.Items[i].Actor, answers, none, false)
	}
	for i := range t.content.Events {
		fill(&t.content.Events[i].Actor, answers, none, false)
	}
	m := d.memory[t.key]
	m.membersAt = now
	d.memory[t.key] = m
}

// answer returns the answers for logins on t's path, by login in lower case,
// or how t is postponed when one of them needs a lookup that is not made.
// A lookup under a context that has ended, whichever context ended it, was
// not made: it is skipped. One that failed under a live context and that
// postponement puts off is postponed as postponement says. One that panicked
// (forge.ErrPanicked) answered nothing either: it is deferred. A lookup that
// was made and failed otherwise, forge.ErrNotFound included, is an answer:
// failed, and not cached.
func (d *Daemon) answer(ctx context.Context, h *hostState, s *hostSweep, t *thread, logins []string, now time.Time) (
	map[string]memberAnswer, postponement,
) {
	path := t.det.Ref.Repo
	out := make(map[string]memberAnswer, len(logins))
	for _, login := range logins {
		k := memberKey{h.key, strings.ToLower(path), strings.ToLower(login)}
		if e, ok := d.members[k]; ok {
			out[k.login] = memberAnswer{m: e.m}
			continue
		}
		if s.failed[k] {
			out[k.login] = memberAnswer{failed: true}
			continue
		}
		switch {
		case s.ended, ctx.Err() != nil:
			return nil, skippedRead
		case s.lookups >= d.cfg.MaxMemberLookups:
			return nil, deferredRead
		}
		s.lookups++
		m, err := h.Reader.Member(ctx, path, login)
		if err != nil {
			if ctx.Err() != nil {
				return nil, skippedRead
			}
			if p := s.postponement(err); p != notPostponed {
				return nil, p
			}
			if errors.Is(err, forge.ErrPanicked) {
				return nil, deferredRead
			}
			d.log.DebugContext(ctx, "member lookup failed; counted as no membership this sweep",
				slog.String("thread", d.threadName(t.bindings[0].Thread)), slog.Any("error", err))
			if s.failed == nil {
				s.failed = map[memberKey]bool{}
			}
			s.failed[k] = true
			out[k.login] = memberAnswer{failed: true}
			continue
		}
		d.members[k] = memberEntry{m: m, at: now}
		out[k.login] = memberAnswer{m: m}
	}
	return out, notPostponed
}

// wanted returns, once each in the order found, the logins of the actors
// with no standing that a fact of one of t's bindings can name (placeable),
// other than the account's. A binding with no baseline yet wants none: its
// first diff states a level and names no actor.
func (d *Daemon) wanted(t *thread, account string) []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range t.bindings {
		prev, ok := d.deps.Store.Delivered(b.Session, b.Thread)
		if needsBaseline(prev, ok) {
			continue
		}
		for _, a := range placeable(t.decl, prev, t.det, t.content) {
			k := strings.ToLower(a.Login)
			if a.Login == "" || a.Standing != "" || a.IsViewer || strings.EqualFold(a.Login, account) || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, a.Login)
		}
	}
	return out
}

// placeable returns the actors of c that a fact diffing det against prev can
// name: for a state, draft flag or label that differs from prev, the actor of
// the latest event of that kind, or for that label; each review's actor whose
// state differs from the one prev holds for the login; and, where decl
// withdraws a verdict by absence and c holds every review, the login alone of
// each reviewer prev holds at a verdict withdrawn who has no review in c.
func placeable(decl *forge.Declaration, prev differ.Delivered, det forge.Detection, c *forge.Content) []forge.Actor {
	var out []forge.Actor
	latest := func(kind forge.EventKind, name string) {
		for _, e := range slices.Backward(c.Events) {
			if e.Kind == kind && (name == "" || e.Name == name) {
				out = append(out, e.Actor)
				return
			}
		}
	}
	if det.State != prev.State {
		if s, ok := decl.StateOf(det.State); ok && s.Event != 0 {
			latest(s.Event, "")
		}
	}
	switch {
	case det.Draft == prev.Draft:
	case det.Draft:
		latest(forge.ConvertedToDraft, "")
	default:
		latest(forge.ReadyForReview, "")
	}
	if !det.LabelsTruncated && !prev.LabelsUnknown {
		for _, name := range slices.Sorted(slices.Values(det.Labels)) {
			if !slices.Contains(prev.Labels, name) {
				latest(forge.Labeled, name)
			}
		}
		for _, name := range slices.Sorted(slices.Values(prev.Labels)) {
			if !slices.Contains(det.Labels, name) {
				latest(forge.Unlabeled, name)
			}
		}
	}
	reviewed := map[string]bool{}
	for i := range c.Items {
		it := &c.Items[i]
		if it.Kind != forge.Review {
			continue
		}
		reviewed[it.Actor.Login] = true
		if prev.ReviewStates[it.Actor.Login] != it.ReviewState {
			out = append(out, it.Actor)
		}
	}
	if w := decl.Withdrawal; w != nil && c.ReviewsComplete {
		for _, login := range slices.Sorted(maps.Keys(prev.ReviewStates)) {
			if !reviewed[login] && slices.Contains(w.Of, prev.ReviewStates[login]) {
				out = append(out, forge.Actor{Login: login})
			}
		}
	}
	return out
}

// fillFacts fills the actor of each of facts from t's member answers (fill);
// an actor that is a login alone, as a withdrawal's is, had its bot-ness
// reported by nobody.
func fillFacts(t *thread, facts []differ.Fact) {
	if t.members == nil {
		return
	}
	for i := range facts {
		a := &facts[i].Actor
		fill(a, t.members, t.decl.Lookup.None, *a == forge.Actor{Login: a.Login})
	}
}

// fill sets a's standing from its login's answer when a has a login and no
// standing: a lookup's answer sets the standing, marks a a bot when it says
// so, never clearing a bot flag a carries, and makes its bot-ness known; a
// failed one sets none, and leaves bot-ness unknown where a has it so or
// unreported says nobody reported it.
func fill(a *forge.Actor, answers map[string]memberAnswer, none string, unreported bool) {
	if a.Login == "" || a.Standing != "" {
		return
	}
	ans, ok := answers[strings.ToLower(a.Login)]
	switch {
	case !ok:
	case ans.failed:
		a.Standing, a.BotUnknown = none, a.BotUnknown || unreported
	default:
		a.Standing, a.IsBot, a.BotUnknown = ans.m.Standing, a.IsBot || ans.m.Bot, false
	}
}
