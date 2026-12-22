package policy

import (
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// Reason is why a fact was decided as it was, from a closed list. The zero
// value is no reason known.
type Reason int

// The reasons, each belonging to one disposition.
const (
	ReasonNone Reason = iota
	// Hold.
	ReasonUnconfigured
	ReasonWatched
	ReasonMuted
	ReasonDismissal
	ReasonUntrustedAuthor
	ReasonUntrustedNoAuthor
	ReasonAuthorNotListed
	ReasonNoAuthor
	ReasonNoAuthorForeign
	ReasonByAccount
	ReasonAccountCaused
	ReasonNoListedReview
	ReasonNotOwn
	ReasonUntrusted
	ReasonNeverWakes
	// Suppress.
	ReasonOwnPush
	ReasonOwnChange
	// Wake.
	ReasonOwnThread
	ReasonAuthorListed
	ReasonListedReview
)

var reasonWords = map[Reason]string{
	ReasonUnconfigured:      "its host is not configured",
	ReasonWatched:           "watched, not subscribed",
	ReasonMuted:             "muted thread",
	ReasonDismissal:         "a dismissed review",
	ReasonUntrustedAuthor:   "untrusted repository, and its author is not in the wake list",
	ReasonUntrustedNoAuthor: "untrusted repository, and no author is recorded for it",
	ReasonAuthorNotListed:   "its author is not in the wake list",
	ReasonNoAuthor:          "no author is recorded for it",
	ReasonNoAuthorForeign:   "no author is recorded for it, and the thread is not the account's own",
	ReasonByAccount:         "by the account itself",
	ReasonAccountCaused:     "the account's own push or review caused it",
	ReasonNoListedReview:    "no review by an author in the wake list beside it",
	ReasonNotOwn:            "not the account's own thread",
	ReasonUntrusted:         "untrusted repository",
	ReasonNeverWakes:        "this kind of change never wakes",
	ReasonOwnPush:           "the session's own push",
	ReasonOwnChange:         "the account's own change coming back",
	ReasonOwnThread:         "the account's own thread",
	ReasonAuthorListed:      "its author is in the wake list",
	ReasonListedReview:      "beside a review by an author in the wake list",
}

// String is the reason in fixed words; empty for ReasonNone.
func (r Reason) String() string { return reasonWords[r] }

// Disposition is the disposition r explains; zero for ReasonNone.
func (r Reason) Disposition() Disposition {
	switch {
	case r == ReasonNone:
		return 0
	case r < ReasonOwnPush:
		return Hold
	case r < ReasonOwnThread:
		return Suppress
	}
	return Wake
}

// Explain returns why each of decided, b's facts as DecideAll decided them,
// was decided so, in order: the rules DecideAll applied, judged again from
// the policy's configuration and push memory, with a head change taken as
// the session's own exactly when its decision suppressed it, so no git
// command runs again. A decision those rules would not make now, as when
// the push memory changed in between, is given ReasonNone.
func (p *Policy) Explain(decided []Decision, b registry.Binding) []Reason {
	out := make([]Reason, len(decided))
	host, path := b.Thread.Host, b.Thread.Repo
	h := p.host(host)
	if h == nil {
		for i := range decided {
			if decided[i].Disposition == Hold {
				out[i] = ReasonUnconfigured
			}
		}
		return out
	}
	decl := p.declOf(h)
	trusted := p.Trusted(host, path)
	ownHeads := make([]bool, len(decided))
	var c cause
	for i := range decided {
		f := &decided[i].Fact
		switch {
		case f.Kind == differ.HeadChanged:
			ownHeads[i] = decided[i].Disposition == Suppress
			c.account = c.account || ownHeads[i]
		case isReview(decl, f) && p.isViewer(f.Actor, h):
			c.account = true
		case isReview(decl, f) && p.Class(f.Actor, host, path) == WakeEligible:
			c.eligibleReview = true
		}
	}
	own := b.TreatedAsOwn()
	for i := range decided {
		f := &decided[i].Fact
		d, r := judge(decl, f, b, p.Class(f.Actor, host, path), ownHeads[i], own, trusted, c)
		if d == decided[i].Disposition {
			out[i] = r
		}
	}
	return out
}

// judge decides one of b's facts, f, by its author's class, whether a head
// change is the session's own, whether b treats the thread as the account's
// own, whether its path is trusted, and what the facts beside it show, and
// says why.
func judge(decl *forge.Declaration, f *differ.Fact, b registry.Binding, class AuthorClass, ownHead, own, trusted bool,
	c cause,
) (Disposition, Reason) {
	switch {
	case echo(*f, class, ownHead) && f.Kind == differ.HeadChanged:
		return Suppress, ReasonOwnPush
	case echo(*f, class, ownHead):
		return Suppress, ReasonOwnChange
	case b.Role != registry.Subscriber:
		return Hold, ReasonWatched
	case b.Muted:
		return Hold, ReasonMuted
	case dismissal(decl, f):
		return Hold, ReasonDismissal
	case !own && !trusted && class != WakeEligible && unauthored(f):
		return Hold, ReasonUntrustedNoAuthor
	case !own && !trusted && class != WakeEligible:
		return Hold, ReasonUntrustedAuthor
	}
	d := table(f.Kind, own, trusted, class, c)
	return d, tableReason(d, f, own, class, c)
}

// unauthored reports whether f records no author.
func unauthored(f *differ.Fact) bool { return f.Actor.Login == "" && !f.Actor.IsViewer }

// tableReason says why table decided d for f, by an author of class.
func tableReason(d Disposition, f *differ.Fact, own bool, class AuthorClass, c cause) Reason {
	wake := d == Wake
	switch f.Kind {
	case differ.ItemsAdded, differ.ReviewStateChanged, differ.StateChanged:
		switch {
		case wake && class == WakeEligible:
			return ReasonAuthorListed
		case wake:
			return ReasonOwnThread
		case class == Self:
			return ReasonByAccount
		case unauthored(f) && f.Kind == differ.StateChanged:
			return ReasonNoAuthorForeign
		case unauthored(f):
			return ReasonNoAuthor
		}
		return ReasonAuthorNotListed
	case differ.ReviewDecisionChanged:
		switch {
		case wake && own:
			return ReasonOwnThread
		case wake:
			return ReasonListedReview
		case c.account:
			return ReasonAccountCaused
		}
		return ReasonNoListedReview
	case differ.CIFailing, differ.CIPassed, differ.HeadChanged:
		switch {
		case wake:
			return ReasonOwnThread
		case !own:
			return ReasonNotOwn
		}
		return ReasonUntrusted
	}
	return ReasonNeverWakes
}
