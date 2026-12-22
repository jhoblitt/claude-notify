package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	gh "github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// pushed is the id of a commit the account committed; forgedOID one GitHub
// credits to the account that was made elsewhere.
const (
	pushed    = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	forgedOID = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"
)

// committedTo is the binding the committed rule makes of session to thread
// n as detection(n) names it.
func committedTo(session string, n int) registry.Binding {
	b := binding(session, n, registry.Subscriber)
	b.Own, b.Origin, b.Committed = false, registry.OriginCommitted, true
	return b
}

var _ = Describe("binding a pull request the account committed to", func() {
	var (
		h *harness
		// links are the transcripts' links, by session.
		links map[string][]lookup.Reference
		// github is what a commit read returns for each thread number.
		github map[int]forge.Commits
		// madeIn holds the directories whose reflog shows a commit made there.
		madeIn  map[string]bool
		optOuts []forge.ThreadRef
		// ownOptOuts are opt-outs of one session each; optOuts hold for every session.
		ownOptOuts []registry.OptOut
	)

	// register registers session id at at, working in /work/<id>.
	register := func(id string, at time.Time) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, RegisteredAt: at, Cwd: "/work/" + id}
	}

	link := func(id string, n int) {
		links[id] = append(links[id], lookup.Reference{Ref: ref(n)})
	}

	// contributorPR makes thread n an open pull request another account
	// opened, carrying commits GitHub credits to the account.
	contributorPR := func(n int, oids ...string) {
		det := detection(n)
		det.ViewerIsAuthor = false
		h.mu.Lock()
		defer h.mu.Unlock()
		github[n] = forge.Commits{Ref: ref(n), Detection: det, OIDs: oids}
		h.dets[node(n)] = det
		h.checks[node(n)] = forge.HeadChecks{HeadOID: head1, Checks: green}
		h.contents[node(n)] = content()
	}

	// readRounds returns the thread numbers each commit read asked for.
	readRounds := func() [][]int {
		var out [][]int
		for i := range h.forge.CommitsByCallCount() {
			_, refs, login := h.forge.CommitsByArgsForCall(i)
			Expect(login).To(Equal("me"))
			var ns []int
			for _, r := range refs {
				ns = append(ns, r.Number)
			}
			out = append(out, ns)
		}
		return out
	}

	bindings := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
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
		links = map[string][]lookup.Reference{}
		github = map[int]forge.Commits{}
		madeIn = map[string]bool{"/work/" + s1: true}
		optOuts, ownOptOuts = nil, nil
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) { return links, nil }
		h.forge.CommitsByStub = func(_ context.Context, refs []forge.ThreadRef, _ string) ([]forge.Commits, error) {
			h.log("commits")
			h.mu.Lock()
			defer h.mu.Unlock()
			out := make([]forge.Commits, len(refs))
			for i, r := range refs {
				c, ok := github[r.Number]
				if !ok {
					c = forge.Commits{Err: fmt.Errorf("%s: %w", secretText, forge.ErrNotFound)}
				}
				c.Ref = r
				out[i] = c
			}
			return out, nil
		}
		h.reflog.MadeHereStub = func(_ context.Context, dir string, oids []string) (bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return madeIn[dir] && slices.Contains(oids, pushed), nil
		}
		h.store.OptedOutStub = func(session string, t forge.ThreadRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return optedOut(optOuts, ownOptOuts, session, t)
		}
		h.store.BindStub = func(b registry.Binding) error {
			h.log("bind:%s", b.Session)
			h.mu.Lock()
			defer h.mu.Unlock()
			if !b.Explicit() && optedOut(optOuts, ownOptOuts, b.Session, b.Thread) {
				return registry.ErrOptedOut
			}
			h.bindings = append(h.bindings, b)
			return nil
		}
		register(s1, t0.Add(-time.Minute))
	})

	It("binds it to the linking session whose directory made the commit, as the account's committed pull request, "+
		"and says so in fixed words", func(ctx SpecContext) {
		contributorPR(1, pushed)
		link(s1, 1)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(committedTo(s1, 1)))
		_, dir, oids := h.reflog.MadeHereArgsForCall(0)
		Expect(dir).To(Equal("/work/" + s1))
		Expect(oids).To(Equal([]string{pushed}))
		calls := h.called()
		Expect(slices.Index(calls, "bind:s1")).To(BeNumerically("<", slices.Index(calls, "detect")))
		_, baselined := h.records[recordKey{s1, ref(1)}]
		Expect(baselined).To(BeTrue(), "the sweep that follows baselines it")
		Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
			ContainSubstring(`"level":"INFO"`),
			ContainSubstring(`"msg":"pull request the account committed to bound to the session it was committed in"`),
			ContainSubstring(`"session":"s1"`),
			ContainSubstring(`"thread":"github.com/octo/repo#1"`),
		)))
	})

	It("leaves alone a pull request no live session links, reading nothing", func(ctx SpecContext) {
		contributorPR(1, pushed)
		links["gone"] = []lookup.Reference{{Ref: ref(1)}}

		round(ctx)

		Expect(h.forge.CommitsByCallCount()).To(BeZero())
		Expect(bindings()).To(BeEmpty())
	})

	DescribeTable("leaves it unbound, and reads it again the next round",
		func(ctx SpecContext, setup func()) {
			contributorPR(1, pushed)
			link(s1, 1)
			setup()

			round(ctx)
			round(ctx)

			Expect(bindings()).To(BeEmpty())
			Expect(readRounds()).To(Equal([][]int{{1}, {1}}))
		},
		Entry("when GitHub lists no commit by the account", func() { contributorPR(1) }),
		Entry("when the account's commit was not made in the session's directory, as a contributor's commit "+
			"naming the account as committer that a session checked out to review", func() {
			contributorPR(1, forgedOID)
		}),
		Entry("when the session's directory made no commit of the account's", func() { madeIn = nil }),
		Entry("when the directory cannot be checked", func() {
			h.reflog.MadeHereStub = nil
			h.reflog.MadeHereReturns(true, errors.New("git: "+secretText))
		}),
		Entry("when the session has no directory", func() {
			h.regs[s1] = session.Registration{ID: s1, RegisteredAt: t0}
		}),
		Entry("when the read of it fails", func() {
			github[1] = forge.Commits{Err: errors.New(secretText)}
		}),
	)

	DescribeTable("leaves it unbound, and does not read it again",
		func(ctx SpecContext, setup func(det *forge.Detection)) {
			contributorPR(1, pushed)
			c := github[1]
			setup(&c.Detection)
			github[1] = c
			link(s1, 1)

			round(ctx)
			round(ctx)

			Expect(bindings()).To(BeEmpty())
			Expect(readRounds()).To(Equal([][]int{{1}}))
		},
		Entry("when it is closed", func(det *forge.Detection) { det.State = "CLOSED" }),
		Entry("when it is merged", func(det *forge.Detection) { det.State = "MERGED" }),
		Entry("when the account opened it", func(det *forge.Detection) { det.ViewerIsAuthor = true }),
		Entry("when it is an issue", func(det *forge.Detection) { det.Kind = forge.Issue }),
		Entry("when it is on another host", func(det *forge.Detection) { det.Ref.Host = "ghe.example.com" }),
	)

	It("leaves it unbound, and does not read it again, when it is in another space", func(ctx SpecContext) {
		h.addToy(h.forge, h.account)
		asked := onToy(ref(1), "change")
		det := detection(1)
		det.Ref, det.State, det.ViewerIsAuthor = onToy(ref(1), "issue"), "active", false
		det.Kind, det.HeadOID, det.Rollup = forge.Issue, "", ""
		github[1] = forge.Commits{Ref: asked, Detection: det, OIDs: []string{pushed}}
		links[s1] = []lookup.Reference{{Ref: asked}}

		round(ctx)
		round(ctx)

		Expect(bindings()).To(BeEmpty())
		Expect(readRounds()).To(Equal([][]int{{1}}))
	})

	It("keeps two linked references differing only in space apart, and settles one whose commit read comes back "+
		"in another space", func(ctx SpecContext) {
		h.addToy(h.forge, h.account)
		spaced := func(space string) forge.ThreadRef { return onToy(ref(1), space) }
		issue, change := spaced("issue"), spaced("change")
		det := detection(1)
		det.Ref, det.NodeID, det.State, det.ViewerIsAuthor = change, "N_change", "active", false
		h.mu.Lock()
		h.dets[det.NodeID] = det
		h.checks[det.NodeID] = forge.HeadChecks{HeadOID: head1, Checks: green}
		h.contents[det.NodeID] = content()
		h.mu.Unlock()
		h.forge.CommitsByStub = func(_ context.Context, refs []forge.ThreadRef, _ string) ([]forge.Commits, error) {
			out := make([]forge.Commits, len(refs))
			for i, r := range refs {
				// Both come back as the change, so the issue's read is in
				// another space than asked.
				out[i] = forge.Commits{Ref: r, Detection: det, OIDs: []string{pushed}}
			}
			return out, nil
		}
		links[s1] = []lookup.Reference{{Ref: issue}, {Ref: change}}

		round(ctx)
		round(ctx)

		Expect(h.forge.CommitsByCallCount()).To(Equal(1), "both settled in the first round")
		_, refs, _ := h.forge.CommitsByArgsForCall(0)
		Expect(refs).To(Equal([]forge.ThreadRef{change, issue}), "two candidates, in key order")
		want := committedTo(s1, 1)
		want.Thread, want.NodeID = change, det.NodeID
		Expect(bindings()).To(ConsistOf(want))
		Expect(h.logs.String()).To(ContainSubstring(`"reason":"another space"`))
	})

	It("does not read again one GitHub does not show", func(ctx SpecContext) {
		link(s1, 1)

		round(ctx)
		round(ctx)

		Expect(readRounds()).To(Equal([][]int{{1}}))
	})

	It("reads one again on later rounds while it stays open and unbound, and binds it once the session has pushed",
		func(ctx SpecContext) {
			contributorPR(1)
			link(s1, 1)
			round(ctx)
			Expect(bindings()).To(BeEmpty())

			contributorPR(1, forgedOID, pushed)
			round(ctx)
			Expect(bindings()).To(ConsistOf(committedTo(s1, 1)))

			round(ctx)
			Expect(readRounds()).To(Equal([][]int{{1}, {1}}), "a bound pull request is not read again")
		})

	It("gives it to the most recently registered of the sessions that qualify", func(ctx SpecContext) {
		register(s2, t0)
		register("s3", t0.Add(time.Second))
		contributorPR(1, pushed)
		link(s1, 1)
		link(s2, 1)
		link("s3", 1)
		madeIn = map[string]bool{"/work/" + s1: true, "/work/" + s2: true}

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(committedTo(s2, 1)), "s3 registered last but made no commit")
	})

	Describe("when the most recently registered session that qualifies opted out of it", func() {
		// checked returns the directories whose reflogs were checked.
		checked := func() []string {
			var out []string
			for i := range h.reflog.MadeHereCallCount() {
				_, dir, _ := h.reflog.MadeHereArgsForCall(i)
				out = append(out, dir)
			}
			return out
		}

		BeforeEach(func() {
			register(s2, t0)
			contributorPR(1, pushed)
			madeIn = map[string]bool{"/work/" + s1: true, "/work/" + s2: true}
			ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s2}}
		})

		It("gives it to the next in the same round, checking no directory of the one passed over", func(ctx SpecContext) {
			link(s1, 1)
			link(s2, 1)

			h.cycle(ctx)

			Expect(bindings()).To(ConsistOf(committedTo(s1, 1)))
			Expect(checked()).To(Equal([]string{"/work/" + s1}))
		})

		It("gives it to the next in the same round when the opt-out is under the name GitHub returns",
			func(ctx SpecContext) {
				old := forge.ThreadRef{Host: "github.com", Repo: "octo/old-name", Number: 1}
				links[s1] = []lookup.Reference{{Ref: old}}
				links[s2] = []lookup.Reference{{Ref: old}}

				h.cycle(ctx)

				Expect(bindings()).To(ConsistOf(committedTo(s1, 1)))
				Expect(checked()).To(Equal([]string{"/work/" + s1}))
			})
	})

	It("counts toward the session's cap of inferred bindings", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 1
		h.rebuild()
		contributorPR(1, pushed)
		contributorPR(2, pushed)
		link(s1, 1)
		link(s1, 2)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(committedTo(s1, 1)))
		Expect(loudLogs(h.logs.String())).To(ContainElement(ContainSubstring("as many inferred bindings as allowed")))
	})

	DescribeTable("leaves alone one a session is already subscribed to or that was unsubscribed",
		func(ctx SpecContext, setup func()) {
			contributorPR(1, pushed)
			link(s1, 1)
			setup()
			before := bindings()

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(before))
			Expect(h.store.BindCallCount()).To(BeZero())
		},
		Entry("another session is subscribed to it automatically", func() { h.bindings = append(h.bindings, inferred("s0", 1)) }),
		Entry("watched by the session", func() { h.bindings = append(h.bindings, binding(s1, 1, registry.Watcher)) }),
		Entry("subscribed to by the session by command", func() {
			h.bindings = append(h.bindings, binding(s1, 1, registry.Subscriber))
		}),
		Entry("unsubscribed", func() { optOuts = []forge.ThreadRef{ref(1)} }),
	)

	It("reads nothing for one a session is subscribed to automatically under the linked name", func(ctx SpecContext) {
		contributorPR(1, pushed)
		link(s1, 1)
		h.bindings = append(h.bindings, automatic("s0", 1, registry.OriginCreation))

		round(ctx)
		round(ctx)

		Expect(h.forge.CommitsByCallCount()).To(BeZero())
	})

	It("settles one a session is subscribed to automatically under another name before any reflog check",
		func(ctx SpecContext) {
			contributorPR(1, pushed)
			link(s1, 1)
			renamed := inferred("s0", 1)
			renamed.Thread.Repo = "octo/old-name"
			h.bindings = append(h.bindings, renamed)

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(renamed))
			Expect(readRounds()).To(Equal([][]int{{1}}), "read once, then settled")
			Expect(h.reflog.MadeHereCallCount()).To(BeZero())
		})

	It("passes over a linking session bound to it under another name before checking its directory, "+
		"and binds the next linking session", func(ctx SpecContext) {
		register(s2, t0)
		madeIn = map[string]bool{"/work/" + s1: true, "/work/" + s2: true}
		contributorPR(1, pushed)
		link(s1, 1)
		link(s2, 1)
		watch := binding(s2, 1, registry.Watcher)
		watch.Thread.Repo = "octo/old-name"
		h.bindings = append(h.bindings, watch)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(watch, committedTo(s1, 1)))
		Expect(h.reflog.MadeHereCallCount()).To(Equal(1), "the watching session's directory is not checked")
		_, dir, _ := h.reflog.MadeHereArgsForCall(0)
		Expect(dir).To(Equal("/work/" + s1))
	})

	It("reads nothing for one a linking session is subscribed to automatically under the linked name, "+
		"and binds no other linking session", func(ctx SpecContext) {
		register(s2, t0)
		contributorPR(1, pushed)
		link(s1, 1)
		link(s2, 1)
		own := committedTo(s2, 1)
		h.bindings = append(h.bindings, own)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(own))
		Expect(h.forge.CommitsByCallCount()).To(BeZero())
	})

	It("binds one a session watches and another subscribes to by command, beside them", func(ctx SpecContext) {
		contributorPR(1, pushed)
		link(s1, 1)
		held := []registry.Binding{binding("s0", 1, registry.Watcher), binding("s3", 1, registry.Subscriber)}
		h.bindings = append(h.bindings, held...)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(append(held, committedTo(s1, 1))))
		Expect(readRounds()).To(Equal([][]int{{1}}))
		Expect(h.reflog.MadeHereCallCount()).To(Equal(1))
	})

	It("passes over the most recently registered linking session when it watches the pull request, checking no "+
		"directory of it, and gives it to the next in the same round", func(ctx SpecContext) {
		register(s2, t0)
		madeIn = map[string]bool{"/work/" + s1: true, "/work/" + s2: true}
		contributorPR(1, pushed)
		link(s1, 1)
		link(s2, 1)
		watch := binding(s2, 1, registry.Watcher)
		h.bindings = append(h.bindings, watch)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(watch, committedTo(s1, 1)))
		_, dir, _ := h.reflog.MadeHereArgsForCall(0)
		Expect(h.reflog.MadeHereCallCount()).To(Equal(1))
		Expect(dir).To(Equal("/work/" + s1))
	})

	It("reads in batches, at most two requests a round, those read longest ago first", func(ctx SpecContext) {
		for n := 1; n <= 45; n++ {
			contributorPR(n)
			link(s1, n)
		}

		round(ctx)
		round(ctx)

		got := readRounds()
		Expect(got).To(HaveLen(4))
		for _, batch := range got {
			Expect(len(batch)).To(BeNumerically("<=", gh.CommitBatchSize))
		}
		Expect(slices.Concat(got[0], got[1])).To(HaveLen(40), "the first round's two requests")
		Expect(got[2][:5]).To(Equal([]int{41, 42, 43, 44, 45}), "those not read the first round come first the second")
	})

	It("makes at most ten reflog checks a round, and puts those it could not check first the next round",
		func(ctx SpecContext) {
			madeIn = nil
			for n := 1; n <= 12; n++ {
				contributorPR(n, pushed)
				link(s1, n)
			}

			round(ctx)
			Expect(h.reflog.MadeHereCallCount()).To(Equal(10))

			round(ctx)
			Expect(readRounds()[1][:2]).To(Equal([]int{11, 12}))
			Expect(h.reflog.MadeHereCallCount()).To(Equal(20))
		})

	It("checks the sessions linking one pull request three a round, resuming where it stopped, so the twelfth "+
		"is checked in the fourth round", func(ctx SpecContext) {
		register("oldest", t0.Add(-2*time.Hour))
		link("oldest", 1)
		for i := range 11 {
			id := fmt.Sprintf("s%02d", i)
			register(id, t0.Add(time.Duration(i)*time.Second))
			link(id, 1)
		}
		contributorPR(1, pushed)
		madeIn = map[string]bool{"/work/oldest": true}

		for r := 1; r <= 3; r++ {
			round(ctx)
			Expect(h.reflog.MadeHereCallCount()).To(Equal(3*r), "round %d", r)
			Expect(bindings()).To(BeEmpty(), "round %d", r)
		}
		round(ctx)

		Expect(bindings()).To(ConsistOf(committedTo("oldest", 1)))
		var dirs []string
		for i := range h.reflog.MadeHereCallCount() {
			_, dir, _ := h.reflog.MadeHereArgsForCall(i)
			dirs = append(dirs, dir)
		}
		Expect(dirs).To(HaveLen(12))
		Expect(slices.Compact(slices.Sorted(slices.Values(dirs)))).To(HaveLen(12), "each session checked once")
	})

	It("checks a pull request sorting after one linked by many sessions while that one is still worked through",
		func(ctx SpecContext) {
			for i := range 12 {
				id := fmt.Sprintf("s%02d", i)
				register(id, t0.Add(time.Duration(i)*time.Second))
				link(id, 1)
			}
			contributorPR(1, pushed)
			contributorPR(2, pushed)
			link(s1, 2)
			madeIn = map[string]bool{"/work/" + s1: true}

			round(ctx)

			Expect(bindings()).To(ConsistOf(committedTo(s1, 2)))
			Expect(h.reflog.MadeHereCallCount()).To(Equal(4), "three for the first pull request, one for the second")
		})

	It("remembers a bounded number of linked pull requests, and leaves new ones out past it, saying so once",
		func(ctx SpecContext) {
			h.d.LimitTouched(2)
			for n := 1; n <= 3; n++ {
				link(s1, n)
			}

			round(ctx)
			round(ctx)

			Expect(readRounds()).To(Equal([][]int{{1, 2}}), "1 and 2 are settled as missing; 3 is never read")
			n := 0
			for _, l := range loudLogs(h.logs.String()) {
				if strings.Contains(l, "remembers as many linked pull requests as allowed") {
					n++
				}
			}
			Expect(n).To(Equal(1))
		})

	It("makes no commit read below the budget floor", func(ctx SpecContext) {
		h.bind("s0", 9, registry.Subscriber)
		h.observe("s0", 9)
		h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
		h.cycle(ctx)
		contributorPR(1, pushed)
		link(s1, 1)

		round(ctx)

		Expect(h.forge.CommitsByCallCount()).To(BeZero())
	})

	It("reads nothing without the account's login", func(ctx SpecContext) {
		h.account = ""
		h.rebuild()
		contributorPR(1, pushed)
		link(s1, 1)

		h.cycle(ctx)

		Expect(h.forge.CommitsByCallCount()).To(BeZero())
	})

	It("warns once when a commit read fails as a whole, and logs nothing GitHub sent above debug", func(ctx SpecContext) {
		contributorPR(1, pushed)
		link(s1, 1)
		h.forge.CommitsByStub = func(context.Context, []forge.ThreadRef, string) ([]forge.Commits, error) {
			return nil, errors.New("read failed: " + secretText)
		}

		round(ctx)
		round(ctx)

		loud := loudLogs(h.logs.String())
		n := 0
		for _, l := range loud {
			if strings.Contains(l, "reading the account's commits on linked pull requests failed") {
				n++
			}
			Expect(l).NotTo(ContainSubstring(secretText))
			Expect(l).NotTo(ContainSubstring(pushed))
			Expect(l).NotTo(ContainSubstring(`"me"`))
		}
		Expect(n).To(Equal(1))
	})
})
