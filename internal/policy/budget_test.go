package policy_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
)

var _ = Describe("CheckWake and CommitWake", func() {
	var (
		p  *policy.Policy
		t0 time.Time
	)

	BeforeEach(func() {
		p = newPolicy(&policyfakes.FakeCommitFinder{})
		t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	})

	ci := func(repo string) differ.Fact { return fact(differ.CIFailing, repo, nobody) }
	closed := func(repo string) differ.Fact {
		f := fact(differ.StateChanged, repo, stranger)
		f.Value = "CLOSED"
		return f
	}
	threadN := func(n int) forge.ThreadRef {
		return forge.ThreadRef{Host: "github.com", Repo: trustedRepo, Number: n}
	}
	// wakeOne checks one wake of f on t and commits it when allowed, as one
	// digest carrying that thread alone.
	wakeOne := func(session string, t forge.ThreadRef, f differ.Fact, at time.Time) bool {
		if !p.CheckWake(session, t, f, at) {
			return false
		}
		p.CommitWake(session, []policy.ThreadWake{{Thread: t, Fact: f}}, at)
		return true
	}
	// spend makes n wakes on thread t, a minute apart from start, and
	// returns how many were allowed.
	spend := func(session string, t forge.ThreadRef, f differ.Fact, start time.Time, n int) int {
		allowed := 0
		for i := range n {
			if wakeOne(session, t, f, start.Add(time.Duration(i)*time.Minute)) {
				allowed++
			}
		}
		return allowed
	}

	It("defaults to 4 per thread per hour, 12 per session per hour, 60 per session per day, 6 hours of exemption", func() {
		Expect(policy.DefaultBudgets()).To(Equal(policy.Budgets{
			ThreadPerHour:  4,
			SessionPerHour: 12,
			SessionPerDay:  60,
			ExemptWindow:   6 * time.Hour,
		}))
	})

	DescribeTable("Validate",
		func(b policy.Budgets, wantErr bool) {
			err := b.Validate()
			if wantErr {
				Expect(err).To(MatchError(policy.ErrInvalidBudget))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
		},
		Entry("the defaults", policy.DefaultBudgets(), false),
		Entry("all zero, meaning the defaults", policy.Budgets{}, false),
		Entry("a negative thread budget", policy.Budgets{ThreadPerHour: -1}, true),
		Entry("a negative session hourly budget", policy.Budgets{SessionPerHour: -1}, true),
		Entry("a negative daily budget", policy.Budgets{SessionPerDay: -1}, true),
		Entry("a negative exempt window", policy.Budgets{ExemptWindow: -time.Minute}, true),
	)

	It("names the negative budget", func() {
		Expect(policy.Budgets{SessionPerDay: -3}.Validate()).To(MatchError(ContainSubstring("session per day")))
	})

	It("fills a zero budget with its default", func() {
		p = githubPolicy(policy.Config{Budgets: policy.Budgets{ThreadPerHour: 2}}, viewer, nil)
		Expect(spend("s", threadN(1), ci(trustedRepo), t0, 3)).To(Equal(2))
		for i := 2; i <= 6; i++ {
			Expect(spend("s", threadN(i), ci(trustedRepo), t0, 2)).To(Equal(2), "thread %d", i)
		}
		Expect(wakeOne("s", threadN(7), ci(trustedRepo), t0.Add(10*time.Minute))).To(BeFalse(),
			"the session's default of 12 per hour")
	})

	It("refuses the wake after the thread's hourly budget", func() {
		Expect(spend("s", threadN(1), ci(trustedRepo), t0, 4)).To(Equal(4))
		Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0.Add(59*time.Minute))).To(BeFalse())
		Expect(wakeOne("s", threadN(2), ci(trustedRepo), t0.Add(59*time.Minute))).To(BeTrue(),
			"another thread of the same session")
	})

	It("allows the thread again an hour after its first wake", func() {
		Expect(spend("s", threadN(1), ci(trustedRepo), t0, 4)).To(Equal(4))
		Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0.Add(time.Hour))).To(BeTrue())
		Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0.Add(time.Hour))).To(BeFalse())
	})

	It("refuses the wake after the session's hourly budget, across threads", func() {
		for i := range 6 {
			Expect(spend("s", threadN(i), ci(trustedRepo), t0, 2)).To(Equal(2), "thread %d", i)
		}
		Expect(wakeOne("s", threadN(99), ci(trustedRepo), t0.Add(30*time.Minute))).To(BeFalse())
		Expect(wakeOne("other-session", threadN(98), ci(trustedRepo), t0.Add(30*time.Minute))).To(BeTrue())
	})

	It("refuses the wake after the session's daily budget", func() {
		for h := range 5 {
			start := t0.Add(time.Duration(2*h) * time.Hour)
			for i := range 6 {
				t := threadN(h*10 + i)
				Expect(spend("s", t, ci(trustedRepo), start, 2)).To(Equal(2), "hour %d thread %d", h, i)
			}
		}
		later := t0.Add(23 * time.Hour)
		Expect(wakeOne("s", threadN(500), ci(trustedRepo), later)).To(BeFalse())
		Expect(wakeOne("s", threadN(500), ci(trustedRepo), t0.Add(24*time.Hour))).To(BeTrue())
	})

	Describe("the first closed, merged or reopened fact per thread", func() {
		It("is exempt from the thread's and the session's hourly budgets", func() {
			for i := range 3 {
				Expect(spend("s", threadN(i), ci(trustedRepo), t0, 4)).To(Equal(4), "thread %d", i)
			}
			Expect(wakeOne("s", threadN(0), closed(trustedRepo), t0.Add(10*time.Minute))).To(BeTrue())
		})

		It("is exempt once per thread in any 6 hours", func() {
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0)).To(BeTrue())
			Expect(spend("s", threadN(1), ci(trustedRepo), t0, 4)).To(Equal(4),
				"the exempt wake used none of the thread's hourly budget")
			Expect(spend("s", threadN(1), ci(trustedRepo), t0.Add(5*time.Hour+30*time.Minute), 4)).To(Equal(4))
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0.Add(5*time.Hour+59*time.Minute))).To(BeFalse(),
				"the exemption is used and the thread's hourly budget is spent")
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0.Add(6*time.Hour))).To(BeTrue(),
				"a new 6 hours have begun")
			Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0.Add(6*time.Hour+time.Minute))).To(BeFalse(),
				"the thread's hourly budget is still spent")
		})

		It("is refused when the thread's hourly budget is spent and its exemption is used", func() {
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0)).To(BeTrue())
			Expect(spend("s", threadN(1), ci(trustedRepo), t0, 4)).To(Equal(4))
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0.Add(10*time.Minute))).To(BeFalse())
		})

		It("counts toward the session's daily budget", func() {
			p = githubPolicy(policy.Config{Budgets: policy.Budgets{SessionPerDay: 2}}, viewer, nil)
			Expect(wakeOne("s", threadN(1), closed(trustedRepo), t0)).To(BeTrue())
			Expect(wakeOne("s", threadN(2), closed(trustedRepo), t0)).To(BeTrue())
			Expect(wakeOne("s", threadN(3), ci(trustedRepo), t0)).To(BeFalse())
		})

		It("is refused when the session's daily budget is spent", func() {
			p = githubPolicy(policy.Config{Budgets: policy.Budgets{SessionPerDay: 1}}, viewer, nil)
			Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0)).To(BeTrue())
			Expect(wakeOne("s", threadN(2), closed(trustedRepo), t0.Add(time.Hour))).To(BeFalse())
		})
	})

	It("keeps wakes inside their windows across Expire", func() {
		Expect(spend("s", threadN(1), ci(trustedRepo), t0, 4)).To(Equal(4))
		p.Expire(t0.Add(30 * time.Minute))
		Expect(wakeOne("s", threadN(1), ci(trustedRepo), t0.Add(31*time.Minute))).To(BeFalse())
	})

	It("counts a thread's budget per session", func() {
		Expect(spend("a", threadN(1), ci(trustedRepo), t0, 5)).To(Equal(4))
		Expect(spend("b", threadN(1), ci(trustedRepo), t0.Add(5*time.Minute), 5)).To(Equal(4),
			"a's wakes are not b's")

		Expect(wakeOne("b", threadN(1), closed(trustedRepo), t0.Add(20*time.Minute))).To(BeTrue(), "b's exemption")
		Expect(wakeOne("a", threadN(1), closed(trustedRepo), t0.Add(21*time.Minute))).To(BeTrue(),
			"a's hourly budget is spent, and b's exemption is not a's")
		Expect(wakeOne("a", threadN(1), closed(trustedRepo), t0.Add(22*time.Minute))).To(BeFalse(),
			"a's exemption is used")
	})

	It("counts two threads differing only in space apart", func() {
		toy := func(space string) forge.ThreadRef {
			return forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: space, Number: 5}
		}
		Expect(spend("s", toy("issue"), ci(trustedRepo), t0, 5)).To(Equal(4))
		Expect(wakeOne("s", toy("change"), ci(trustedRepo), t0.Add(5*time.Minute))).To(BeTrue(),
			"the issue's hourly budget is not the change's")

		Expect(wakeOne("s", toy("issue"), closed(trustedRepo), t0.Add(6*time.Minute))).To(BeTrue())
		Expect(wakeOne("s", toy("change"), closed(trustedRepo), t0.Add(6*time.Minute))).To(BeTrue(),
			"the issue's exemption is not the change's")
	})

	It("records nothing on a check", func() {
		for range 100 {
			Expect(p.CheckWake("s", threadN(1), ci(trustedRepo), t0)).To(BeTrue())
		}
		Expect(spend("s", threadN(1), ci(trustedRepo), t0, 5)).To(Equal(4))
	})

	It("counts one digest waking three threads as one session wake and three thread wakes", func() {
		p = githubPolicy(policy.Config{Budgets: policy.Budgets{SessionPerHour: 2, ThreadPerHour: 1}}, viewer, nil)
		p.CommitWake("s", []policy.ThreadWake{
			{Thread: threadN(1), Fact: ci(trustedRepo)},
			{Thread: threadN(2), Fact: ci(trustedRepo)},
			{Thread: threadN(3), Fact: ci(trustedRepo)},
		}, t0)

		for i := 1; i <= 3; i++ {
			Expect(p.CheckWake("s", threadN(i), ci(trustedRepo), t0)).To(BeFalse(), "thread %d's wake was recorded", i)
		}
		Expect(p.CheckWake("s", threadN(4), ci(trustedRepo), t0)).To(BeTrue(), "one of the session's two hourly wakes is left")
		p.CommitWake("s", []policy.ThreadWake{{Thread: threadN(4), Fact: ci(trustedRepo)}}, t0)
		Expect(p.CheckWake("s", threadN(5), ci(trustedRepo), t0)).To(BeFalse(), "the session's two hourly wakes are used")
	})

	It("commits nothing for a digest with no thread", func() {
		p = githubPolicy(policy.Config{Budgets: policy.Budgets{SessionPerDay: 1}}, viewer, nil)
		p.CommitWake("s", nil, t0)
		Expect(p.CheckWake("s", threadN(1), ci(trustedRepo), t0)).To(BeTrue())
	})

	Describe("a digest's session wake", func() {
		BeforeEach(func() {
			p = githubPolicy(policy.Config{Budgets: policy.Budgets{SessionPerHour: 1}}, viewer, nil)
		})

		It("is exempt from the session's hourly budget when every thread's fact was exempt", func() {
			p.CommitWake("s", []policy.ThreadWake{
				{Thread: threadN(1), Fact: closed(trustedRepo)},
				{Thread: threadN(2), Fact: closed(trustedRepo)},
			}, t0)
			Expect(p.CheckWake("s", threadN(3), ci(trustedRepo), t0)).To(BeTrue())
		})

		It("counts against the session's hourly budget when one thread's fact was not exempt", func() {
			p.CommitWake("s", []policy.ThreadWake{
				{Thread: threadN(1), Fact: closed(trustedRepo)},
				{Thread: threadN(2), Fact: ci(trustedRepo)},
			}, t0)
			Expect(p.CheckWake("s", threadN(3), ci(trustedRepo), t0)).To(BeFalse())
		})
	})
})
