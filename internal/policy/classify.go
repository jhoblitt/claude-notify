package policy

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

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

// Class classifies a as an author on a path of host, the same on every
// path but for push access: the account; a wake-login, wake-eligible; a
// bot, wake-eligible only with a login and when the host's wake list has
// AnyBot; anyone else with a login wake-eligible when the declaration marks
// a's standing Wakes, whatever the list holds, or when the list has
// AnyAccount or a's declared standing, or, on a host that declares
// forge.Access, has its WakesAs and a can push to path, except that one
// whose bot-ness is unknown needs AnyBot in the list too, since a bot could
// not wake without it. On a host the policy does not have, everyone is Other.
func (p *Policy) Class(a forge.Actor, host, path string) AuthorClass {
	class, _ := p.classify(a, host, path)
	return class
}

// classify is Class, also reporting whether a is wake-eligible by a
// standing the declaration marks Wakes.
func (p *Policy) classify(a forge.Actor, host, path string) (class AuthorClass, byStanding bool) {
	h := p.host(host)
	if h == nil {
		return Other, false
	}
	switch {
	case p.isViewer(a, h):
		return Self, false
	case listed(h.WakeLogins, a.Login):
		return WakeEligible, false
	case a.IsBot || listed(h.BotLogins, a.Login):
		if a.Login != "" && h.allows(AnyBot) {
			return WakeEligible, false
		}
		return Bot, false
	case a.Login != "" && h.standingWakes(a.Standing):
		if a.BotUnknown && !h.allows(AnyBot) {
			return Other, false
		}
		return WakeEligible, true
	case a.Login != "" && (h.allows(AnyAccount) || h.allowsStanding(a.Standing) ||
		(h.Decl.Access != nil && h.allows(h.Decl.Access.WakesAs) && p.canPush(a, h, path))):
		if a.BotUnknown && !h.allows(AnyBot) {
			return Other, false
		}
		return WakeEligible, false
	}
	return Other, false
}

// Named reports whether a digest may show a's login on a thread on a path
// of host, answered in one step from the host's lists and declaration, a's
// own fields and the push memory: a wake-login; a listed bot; or, on a
// trusted path, an author who is not a bot and whose standing the
// declaration marks Named, or who can push to path on a host that declares
// forge.Access, as a reports or as remembered. Whether a can wake a session
// plays no part. On a host the policy does not have, nobody is named.
func (p *Policy) Named(a forge.Actor, host, path string) bool {
	h := p.host(host)
	switch {
	case h == nil || a.Login == "":
		return false
	case listed(h.WakeLogins, a.Login):
		return true
	case a.IsBot || listed(h.BotLogins, a.Login):
		return listed(h.BotLogins, a.Login)
	case !p.Trusted(host, path):
		return false
	}
	if s, ok := h.Decl.StandingOf(a.Standing); ok && s.Named {
		return true
	}
	return h.Decl.Access != nil && p.canPush(a, h, path)
}

func (h *hostRules) allows(entry string) bool {
	return slices.Contains(h.WakeList, entry)
}

// standingWakes reports whether standing is one the host declares and marks
// Wakes.
func (h *hostRules) standingWakes(standing string) bool {
	s, ok := h.Decl.StandingOf(standing)
	return ok && s.Wakes
}

// allowsStanding reports whether standing is one the host declares and its
// wake list holds.
func (h *hostRules) allowsStanding(standing string) bool {
	_, ok := h.Decl.StandingOf(standing)
	return ok && h.allows(standing)
}

// IsViewer reports whether a is the account itself on host; on a host the
// policy does not have, only a's own flag says so.
func (p *Policy) IsViewer(a forge.Actor, host string) bool {
	return p.isViewer(a, p.host(host))
}

// WakeLogin reports whether login is on host's wake-logins list. It reads
// the configuration only.
func (p *Policy) WakeLogin(host, login string) bool {
	h := p.host(host)
	return h != nil && listed(h.WakeLogins, login)
}

// ListedBot reports whether login is on host's bot list. A bot the
// provider types as one but the developer did not list is not.
func (p *Policy) ListedBot(host, login string) bool {
	h := p.host(host)
	return h != nil && listed(h.BotLogins, login)
}

// isViewer reports whether a is the account on h, which may be nil.
func (p *Policy) isViewer(a forge.Actor, h *hostRules) bool {
	if a.IsViewer {
		return true
	}
	if h == nil {
		return false
	}
	v := p.viewerOf(h)
	return v != "" && strings.EqualFold(a.Login, v)
}

// canPush reports whether a was reported able to push to path on h, by a
// or as remembered. A push answer a carries wins over a remembered one.
func (p *Policy) canPush(a forge.Actor, h *hostRules, path string) bool {
	if a.CanPushKnown {
		return a.CanPush
	}
	if a.Login == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.pushes[keyPush(h.Name, path, a.Login)]
	return ok
}

// keyPush keys the memory on host's name as the policy holds it, and on
// path and login in lower case.
func keyPush(host, path, login string) pushKey {
	return pushKey{host, strings.ToLower(path), strings.ToLower(login)}
}

// RememberPush records whether the provider reported login able to push to
// path on host, as of now. A report of no access forgets an earlier one.
// Only a host that declares forge.Access remembers. Call it for each review
// whose author's push access is known, before DecideAll on the same cycle's
// facts.
func (p *Policy) RememberPush(host, path, login string, canPush bool, now time.Time) {
	h := p.host(host)
	if login == "" || h == nil || h.Decl.Access == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(now)
	k := keyPush(h.Name, path, login)
	if canPush {
		p.pushes[k] = now
	} else {
		delete(p.pushes, k)
	}
}

// Expire forgets, as of now, push access last confirmed its host's
// forge.Access.Remember or more ago, and wakes outside every budget window.
// Class reads no clock, so remembered push access lapses only here and in
// RememberPush; call Expire once per cycle.
func (p *Policy) Expire(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(now)
}

func (p *Policy) expire(now time.Time) {
	for k, at := range p.pushes {
		h := p.hostNamed(k.host)
		if h == nil || h.Decl.Access == nil || now.Sub(at) >= h.Decl.Access.Remember {
			delete(p.pushes, k)
		}
	}
	p.expireBudgets(now)
}

// hostNamed returns the host whose name is exactly name; nil when the
// policy has none.
func (p *Policy) hostNamed(name string) *hostRules {
	for _, h := range p.hosts {
		if h.Name == name {
			return h
		}
	}
	return nil
}

// DecideAll decides each of facts, which are b's, in input order. dir is
// the session's working directory, where an ordinary push's new head is
// looked for; empty when unknown. A review-decision change carries no
// actor, so it is judged by the facts beside it: it holds when they show
// a head change judged the session's own or a review by the account, and
// on a foreign thread it wakes only beside a review by a wake-eligible
// author. A recorded derived subject and a subject the account committed
// to are decided as the account's own threads, and so is every binding of
// a kind the declaration marks DecidedAsOwn. The rules are those of the
// binding's host; on a host the policy lacks, every fact holds.
func (p *Policy) DecideAll(ctx context.Context, facts []differ.Fact, b registry.Binding, dir string) []Decision {
	host, path := b.Thread.Host, b.Thread.Repo
	h := p.host(host)
	if h == nil {
		return holdAll(facts)
	}
	decl := p.declOf(h)
	trusted := p.Trusted(host, path)
	ownHeads := make([]bool, len(facts))
	var c cause
	for i := range facts {
		f := &facts[i]
		switch {
		case f.Kind == differ.HeadChanged:
			ownHeads[i] = p.ownHead(ctx, *f, h, dir)
			c.account = c.account || ownHeads[i]
		case isReview(decl, f) && p.isViewer(f.Actor, h):
			c.account = true
		case isReview(decl, f) && p.Class(f.Actor, host, path) == WakeEligible:
			c.eligibleReview = true
		}
	}
	own := decidedAsOwn(decl, b)
	out := make([]Decision, len(facts))
	for i := range facts {
		f := &facts[i]
		class, byStanding := p.classify(f.Actor, host, path)
		d, _ := judge(decl, f, b, author{class, byStanding}, ownHeads[i], own, trusted, c)
		out[i] = Decision{Fact: *f, Disposition: d}
	}
	return out
}

// decidedAsOwn reports whether every rule that asks decides b as the
// account's own thread: b treats it so, or decl marks b's kind DecidedAsOwn.
func decidedAsOwn(decl *forge.Declaration, b registry.Binding) bool {
	return b.TreatedAsOwn() || decl.KindOf(b.Kind).DecidedAsOwn
}

func holdAll(facts []differ.Fact) []Decision {
	out := make([]Decision, len(facts))
	for i := range facts {
		out[i] = Decision{Fact: facts[i], Disposition: Hold}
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
// is not: the provider credits it to the dismissed review's author, who did
// nothing.
func isReview(decl *forge.Declaration, f *differ.Fact) bool {
	return (f.Kind == differ.ReviewStateChanged && !dismissal(decl, f)) ||
		(f.Kind == differ.ItemsAdded && f.ItemKind == forge.Review)
}

// dismissal reports whether f is a review moved to a verdict decl marks
// Imposed, such as GitHub's dismissal, which a push can do as a side effect
// of branch protection; it never wakes.
func dismissal(decl *forge.Declaration, f *differ.Fact) bool {
	return f.Kind == differ.ReviewStateChanged && decl.VerdictOf(f.Value).Imposed
}

// table is the spec's wake and hold table for a subscriber binding on an own
// thread, or on a foreign thread that is trusted or whose fact a
// wake-eligible author caused.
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
