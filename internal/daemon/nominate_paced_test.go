package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// roundTripFunc is an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var _ = Describe("a merge request nominated on a GitLab host, whose reads go through its pace", func() {
	const glHost = "gitlab.example.test"

	var (
		h      *harness
		reader *daemonfakes.FakeForge
		// sent counts the requests that got past the pace to the host.
		sentMu sync.Mutex
		sent   int
		// created holds when each merge request was opened; one not in it
		// was opened a minute before it was read.
		created map[int]time.Time
		// failFirst makes the first resolve of the merge request it names
		// fail before it reaches the pace.
		failFirst map[int]bool
	)

	mr := func(n int) forge.ThreadRef {
		return forge.ThreadRef{Host: glHost, Repo: "grp/app", Space: gitlab.Space, Number: n}
	}

	reached := func() int {
		sentMu.Lock()
		defer sentMu.Unlock()
		return sent
	}

	// paced makes the GitLab host's reads go through lim's transport, each
	// resolve one request answering the account's open merge request, and
	// rebuilds the daemon.
	paced := func(lim *pace.Limiter) {
		GinkgoHelper()
		client := &http.Client{Transport: lim.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sentMu.Lock()
			defer sentMu.Unlock()
			sent++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		}), time.Minute)}
		reader.ResolveStub = func(ctx context.Context, r forge.ThreadRef) (forge.Detection, error) {
			if failFirst[r.Number] {
				delete(failFirst, r.Number)
				return forge.Detection{}, errors.New("resolving a merge request: connection reset")
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+glHost+"/api/graphql", http.NoBody)
			Expect(err).NotTo(HaveOccurred())
			resp, err := client.Do(req)
			if err != nil {
				return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
			}
			Expect(resp.Body.Close()).To(Succeed())
			at, ok := created[r.Number]
			if !ok {
				at = h.clock.Now().Add(-time.Minute)
			}
			return forge.Detection{
				Ref: r, NodeID: fmt.Sprintf("gid://gitlab/Project/7/MergeRequest/%d", r.Number), RepoID: "gid://gitlab/Project/7",
				Kind: forge.Change, State: "opened", ViewerIsAuthor: true, CreatedAt: at,
			}, nil
		}
		h.extra = []daemon.Host{{Name: glHost, Provider: gitlab.New(), Reader: reader, Account: "notify", Pace: lim}}
		h.rebuild()
	}

	nominate := func(ctx context.Context, ns ...int) {
		GinkgoHelper()
		var body daemon.NominateBody
		for _, n := range ns {
			body.Threads = append(body.Threads, daemon.ThreadBody{Host: glHost, Repo: "grp/app", Space: gitlab.Space, Number: n})
		}
		Expect(h.d.Handle(ctx, nominateRequest(s1, body))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
	}

	judge := func(ctx context.Context) time.Duration { return h.d.JudgeDue(ctx) }

	reads := func() int { return reader.ResolveCallCount() }

	bound := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
	}

	inferredOn := func(n int) types.GomegaMatcher {
		return SatisfyAll(HaveField("Thread", mr(n)), HaveField("Session", s1), HaveField("Role", registry.Subscriber),
			HaveField("Origin", registry.OriginCreation))
	}

	BeforeEach(func() {
		h = newHarness()
		// No budget a host reports could clear this floor; a GitLab host
		// reports none, so it is never judged against it.
		h.cfg.BudgetFloor = 1 << 30
		reader = &daemonfakes.FakeForge{}
		reader.AccountReturns(forge.Account{Login: "notify"}, nil)
		sent = 0
		created, failFirst = map[int]time.Time{}, map[int]bool{}
		h.mu.Lock()
		h.regs[s1] = session.Registration{ID: s1, RegisteredAt: t0.Add(-time.Hour)}
		h.mu.Unlock()
		h.store.BindStub = func(b registry.Binding) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.bindings = append(h.bindings, b)
			return nil
		}
	})

	never := func(time.Duration) <-chan time.Time { return nil }

	It("takes a read for which no request slot comes before its deadline as a failed one: made once more "+
		"30 seconds later, then settled, nothing reaching the host; once a slot frees, another is read and bound",
		func(ctx SpecContext) {
			// The pace's clock is the system's, shifted, since the read's
			// deadline is the system clock's; spent holds the one slot.
			var (
				mu    sync.Mutex
				shift time.Duration
			)
			now := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return time.Now().Add(shift)
			}
			lim := pace.New(1, pace.WithClock(now, never))
			h.cfg.ResolveTimeout = time.Second
			paced(lim)
			spent := &http.Client{Transport: lim.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
			}), time.Minute)}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+glHost+"/", http.NoBody)
			Expect(err).NotTo(HaveOccurred())
			resp, err := spent.Do(req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Body.Close()).To(Succeed())

			nominate(ctx, 1)
			judge(ctx)
			Expect(reads()).To(Equal(1))
			h.advance(29 * time.Second)
			judge(ctx)
			Expect(reads()).To(Equal(1), "not before the retry is due")
			h.advance(time.Second)
			judge(ctx)
			Expect(reads()).To(Equal(2), "read once more, 30 seconds later")
			h.advance(time.Minute)
			judge(ctx)
			Expect(reads()).To(Equal(2), "and then not again")
			Expect(reached()).To(BeZero(), "the pace refused both")

			mu.Lock()
			shift = 2 * time.Minute
			mu.Unlock()
			h.advance(2 * time.Hour)
			nominate(ctx, 1, 2)
			judge(ctx)

			Expect(reads()).To(Equal(3), "the first is settled; the second is read")
			Expect(reached()).To(Equal(1))
			Expect(bound()).To(HaveExactElements(inferredOn(2)))
			Expect(loudLogs(h.logs.String())).To(HaveExactElements(ContainSubstring(
				`"msg":"session subscribed automatically","session":"s1","thread":"gitlab.example.test/grp/app!2"`)), "the refusals logged at debug only")
		})

	Describe("while a 429 holds the host", func() {
		var lim *pace.Limiter

		BeforeEach(func() {
			lim = pace.New(60, pace.WithClock(h.clock.Now, never))
			paced(lim)
			created[1] = t0.Add(-time.Minute)
		})

		It("waits for the hold, not counted against the session's reads, and is read when it ends and bound, "+
			"its ten minutes counted from when it was received", func(ctx SpecContext) {
			// One read an hour: a read the hold refused and still counted
			// would leave none for the read after it.
			h.cfg.MaxNominatedReadsPerHour = 1
			h.rebuild()
			lim.HoldUntil(t0.Add(20 * time.Minute))

			nominate(ctx, 1)
			Expect(judge(ctx)).To(Equal(20*time.Minute), "it waits for the hold's end")
			Expect(reads()).To(Equal(1))
			h.advance(20*time.Minute - time.Second)
			judge(ctx)
			Expect(reads()).To(Equal(1), "not before the hold ends")
			h.advance(time.Second)
			judge(ctx)

			Expect(reads()).To(Equal(2))
			Expect(reached()).To(Equal(1))
			Expect(bound()).To(HaveExactElements(inferredOn(1)))
			Expect(h.logs.String()).To(ContainSubstring(
				`"msg":"nominated thread waits for its host's hold","thread":"gitlab.example.test/grp/app!1"`))
		})

		It("waits for one hold only: held again when that read comes, it is a failed read, read once more "+
			"30 seconds later, then settled", func(ctx SpecContext) {
			lim.HoldUntil(t0.Add(20 * time.Minute))

			nominate(ctx, 1)
			judge(ctx)
			h.advance(20 * time.Minute)
			lim.HoldUntil(t0.Add(40 * time.Minute))
			judge(ctx)
			Expect(reads()).To(Equal(2))
			h.advance(30 * time.Second)
			judge(ctx)
			Expect(reads()).To(Equal(3), "the failed read's one more")
			h.advance(time.Hour)
			judge(ctx)
			nominate(ctx, 1)
			judge(ctx)

			Expect(reads()).To(Equal(3), "settled")
			Expect(reached()).To(BeZero())
			Expect(bound()).To(BeEmpty())
		})

		It("does not wait for a hold that ends more than an hour after it was received: it is a failed read",
			func(ctx SpecContext) {
				failFirst[1] = true

				nominate(ctx, 1)
				judge(ctx)
				Expect(reads()).To(Equal(1), "failed before the hold")
				h.advance(30 * time.Second)
				lim.HoldUntil(t0.Add(time.Hour + time.Minute))
				judge(ctx)
				Expect(reads()).To(Equal(2), "refused by the hold, which ends an hour and a minute after it was received")
				h.advance(2 * time.Hour)
				judge(ctx)
				nominate(ctx, 1)
				judge(ctx)

				Expect(reads()).To(Equal(2), "settled")
				Expect(bound()).To(BeEmpty())
			})
	})

	Describe("refused as held back by a host whose hold has ended by the time it is asked when the hold ends",
		func() {
			var (
				pacer *daemonfakes.FakePacer
				// refusals is how many resolves, from the next, are refused
				// as held back.
				refusals int
			)

			BeforeEach(func() {
				pacer = &daemonfakes.FakePacer{}
				refusals = 0
				reader.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
					if refusals > 0 {
						refusals--
						return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", pace.ErrHeldBack)
					}
					return forge.Detection{
						Ref: r, NodeID: fmt.Sprintf("gid://gitlab/Project/7/MergeRequest/%d", r.Number), RepoID: "gid://gitlab/Project/7",
						Kind: forge.Change, State: "opened", ViewerIsAuthor: true, CreatedAt: h.clock.Now().Add(-time.Minute),
					}, nil
				}
				h.extra = []daemon.Host{{Name: glHost, Provider: gitlab.New(), Reader: reader, Account: "notify", Pace: pacer}}
				h.rebuild()
			})

			DescribeTable("is read again in the same pass, not counted against the session's reads, and bound",
				func(ctx SpecContext, heldUntil time.Time) {
					// One read an hour: a refused read still counted would
					// leave none for the read after it.
					h.cfg.MaxNominatedReadsPerHour = 1
					h.rebuild()
					pacer.HeldUntilReturns(heldUntil)
					refusals = 1

					nominate(ctx, 1)

					Expect(judge(ctx)).To(BeZero(), "nothing left waiting")
					Expect(reads()).To(Equal(2), "read again without the clock moving")
					Expect(bound()).To(HaveExactElements(inferredOn(1)))
				},
				Entry("the host reports no hold", time.Time{}),
				Entry("the hold it reports ended a minute before", t0.Add(-time.Minute)),
			)

			DescribeTable("refused as held back again, is a failed read: read once more 30 seconds later, then settled",
				func(ctx SpecContext, heldUntil time.Time) {
					pacer.HeldUntilReturns(heldUntil)
					refusals = 3

					nominate(ctx, 1)
					Expect(judge(ctx)).To(Equal(30*time.Second), "its one more read due in 30 seconds")
					Expect(reads()).To(Equal(2), "read again at once, and then not until the one more is due")
					h.advance(30 * time.Second)
					judge(ctx)
					Expect(reads()).To(Equal(3), "the failed read's one more")
					h.advance(time.Hour)
					judge(ctx)
					nominate(ctx, 1)
					judge(ctx)

					Expect(reads()).To(Equal(3), "settled")
					Expect(bound()).To(BeEmpty())
				},
				Entry("the host reports no hold", time.Time{}),
				Entry("the hold it reports ended a minute before", t0.Add(-time.Minute)),
			)
		})

	It("is bound to the session whose directory holds the subagent's transcript, the request naming no session",
		func(ctx SpecContext) {
			paced(pace.New(60, pace.WithClock(h.clock.Now, never)))

			Expect(h.d.Handle(ctx, nominateRequest("", daemon.NominateBody{
				Threads:    []daemon.ThreadBody{{Host: glHost, Repo: "grp/app", Space: gitlab.Space, Number: 3}},
				Transcript: "/home/u/.claude/projects/-work/" + s1 + "/subagents/agent-a1.jsonl", Agent: "agent-a1",
			}))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			judge(ctx)

			Expect(bound()).To(HaveExactElements(inferredOn(3)))
		})
})
