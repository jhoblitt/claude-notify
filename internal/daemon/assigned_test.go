package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("binding a backport assigned to the account", func() {
	var (
		h *harness
		// found are the backports GitHub has; the assigned search returns
		// those assigned to the account, a group's search those in its
		// repositories.
		found   []forge.Derived
		links   map[string][]lookup.Reference
		created map[string][]forge.ThreadRef
		// originals is what GitHub answers for each original read.
		originals map[int]forge.Original
		// created is what a read of a created pull request answers.
		resolved map[int]forge.Detection
		optOuts  []forge.ThreadRef
	)

	// assigned is thread n, an assigned backport of thread of.
	assigned := func(n, of int) forge.Derived {
		return forge.Derived{Ref: ref(n), NodeID: node(n), RepoID: "R_repo", Assigned: true, Of: of}
	}

	// recordedAs is the binding made of session to backport n of of.
	recordedAs := func(session string, n, of int, basis string) registry.Binding {
		b := binding(session, n, registry.Subscriber)
		b.Own, b.Origin, b.BackportOf, b.Basis = false, registry.OriginBackport, of, basis
		return b
	}

	// automaticBinding is session's subscriber binding of thread n that its
	// tool's creation of it made.
	automaticBinding := func(session string, n int) registry.Binding {
		b := binding(session, n, registry.Subscriber)
		b.Origin = registry.OriginCreation
		return b
	}

	offer := func(bps ...forge.Derived) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, bp := range bps {
			found = append(found, bp)
			det := detection(bp.Ref.Number)
			det.Ref, det.ViewerIsAuthor = bp.Ref, false
			h.dets[bp.NodeID] = det
			h.checks[bp.NodeID] = forge.HeadChecks{HeadOID: head1, Checks: green}
			h.contents[bp.NodeID] = content()
		}
	}

	// own binds session as subscriber to thread n, mutated, already observed.
	own := func(session string, n int, mutate func(*registry.Binding)) {
		h.bind(session, n, registry.Subscriber)
		h.mu.Lock()
		mutate(&h.bindings[len(h.bindings)-1])
		h.dets[node(n)] = detection(n)
		h.mu.Unlock()
		h.observe(session, n)
	}

	register := func(id string, at time.Time) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, RegisteredAt: at, Cwd: "/work/" + id}
	}

	link := func(id string, n int) {
		links[id] = append(links[id], lookup.Reference{Ref: ref(n)})
	}

	// merged makes thread n, as an original read finds it, a pull request
	// another account opened that the account merged.
	merged := func(n int) {
		det := detection(n)
		det.State, det.ViewerIsAuthor = "MERGED", false
		originals[n] = forge.Original{Detection: det, MergedByAccount: true}
	}

	bindings := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
	}

	originalReads := func() []int {
		var out []int
		for i := range h.forge.OriginalByCallCount() {
			_, r, login := h.forge.OriginalByArgsForCall(i)
			Expect(login).To(Equal("me"))
			out = append(out, r.Number)
		}
		return out
	}

	round := func(ctx context.Context) {
		GinkgoHelper()
		h.advance(h.cfg.InferEvery)
		h.cycle(ctx)
	}

	BeforeEach(func() {
		h = newHarness()
		h.account = "me"
		h.rebuild()
		found, optOuts = nil, nil
		links = map[string][]lookup.Reference{}
		created = map[string][]forge.ThreadRef{}
		originals = map[int]forge.Original{}
		resolved = map[int]forge.Detection{}
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
			out := createdLinks(created)
			for id, ls := range links {
				out[id] = append(out[id], ls...)
			}
			return out, nil
		}
		h.forge.CommitsByStub = func(_ context.Context, refs []forge.ThreadRef, _ string) ([]forge.Commits, error) {
			out := make([]forge.Commits, len(refs))
			for i, r := range refs {
				out[i] = forge.Commits{Ref: r, Err: forge.ErrNotFound}
			}
			return out, nil
		}
		h.forge.DerivedStub = func(_ context.Context, groups [][]string, assignee string, _ time.Duration) (
			forge.DerivedSearch, error,
		) {
			h.log("search:%s", assignee)
			h.mu.Lock()
			defer h.mu.Unlock()
			var out forge.DerivedSearch
			for _, bp := range found {
				inGroup := slices.ContainsFunc(groups, func(g []string) bool {
					return slices.ContainsFunc(g, func(r string) bool { return strings.EqualFold(r, bp.Ref.Repo) })
				})
				if inGroup || assignee != "" && bp.Assigned {
					out.Found = append(out.Found, bp)
				}
			}
			return out, nil
		}
		h.forge.OriginalByStub = func(_ context.Context, r forge.ThreadRef, _ string) (forge.Original, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if o, ok := originals[r.Number]; ok {
				return o, nil
			}
			return forge.Original{}, fmt.Errorf("%s: %w", secretText, forge.ErrNotFound)
		}
		h.forge.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if det, ok := resolved[r.Number]; ok {
				return det, nil
			}
			return forge.Detection{}, fmt.Errorf("%s: %w", secretText, forge.ErrNotFound)
		}
		h.store.OptedOutStub = func(_ string, t forge.ThreadRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return slices.Contains(optOuts, t)
		}
		h.store.BindStub = func(b registry.Binding) error {
			h.log("bind:%s", b.Session)
			h.mu.Lock()
			defer h.mu.Unlock()
			if !b.Explicit() && slices.Contains(optOuts, b.Thread) {
				return registry.ErrOptedOut
			}
			h.bindings = slices.DeleteFunc(h.bindings, func(o registry.Binding) bool {
				return o.Session == b.Session && o.Thread == b.Thread
			})
			h.bindings = append(h.bindings, b)
			return nil
		}
		register(s1, t0.Add(-time.Minute))
	})

	It("searches for the account's assigned backports first, by its login", func(ctx SpecContext) {
		own(s1, 1, func(*registry.Binding) {})

		h.cycle(ctx)

		Expect(h.called()).To(ContainElement("search:me"))
		_, groups, assignee, _ := h.forge.DerivedArgsForCall(0)
		Expect(assignee).To(Equal("me"))
		Expect(groups).To(Equal([][]string{{"octo/repo"}}))
	})

	DescribeTable("binds it to a session subscribed to its original, however it was bound, "+
		"recording how the original is the account's",
		func(ctx SpecContext, mutate func(*registry.Binding), bp forge.Derived, basis, msg string) {
			own(s1, 1, mutate)
			offer(bp)

			h.cycle(ctx)

			Expect(bindings()).To(ContainElement(recordedAs(s1, 2, 1, basis)))
			Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
				ContainSubstring(`"level":"INFO"`), ContainSubstring(`"msg":"`+msg+`"`), ContainSubstring(`"session":"s1"`),
				ContainSubstring(`"thread":"github.com/octo/repo#2"`), ContainSubstring(`"backport_of":1`),
			)))
			Expect(originalReads()).To(BeEmpty(), "a bound original is not read")
		},
		Entry("one the account opened", func(*registry.Binding) {}, assigned(2, 1), "",
			"backport bound to a session subscribed to its original"),
		Entry("one the account committed to, assigned", func(b *registry.Binding) {
			b.Own, b.Origin, b.Committed = false, registry.OriginCommitted, true
		}, assigned(2, 1), registry.BasisCommitted, "backport bound to a session subscribed to its original"),
		Entry("one the account committed to, not assigned", func(b *registry.Binding) {
			b.Own, b.Origin, b.Committed = false, registry.OriginCommitted, true
		}, forge.Derived{Ref: ref(2), NodeID: node(2), RepoID: "R_repo", Of: 1}, registry.BasisCommitted,
			"backport bound to a session subscribed to its original"),
		Entry("another account's, subscribed to by hand", func(b *registry.Binding) { b.Own = false },
			assigned(2, 1), registry.BasisAssigned,
			"backport assigned to the account bound to the session connected with its original"),
		Entry("another account's, itself a backport", func(b *registry.Binding) { b.Own, b.BackportOf = false, 7 },
			assigned(2, 1), registry.BasisAssigned,
			"backport assigned to the account bound to the session connected with its original"),
	)

	It("binds it, with no binding to its original, to the most recently registered session whose transcript links "+
		"the original, reading the original's repository once", func(ctx SpecContext) {
		register(s2, t0)
		link(s1, 1)
		link(s2, 1)
		merged(1)
		offer(assigned(2, 1))

		h.cycle(ctx)
		Expect(bindings()).To(ConsistOf(recordedAs(s2, 2, 1, registry.BasisAssigned)))

		offer(assigned(3, 1))
		round(ctx)
		Expect(bindings()).To(ContainElement(recordedAs(s2, 3, 1, registry.BasisAssigned)))
		Expect(originalReads()).To(Equal([]int{1}), "read once in the daemon's run")
	})

	It("binds it through a linked original the account opened and did not merge, as one it opened",
		func(ctx SpecContext) {
			link(s1, 1)
			det := detection(1)
			det.State = "MERGED"
			originals[1] = forge.Original{Detection: det}
			offer(assigned(2, 1))

			h.cycle(ctx)

			Expect(bindings()).To(ConsistOf(recordedAs(s1, 2, 1, "")))
		})

	It("looks again each round at a backport refused for a session only a link connects with it, "+
		"and binds it once the refusal no longer holds", func(ctx SpecContext) {
		link(s1, 1)
		merged(1)
		offer(assigned(2, 1))
		optOuts = []forge.ThreadRef{ref(2)}

		round(ctx)
		round(ctx)
		Expect(bindings()).To(BeEmpty())

		optOuts = nil
		round(ctx)
		Expect(bindings()).To(ConsistOf(recordedAs(s1, 2, 1, registry.BasisAssigned)))
	})

	It("binds it to every session subscribed to an original the account neither opened nor committed to, "+
		"as assigned", func(ctx SpecContext) {
		own(s1, 1, func(b *registry.Binding) { b.Own = false })
		own(s2, 1, func(b *registry.Binding) { b.Own, b.Origin = false, registry.OriginTranscript })
		offer(assigned(2, 1))

		h.cycle(ctx)

		Expect(bindings()).To(ContainElements(
			recordedAs(s1, 2, 1, registry.BasisAssigned), recordedAs(s2, 2, 1, registry.BasisAssigned)))
		Expect(originalReads()).To(BeEmpty())
	})

	It("binds it through a linked original beside a binding another session made of it by command", func(ctx SpecContext) {
		link(s1, 1)
		merged(1)
		offer(assigned(2, 1))
		byHand := binding("s0", 2, registry.Subscriber)
		h.bindings = append(h.bindings, byHand)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(byHand, recordedAs(s1, 2, 1, registry.BasisAssigned)))
	})

	It("binds it through a linked original beside a session that holds it as a backport of the same original",
		func(ctx SpecContext) {
			link(s1, 1)
			merged(1)
			offer(assigned(2, 1))
			former := recordedAs("s0", 2, 1, registry.BasisAssigned)
			h.bindings = append(h.bindings, former)

			h.cycle(ctx)

			Expect(bindings()).To(ConsistOf(former, recordedAs(s1, 2, 1, registry.BasisAssigned)))
		})

	It("prefers a session subscribed to the original over one that links it", func(ctx SpecContext) {
		register(s2, t0)
		own(s1, 1, func(b *registry.Binding) { b.Own = false })
		link(s2, 1)
		merged(1)
		offer(assigned(2, 1))

		h.cycle(ctx)

		Expect(bindings()).To(ContainElement(recordedAs(s1, 2, 1, registry.BasisAssigned)))
	})

	It("leaves it unbound while no session is connected with its original, and binds it once one links it",
		func(ctx SpecContext) {
			merged(1)
			own(s1, 9, func(*registry.Binding) {})
			offer(assigned(2, 1))

			round(ctx)
			round(ctx)
			Expect(bindings()).NotTo(ContainElement(HaveField("Thread", ref(2))))

			link(s1, 1)
			round(ctx)
			Expect(bindings()).To(ContainElement(recordedAs(s1, 2, 1, registry.BasisAssigned)))
		})

	DescribeTable("leaves it unbound",
		func(ctx SpecContext, setup func()) {
			link(s1, 1)
			merged(1)
			offer(assigned(2, 1))
			setup()
			before := bindings()

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(before))
		},
		Entry("when it is not assigned to the account and its original is not the account's", func() {
			found[0].Assigned = false
			own(s1, 1, func(b *registry.Binding) { b.Own = false })
		}),
		Entry("when the linked original is in a repository with its name but another id", func() {
			o := originals[1]
			o.Detection.RepoID = "R_someone_elses"
			originals[1] = o
		}),
		Entry("when the account neither merged nor approved the linked original", func() {
			o := originals[1]
			o.MergedByAccount = false
			originals[1] = o
		}),
		Entry("when the linked original read back is another number", func() {
			o := originals[1]
			o.Detection.Ref.Number = 7
			originals[1] = o
		}),
		Entry("when the linked original read back is in another space", func() {
			o := originals[1]
			o.Detection.Ref.Space = "issue"
			originals[1] = o
		}),
		Entry("when the linked original read back is an issue", func() {
			o := originals[1]
			o.Detection.Kind = forge.Issue
			originals[1] = o
		}),
		Entry("when the only binding to the original's number is to an issue", func() {
			links = map[string][]lookup.Reference{}
			own("s0", 1, func(b *registry.Binding) { b.Own, b.Kind = false, forge.Issue })
		}),
		Entry("when the bound original is in a repository with its name but another id", func() {
			own("s0", 1, func(b *registry.Binding) { b.Own, b.RepoID = false, "R_someone_elses" })
			links = map[string][]lookup.Reference{}
		}),
		Entry("when GitHub does not show the linked original", func() { delete(originals, 1) }),
		Entry("when the session that links the original is not registered", func() {
			links = map[string][]lookup.Reference{"gone": {{Ref: ref(1)}}}
		}),
		Entry("when another session is subscribed to it automatically", func() {
			h.bindings = append(h.bindings, automaticBinding("s0", 2))
		}),
		Entry("when the session watches it", func() { h.bindings = append(h.bindings, binding(s1, 2, registry.Watcher)) }),
		Entry("when an opt-out is recorded for it", func() { optOuts = []forge.ThreadRef{ref(2)} }),
		Entry("when it is the original's own node", func() { found[0].NodeID = node(1) }),
	)

	DescribeTable("attributes it only to an original in its own space",
		func(ctx SpecContext, setup func(space string), originalSpace string, binds bool) {
			h.addToy(h.forge, h.account)
			setup(originalSpace)
			bp := assigned(2, 1)
			bp.Ref = onToy(bp.Ref, "change")
			offer(bp)

			round(ctx)
			round(ctx)

			want := recordedAs(s1, 2, 1, registry.BasisAssigned)
			want.Thread = onToy(want.Thread, "change")
			if binds {
				Expect(bindings()).To(ContainElement(want))
			} else {
				Expect(bindings()).NotTo(ContainElement(HaveField("Thread.Number", 2)))
			}
		},
		Entry("not one bound to the session but opened by another account, in another space with its path and number",
			func(space string) {
				own(s1, 1, func(b *registry.Binding) { b.Own, b.Thread = false, onToy(b.Thread, space) })
			},
			"issue", false),
		Entry("one a session's binding names in its space",
			func(space string) {
				own(s1, 1, func(b *registry.Binding) { b.Own, b.Thread = false, onToy(b.Thread, space) })
			},
			"change", true),
		Entry("not one a transcript links in another space with its path and number",
			func(space string) {
				r := onToy(ref(1), space)
				links[s1] = []lookup.Reference{{Ref: r}}
				merged(1)
				o := originals[1]
				o.Detection.Ref, o.Detection.State = onToy(ref(1), "change"), "done"
				originals[1] = o
			},
			"issue", false),
		Entry("one a transcript links in its space",
			func(space string) {
				r := onToy(ref(1), space)
				links[s1] = []lookup.Reference{{Ref: r}}
				merged(1)
				o := originals[1]
				o.Detection.Ref, o.Detection.State = onToy(ref(1), "change"), "done"
				originals[1] = o
			},
			"change", true),
	)

	It("binds at most ten backports of one original", func(ctx SpecContext) {
		own(s1, 1, func(b *registry.Binding) { b.Own = false })
		for n := 100; n <= 110; n++ {
			offer(assigned(n, 1))
		}

		round(ctx)
		round(ctx)

		n := 0
		for _, b := range bindings() {
			if b.BackportOf == 1 {
				n++
			}
		}
		Expect(n).To(Equal(10))
	})

	It("does not charge it to the session's inferred cap", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 1
		h.rebuild()
		own(s1, 5, func(b *registry.Binding) { b.Origin = registry.OriginTranscript })
		link(s1, 1)
		merged(1)
		offer(assigned(2, 1))

		h.cycle(ctx)

		Expect(bindings()).To(ContainElement(recordedAs(s1, 2, 1, registry.BasisAssigned)))
	})

	It("counts the original's read toward the round's reads, and makes it on a later round when none are left",
		func(ctx SpecContext) {
			h.cfg.MaxInferReads = 1
			h.rebuild()
			created[s1] = []forge.ThreadRef{ref(5)}
			resolved[5] = detection(5)
			link(s1, 1)
			merged(1)
			offer(assigned(2, 1))

			round(ctx)
			Expect(h.forge.ResolveCallCount()).To(Equal(1), "the created pull request took the round's one read")
			Expect(originalReads()).To(BeEmpty())
			Expect(bindings()).NotTo(ContainElement(HaveField("Thread", ref(2))))

			round(ctx)
			Expect(originalReads()).To(Equal([]int{1}))
			Expect(bindings()).To(ContainElement(recordedAs(s1, 2, 1, registry.BasisAssigned)))
		})

	It("does not search for assigned backports without the account's login, or with nothing to connect one to",
		func(ctx SpecContext) {
			h.cycle(ctx)
			Expect(h.forge.DerivedCallCount()).To(BeZero(), "no binding and no link")

			h.account = ""
			h.rebuild()
			own(s1, 1, func(*registry.Binding) {})
			round(ctx)
			_, _, assignee, _ := h.forge.DerivedArgsForCall(0)
			Expect(assignee).To(BeEmpty())
		})

	DescribeTable("binds it through a linked original only when GitHub records the account acting on it",
		func(ctx SpecContext, mergedBy, approved, binds bool) {
			link(s1, 1)
			det := detection(1)
			det.State, det.ViewerIsAuthor = "MERGED", false
			originals[1] = forge.Original{Detection: det, MergedByAccount: mergedBy, ApprovedByAccount: approved}
			offer(assigned(2, 1))

			h.cycle(ctx)

			if binds {
				Expect(bindings()).To(ConsistOf(recordedAs(s1, 2, 1, registry.BasisAssigned)))
			} else {
				Expect(bindings()).To(BeEmpty())
			}
		},
		Entry("merged by the account", true, false, true),
		Entry("merged by someone else and approved by the account", false, true, true),
		Entry("merged and approved by the account", true, true, true),
		Entry("neither merged nor approved by the account", false, false, false),
	)

	It("reads an open original the account has not acted on again on a later round, and binds once it approves",
		func(ctx SpecContext) {
			link(s1, 1)
			det := detection(1)
			det.ViewerIsAuthor = false
			originals[1] = forge.Original{Detection: det}
			offer(assigned(2, 1))

			round(ctx)
			Expect(bindings()).To(BeEmpty())

			originals[1] = forge.Original{Detection: det, ApprovedByAccount: true}
			round(ctx)
			Expect(bindings()).To(ConsistOf(recordedAs(s1, 2, 1, registry.BasisAssigned)))
			Expect(originalReads()).To(Equal([]int{1, 1}))
		})

	It("does not read a merged original the account did not act on again", func(ctx SpecContext) {
		link(s1, 1)
		merged(1)
		o := originals[1]
		o.MergedByAccount = false
		originals[1] = o
		offer(assigned(2, 1))

		round(ctx)
		round(ctx)

		Expect(originalReads()).To(Equal([]int{1}))
		Expect(bindings()).To(BeEmpty())
	})

	DescribeTable("reads nothing for a backport it would leave alone anyway",
		func(ctx SpecContext, setup func()) {
			link(s1, 1)
			merged(1)
			offer(assigned(2, 1))
			setup()

			round(ctx)
			round(ctx)

			Expect(originalReads()).To(BeEmpty())
			Expect(h.store.BindCallCount()).To(BeZero())
		},
		Entry("another session is subscribed to it automatically", func() {
			h.bindings = append(h.bindings, automaticBinding("s0", 2))
		}),
		Entry("the session watches it", func() { h.bindings = append(h.bindings, binding(s1, 2, registry.Watcher)) }),
		Entry("an opt-out is recorded for it", func() { optOuts = []forge.ThreadRef{ref(2)} }),
	)

	It("remembers a bounded number of originals' reads, and reads no new one past it, saying so once",
		func(ctx SpecContext) {
			h.d.LimitOriginals(1)
			link(s1, 1)
			link(s1, 3)
			merged(1)
			merged(3)
			offer(assigned(2, 1), assigned(4, 3))

			round(ctx)
			round(ctx)

			Expect(originalReads()).To(Equal([]int{1}))
			Expect(bindings()).To(ConsistOf(recordedAs(s1, 2, 1, registry.BasisAssigned)))
			n := 0
			for _, l := range loudLogs(h.logs.String()) {
				if strings.Contains(l, "as many backports' originals are remembered as allowed") {
					n++
				}
			}
			Expect(n).To(Equal(1))
		})

	It("logs no text from GitHub at info level or above", func(ctx SpecContext) {
		link(s1, 1)
		merged(1)
		offer(assigned(2, 1))

		round(ctx)

		for _, l := range loudLogs(h.logs.String()) {
			Expect(l).NotTo(ContainSubstring(secretText))
			Expect(l).NotTo(ContainSubstring(`"me"`))
		}
	})
})
