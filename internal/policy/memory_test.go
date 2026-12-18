package policy_test

import (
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

var _ = Describe("Memory and Restore", func() {
	var (
		t0         time.Time
		old        *policy.Policy
		ci, closed differ.Fact
		maintainer forge.Actor
	)
	everyThread := func(forge.ThreadRef) bool { return true }
	threadN := func(n int) forge.ThreadRef { return forge.ThreadRef{Host: "github.com", Repo: trustedRepo, Number: n} }

	BeforeEach(func() {
		t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
		old = newPolicy(&policyfakes.FakeCommitFinder{})
		ci = fact(differ.CIFailing, trustedRepo, nobody)
		closed = fact(differ.StateChanged, trustedRepo, stranger)
		closed.Value = "CLOSED"
		maintainer = forge.Actor{Login: "Maint2", Standing: "NONE"}
	})

	It("give a new policy the wakes, the exemptions and the push access an old one learned", func() {
		for i := range 4 {
			old.CommitWake("sess-1", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0.Add(time.Duration(i)*time.Minute))
		}
		old.CommitWake("sess-1", []policy.ThreadWake{{Thread: threadN(2), Fact: closed}}, t0.Add(5*time.Minute))
		old.RememberPush("github.com", trustedRepo, maintainer.Login, true, t0)
		now := t0.Add(10 * time.Minute)
		Expect(old.Class(maintainer, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))

		fresh := newPolicy(&policyfakes.FakeCommitFinder{})
		fresh.Restore(old.Memory(), now, everyThread)

		Expect(fresh.Memory()).To(Equal(old.Memory()))
		Expect(fresh.CheckWake("sess-1", threadN(1), ci, now)).To(BeFalse(), "the thread's hourly budget is spent")
		Expect(fresh.Class(maintainer, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
		Expect(fresh.Named(maintainer, "github.com", trustedRepo)).To(BeTrue())
	})

	It("keeps a thread's exemption closed", func() {
		for i := range 4 {
			old.CommitWake("sess-1", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0.Add(time.Duration(i)*time.Minute))
		}
		old.CommitWake("sess-1", []policy.ThreadWake{{Thread: threadN(1), Fact: closed}}, t0.Add(5*time.Minute))
		now := t0.Add(10 * time.Minute)
		Expect(old.CheckWake("sess-1", threadN(1), closed, now)).To(BeFalse())

		fresh := newPolicy(&policyfakes.FakeCommitFinder{})
		Expect(fresh.CheckWake("sess-1", threadN(1), closed, now)).To(BeTrue(), "a policy that learned nothing")
		fresh.Restore(old.Memory(), now, everyThread)

		Expect(fresh.CheckWake("sess-1", threadN(1), closed, now)).To(BeFalse())
	})

	It("drops what no window covers at the restore, any time after it, threads no longer bound, and "+
		"push access its host no longer remembers", func() {
		gone := threadN(9)
		at := func(d time.Duration) time.Time { return t0.Add(d) }
		push := func(host, login string) registry.Push {
			return registry.Push{Host: host, Path: trustedRepo, Login: login}
		}
		fresh := newPolicy(&policyfakes.FakeCommitFinder{})

		fresh.Restore(registry.PolicyMemory{
			Wakes: registry.Wakes{
				Sessions: map[string][]registry.Wake{
					"sess-1": {{At: at(-25 * time.Hour)}, {At: at(-23 * time.Hour), Exempt: true}, {At: at(time.Minute)}},
					"sess-2": {{At: at(-25 * time.Hour)}},
				},
				Threads: map[forge.ThreadRef][]time.Time{
					threadN(1): {at(-61 * time.Minute), at(-59 * time.Minute), at(time.Minute)},
					gone:       {at(-time.Minute)},
				},
				Exempt: map[forge.ThreadRef]time.Time{
					threadN(1): at(-7 * time.Hour), threadN(2): at(-5 * time.Hour), threadN(3): at(time.Minute),
					gone: at(-time.Minute),
				},
			},
			Pushes: map[registry.Push]time.Time{
				push("github.com", "old"):      at(-91 * 24 * time.Hour),
				push("github.com", "kept"):     at(-89 * 24 * time.Hour),
				push("github.com", "later"):    at(time.Hour),
				push("elsewhere.example", "x"): at(-time.Hour),
				push("GitHub.com", "recased"):  at(-time.Hour),
			},
		}, t0, func(t forge.ThreadRef) bool { return t != gone })

		Expect(fresh.Memory()).To(Equal(registry.PolicyMemory{
			Wakes: registry.Wakes{
				Sessions: map[string][]registry.Wake{"sess-1": {{At: at(-23 * time.Hour), Exempt: true}}},
				Threads:  map[forge.ThreadRef][]time.Time{threadN(1): {at(-59 * time.Minute)}},
				Exempt:   map[forge.ThreadRef]time.Time{threadN(2): at(-5 * time.Hour)},
			},
			Pushes: map[registry.Push]time.Time{
				push("github.com", "kept"): at(-89 * 24 * time.Hour), push("github.com", "recased"): at(-time.Hour),
			},
		}))
	})

	It("keys push access as RememberPush does: the host's name as the policy holds it, path and login in lower case",
		func() {
			fresh := newPolicy(&policyfakes.FakeCommitFinder{})
			fresh.Restore(registry.PolicyMemory{Pushes: map[registry.Push]time.Time{
				{Host: "github.com", Path: "Trusted-Org/Widget", Login: "Maint2"}: t0,
			}}, t0, everyThread)

			Expect(fresh.Memory().Pushes).To(Equal(map[registry.Push]time.Time{
				{Host: "github.com", Path: "trusted-org/widget", Login: "maint2"}: t0,
			}))
			Expect(fresh.Class(maintainer, "github.com", trustedRepo)).To(Equal(policy.WakeEligible))
		})

	It("keeps the later time of two entries whose hosts differ only by case", func() {
		earlier, later := t0.Add(-2*24*time.Hour), t0.Add(-24*time.Hour)
		for range 20 {
			fresh := newPolicy(&policyfakes.FakeCommitFinder{})
			fresh.Restore(registry.PolicyMemory{Pushes: map[registry.Push]time.Time{
				{Host: "github.com", Path: trustedRepo, Login: "maint2"}: earlier,
				{Host: "GitHub.com", Path: trustedRepo, Login: "maint2"}: later,
				{Host: "GITHUB.COM", Path: trustedRepo, Login: "maint2"}: earlier,
			}}, t0, everyThread)

			Expect(fresh.Memory().Pushes).To(Equal(map[registry.Push]time.Time{
				{Host: "github.com", Path: trustedRepo, Login: "maint2"}: later,
			}))
		}
	})

	It("forgets push access on a host that declares none", func() {
		decl := github.Declaration()
		decl.Access = nil
		fresh := policy.New([]policy.Host{policy.DefaultHost("github.com", "https://github.com", decl)}, policy.Budgets{}, nil)

		fresh.Restore(registry.PolicyMemory{Pushes: map[registry.Push]time.Time{
			{Host: "github.com", Path: trustedRepo, Login: "maint2"}: t0,
		}}, t0, everyThread)

		Expect(fresh.Memory()).To(Equal(registry.PolicyMemory{}))
	})
})
