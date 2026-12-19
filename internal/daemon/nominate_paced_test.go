package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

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
	// resolve one request answering the account's merge request, opened a
	// minute before it was read, and rebuilds the daemon.
	paced := func(lim *pace.Limiter) {
		GinkgoHelper()
		client := &http.Client{Transport: lim.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sentMu.Lock()
			defer sentMu.Unlock()
			sent++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		}), time.Minute)}
		reader.ResolveStub = func(ctx context.Context, r forge.ThreadRef) (forge.Detection, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+glHost+"/api/graphql", http.NoBody)
			Expect(err).NotTo(HaveOccurred())
			resp, err := client.Do(req)
			if err != nil {
				return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
			}
			Expect(resp.Body.Close()).To(Succeed())
			return forge.Detection{
				Ref: r, NodeID: fmt.Sprintf("gid://gitlab/Project/7/MergeRequest/%d", r.Number), RepoID: "gid://gitlab/Project/7",
				Kind: forge.Change, State: "opened", ViewerIsAuthor: true, CreatedAt: h.clock.Now().Add(-time.Minute),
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

	judge := func(ctx context.Context) { h.d.JudgeDue(ctx) }

	BeforeEach(func() {
		h = newHarness()
		// No budget a host reports could clear this floor; a GitLab host
		// reports none, so it is never judged against it.
		h.cfg.BudgetFloor = 1 << 30
		reader = &daemonfakes.FakeForge{}
		reader.AccountReturns(forge.Account{Login: "notify"}, nil)
		sent = 0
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

	DescribeTable("takes a read the pace refuses as a failed one: made once more 30 seconds later, then settled, "+
		"nothing reaching the host; once the pace lets reads through, another is read and bound",
		func(ctx SpecContext, refuse func() (release func())) {
			release := refuse()

			nominate(ctx, 1)
			judge(ctx)
			Expect(reader.ResolveCallCount()).To(Equal(1))
			h.advance(29 * time.Second)
			judge(ctx)
			Expect(reader.ResolveCallCount()).To(Equal(1), "not before the retry is due")
			h.advance(time.Second)
			judge(ctx)
			Expect(reader.ResolveCallCount()).To(Equal(2), "read once more, 30 seconds later")
			h.advance(time.Minute)
			judge(ctx)
			Expect(reader.ResolveCallCount()).To(Equal(2), "and then not again")
			Expect(reached()).To(BeZero(), "the pace refused both")

			release()
			h.advance(2 * time.Hour)
			nominate(ctx, 1, 2)
			judge(ctx)

			Expect(reader.ResolveCallCount()).To(Equal(3), "the first is settled; the second is read")
			Expect(reached()).To(Equal(1))
			h.mu.Lock()
			bound := slices.Clone(h.bindings)
			h.mu.Unlock()
			Expect(bound).To(HaveExactElements(SatisfyAll(
				HaveField("Thread", mr(2)), HaveField("Session", s1), HaveField("Role", registry.Owner),
				HaveField("Explicit", false))))
			Expect(loudLogs(h.logs.String())).To(HaveExactElements(ContainSubstring(
				`"msg":"owner inferred","session":"s1","thread":"gitlab.example.test/grp/app!2"`)), "the refusals logged at debug only")
		},
		Entry("while a 429 holds the host", func() func() {
			lim := pace.New(60, pace.WithClock(h.clock.Now, never))
			paced(lim)
			lim.HoldUntil(h.clock.Now().Add(time.Hour))
			return func() {}
		}),
		Entry("when no request slot comes before the read's deadline", func() func() {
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
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+glHost+"/", http.NoBody)
			Expect(err).NotTo(HaveOccurred())
			resp, err := spent.Do(req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Body.Close()).To(Succeed())
			return func() {
				mu.Lock()
				defer mu.Unlock()
				shift = 2 * time.Minute
			}
		}),
	)

	It("is bound to the session whose directory holds the subagent's transcript, the request naming no session",
		func(ctx SpecContext) {
			paced(pace.New(60, pace.WithClock(h.clock.Now, never)))

			Expect(h.d.Handle(ctx, nominateRequest("", daemon.NominateBody{
				Threads:    []daemon.ThreadBody{{Host: glHost, Repo: "grp/app", Space: gitlab.Space, Number: 3}},
				Transcript: "/home/u/.claude/projects/-work/" + s1 + "/subagents/agent-a1.jsonl", Agent: "agent-a1",
			}))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			judge(ctx)

			h.mu.Lock()
			bound := slices.Clone(h.bindings)
			h.mu.Unlock()
			Expect(bound).To(HaveExactElements(SatisfyAll(
				HaveField("Thread", mr(3)), HaveField("Session", s1), HaveField("Role", registry.Owner),
				HaveField("Explicit", false))))
		})
})
