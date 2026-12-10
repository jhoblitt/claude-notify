package policy

import (
	"context"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// PushMemory is how long an author reported able to push to a repository
// stays wake-eligible there without a fresh report.
const PushMemory = 90 * 24 * time.Hour

// AuthorClass is who an actor is to the account. The zero value is
// unknown.
type AuthorClass int

// The classes, in precedence order: where more than one fits, the first
// applies.
const (
	Self AuthorClass = iota + 1
	Bot
	WakeEligible
	Other
)

// Disposition is what happens to a fact. The zero value is unknown.
type Disposition int

// The dispositions.
const (
	// Wake: sent in the session's next cycle, within the budgets.
	Wake Disposition = iota + 1
	// Hold: folded into the session's next digest, whatever starts it.
	Hold
	// Suppress: the session's own action coming back; never shown.
	Suppress
)

// Decision is the disposition of one fact.
type Decision struct {
	Fact        differ.Fact
	Disposition Disposition
}

// Class classifies a as an author in repo ("owner/name"). Standing in a
// repository counts only where the repository is trusted.
func (p *Policy) Class(a forge.Actor, repo string) AuthorClass {
	switch {
	case p.isViewer(a):
		return Self
	case listed(p.cfg.WakeLogins, a.Login):
		return WakeEligible
	case a.IsBot || listed(p.cfg.BotLogins, a.Login):
		return Bot
	case p.Trusted(repo) && p.standing(a, repo):
		return WakeEligible
	}
	return Other
}

// ListedBot reports whether login is on the developer's bot list. A bot
// GitHub types as one but the developer did not list is not.
func (p *Policy) ListedBot(login string) bool {
	return listed(p.cfg.BotLogins, login)
}

func (p *Policy) isViewer(a forge.Actor) bool {
	return a.IsViewer || (p.viewer != "" && strings.EqualFold(a.Login, p.viewer))
}

// standing reports whether a's association or push access makes them
// wake-eligible in a trusted repo. A push answer a carries wins over a
// remembered one.
func (p *Policy) standing(a forge.Actor, repo string) bool {
	switch a.Association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	if a.CanPushKnown {
		return a.CanPush
	}
	if a.Login == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.pushes[pushKey(repo, a.Login)]
	return ok
}

func pushKey(repo, login string) repoLogin {
	return repoLogin{strings.ToLower(repo), strings.ToLower(login)}
}

// RememberPush records whether GitHub reported login able to push to repo,
// as of now. A report of no access forgets an earlier one. Call it for each
// review whose author's push access is known, before DecideAll on the same
// cycle's facts.
func (p *Policy) RememberPush(repo, login string, canPush bool, now time.Time) {
	if login == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(now)
	k := pushKey(repo, login)
	if canPush {
		p.pushes[k] = now
	} else {
		delete(p.pushes, k)
	}
}

// Expire forgets, as of now, push access last confirmed PushMemory or more
// ago, and wakes outside every budget window. Class reads no clock, so
// remembered push access lapses only here and in RememberPush; call Expire
// once per cycle.
func (p *Policy) Expire(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(now)
}

func (p *Policy) expire(now time.Time) {
	for k, at := range p.pushes {
		if now.Sub(at) >= PushMemory {
			delete(p.pushes, k)
		}
	}
	p.expireBudgets(now)
}

// DecideAll decides each of facts, which are b's, in input order. dir is
// the session's working directory, where an ordinary push's new head is
// looked for; empty when unknown. A review-decision change carries no
// actor, so it is judged by the facts beside it: it holds when they show
// a head change judged the session's own or a review by the account, and
// on a foreign thread it wakes only beside a review by a wake-eligible
// author.
func (p *Policy) DecideAll(ctx context.Context, facts []differ.Fact, b registry.Binding, dir string) []Decision {
	repo := b.Thread.Repo
	trusted := p.Trusted(repo)
	ownHeads := make([]bool, len(facts))
	var c cause
	for i := range facts {
		f := &facts[i]
		switch {
		case f.Kind == differ.HeadChanged:
			ownHeads[i] = p.ownHead(ctx, *f, dir)
			c.account = c.account || ownHeads[i]
		case isReview(f) && p.isViewer(f.Actor):
			c.account = true
		case isReview(f) && p.Class(f.Actor, repo) == WakeEligible:
			c.eligibleReview = true
		}
	}
	out := make([]Decision, len(facts))
	for i := range facts {
		f := &facts[i]
		class := p.Class(f.Actor, repo)
		var d Disposition
		switch {
		case echo(*f, class, ownHeads[i]):
			d = Suppress
		case b.Role != registry.Owner || b.Muted || dismissal(f):
			d = Hold
		case !b.Own && !trusted && class != WakeEligible:
			d = Hold
		default:
			d = table(f.Kind, b.Own, trusted, class, c)
		}
		out[i] = Decision{Fact: *f, Disposition: d}
	}
	return out
}

// cause is what the facts of one thread in one cycle show about who moved
// its review decision.
type cause struct {
	account        bool // the session's own push or the account's review
	eligibleReview bool // a review by a wake-eligible author
}

// isReview reports whether f is a review its actor submitted. A dismissal
// is not: GitHub credits it to the dismissed review's author, who did
// nothing.
func isReview(f *differ.Fact) bool {
	return (f.Kind == differ.ReviewStateChanged && !dismissal(f)) ||
		(f.Kind == differ.ItemsAdded && f.ItemKind == forge.Review)
}

// dismissal reports whether f is a review dismissed, which a push can do
// as a side effect of branch protection; it never wakes.
func dismissal(f *differ.Fact) bool {
	return f.Kind == differ.ReviewStateChanged && f.Value == reviewDismissed
}

const reviewDismissed = "DISMISSED"

// table is the spec's wake and hold table for an owner binding on an own
// thread, or on a foreign thread that is trusted or whose fact a listed
// login caused.
func table(kind differ.FactKind, own, trusted bool, class AuthorClass, c cause) Disposition {
	wakeIf := func(ok bool) Disposition {
		if ok {
			return Wake
		}
		return Hold
	}
	switch kind {
	case differ.ItemsAdded, differ.ReviewStateChanged:
		return wakeIf(class == WakeEligible)
	case differ.ReviewDecisionChanged:
		return wakeIf(!c.account && (own || c.eligibleReview))
	case differ.StateChanged:
		return wakeIf(own || class == WakeEligible)
	case differ.CIFailing, differ.CIPassed:
		return wakeIf(own)
	case differ.HeadChanged:
		// The owner of an untrusted repository can push to the account's
		// branch there; the CI result on the new head still wakes.
		return wakeIf(own && trusted)
	}
	return Hold
}
