package policy_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// The made-up advisory the advisory specs decide, in a repository the
// account octo neither owns nor trusts, and the authors of its facts.
var (
	advisoryThread = forge.ThreadRef{Host: "github.com", Repo: "o/r", Space: github.AdvisorySpace, Ident: "GHSA-2c3m-9v4x-q7rw"}
	octo           = forge.Actor{Login: "octo", Standing: "ADVISORY_COLLABORATOR"}
	reporter       = forge.Actor{Login: "reporter", Standing: "ADVISORY_COLLABORATOR"}
	member1        = forge.Actor{Login: "member1", Standing: "MEMBER"}
	pal            = forge.Actor{Login: "pal", Standing: "NONE"}
	collabBot      = forge.Actor{Login: "ci[bot]", IsBot: true, Standing: "ADVISORY_COLLABORATOR"}
)

// The dispositions of the advisory's two unmuted subscribers, its muted one
// and its watcher, in that order, for a fact that wakes and for one that
// does not.
var (
	wakesUnmuted = []policy.Disposition{policy.Wake, policy.Wake, policy.Hold, policy.Hold}
	holdsAll     = []policy.Disposition{policy.Hold, policy.Hold, policy.Hold, policy.Hold}
)

// advisoryPolicy is github.com's policy for the account octo, with pal on the
// wake-logins and wake as its wake list.
func advisoryPolicy(wake ...string) *policy.Policy {
	if wake == nil {
		wake = []string{}
	}
	return githubPolicy(policy.Config{WakeLogins: []string{"pal"}, WakeAssociations: wake}, "octo", nil)
}

// advisoryBinding is session's subscriber binding of the advisory, which the
// account did not create.
func advisoryBinding(session string) registry.Binding {
	return registry.Binding{
		Thread: advisoryThread, NodeID: "R_kgDOr/GHSA-2c3m-9v4x-q7rw", RepoID: "R_kgDOr", Kind: forge.Advisory,
		Session: session, Role: registry.Subscriber,
	}
}

// advisoryComment is one new comment on the advisory by a.
func advisoryComment(a forge.Actor) differ.Fact {
	return differ.Fact{Kind: differ.ItemsAdded, Thread: advisoryThread, ItemKind: forge.Comment, Count: 1, Actor: a}
}

// advisoryState is the advisory's change into state, which names no one.
func advisoryState(state string) differ.Fact {
	return differ.Fact{Kind: differ.StateChanged, Thread: advisoryThread, Value: state}
}

var _ = Describe("a security advisory", func() {
	DescribeTable("its authors' classes",
		func(wake []string, a forge.Actor, want policy.AuthorClass) {
			Expect(advisoryPolicy(wake...).Class(a, "github.com", advisoryThread.Repo)).To(Equal(want), "actor %+v", a)
		},
		Entry("the account, a collaborator on it", []string{"OWNER"}, octo, policy.Self),
		Entry("a collaborator on it", []string{"OWNER"}, reporter, policy.WakeEligible),
		Entry("a collaborator on it, with an empty wake list", []string{}, reporter, policy.WakeEligible),
		Entry("a bot collaborating on it, without BOT", []string{"OWNER"}, collabBot, policy.Bot),
		Entry("a bot collaborating on it, with BOT", []string{"OWNER", policy.AnyBot}, collabBot, policy.WakeEligible),
		Entry("a collaborator on it whose bot-ness is unknown, without BOT", []string{"OWNER"},
			forge.Actor{Login: "reporter", Standing: "ADVISORY_COLLABORATOR", BotUnknown: true}, policy.Other),
		Entry("a collaborator on it whose bot-ness is unknown, with BOT", []string{"OWNER", policy.AnyBot},
			forge.Actor{Login: "reporter", Standing: "ADVISORY_COLLABORATOR", BotUnknown: true}, policy.WakeEligible),
		Entry("a member who does not collaborate on it", []string{"OWNER"}, member1, policy.Other),
		Entry("a member who does not collaborate on it, with wake: [MEMBER]", []string{"MEMBER"}, member1,
			policy.WakeEligible),
		Entry("a wake-login with no association", []string{"OWNER"}, pal, policy.WakeEligible),
		Entry("the standing with no login", []string{"OWNER"}, forge.Actor{Standing: "ADVISORY_COLLABORATOR"},
			policy.Other),
	)

	DescribeTable("whom a digest names, on a path trusted and on one not",
		func(a forge.Actor, trusted, untrusted bool) {
			p := advisoryPolicy("OWNER")
			Expect(p.Named(a, "github.com", "octo/demo")).To(Equal(trusted), "trusted")
			Expect(p.Named(a, "github.com", advisoryThread.Repo)).To(Equal(untrusted), "not trusted")
		},
		Entry("a collaborator on it", reporter, true, false),
		Entry("a bot collaborating on it", collabBot, false, false),
	)

	It("is no entry a wake list takes, which then words its refusal as before", func() {
		_, err := policy.ParseWakeList(github.Declaration(), []string{"advisory_collaborator"})
		Expect(err).To(MatchError(`invalid wake association: "advisory_collaborator" is not one of ` +
			"OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR, FIRST_TIMER, MANNEQUIN, NONE, ANY or BOT"))
	})

	DescribeTable("words why each fact on it is decided as it is, in a repository not trusted",
		func(f differ.Fact, want string) {
			p := advisoryPolicy("OWNER")
			b := advisoryBinding("sess-1")
			reasons := p.Explain(p.DecideAll(context.Background(), []differ.Fact{f}, b, ""), b)
			Expect(reasons).To(HaveLen(1))
			Expect(reasons[0].String()).To(Equal(want))
		},
		Entry("a collaborator's comment", advisoryComment(reporter), "its author's standing on the thread always wakes"),
		Entry("a wake-login's comment", advisoryComment(pal), "its author is in the wake list"),
		Entry("a bot's comment, with BOT absent", advisoryComment(collabBot), "its author is not in the wake list"),
		Entry("the account's own comment", advisoryComment(octo), "by the account itself"),
		Entry("its publication", advisoryState("PUBLISHED"), "the account's own thread"),
	)

	It("gives its standing's reason to a wake by that rule alone, never to one by the wake list or to a fact with no author",
		func() {
			p := advisoryPolicy("OWNER", policy.AnyBot, policy.AnyAccount)
			b := advisoryBinding("sess-1")
			facts := []differ.Fact{
				advisoryComment(reporter), advisoryComment(collabBot), advisoryComment(member1),
				advisoryComment(forge.Actor{Login: "pal", Standing: "ADVISORY_COLLABORATOR"}),
				advisoryState("WITHDRAWN"),
			}
			var got []string
			for _, r := range p.Explain(p.DecideAll(context.Background(), facts, b, ""), b) {
				got = append(got, r.String())
			}
			Expect(got).To(Equal([]string{
				"its author's standing on the thread always wakes",
				"its author is in the wake list",
				"its author is in the wake list",
				"its author is in the wake list",
				"the account's own thread",
			}))
		})

	Describe("decided for three subscribers, one muted, and a watcher, in a repository not trusted", func() {
		var (
			p        *policy.Policy
			bindings []registry.Binding
		)

		BeforeEach(func() {
			p = advisoryPolicy("OWNER")
			muted := advisoryBinding("sess-3")
			muted.Muted = true
			watcher := advisoryBinding("sess-4")
			watcher.Role = registry.Watcher
			bindings = []registry.Binding{advisoryBinding("sess-1"), advisoryBinding("sess-2"), muted, watcher}
		})

		// decide returns each binding's disposition of f, in order.
		decide := func(f differ.Fact) []policy.Disposition {
			GinkgoHelper()
			out := make([]policy.Disposition, len(bindings))
			for i, b := range bindings {
				got := p.DecideAll(context.Background(), []differ.Fact{f}, b, "")
				Expect(got).To(HaveLen(1))
				out[i] = got[0].Disposition
			}
			return out
		}

		It("holds the account's own comment for all", func() {
			Expect(decide(advisoryComment(octo))).To(Equal(holdsAll))
		})

		It("wakes the unmuted subscribers for a collaborator's comment, and holds the muted one and the watcher", func() {
			Expect(decide(advisoryComment(reporter))).To(Equal(wakesUnmuted))
		})

		It("decides a comment by a member who does not collaborate by the configured list", func() {
			Expect(decide(advisoryComment(member1))).To(Equal(holdsAll))
			p = advisoryPolicy("MEMBER")
			Expect(decide(advisoryComment(member1))).To(Equal(wakesUnmuted))
		})

		It("decides a bot collaborating on it by BOT", func() {
			Expect(decide(advisoryComment(collabBot))).To(Equal(holdsAll))
			p = advisoryPolicy("OWNER", policy.AnyBot)
			Expect(decide(advisoryComment(collabBot))).To(Equal(wakesUnmuted))
		})

		It("wakes the unmuted subscribers for each state change, which names no one", func() {
			for _, state := range []string{"TRIAGE", "DRAFT", "PUBLISHED", "CLOSED", "WITHDRAWN"} {
				Expect(decide(advisoryState(state))).To(Equal(wakesUnmuted), state)
			}
		})

		It("decides a pull request in the same repository, in the same call's policy, as before", func() {
			pr := registry.Binding{
				Thread: forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 7}, Kind: forge.Change,
				Session: "sess-1", Role: registry.Subscriber,
			}
			facts := []differ.Fact{
				{
					Kind: differ.ItemsAdded, Thread: pr.Thread, ItemKind: forge.Comment, Count: 1,
					Actor: forge.Actor{Login: "reporter", Standing: "NONE"},
				},
				{Kind: differ.ItemsAdded, Thread: pr.Thread, ItemKind: forge.Comment, Count: 1, Actor: member1},
				{Kind: differ.ItemsAdded, Thread: pr.Thread, ItemKind: forge.Comment, Count: 1, Actor: pal},
				{Kind: differ.StateChanged, Thread: pr.Thread, Value: "MERGED"},
				{Kind: differ.CIFailing, Thread: pr.Thread},
			}
			Expect(decide(advisoryComment(reporter))).To(Equal(wakesUnmuted))
			got := p.DecideAll(context.Background(), facts, pr, "")
			want := []policy.Disposition{policy.Hold, policy.Hold, policy.Wake, policy.Hold, policy.Hold}
			Expect(got).To(HaveLen(len(want)))
			for i := range got {
				Expect(got[i].Disposition).To(Equal(want[i]), "fact %d", i)
			}
		})
	})
})
