package policy_test

import (
	"sync"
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
	everyThread := func(string, forge.ThreadRef) bool { return true }
	threadN := func(n int) forge.ThreadRef { return forge.ThreadRef{Host: "github.com", Repo: trustedRepo, Number: n} }
	key := func(n int, session string) registry.WakeKey {
		return registry.WakeKey{Thread: threadN(n), Session: session}
	}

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
				Threads: map[registry.WakeKey][]time.Time{
					key(1, "sess-1"):                  {at(-61 * time.Minute), at(-59 * time.Minute), at(time.Minute)},
					{Thread: gone, Session: "sess-1"}: {at(-time.Minute)},
				},
				Exempt: map[registry.WakeKey]time.Time{
					key(1, "sess-1"): at(-7 * time.Hour), key(2, "sess-1"): at(-5 * time.Hour), key(3, "sess-1"): at(time.Minute),
					{Thread: gone, Session: "sess-1"}: at(-time.Minute),
				},
			},
			Pushes: map[registry.Push]time.Time{
				push("github.com", "old"):      at(-91 * 24 * time.Hour),
				push("github.com", "kept"):     at(-89 * 24 * time.Hour),
				push("github.com", "later"):    at(time.Hour),
				push("elsewhere.example", "x"): at(-time.Hour),
				push("GitHub.com", "recased"):  at(-time.Hour),
			},
		}, t0, func(_ string, t forge.ThreadRef) bool { return t != gone })

		Expect(fresh.Memory()).To(Equal(registry.PolicyMemory{
			Wakes: registry.Wakes{
				Sessions: map[string][]registry.Wake{"sess-1": {{At: at(-23 * time.Hour), Exempt: true}}},
				Threads:  map[registry.WakeKey][]time.Time{key(1, "sess-1"): {at(-59 * time.Minute)}},
				Exempt:   map[registry.WakeKey]time.Time{key(2, "sess-1"): at(-5 * time.Hour)},
			},
			Pushes: map[registry.Push]time.Time{
				push("github.com", "kept"): at(-89 * 24 * time.Hour), push("github.com", "recased"): at(-time.Hour),
			},
		}))
	})

	Describe("by thread and session", func() {
		// spend commits n wakes of session on thread t, a minute apart from
		// start.
		spend := func(p *policy.Policy, session string, n, count int, start time.Time) {
			for i := range count {
				p.CommitWake(session, []policy.ThreadWake{{Thread: threadN(n), Fact: ci}}, start.Add(time.Duration(i)*time.Minute))
			}
		}

		It("keeps two sessions' wakes on one thread apart across Memory and Restore", func() {
			spend(old, "a", 1, 3, t0)
			spend(old, "b", 1, 1, t0.Add(5*time.Minute))
			now := t0.Add(10 * time.Minute)

			Expect(old.Memory().Wakes.Threads).To(Equal(map[registry.WakeKey][]time.Time{
				key(1, "a"): {t0, t0.Add(time.Minute), t0.Add(2 * time.Minute)},
				key(1, "b"): {t0.Add(5 * time.Minute)},
			}))
			fresh := newPolicy(&policyfakes.FakeCommitFinder{})
			fresh.Restore(old.Memory(), now, everyThread)

			Expect(fresh.Memory()).To(Equal(old.Memory()))
			Expect(fresh.CheckWake("a", threadN(1), ci, now)).To(BeTrue(), "a's fourth")
			fresh.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, now)
			Expect(fresh.CheckWake("a", threadN(1), ci, now)).To(BeFalse(), "a's fifth")
			Expect(fresh.CheckWake("b", threadN(1), ci, now)).To(BeTrue(), "b has spent one")
		})

		It("drops at Restore the wakes and exemption of a pair bound refuses, keeping the thread's other pairs", func() {
			spend(old, "a", 1, 4, t0)
			spend(old, "b", 1, 4, t0)
			old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: closed}}, t0.Add(5*time.Minute))
			old.CommitWake("b", []policy.ThreadWake{{Thread: threadN(1), Fact: closed}}, t0.Add(5*time.Minute))
			now := t0.Add(10 * time.Minute)

			fresh := newPolicy(&policyfakes.FakeCommitFinder{})
			fresh.Restore(old.Memory(), now, func(s string, t forge.ThreadRef) bool { return s == "a" && t == threadN(1) })

			Expect(fresh.Memory().Wakes.Threads).To(HaveLen(1))
			Expect(fresh.Memory().Wakes.Threads).To(HaveKey(key(1, "a")))
			Expect(fresh.Memory().Wakes.Exempt).To(Equal(map[registry.WakeKey]time.Time{key(1, "a"): t0.Add(5 * time.Minute)}))
			Expect(fresh.CheckWake("b", threadN(1), closed, now)).To(BeTrue(), "b's exemption was dropped")
			Expect(fresh.CheckWake("a", threadN(1), closed, now)).To(BeFalse())
		})

		Describe("MoveWakes", func() {
			It("gives the session moved to the wakes of the one moved from, on the one thread named", func() {
				spend(old, "a", 1, 4, t0)
				spend(old, "a", 2, 2, t0)
				now := t0.Add(10 * time.Minute)

				old.MoveWakes("a", "c", new(threadN(1)))

				Expect(old.CheckWake("c", threadN(1), ci, now)).To(BeFalse(), "c has a's 4")
				Expect(old.CheckWake("a", threadN(1), ci, now)).To(BeTrue(), "a's wakes on thread 1 moved")
				Expect(old.Memory().Wakes.Threads).To(Equal(map[registry.WakeKey][]time.Time{
					key(1, "c"): {t0, t0.Add(time.Minute), t0.Add(2 * time.Minute), t0.Add(3 * time.Minute)},
					key(2, "a"): {t0, t0.Add(time.Minute)},
				}), "a's other threads stay a's")
			})

			It("moves every thread when none is named, the exemptions with them, and not the session's own wakes",
				func() {
					spend(old, "a", 1, 2, t0)
					old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(2), Fact: closed}}, t0.Add(3*time.Minute))

					old.MoveWakes("a", "c", nil)

					m := old.Memory()
					Expect(m.Wakes.Threads).To(Equal(map[registry.WakeKey][]time.Time{key(1, "c"): {t0, t0.Add(time.Minute)}}))
					Expect(m.Wakes.Exempt).To(Equal(map[registry.WakeKey]time.Time{key(2, "c"): t0.Add(3 * time.Minute)}))
					Expect(m.Wakes.Sessions).To(HaveKey("a"))
					Expect(m.Wakes.Sessions).NotTo(HaveKey("c"))
				})

			It("merges onto a session with entries of its own: times in order, the later exemption", func() {
				old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0)
				old.CommitWake("c", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0.Add(time.Minute))
				old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0.Add(2*time.Minute))
				old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: closed}}, t0.Add(3*time.Minute))
				old.CommitWake("c", []policy.ThreadWake{{Thread: threadN(1), Fact: closed}}, t0.Add(4*time.Minute))
				old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(2), Fact: closed}}, t0.Add(6*time.Minute))
				old.CommitWake("c", []policy.ThreadWake{{Thread: threadN(2), Fact: closed}}, t0.Add(5*time.Minute))

				old.MoveWakes("a", "c", nil)

				m := old.Memory()
				Expect(m.Wakes.Threads).To(Equal(map[registry.WakeKey][]time.Time{
					key(1, "c"): {t0, t0.Add(time.Minute), t0.Add(2 * time.Minute)},
				}))
				Expect(m.Wakes.Exempt).To(Equal(map[registry.WakeKey]time.Time{
					key(1, "c"): t0.Add(4 * time.Minute), key(2, "c"): t0.Add(6 * time.Minute),
				}))
			})

			It("loses no wake committed while sessions' wakes move back and forth", func() {
				var wg sync.WaitGroup
				// One time for every commit, since a commit's time must not run
				// backwards.
				for range 50 {
					wg.Go(func() {
						old.CommitWake("a", []policy.ThreadWake{{Thread: threadN(1), Fact: ci}}, t0)
						old.CheckWake("c", threadN(1), ci, t0)
					})
				}
				wg.Go(func() {
					for range 50 {
						old.MoveWakes("a", "c", nil)
						old.MoveWakes("c", "a", new(threadN(1)))
					}
				})
				wg.Wait()

				m := old.Memory().Wakes.Threads
				Expect(len(m[key(1, "a")]) + len(m[key(1, "c")])).To(Equal(50))
			})

			It("changes nothing when a session is moved onto itself or has nothing to move", func() {
				spend(old, "a", 1, 2, t0)
				before := old.Memory()

				old.MoveWakes("a", "a", nil)
				old.MoveWakes("z", "a", nil)
				old.MoveWakes("a", "c", new(threadN(9)))

				Expect(old.Memory()).To(Equal(before))
			})
		})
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
