package policy_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("Trusted", func() {
	var p *policy.Policy

	BeforeEach(func() {
		p = newPolicy(&policyfakes.FakeCommitFinder{})
	})

	DescribeTable("a repository's trust",
		func(repo string, want bool) {
			Expect(p.Trusted("github.com", repo)).To(Equal(want), "repo %q", repo)
		},
		Entry("listed owner", "trusted-org/widget", true),
		Entry("listed owner in another case", "Trusted-Org/anything", true),
		Entry("listed repository", listedRepo, true),
		Entry("another repository of a listed repository's owner", "solo/other", false),
		Entry("the account's own repository, unlisted", "me/tool", true),
		Entry("the account's own repository in another case", "ME/tool", true),
		Entry("a stranger's repository", "stranger/gadget", false),
		Entry("an owner whose name extends a listed owner", "trusted-org-fork/widget", false),
		Entry("an empty name", "", false),
	)

	It("trusts no repository on an empty owner when the viewer login is empty", func() {
		p = githubPolicy(policy.Config{}, "", &policyfakes.FakeCommitFinder{})
		Expect(p.Trusted("github.com", "/widget")).To(BeFalse())
	})
})

var _ = Describe("Class", func() {
	var p *policy.Policy

	BeforeEach(func() {
		p = newPolicy(&policyfakes.FakeCommitFinder{})
	})

	DescribeTable("an author's class",
		func(a forge.Actor, repo string, want policy.AuthorClass) {
			Expect(p.Class(a, "github.com", repo)).To(Equal(want), "actor %+v in %q", a, repo)
		},
		Entry("the viewer flag", forge.Actor{Login: "alias", IsViewer: true}, strangeRepo, policy.Self),
		Entry("the viewer login without the flag", forge.Actor{Login: "ME"}, strangeRepo, policy.Self),
		Entry("the viewer even when listed as a bot",
			forge.Actor{Login: viewer, IsViewer: true, IsBot: true}, trustedRepo, policy.Self),
		Entry("a GitHub-typed bot", typedBot, trustedRepo, policy.Bot),
		Entry("a listed bot that is also a collaborator",
			forge.Actor{Login: "ci-helper", Standing: "COLLABORATOR"}, trustedRepo, policy.Bot),
		Entry("a listed bot in another case", forge.Actor{Login: "CI-Helper"}, trustedRepo, policy.Bot),
		Entry("a typed bot listed as wake-eligible",
			forge.Actor{Login: "friend", IsBot: true}, strangeRepo, policy.WakeEligible),
		Entry("a listed login anywhere", listed, strangeRepo, policy.WakeEligible),
		Entry("a member in a trusted repository", member, trustedRepo, policy.WakeEligible),
		Entry("an owner in a trusted repository",
			forge.Actor{Login: "boss", Standing: "OWNER"}, trustedRepo, policy.WakeEligible),
		Entry("a collaborator in a trusted repository",
			forge.Actor{Login: "collab", Standing: "COLLABORATOR"}, trustedRepo, policy.WakeEligible),
		Entry("a member of the account's own repository", member, accountRepo, policy.WakeEligible),
		Entry("a member outside trusted repositories", member, strangeRepo, policy.WakeEligible),
		Entry("a contributor in a trusted repository",
			forge.Actor{Login: "drive-by", Standing: "CONTRIBUTOR"}, trustedRepo, policy.Other),
		Entry("a review author who can push in a trusted repository",
			forge.Actor{Login: "secret-maint", Standing: "NONE", CanPush: true, CanPushKnown: true},
			trustedRepo, policy.WakeEligible),
		Entry("a review author who can push outside trusted repositories",
			forge.Actor{Login: "secret-maint", Standing: "NONE", CanPush: true, CanPushKnown: true},
			strangeRepo, policy.WakeEligible),
		Entry("a stranger", stranger, trustedRepo, policy.Other),
		Entry("no actor", nobody, trustedRepo, policy.Other),
	)

	DescribeTable("whether a login is a listed bot",
		func(login string, want bool) {
			Expect(p.ListedBot("github.com", login)).To(Equal(want), "login %q", login)
		},
		Entry("a listed bot", "ci-helper", true),
		Entry("a listed bot in another case", "CI-Helper", true),
		Entry("a bot GitHub types but nobody listed", typedBot.Login, false),
		Entry("a wake-eligible login", listed.Login, false),
		Entry("an empty login", "", false),
	)

	DescribeTable("an actor whose bot-ness is unknown wakes through ANY or a standing only beside BOT, and every "+
		"class of the same actor with it known is unchanged",
		func(wake []string, a forge.Actor, known, unknown policy.AuthorClass) {
			const host = "toy.test"
			p = policy.New([]policy.Host{{
				Name: host, Web: "https://toy.test", Decl: toy.New().Declaration(), WakeList: wake,
				WakeLogins: []string{"pal"}, BotLogins: []string{"helper"},
			}}, policy.Budgets{}, nil)
			p.SetViewer(host, viewer)

			Expect(p.Class(a, host, "fleet/boat")).To(Equal(known), "bot-ness known")
			a.BotUnknown = true
			Expect(p.Class(a, host, "fleet/boat")).To(Equal(unknown), "bot-ness unknown")
		},
		Entry("ANY", []string{policy.AnyAccount}, forge.Actor{Login: "ann", Standing: "none"},
			policy.WakeEligible, policy.Other),
		Entry("ANY and BOT", []string{policy.AnyAccount, policy.AnyBot}, forge.Actor{Login: "ann", Standing: "none"},
			policy.WakeEligible, policy.WakeEligible),
		Entry("a listed standing", []string{"captain"}, forge.Actor{Login: "ann", Standing: "captain"},
			policy.WakeEligible, policy.Other),
		Entry("a listed standing and BOT", []string{"captain", policy.AnyBot}, forge.Actor{Login: "ann", Standing: "captain"},
			policy.WakeEligible, policy.WakeEligible),
		Entry("a standing not listed", []string{"captain"}, forge.Actor{Login: "ann", Standing: "deckhand"},
			policy.Other, policy.Other),
		Entry("a wake-login", []string{policy.AnyAccount}, forge.Actor{Login: "pal", Standing: "none"},
			policy.WakeEligible, policy.WakeEligible),
		Entry("the account", []string{policy.AnyAccount}, forge.Actor{Login: viewer},
			policy.Self, policy.Self),
		Entry("a typed bot", []string{policy.AnyAccount}, forge.Actor{Login: "robo", IsBot: true},
			policy.Bot, policy.Bot),
		Entry("a typed bot beside BOT", []string{policy.AnyAccount, policy.AnyBot}, forge.Actor{Login: "robo", IsBot: true},
			policy.WakeEligible, policy.WakeEligible),
		Entry("a listed bot", []string{"captain"}, forge.Actor{Login: "helper", Standing: "captain"},
			policy.Bot, policy.Bot),
		Entry("no login", []string{policy.AnyAccount, policy.AnyBot}, forge.Actor{Standing: "captain"},
			policy.Other, policy.Other),
	)

	Describe("remembered push access", func() {
		var t0 time.Time
		var plain forge.Actor

		BeforeEach(func() {
			t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			plain = forge.Actor{Login: "secret-maint", Standing: "NONE"}
		})

		It("makes a NONE author wake-eligible in the trusted repository it was reported for", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
			Expect(p.Class(plain, "github.com", "trusted-org/other")).To(Equal(policy.Other))
		})

		It("matches the login and repository in any case", func() {
			p.RememberPush("github.com", "Trusted-Org/Widget", "Secret-Maint", true, t0)
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
		})

		It("counts in a repository that is not trusted too", func() {
			p.RememberPush("github.com", strangeRepo, "secret-maint", true, t0)
			Expect(p.Class(plain, "github.com", strangeRepo)).To(Equal(policy.WakeEligible))
		})

		It("lasts until 90 days after it was last confirmed", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			p.Expire(t0.Add(89 * 24 * time.Hour))
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
			p.Expire(t0.Add(90 * 24 * time.Hour))
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.Other))
		})

		It("restarts the 90 days on a later confirmation", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0.Add(60*24*time.Hour))
			p.Expire(t0.Add(100 * 24 * time.Hour))
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
		})

		It("is expired by a later RememberPush for anyone", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			p.RememberPush("github.com", trustedRepo, "someone-else", true, t0.Add(91*24*time.Hour))
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.Other))
		})

		It("is corrected by a later review reporting no push access", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			p.RememberPush("github.com", trustedRepo, "secret-maint", false, t0.Add(time.Hour))
			Expect(p.Class(plain, "github.com", trustedRepo)).To(Equal(policy.Other))
		})

		It("yields to a push answer the actor itself carries", func() {
			p.RememberPush("github.com", trustedRepo, "secret-maint", true, t0)
			revoked := plain
			revoked.CanPushKnown = true
			Expect(p.Class(revoked, "github.com", trustedRepo)).To(Equal(policy.Other))
		})

		It("ignores an empty login", func() {
			p.RememberPush("github.com", trustedRepo, "", true, t0)
			Expect(p.Class(nobody, "github.com", trustedRepo)).To(Equal(policy.Other))
		})
	})
})

var _ = Describe("DecideAll", func() {
	var (
		p      *policy.Policy
		finder *policyfakes.FakeCommitFinder
		ctx    context.Context
	)

	BeforeEach(func() {
		finder = &policyfakes.FakeCommitFinder{}
		p = newPolicy(finder)
		ctx = context.Background()
	})

	decideOne := func(b registry.Binding, f differ.Fact) policy.Disposition {
		got := p.DecideAll(ctx, []differ.Fact{f}, b, sessionDir)
		Expect(got).To(HaveLen(1))
		Expect(got[0].Fact).To(Equal(f))
		return got[0].Disposition
	}

	withValue := func(f differ.Fact, v string) differ.Fact {
		f.Value = v
		return f
	}
	withItems := func(f differ.Fact, kind forge.ItemKind) differ.Fact {
		f.ItemKind, f.Count = kind, 2
		return f
	}
	forcePush := func(repo string, a forge.Actor) differ.Fact {
		f := fact(differ.HeadChanged, repo, a)
		f.Value, f.HeadOID = differ.ValueForcePushed, headOID
		return f
	}
	// plainPush is a push the session's repository does not have: the
	// fake finder answers false unless a spec says otherwise.
	plainPush := func(repo string) differ.Fact {
		f := fact(differ.HeadChanged, repo, nobody)
		f.Value, f.HeadOID = differ.ValuePushed, headOID
		return f
	}

	DescribeTable("the wake and hold table",
		func(repo string, own bool, f differ.Fact, want policy.Disposition) {
			Expect(decideOne(subscriberBinding(repo, own), f)).To(Equal(want))
		},
		// Wake, own threads.
		Entry("own: first CI failure", trustedRepo, true,
			fact(differ.CIFailing, trustedRepo, nobody), policy.Wake),
		Entry("own: all green", trustedRepo, true,
			fact(differ.CIPassed, trustedRepo, nobody), policy.Wake),
		Entry("own: head force-pushed by another account", trustedRepo, true,
			forcePush(trustedRepo, stranger), policy.Wake),
		Entry("own: head pushed outside the session", trustedRepo, true,
			plainPush(trustedRepo), policy.Wake),
		Entry("own: review decision changed", trustedRepo, true,
			withValue(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "APPROVED"), policy.Wake),
		Entry("own: closed by a stranger", trustedRepo, true,
			withValue(fact(differ.StateChanged, trustedRepo, stranger), "CLOSED"), policy.Wake),
		Entry("own: merged with no recorded actor", trustedRepo, true,
			withValue(fact(differ.StateChanged, trustedRepo, nobody), "MERGED"), policy.Wake),
		Entry("own: closed by the account", trustedRepo, true,
			withValue(fact(differ.StateChanged, trustedRepo, self), "CLOSED"), policy.Wake),
		Entry("own: comment by a member", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.Comment), policy.Wake),
		Entry("own: inline comments by a member", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.InlineComment), policy.Wake),
		Entry("own: review by a member", trustedRepo, true,
			withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "CHANGES_REQUESTED"), policy.Wake),
		Entry("own, untrusted repository: CI failure", strangeRepo, true,
			fact(differ.CIFailing, strangeRepo, nobody), policy.Wake),
		Entry("own, untrusted repository: reopened", strangeRepo, true,
			withValue(fact(differ.StateChanged, strangeRepo, stranger), "OPEN"), policy.Wake),
		Entry("own, untrusted repository: review decision changed", strangeRepo, true,
			withValue(fact(differ.ReviewDecisionChanged, strangeRepo, nobody), "APPROVED"), policy.Wake),
		Entry("own, untrusted repository: comment by a listed login", strangeRepo, true,
			withItems(fact(differ.ItemsAdded, strangeRepo, listed), forge.Comment), policy.Wake),
		Entry("own: comment by a GitHub-typed bot listed as wake-eligible", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, forge.Actor{Login: "friend", IsBot: true}), forge.Comment),
			policy.Wake),

		// Wake, foreign threads in trusted repositories.
		Entry("foreign, trusted: comment by a member", trustedRepo, false,
			withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.Comment), policy.Wake),
		Entry("foreign, trusted: review by a member", trustedRepo, false,
			withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "APPROVED"), policy.Wake),
		Entry("foreign, trusted: merged by a member", trustedRepo, false,
			withValue(fact(differ.StateChanged, trustedRepo, member), "MERGED"), policy.Wake),
		Entry("foreign, the account's own repository: comment by a member", accountRepo, false,
			withItems(fact(differ.ItemsAdded, accountRepo, member), forge.Comment), policy.Wake),

		// Hold.
		Entry("labels added by a member", trustedRepo, true,
			fact(differ.LabelsAdded, trustedRepo, member), policy.Hold),
		Entry("labels removed by a member", trustedRepo, true,
			fact(differ.LabelsRemoved, trustedRepo, member), policy.Hold),
		Entry("edits by a member", trustedRepo, true,
			withItems(fact(differ.ItemsEdited, trustedRepo, member), forge.Comment), policy.Hold),
		Entry("deletions", trustedRepo, true,
			withItems(fact(differ.ItemsDeleted, trustedRepo, nobody), forge.Comment), policy.Hold),
		Entry("comment by a GitHub-typed bot", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, typedBot), forge.Comment), policy.Hold),
		Entry("review by a listed bot that is a collaborator", trustedRepo, true,
			withValue(fact(differ.ReviewStateChanged, trustedRepo,
				forge.Actor{Login: "ci-helper", Standing: "COLLABORATOR"}), "APPROVED"), policy.Hold),
		Entry("comment by another author", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, stranger), forge.Comment), policy.Hold),
		Entry("the account's own comment", trustedRepo, true,
			withItems(fact(differ.ItemsAdded, trustedRepo, self), forge.Comment), policy.Hold),
		Entry("the account's own review", trustedRepo, false,
			withValue(fact(differ.ReviewStateChanged, trustedRepo, self), "APPROVED"), policy.Hold),
		Entry("ready for review, marked by a member", trustedRepo, true,
			withValue(fact(differ.DraftChanged, trustedRepo, member), differ.ValueReady), policy.Hold),
		Entry("activity not examined", trustedRepo, true,
			fact(differ.ActivityUnexamined, trustedRepo, nobody), policy.Hold),
		Entry("thread unreadable", trustedRepo, true,
			fact(differ.ThreadUnreadable, trustedRepo, nobody), policy.Hold),
		Entry("level stated", trustedRepo, true,
			fact(differ.LevelStated, trustedRepo, nobody), policy.Hold),
		Entry("binding changed", trustedRepo, true,
			fact(differ.BindingChanged, trustedRepo, nobody), policy.Hold),
		Entry("an unknown fact kind", trustedRepo, true,
			fact(differ.FactKind(0), trustedRepo, member), policy.Hold),
		Entry("own: a member's review dismissed", trustedRepo, true,
			withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "DISMISSED"), policy.Hold),
		Entry("foreign, trusted: a member's review dismissed", trustedRepo, false,
			withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "DISMISSED"), policy.Hold),
		Entry("own, untrusted repository: head force-pushed by another account", strangeRepo, true,
			forcePush(strangeRepo, stranger), policy.Hold),
		Entry("own, untrusted repository: head pushed outside the session", strangeRepo, true,
			plainPush(strangeRepo), policy.Hold),
		Entry("foreign, trusted: review decision changed with nothing beside it", trustedRepo, false,
			withValue(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "APPROVED"), policy.Hold),
		Entry("own, untrusted repository: comment by a member", strangeRepo, true,
			withItems(fact(differ.ItemsAdded, strangeRepo, member), forge.Comment), policy.Wake),
		Entry("foreign, trusted: CI failure", trustedRepo, false,
			fact(differ.CIFailing, trustedRepo, nobody), policy.Hold),
		Entry("foreign, trusted: all green", trustedRepo, false,
			fact(differ.CIPassed, trustedRepo, nobody), policy.Hold),
		Entry("foreign, trusted: head force-pushed by a member", trustedRepo, false,
			forcePush(trustedRepo, member), policy.Hold),
		Entry("foreign, trusted: closed by another author", trustedRepo, false,
			withValue(fact(differ.StateChanged, trustedRepo, stranger), "CLOSED"), policy.Hold),
		Entry("foreign, trusted: closed by the account", trustedRepo, false,
			withValue(fact(differ.StateChanged, trustedRepo, self), "CLOSED"), policy.Hold),
		Entry("foreign, trusted: merged with no recorded actor", trustedRepo, false,
			withValue(fact(differ.StateChanged, trustedRepo, nobody), "MERGED"), policy.Hold),
		Entry("foreign, untrusted: comment by a member", strangeRepo, false,
			withItems(fact(differ.ItemsAdded, strangeRepo, member), forge.Comment), policy.Wake),
		Entry("foreign, untrusted: review decision changed", strangeRepo, false,
			withValue(fact(differ.ReviewDecisionChanged, strangeRepo, nobody), "APPROVED"), policy.Hold),
		Entry("foreign, untrusted: closed by its author", strangeRepo, false,
			withValue(fact(differ.StateChanged, strangeRepo, stranger), "CLOSED"), policy.Hold),

		// Foreign threads in untrusted repositories, caused by a listed login.
		Entry("foreign, untrusted: comment by a listed login", strangeRepo, false,
			withItems(fact(differ.ItemsAdded, strangeRepo, listed), forge.Comment), policy.Wake),
		Entry("foreign, untrusted: closed by a listed login", strangeRepo, false,
			withValue(fact(differ.StateChanged, strangeRepo, listed), "CLOSED"), policy.Wake),
		Entry("foreign, untrusted: labels by a listed login", strangeRepo, false,
			fact(differ.LabelsAdded, strangeRepo, listed), policy.Hold),
	)

	It("holds every watcher copy", func() {
		b := subscriberBinding(trustedRepo, true)
		b.Role = registry.Watcher
		Expect(decideOne(b, fact(differ.CIFailing, trustedRepo, nobody))).To(Equal(policy.Hold))
		Expect(decideOne(b, withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.Comment))).
			To(Equal(policy.Hold))
	})

	It("holds facts for a muted binding", func() {
		b := subscriberBinding(trustedRepo, true)
		b.Muted = true
		Expect(decideOne(b, withValue(fact(differ.StateChanged, trustedRepo, member), "MERGED"))).
			To(Equal(policy.Hold))
	})

	It("returns one decision per fact, in input order", func() {
		facts := []differ.Fact{
			fact(differ.CIFailing, trustedRepo, nobody),
			fact(differ.LabelsAdded, trustedRepo, self),
			fact(differ.LabelsAdded, trustedRepo, member),
		}
		got := p.DecideAll(ctx, facts, subscriberBinding(trustedRepo, true), sessionDir)
		Expect(got).To(Equal([]policy.Decision{
			{Fact: facts[0], Disposition: policy.Wake},
			{Fact: facts[1], Disposition: policy.Suppress},
			{Fact: facts[2], Disposition: policy.Hold},
		}))
	})

	It("returns no decisions for no facts", func() {
		Expect(p.DecideAll(ctx, nil, subscriberBinding(trustedRepo, true), sessionDir)).To(BeEmpty())
	})

	It("holds every fact of an own binding on a host the policy lacks", func() {
		b := subscriberBinding(trustedRepo, true)
		b.Thread.Host = "unknown.test"
		facts := []differ.Fact{
			fact(differ.CIFailing, trustedRepo, nobody),
			withValue(fact(differ.StateChanged, trustedRepo, listed), "CLOSED"),
			fact(differ.ThreadUnreadable, trustedRepo, nobody),
		}
		for i := range facts {
			facts[i].Thread = b.Thread
		}

		got := p.DecideAll(ctx, facts, b, sessionDir)

		Expect(got).To(Equal([]policy.Decision{
			{Fact: facts[0], Disposition: policy.Hold},
			{Fact: facts[1], Disposition: policy.Hold},
			{Fact: facts[2], Disposition: policy.Hold},
		}))
	})

	Describe("a recorded backport of the account's pull request", func() {
		backport := func(repo string) registry.Binding {
			b := subscriberBinding(repo, false)
			b.BackportOf = 19026
			return b
		}

		DescribeTable("is decided as the account's own, and the same binding without the record as another's",
			func(repo string, f differ.Fact, recorded, unrecorded policy.Disposition) {
				Expect(decideOne(backport(repo), f)).To(Equal(recorded), "with the record")
				Expect(decideOne(subscriberBinding(repo, false), f)).To(Equal(unrecorded), "without it")
			},
			Entry("untrusted: CI failure", strangeRepo,
				fact(differ.CIFailing, strangeRepo, nobody), policy.Wake, policy.Hold),
			Entry("untrusted: all green", strangeRepo,
				fact(differ.CIPassed, strangeRepo, nobody), policy.Wake, policy.Hold),
			Entry("untrusted: merged by a stranger", strangeRepo,
				withValue(fact(differ.StateChanged, strangeRepo, stranger), "MERGED"), policy.Wake, policy.Hold),
			Entry("untrusted: closed by the account", strangeRepo,
				withValue(fact(differ.StateChanged, strangeRepo, self), "CLOSED"), policy.Wake, policy.Hold),
			Entry("untrusted: review decision changed", strangeRepo,
				withValue(fact(differ.ReviewDecisionChanged, strangeRepo, nobody), "APPROVED"), policy.Wake, policy.Hold),
			Entry("trusted: head force-pushed by another account", trustedRepo,
				forcePush(trustedRepo, stranger), policy.Wake, policy.Hold),
			Entry("trusted: head force-pushed by the account, dropped either way", trustedRepo,
				forcePush(trustedRepo, self), policy.Suppress, policy.Suppress),
		)
	})

	Describe("a pull request the account committed to", func() {
		committed := func(repo string) registry.Binding {
			b := subscriberBinding(repo, false)
			b.Committed = true
			return b
		}

		DescribeTable("is decided as the account's own, and the same binding without the record as another's",
			func(repo string, f differ.Fact, recorded, unrecorded policy.Disposition) {
				Expect(decideOne(committed(repo), f)).To(Equal(recorded), "with the record")
				Expect(decideOne(subscriberBinding(repo, false), f)).To(Equal(unrecorded), "without it")
			},
			Entry("untrusted: CI failure", strangeRepo,
				fact(differ.CIFailing, strangeRepo, nobody), policy.Wake, policy.Hold),
			Entry("untrusted: merged by a stranger", strangeRepo,
				withValue(fact(differ.StateChanged, strangeRepo, stranger), "MERGED"), policy.Wake, policy.Hold),
			Entry("trusted: head force-pushed by another account", trustedRepo,
				forcePush(trustedRepo, stranger), policy.Wake, policy.Hold),
		)

		It("is not the account's own on an issue", func() {
			b := committed(strangeRepo)
			b.Kind = forge.Issue
			Expect(decideOne(b, fact(differ.CIFailing, strangeRepo, nobody))).To(Equal(policy.Hold))
		})
	})

	Describe("a review-decision change in the same batch as the account's own action", func() {
		var decision differ.Fact
		var b registry.Binding

		BeforeEach(func() {
			decision = withValue(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "REVIEW_REQUIRED")
			b = subscriberBinding(trustedRepo, true)
		})

		dispositions := func(facts ...differ.Fact) []policy.Disposition {
			var out []policy.Disposition
			for _, d := range p.DecideAll(ctx, facts, b, sessionDir) {
				out = append(out, d.Disposition)
			}
			return out
		}

		It("holds after a push whose head is in the session's repository", func() {
			finder.HasCommitReturns(true, nil)
			push := fact(differ.HeadChanged, trustedRepo, nobody)
			push.Value, push.HeadOID = differ.ValuePushed, headOID
			Expect(dispositions(decision, push)).To(Equal([]policy.Disposition{policy.Hold, policy.Suppress}))
		})

		It("holds after the account's own force-push", func() {
			Expect(dispositions(forcePush(trustedRepo, self), decision)).
				To(Equal([]policy.Disposition{policy.Suppress, policy.Hold}))
		})

		It("holds after the account's own review", func() {
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, self), "APPROVED")
			b.Own = false
			Expect(dispositions(review, decision)).To(Equal([]policy.Disposition{policy.Hold, policy.Hold}))
		})

		It("wakes after a push the session's repository does not have", func() {
			push := fact(differ.HeadChanged, trustedRepo, nobody)
			push.Value, push.HeadOID = differ.ValuePushed, headOID
			Expect(dispositions(decision, push)).To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("wakes after another account's force-push", func() {
			Expect(dispositions(forcePush(trustedRepo, stranger), decision)).
				To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("wakes alongside another reviewer's review", func() {
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "APPROVED")
			Expect(dispositions(review, decision)).To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("wakes alongside a dismissal, which holds", func() {
			dismissed := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "DISMISSED")
			Expect(dispositions(dismissed, decision)).To(Equal([]policy.Disposition{policy.Hold, policy.Wake}))
		})
	})

	Describe("a review-decision change on a foreign thread in a trusted repository", func() {
		var decision differ.Fact
		var b registry.Binding

		BeforeEach(func() {
			decision = withValue(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "REVIEW_REQUIRED")
			b = subscriberBinding(trustedRepo, false)
		})

		dispositions := func(facts ...differ.Fact) []policy.Disposition {
			var out []policy.Disposition
			for _, d := range p.DecideAll(ctx, facts, b, sessionDir) {
				out = append(out, d.Disposition)
			}
			return out
		}

		It("wakes beside a wake-eligible author's review state", func() {
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "APPROVED")
			Expect(dispositions(decision, review)).To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("wakes beside a wake-eligible author's request for changes", func() {
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "CHANGES_REQUESTED")
			Expect(dispositions(review, decision)).To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("holds after the thread's author pushes and a member's approval is dismissed", func() {
			dismissed := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "DISMISSED")
			Expect(dispositions(forcePush(trustedRepo, stranger), dismissed, decision)).
				To(Equal([]policy.Disposition{policy.Hold, policy.Hold, policy.Hold}))
		})

		It("is not explained by a dismissal credited to a listed login", func() {
			dismissed := withValue(fact(differ.ReviewStateChanged, trustedRepo, listed), "DISMISSED")
			Expect(dispositions(dismissed, decision)).To(Equal([]policy.Disposition{policy.Hold, policy.Hold}))
		})

		It("wakes beside a new review by a wake-eligible author", func() {
			review := withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.Review)
			Expect(dispositions(decision, review)).To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
		})

		It("holds beside only a head change by the thread's author", func() {
			Expect(dispositions(forcePush(trustedRepo, stranger), decision)).
				To(Equal([]policy.Disposition{policy.Hold, policy.Hold}))
		})

		It("holds beside a review by an author who is not wake-eligible", func() {
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, stranger), "APPROVED")
			Expect(dispositions(review, decision)).To(Equal([]policy.Disposition{policy.Hold, policy.Hold}))
		})

		It("holds beside a wake-eligible comment that is not a review", func() {
			comment := withItems(fact(differ.ItemsAdded, trustedRepo, member), forge.Comment)
			Expect(dispositions(comment, decision)).To(Equal([]policy.Disposition{policy.Wake, policy.Hold}))
		})

		It("holds when the account's own review is beside the wake-eligible one", func() {
			own := withValue(fact(differ.ReviewStateChanged, trustedRepo, self), "APPROVED")
			review := withValue(fact(differ.ReviewStateChanged, trustedRepo, member), "APPROVED")
			Expect(dispositions(own, review, decision)).
				To(Equal([]policy.Disposition{policy.Hold, policy.Wake, policy.Hold}))
		})
	})
})
