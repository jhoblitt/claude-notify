package policy_test

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	gh      = "github.com"
	ghe     = "ghe.test"
	toyName = "toy.test"
	nowhere = "nowhere.test"
)

var _ = Describe("a policy over several hosts", func() {
	var (
		p  *policy.Policy
		t0 time.Time
	)

	// hosts is github.com configured by testConfig, then ghe.test and the
	// toy with their defaults; the viewer is set on github.com alone.
	hosts := func() []policy.Host {
		return []policy.Host{
			policy.HostFromConfig(gh, "https://github.com", github.Declaration(), testConfig()),
			policy.DefaultHost(ghe, "https://ghe.test", github.Declaration()),
			policy.DefaultHost(toyName, "https://toy.test", toy.New().Declaration()),
		}
	}

	BeforeEach(func() {
		p = policy.New(hosts(), policy.Budgets{}, &policyfakes.FakeCommitFinder{})
		p.SetViewer(gh, viewer)
		t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	})

	It("a wake-login, bot-login, trusted entry or viewer on one host means nothing on the other", func() {
		helper := forge.Actor{Login: "ci-helper", Standing: "MEMBER"}
		me := forge.Actor{Login: "ME"}

		Expect(p.WakeLogin(gh, listed.Login)).To(BeTrue())
		Expect(p.WakeLogin(ghe, listed.Login)).To(BeFalse())
		Expect(p.Class(listed, gh, strangeRepo)).To(Equal(policy.WakeEligible))
		Expect(p.Class(listed, ghe, strangeRepo)).To(Equal(policy.Other))

		Expect(p.ListedBot(gh, helper.Login)).To(BeTrue())
		Expect(p.ListedBot(ghe, helper.Login)).To(BeFalse())
		Expect(p.Class(helper, gh, trustedRepo)).To(Equal(policy.Bot))
		Expect(p.Class(helper, ghe, trustedRepo)).To(Equal(policy.WakeEligible))

		Expect(p.Trusted(gh, trustedRepo)).To(BeTrue())
		Expect(p.Trusted(ghe, trustedRepo)).To(BeFalse())
		Expect(p.Named(member, gh, trustedRepo)).To(BeTrue())
		Expect(p.Named(member, ghe, trustedRepo)).To(BeFalse())

		Expect(p.IsViewer(me, gh)).To(BeTrue())
		Expect(p.IsViewer(me, ghe)).To(BeFalse())
		Expect(p.Class(me, ghe, strangeRepo)).To(Equal(policy.Other))
		Expect(p.Trusted(gh, accountRepo)).To(BeTrue())
		Expect(p.Trusted(ghe, accountRepo)).To(BeFalse())
	})

	It("push access remembered on github.com does not wake on ghe.test for the same path and login", func() {
		plain := forge.Actor{Login: "secret-maint", Standing: "NONE"}
		p.RememberPush(gh, strangeRepo, plain.Login, true, t0)

		Expect(p.Class(plain, gh, strangeRepo)).To(Equal(policy.WakeEligible))
		Expect(p.Class(plain, ghe, strangeRepo)).To(Equal(policy.Other))

		p.RememberPush(ghe, trustedRepo, plain.Login, true, t0)
		Expect(p.Class(plain, ghe, trustedRepo)).To(Equal(policy.WakeEligible))
		Expect(p.Class(plain, gh, trustedRepo)).To(Equal(policy.Other))
		Expect(p.Named(plain, gh, trustedRepo)).To(BeFalse())
	})

	DescribeTable("trust is by path prefix at a segment boundary",
		func(path string, want bool) {
			cfg := policy.Config{TrustedRepos: []string{"fleet/east"}}
			p = policy.New([]policy.Host{policy.HostFromConfig(gh, "https://github.com", github.Declaration(), cfg)},
				policy.Budgets{}, nil)
			Expect(p.Trusted(gh, path)).To(Equal(want), "path %q", path)
		},
		Entry("the entry itself", "fleet/east", true),
		Entry("the entry in another case", "Fleet/East", true),
		Entry("a path below the entry", "fleet/east/harbor", true),
		Entry("a path whose segment extends the entry's", "fleet/eastern/x", false),
		Entry("the entry's parent", "fleet", false),
		Entry("a sibling of the entry", "fleet/west", false),
	)

	DescribeTable("the account's own namespace is trusted at any depth",
		func(path string, want bool) {
			Expect(p.Trusted(gh, path)).To(Equal(want), "path %q", path)
		},
		Entry("two segments", "me/tool", true),
		Entry("four segments, in another case", "Me/group/sub/tool", true),
		Entry("a namespace whose name extends the account's", "mex/tool", false),
		Entry("the account's name below another namespace", "stranger/me/tool", false),
	)

	It("a toy host never remembers push access, and a captain wakes under the toy's default list", func() {
		const path = "fleet/east"
		p.SetViewer(toyName, "me")
		captain := forge.Actor{Login: "cap", Standing: "captain"}
		pusher := forge.Actor{Login: "hand", Standing: "deckhand", CanPush: true, CanPushKnown: true}
		remembered := forge.Actor{Login: "hand", Standing: "deckhand"}

		Expect(p.Class(captain, toyName, path)).To(Equal(policy.WakeEligible))
		Expect(p.Class(pusher, toyName, path)).To(Equal(policy.Other))
		p.RememberPush(toyName, path, remembered.Login, true, t0)
		Expect(p.Class(remembered, toyName, path)).To(Equal(policy.Other))

		Expect(p.Named(captain, toyName, "me/boat")).To(BeTrue())
		Expect(p.Named(pusher, toyName, "me/boat")).To(BeFalse())
		Expect(p.Named(remembered, toyName, "me/boat")).To(BeFalse())
	})

	It("a host not in the table classifies everyone Other, names nobody and trusts nothing", func() {
		p.RememberPush(nowhere, trustedRepo, "secret-maint", true, t0)

		for _, a := range []forge.Actor{self, member, listed, typedBot, {Login: "secret-maint"}} {
			Expect(p.Class(a, nowhere, trustedRepo)).To(Equal(policy.Other), "actor %+v", a)
			Expect(p.Named(a, nowhere, trustedRepo)).To(BeFalse(), "actor %+v", a)
		}
		Expect(p.Trusted(nowhere, trustedRepo)).To(BeFalse())
		Expect(p.Trusted(nowhere, accountRepo)).To(BeFalse())
		Expect(p.IsViewer(forge.Actor{Login: "alias", IsViewer: true}, nowhere)).To(BeTrue())
		Expect(p.IsViewer(forge.Actor{Login: viewer}, nowhere)).To(BeFalse())
		Expect(p.WakeLogin(nowhere, listed.Login)).To(BeFalse())
		Expect(p.ListedBot(nowhere, "ci-helper")).To(BeFalse())
	})

	It("SetViewer racing Class, Named, Trusted and IsViewer is clean", func() {
		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Go(func() {
			defer GinkgoRecover()
			for i := range 200 {
				p.SetViewer(ghe, []string{"me", "you"}[i%2])
			}
			close(stop)
		})
		readers := []func(){
			func() { p.Class(forge.Actor{Login: "you"}, ghe, strangeRepo) },
			func() { p.Named(forge.Actor{Login: "secret-maint"}, ghe, "you/tool") },
			func() { p.Trusted(ghe, "me/tool") },
			func() { p.IsViewer(forge.Actor{Login: "me"}, ghe) },
		}
		for _, read := range readers {
			wg.Go(func() {
				defer GinkgoRecover()
				for {
					select {
					case <-stop:
						return
					default:
						read()
					}
				}
			})
		}
		wg.Wait()

		p.SetViewer(ghe, "you")
		Expect(p.IsViewer(forge.Actor{Login: "you"}, ghe)).To(BeTrue())
		Expect(p.Trusted(ghe, "you/tool")).To(BeTrue())
		Expect(p.Class(forge.Actor{Login: "you"}, ghe, strangeRepo)).To(Equal(policy.Self))
	})

	It("ParseWakeList returns the declared spelling and its error lists the host's standings", func() {
		decl := toy.New().Declaration()
		Expect(policy.ParseWakeList(decl, []string{"CAPTAIN", "any", "Deckhand", "captain", "bot"})).
			To(Equal([]string{"captain", "ANY", "deckhand", "BOT"}))

		_, err := policy.ParseWakeList(decl, []string{"captain", "OWNER"})
		Expect(err).To(MatchError(policy.ErrInvalidAssociation))
		Expect(err).To(MatchError(ContainSubstring(`"OWNER" is not one of captain, deckhand, none, ANY or BOT`)))
	})

	It("a recorded derived binding on the toy host, and a toy proposal recorded as committed to, are each decided as the account's own: a CI failure on an untrusted path wakes", func() {
		proposal := forge.ThreadRef{Host: toyName, Repo: "fleet/east/harbor", Space: "change", Number: 12}
		failing := differ.Fact{Kind: differ.CIFailing, Thread: proposal}
		decide := func(b registry.Binding) policy.Disposition {
			got := p.DecideAll(context.Background(), []differ.Fact{failing}, b, sessionDir)
			Expect(got).To(HaveLen(1))
			return got[0].Disposition
		}
		foreign := registry.Binding{Thread: proposal, Kind: forge.Change, Session: "sess-1", Role: registry.Subscriber}
		derived := foreign
		derived.BackportOf = 3
		committed := foreign
		committed.Committed = true

		Expect(p.Trusted(toyName, proposal.Repo)).To(BeFalse())
		Expect(decide(derived)).To(Equal(policy.Wake), "derived")
		Expect(decide(committed)).To(Equal(policy.Wake), "committed to")
		Expect(decide(foreign)).To(Equal(policy.Hold), "neither")
	})

	It("words a host from its declaration and web base, and a host not in the table as unconfigured", func() {
		decl, web, ok := p.Wording("GitHub.com")
		Expect([]any{decl.Name, web, ok}).To(Equal([]any{"github", "https://github.com", true}))
		decl, web, ok = p.Wording(toyName)
		Expect([]any{decl.Name, web, ok}).To(Equal([]any{"toy", "https://toy.test", true}))
		decl, web, ok = p.Wording(nowhere)
		Expect([]any{decl, web, ok}).To(Equal([]any{forge.Unconfigured(), "", false}))
	})

	It("lists each provider's declaration once, in the order of its first host", func() {
		var names []string
		for _, d := range p.Providers() {
			names = append(names, d.Name)
		}
		Expect(names).To(Equal([]string{"github", "toy"}))
	})

	It("remembers push access on a host whose name lower-cases to one it does not case-fold to, and expires it", func() {
		const dotted = "\u0130.test" // lower-cases to i.test, which does not case-fold to it
		p = policy.New([]policy.Host{policy.DefaultHost(dotted, "https://x.test", github.Declaration())}, policy.Budgets{}, nil)
		plain := forge.Actor{Login: "secret-maint", Standing: "NONE"}
		p.RememberPush(dotted, strangeRepo, plain.Login, true, t0)
		Expect(p.Class(plain, dotted, strangeRepo)).To(Equal(policy.WakeEligible))

		Expect(func() { p.Expire(t0.Add(90 * 24 * time.Hour)) }).NotTo(Panic())
		Expect(p.Class(plain, dotted, strangeRepo)).To(Equal(policy.Other))
	})

	It("takes a dismissal from the host's declaration", func() {
		reviewOn := func(host string, a forge.Actor) differ.Fact {
			t := forge.ThreadRef{Host: host, Repo: strangeRepo, Number: 7}
			return differ.Fact{Kind: differ.ReviewStateChanged, Thread: t, Actor: a, Value: "DISMISSED"}
		}
		decide := func(f differ.Fact) policy.Disposition {
			b := registry.Binding{Thread: f.Thread, Kind: forge.Change, Own: true, Session: "sess-1", Role: registry.Subscriber}
			return p.DecideAll(context.Background(), []differ.Fact{f}, b, sessionDir)[0].Disposition
		}

		Expect(decide(reviewOn(gh, member))).To(Equal(policy.Hold), "GitHub's imposed verdict")
		Expect(decide(reviewOn(toyName, forge.Actor{Login: "cap", Standing: "captain"}))).
			To(Equal(policy.Wake), "a value the toy does not declare imposed")
	})
})
