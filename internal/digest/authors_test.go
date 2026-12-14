package digest_test

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// The repositories the policy in factLines trusts and does not.
const (
	trustedRepo   = "trusted-org/widget"
	untrustedRepo = "stranger/gadget"
)

// githubPolicy is a policy whose one host is github.com, configured by cfg
// as the top-level keys configure it, for the account login.
func githubPolicy(cfg policy.Config, login string, finder policy.CommitFinder) *policy.Policy {
	p := policy.New([]policy.Host{policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), cfg)},
		cfg.Budgets, finder)
	p.SetViewer("github.com", login)
	return p
}

// factLines builds one own pull request in trustedRepo, or untrustedRepo,
// with the real policy as the authors: "friend" on the wake-logins,
// "ci-helper" on the bot list, any account allowed to wake, push access
// remembered for "remembered" in both repositories, and remembered then
// forgotten for "forgotten". It returns the fact lines.
func factLines(trusted bool, facts ...differ.Fact) []string {
	GinkgoHelper()
	pol := githubPolicy(policy.Config{
		TrustedRepos:     []string{"trusted-org"},
		WakeLogins:       []string{"friend"},
		BotLogins:        []string{"ci-helper"},
		WakeAssociations: []string{policy.AnyAccount, policy.AnyBot},
	}, "me", nil)
	for _, repo := range []string{trustedRepo, untrustedRepo} {
		pol.RememberPush("github.com", repo, "remembered", true, asOf)
		pol.RememberPush("github.com", repo, "forgotten", true, asOf)
		pol.RememberPush("github.com", repo, "forgotten", false, asOf.Add(time.Minute))
	}
	repo := untrustedRepo
	if trusted {
		repo = trustedRepo
	}
	e := digest.Entry{Binding: ownPR(repo, 5), Trusted: trusted, Facts: facts}
	d := digest.Build([]digest.Entry{e}, pol, token, options())
	var out []string
	for l := range strings.SplitSeq(d.Text, "\n") {
		if s, ok := strings.CutPrefix(l, "- "); ok {
			out = append(out, s)
		}
	}
	return out
}

func commentBy(a forge.Actor, n int) differ.Fact {
	return differ.Fact{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: n, Actor: a}
}

// pushReported is an author whose item reports push access.
var pushReported = forge.Actor{Login: "pusher", Standing: "NONE", CanPush: true, CanPushKnown: true}

var _ = Describe("how an author is shown", func() {
	DescribeTable("in a comment, a review and a state line",
		func(trusted bool, a forge.Actor, want string) {
			Expect(factLines(trusted,
				commentBy(a, 1),
				differ.Fact{Kind: differ.ReviewStateChanged, Value: "APPROVED", Actor: a},
				differ.Fact{Kind: differ.StateChanged, Value: "CLOSED", Actor: a},
			)).To(Equal([]string{
				"1 new comment from " + want + ".",
				"Review by " + want + ": APPROVED.",
				"Closed by " + want + ".",
			}))
		},
		// Repository not trusted: every author but a listed one in fixed words.
		Entry("an owner, not trusted", false, forge.Actor{Login: "boss", Standing: "OWNER"},
			"a maintainer of the repository (owner)"),
		Entry("a member, not trusted", false, forge.Actor{Login: "maint", Standing: "MEMBER"},
			"a maintainer of the repository (member)"),
		Entry("a collaborator, not trusted", false, forge.Actor{Login: "collab", Standing: "COLLABORATOR"},
			"a maintainer of the repository (collaborator)"),
		Entry("push reported on the item, not trusted", false, pushReported, "a maintainer of the repository"),
		Entry("push remembered, not on the item, not trusted", false, forge.Actor{Login: "remembered"}, "another account"),
		Entry("a contributor, not trusted", false, forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"},
			"a contributor"),
		Entry("a first-time contributor, not trusted", false,
			forge.Actor{Login: "newbie", Standing: "FIRST_TIME_CONTRIBUTOR"}, "a first-time contributor"),
		Entry("a first-timer, not trusted", false, forge.Actor{Login: "newer", Standing: "FIRST_TIMER"},
			"a first-time contributor"),
		Entry("a mannequin", false, forge.Actor{Login: "imported", Standing: "MANNEQUIN"}, "another account"),
		Entry("an author with no association", false, forge.Actor{Login: "rando", Standing: "NONE"}, "another account"),
		Entry("an association outside the vocabulary", false, forge.Actor{Login: "odd", Standing: forge.Unknown},
			"another account"),
		Entry("an actor GitHub gave no association for", false, forge.Actor{Login: "closer"}, "another account"),
		Entry("a bot nobody listed", false, forge.Actor{Login: "dependabot[bot]", IsBot: true}, "a bot"),
		Entry("a listed bot, not trusted", false, forge.Actor{Login: "ci-helper"}, "@ci-helper (bot)"),
		Entry("a wake-login, not trusted", false, forge.Actor{Login: "friend", Standing: "MEMBER"}, "@friend (member)"),
		Entry("the account", false, forge.Actor{Login: "me", IsViewer: true, Standing: "OWNER"}, "you"),

		// Trusted repository: maintainers by the item's own fields are named.
		Entry("an owner, trusted", true, forge.Actor{Login: "boss", Standing: "OWNER"}, "@boss (owner)"),
		Entry("a member, trusted", true, forge.Actor{Login: "maint", Standing: "MEMBER"}, "@maint (member)"),
		Entry("a collaborator, trusted", true, forge.Actor{Login: "collab", Standing: "COLLABORATOR"},
			"@collab (collaborator)"),
		Entry("push reported on the item, trusted", true, pushReported, "@pusher"),
		Entry("push remembered, not on the item, trusted", true, forge.Actor{Login: "remembered"}, "@remembered"),
		Entry("push remembered then forgotten, trusted", true, forge.Actor{Login: "forgotten"}, "another account"),
		Entry("push remembered, but the item reports none, trusted", true,
			forge.Actor{Login: "remembered", Standing: "NONE", CanPushKnown: true}, "another account"),
		Entry("no push reported or remembered, trusted", true,
			forge.Actor{Login: "pusher", Standing: "NONE", CanPushKnown: true}, "another account"),
		Entry("a contributor, trusted, though allowed to wake", true,
			forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"}, "a contributor"),
		Entry("a first-time contributor, trusted", true,
			forge.Actor{Login: "newbie", Standing: "FIRST_TIME_CONTRIBUTOR"}, "a first-time contributor"),
		Entry("an author with no association, trusted", true, forge.Actor{Login: "rando", Standing: "NONE"},
			"another account"),
		Entry("a bot nobody listed that is a member, trusted", true,
			forge.Actor{Login: "dependabot[bot]", IsBot: true, Standing: "MEMBER"}, "a bot"),
		Entry("a wake-login, trusted", true, forge.Actor{Login: "friend"}, "@friend"),
	)

	It("names a merge in a trusted repository by an actor with no association whose push access is remembered", func() {
		merged := func(login string) differ.Fact {
			return differ.Fact{Kind: differ.StateChanged, Value: "MERGED", Actor: forge.Actor{Login: login}}
		}

		Expect(factLines(true, merged("remembered"))).To(Equal([]string{"Merged by @remembered."}))
		Expect(factLines(false, merged("remembered"))).To(Equal([]string{"Merged by another account."}))
		Expect(factLines(true, merged("forgotten"))).To(Equal([]string{"Merged by another account."}))
	})

	It("counts the authors described alike, and never merges different descriptions", func() {
		Expect(factLines(false,
			commentBy(forge.Actor{Login: "boss", Standing: "OWNER"}, 1),
			commentBy(forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"}, 2),
			commentBy(forge.Actor{Login: "rando", Standing: "NONE"}, 1),
			commentBy(forge.Actor{Login: "maint", Standing: "MEMBER"}, 2),
			commentBy(forge.Actor{Login: "newbie", Standing: "FIRST_TIME_CONTRIBUTOR"}, 1),
			commentBy(forge.Actor{Login: "newer", Standing: "FIRST_TIMER"}, 1),
			commentBy(forge.Actor{Login: "closer"}, 1),
			commentBy(forge.Actor{Login: "dependabot[bot]", IsBot: true}, 1),
			commentBy(forge.Actor{Login: "renovate[bot]", IsBot: true}, 3),
			commentBy(forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"}, 1),
			commentBy(forge.Actor{Login: "friend"}, 1),
		)).To(Equal([]string{
			"3 new comments from 2 maintainers of the repository.",
			"3 new comments from a contributor.",
			"2 new comments from 2 other accounts.",
			"2 new comments from 2 first-time contributors.",
			"4 new comments from 2 bots.",
			"1 new comment from @friend.",
		}))
	})
})
