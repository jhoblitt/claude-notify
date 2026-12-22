package policy_test

import (
	"context"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// wakeLists are the wake-associations lists the specs try, by name.
var wakeLists = map[string][]string{
	"default":                github.Declaration().DefaultWake,
	"empty":                  {},
	"OWNER":                  {"OWNER"},
	"MEMBER":                 {"MEMBER"},
	"COLLABORATOR":           {"COLLABORATOR"},
	"CONTRIBUTOR":            {"CONTRIBUTOR"},
	"FIRST_TIME_CONTRIBUTOR": {"FIRST_TIME_CONTRIBUTOR"},
	"FIRST_TIMER":            {"FIRST_TIMER"},
	"MANNEQUIN":              {"MANNEQUIN"},
	"NONE":                   {"NONE"},
	"ANY":                    {"ANY"},
	"BOT":                    {"BOT"},
	"ANY, BOT":               {"ANY", "BOT"},
}

// waker is an author and the lists, by name, under which they wake.
type waker struct {
	name     string
	actor    forge.Actor
	remember bool // push access remembered for the repository
	wakes    []string
}

var everyList = []string{
	"default", "empty", "OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR",
	"FIRST_TIMER", "MANNEQUIN", "NONE", "ANY", "BOT", "ANY, BOT",
}

var wakers = []waker{
	{
		"an owner",
		forge.Actor{Login: "boss", Standing: "OWNER"},
		false,
		[]string{"default", "OWNER", "ANY", "ANY, BOT"},
	},
	{
		"a member",
		forge.Actor{Login: "maint", Standing: "MEMBER"},
		false,
		[]string{"default", "MEMBER", "ANY", "ANY, BOT"},
	},
	{
		"a collaborator",
		forge.Actor{Login: "collab", Standing: "COLLABORATOR"},
		false,
		[]string{"default", "COLLABORATOR", "ANY", "ANY, BOT"},
	},
	{
		"a contributor",
		forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"},
		false,
		[]string{"CONTRIBUTOR", "ANY", "ANY, BOT"},
	},
	{
		"a first-time contributor",
		forge.Actor{Login: "newbie", Standing: "FIRST_TIME_CONTRIBUTOR"},
		false,
		[]string{"FIRST_TIME_CONTRIBUTOR", "ANY", "ANY, BOT"},
	},
	{
		"a first-timer",
		forge.Actor{Login: "newer", Standing: "FIRST_TIMER"},
		false,
		[]string{"FIRST_TIMER", "ANY", "ANY, BOT"},
	},
	{
		"a mannequin",
		forge.Actor{Login: "ghost-import", Standing: "MANNEQUIN"},
		false,
		[]string{"MANNEQUIN", "ANY", "ANY, BOT"},
	},
	{
		"an author with no association",
		forge.Actor{Login: "rando", Standing: "NONE"},
		false,
		[]string{"NONE", "ANY", "ANY, BOT"},
	},
	{
		"an actor GitHub gave no association for",
		forge.Actor{Login: "closer"},
		false,
		[]string{"ANY", "ANY, BOT"},
	},
	{
		"an association outside the vocabulary",
		forge.Actor{Login: "odd", Standing: forge.Unknown},
		false,
		[]string{"ANY", "ANY, BOT"},
	},
	{
		"a GitHub-typed bot",
		forge.Actor{Login: "dependabot[bot]", IsBot: true, Standing: "NONE"},
		false,
		[]string{"BOT", "ANY, BOT"},
	},
	{
		"a listed bot that is a member",
		forge.Actor{Login: "ci-helper", Standing: "MEMBER"},
		false,
		[]string{"BOT", "ANY, BOT"},
	},
	{"a wake-login", forge.Actor{Login: "friend", Standing: "NONE"}, false, everyList},
	{"a wake-login GitHub types as a bot", forge.Actor{Login: "friend", IsBot: true}, false, everyList},
	{"the account", forge.Actor{Login: viewer, IsViewer: true, Standing: "OWNER"}, false, nil},
	{
		"push reported on the item",
		forge.Actor{Login: "pusher", Standing: "NONE", CanPush: true, CanPushKnown: true},
		false,
		[]string{"default", "COLLABORATOR", "NONE", "ANY", "ANY, BOT"},
	},
	{
		"push remembered",
		forge.Actor{Login: "pusher", Standing: "NONE"},
		true,
		[]string{"default", "COLLABORATOR", "NONE", "ANY", "ANY, BOT"},
	},
	{
		"no push, though remembered, reported on the item",
		forge.Actor{Login: "pusher", Standing: "NONE", CanPushKnown: true},
		true,
		[]string{"NONE", "ANY", "ANY, BOT"},
	},
	{"no actor", forge.Actor{}, false, nil},
	{"a deleted account with an association", forge.Actor{Standing: "MEMBER"}, false, nil},
	{"a typed bot with no login", forge.Actor{IsBot: true, Standing: "NONE"}, false, nil},
	{
		"a deleted account reported able to push",
		forge.Actor{Standing: "NONE", CanPush: true, CanPushKnown: true},
		false, nil,
	},
}

var _ = Describe("wake-associations", func() {
	var t0 time.Time

	BeforeEach(func() {
		t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	})

	policyWith := func(list []string) *policy.Policy {
		cfg := testConfig()
		cfg.WakeAssociations = list
		return githubPolicy(cfg, viewer, &policyfakes.FakeCommitFinder{})
	}

	comment := func(repo string, a forge.Actor) differ.Fact {
		f := fact(differ.ItemsAdded, repo, a)
		f.ItemKind, f.Count = forge.Comment, 1
		return f
	}
	review := func(repo string, a forge.Actor) differ.Fact {
		f := fact(differ.ReviewStateChanged, repo, a)
		f.Value = "CHANGES_REQUESTED"
		return f
	}
	closed := func(repo string, a forge.Actor) differ.Fact {
		f := fact(differ.StateChanged, repo, a)
		f.Value = "CLOSED"
		return f
	}

	It("decides a comment, a review and a close by each author under each list, on every kind of thread", func() {
		for _, w := range wakers {
			for _, name := range everyList {
				wakes := slices.Contains(w.wakes, name)
				for _, repo := range []string{trustedRepo, strangeRepo} {
					for _, own := range []bool{true, false} {
						p := policyWith(wakeLists[name])
						if w.remember {
							p.RememberPush("github.com", repo, w.actor.Login, true, t0)
						}
						for _, c := range []struct {
							what string
							f    differ.Fact
							want bool
						}{
							{"comment", comment(repo, w.actor), wakes},
							{"review", review(repo, w.actor), wakes},
							// A close wakes on the account's own thread whoever did it.
							{"close", closed(repo, w.actor), own || wakes},
						} {
							want := policy.Hold
							if c.want {
								want = policy.Wake
							}
							got := p.DecideAll(context.Background(), []differ.Fact{c.f}, subscriberBinding(repo, own), sessionDir)
							Expect(got[0].Disposition).To(Equal(want),
								"%s, list %s, %s in %s, own %v", w.name, name, c.what, repo, own)
						}
					}
				}
			}
		}
	})

	It("lets nothing but a listed login wake with an empty list", func() {
		p := policyWith(nil)
		Expect(p.Class(member, "github.com", strangeRepo)).To(Equal(policy.Other))
		Expect(p.Class(listed, "github.com", strangeRepo)).To(Equal(policy.WakeEligible))
	})

	Describe("the rules that stay as they were", func() {
		var p *policy.Policy

		BeforeEach(func() {
			p = policyWith([]string{"ANY", "BOT"})
		})

		decide := func(b registry.Binding, facts ...differ.Fact) []policy.Disposition {
			var out []policy.Disposition
			for _, d := range p.DecideAll(context.Background(), facts, b, sessionDir) {
				out = append(out, d.Disposition)
			}
			return out
		}
		forcePush := func(repo string) differ.Fact {
			f := fact(differ.HeadChanged, repo, stranger)
			f.Value, f.HeadOID = differ.ValueForcePushed, headOID
			return f
		}
		decision := func(repo string) differ.Fact {
			f := fact(differ.ReviewDecisionChanged, repo, nobody)
			f.Value = "CHANGES_REQUESTED"
			return f
		}

		It("wakes for another account's head change on an own thread only in a trusted repository", func() {
			Expect(decide(subscriberBinding(trustedRepo, true), forcePush(trustedRepo))).To(Equal([]policy.Disposition{policy.Wake}))
			Expect(decide(subscriberBinding(strangeRepo, true), forcePush(strangeRepo))).To(Equal([]policy.Disposition{policy.Hold}))
		})

		It("wakes for a review decision on a foreign thread only in a trusted repository, beside an eligible review", func() {
			Expect(decide(subscriberBinding(trustedRepo, false), review(trustedRepo, stranger), decision(trustedRepo))).
				To(Equal([]policy.Disposition{policy.Wake, policy.Wake}))
			Expect(decide(subscriberBinding(strangeRepo, false), review(strangeRepo, stranger), decision(strangeRepo))).
				To(Equal([]policy.Disposition{policy.Wake, policy.Hold}))
		})

		It("holds labels, a watcher copy, a muted binding and a dismissal", func() {
			watcher := subscriberBinding(strangeRepo, true)
			watcher.Role = registry.Watcher
			muted := subscriberBinding(strangeRepo, true)
			muted.Muted = true
			dismissed := review(strangeRepo, stranger)
			dismissed.Value = "DISMISSED"
			Expect(decide(subscriberBinding(strangeRepo, true), fact(differ.LabelsAdded, strangeRepo, stranger))).
				To(Equal([]policy.Disposition{policy.Hold}))
			Expect(decide(watcher, comment(strangeRepo, stranger))).To(Equal([]policy.Disposition{policy.Hold}))
			Expect(decide(muted, comment(strangeRepo, stranger))).To(Equal([]policy.Disposition{policy.Hold}))
			Expect(decide(subscriberBinding(strangeRepo, false), dismissed)).To(Equal([]policy.Disposition{policy.Hold}))
		})

		It("still suppresses the account's own label change", func() {
			Expect(decide(subscriberBinding(strangeRepo, true), fact(differ.LabelsAdded, strangeRepo, self))).
				To(Equal([]policy.Disposition{policy.Suppress}))
		})

		It("leaves the budgets to apply", func() {
			f := comment(strangeRepo, stranger)
			b := subscriberBinding(strangeRepo, false)
			Expect(decide(b, f)).To(Equal([]policy.Disposition{policy.Wake}))
			for i := range policy.DefaultBudgets().ThreadPerHour {
				now := t0.Add(time.Duration(i) * time.Minute)
				Expect(p.CheckWake(b.Session, b.Thread, f, now)).To(BeTrue(), "wake %d", i)
				p.CommitWake(b.Session, []policy.ThreadWake{{Thread: b.Thread, Fact: f}}, now)
			}
			Expect(p.CheckWake(b.Session, b.Thread, f, t0.Add(30*time.Minute))).To(BeFalse())
		})
	})

	Describe("ParseWakeList", func() {
		It("folds case and keeps the order", func() {
			Expect(policy.ParseWakeList(github.Declaration(), []string{"owner", "Member", "any", "Bot", "first_timer"})).
				To(Equal([]string{"OWNER", "MEMBER", "ANY", "BOT", "FIRST_TIMER"}))
		})

		It("accepts every association, ANY and BOT", func() {
			all := append(slices.Clone(github.Associations), "ANY", "BOT")
			Expect(policy.ParseWakeList(github.Declaration(), all)).To(Equal(all))
		})

		It("drops a repeated entry, keeping the first order", func() {
			Expect(policy.ParseWakeList(github.Declaration(), []string{"member", "ANY", "MEMBER", "any", "Owner"})).
				To(Equal([]string{"MEMBER", "ANY", "OWNER"}))
		})

		It("accepts an empty list", func() {
			Expect(policy.ParseWakeList(github.Declaration(), nil)).To(BeEmpty())
		})

		It("matches an entry by its upper case, as v0.6.0 did, which a dotless i passes and case folding does not", func() {
			Expect(policy.ParseWakeList(github.Declaration(), []string{"contr\u0131butor"})).To(Equal([]string{"CONTRIBUTOR"}))
		})

		It("rejects every unknown entry by name", func() {
			_, err := policy.ParseWakeList(github.Declaration(), []string{"OWNER", "maintainer", "UNKNOWN", ""})
			Expect(err).To(MatchError(policy.ErrInvalidAssociation))
			for _, e := range []string{`"maintainer"`, `"UNKNOWN"`, `""`} {
				Expect(err.Error()).To(ContainSubstring(e))
			}
			Expect(strings.Count(err.Error(), "is not one of")).To(Equal(3))
		})
	})

	DescribeTable("whether a digest may name an author, whatever the list",
		func(a forge.Actor, remember, forget, inTrusted, inUntrusted bool) {
			for name, list := range map[string][]string{
				"default": github.Declaration().DefaultWake, "empty": {}, "ANY, BOT": {"ANY", "BOT"},
			} {
				for _, c := range []struct {
					repo string
					want bool
				}{{trustedRepo, inTrusted}, {strangeRepo, inUntrusted}} {
					p := policyWith(list)
					if remember {
						p.RememberPush("github.com", c.repo, a.Login, true, t0)
					}
					if forget {
						p.RememberPush("github.com", c.repo, a.Login, false, t0.Add(time.Minute))
					}
					Expect(p.Named(a, "github.com", c.repo)).To(Equal(c.want), "list %s, %s", name, c.repo)
				}
			}
		},
		Entry("a wake-login", forge.Actor{Login: "friend", Standing: "NONE"}, false, false, true, true),
		Entry("a wake-login GitHub types as a bot", forge.Actor{Login: "friend", IsBot: true}, false, false, true, true),
		Entry("a listed bot that is a member", forge.Actor{Login: "ci-helper", Standing: "MEMBER"}, false, false, true, true),
		Entry("a bot nobody listed that is a member",
			forge.Actor{Login: "dependabot[bot]", IsBot: true, Standing: "MEMBER"}, false, false, false, false),
		Entry("an owner", forge.Actor{Login: "boss", Standing: "OWNER"}, false, false, true, false),
		Entry("a member", member, false, false, true, false),
		Entry("a collaborator", forge.Actor{Login: "collab", Standing: "COLLABORATOR"}, false, false, true, false),
		Entry("a contributor, whom ANY lets wake", forge.Actor{Login: "contrib", Standing: "CONTRIBUTOR"},
			false, false, false, false),
		Entry("an author with no association", stranger, false, false, false, false),
		Entry("push reported on the item",
			forge.Actor{Login: "pusher", Standing: "NONE", CanPush: true, CanPushKnown: true}, false, false, true, false),
		Entry("an actor with no association whose push access is remembered", forge.Actor{Login: "secret-maint"},
			true, false, true, false),
		Entry("the same actor once the memory is forgotten", forge.Actor{Login: "secret-maint"},
			true, true, false, false),
		Entry("remembered push access an item's own answer denies", forge.Actor{Login: "secret-maint", CanPushKnown: true},
			true, false, false, false),
		Entry("a deleted account with an association", forge.Actor{Standing: "OWNER"}, false, false, false, false),
	)

	It("returns its list, never nil", func() {
		Expect(policyWith(nil).WakeAssociations()).To(Equal([]string{}))
		Expect(policyWith([]string{"ANY"}).WakeAssociations()).To(Equal([]string{"ANY"}))
	})

	It("tells the account apart", func() {
		p := policyWith(nil)
		Expect(p.IsViewer(self, "github.com")).To(BeTrue())
		Expect(p.IsViewer(forge.Actor{Login: "ME"}, "github.com")).To(BeTrue())
		Expect(p.IsViewer(member, "github.com")).To(BeFalse())
	})
})
