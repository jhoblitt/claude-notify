package deliver_test

import (
	"context"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// githubPolicy is a policy whose one host is github.com, configured by cfg
// as the top-level keys configure it, for the account login.
func githubPolicy(cfg policy.Config, login string, finder policy.CommitFinder) *policy.Policy {
	p := policy.New([]policy.Host{policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), cfg)},
		cfg.Budgets, finder)
	p.SetViewer("github.com", login)
	return p
}

var _ = Describe("wake-associations, with the real policy, deliverer and digest", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
	})

	// deliverOne has a policy over cfg decide f on s1's own thread 1 in
	// octo/repo, trusted only when cfg says so, expects a wake, and returns
	// the frame written. prepare, if any, runs on the policy first.
	deliverOne := func(cfg policy.Config, f differ.Fact, prepare ...func(*policy.Policy)) string {
		GinkgoHelper()
		pol := githubPolicy(cfg, "me", nil)
		for _, fn := range prepare {
			fn(pol)
		}
		h.d = deliver.New(deliver.Deps{
			Sender: h.sender, Lister: h.lister, Sessions: h.sessions, Budget: pol, Trust: pol,
			Store: h.store, Clock: h.clock, Authors: pol, Logger: slog.New(slog.DiscardHandler),
		}, h.opts)
		decided := pol.DecideAll(context.Background(), []differ.Fact{f}, subscriberBinding(s1, 1), "")
		Expect(decided).To(Equal([]policy.Decision{wake(f)}))
		h.offer(s1, decided...)
		h.flush()
		return h.frame(0)
	}

	It("wakes for a stranger's comment under ANY and carries no login", func() {
		text := deliverOne(policy.Config{WakeAssociations: []string{policy.AnyAccount}},
			comments(1, forge.Actor{Login: "zqxstrangerq", Standing: "NONE"}, 1))

		Expect(text).To(ContainSubstring("\n- 1 new comment from another account.\n"))
		Expect(text).NotTo(ContainSubstring("zqxstrangerq"))
	})

	It("wakes for a member's comment under the default list and carries no login", func() {
		text := deliverOne(policy.Config{WakeAssociations: github.Declaration().DefaultWake},
			comments(1, forge.Actor{Login: "zqxmemberq", Standing: "MEMBER"}, 1))

		Expect(text).To(ContainSubstring("\n- 1 new comment from a maintainer of the repository (member).\n"))
		Expect(text).NotTo(ContainSubstring("zqxmemberq"))
	})

	It("names a merge in a trusted repository by a collaborator whose push access is remembered, as v0.1.0 did", func() {
		merged := differ.Fact{Kind: differ.StateChanged, Thread: ref(1), Actor: forge.Actor{Login: "collab"}, Value: "MERGED"}

		text := deliverOne(policy.Config{TrustedRepos: []string{"octo"}, WakeAssociations: github.Declaration().DefaultWake},
			merged, func(p *policy.Policy) { p.RememberPush("github.com", ref(1).Repo, "collab", true, t0) })

		Expect(text).To(ContainSubstring("\n- Merged by @collab.\n"))
	})

	It("names a wake-login in an untrusted repository", func() {
		text := deliverOne(policy.Config{WakeLogins: []string{"friend"}},
			comments(1, forge.Actor{Login: "friend", Standing: "CONTRIBUTOR"}, 1))

		Expect(text).To(ContainSubstring("\n- 1 new comment from @friend.\n"))
	})
})
