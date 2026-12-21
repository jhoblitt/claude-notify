package daemon_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("an assign away from a session that committed to the pull request, through the real registry", func() {
	It("leaves the session it moved from unbound at the next round of inference", func(ctx SpecContext) {
		const (
			sid    = "79950fef-a85e-494f-828d-98ad458cf00b"
			target = "0024cccc-2222-4000-8000-000000000000"
			dir    = "/home/me/github/rook/.claude/worktrees/pr-18903-n3"
		)
		contributed := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 18903}

		store, rec, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		Expect(store.Bind(registry.Binding{
			Thread: contributed, NodeID: "PR_18903", RepoID: "R_rook", Kind: forge.Change,
			Session: sid, Role: registry.Subscriber, Origin: registry.OriginCommand,
		})).To(Succeed())

		det := forge.Detection{
			Ref: contributed, NodeID: "PR_18903", RepoID: "R_rook", Kind: forge.Change, State: "OPEN",
			UpdatedAt: time.Now().Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS",
		}
		fg := &daemonfakes.FakeForge{}
		fg.CommitsByStub = func(_ context.Context, refs []forge.ThreadRef, _ string) ([]forge.Commits, error) {
			out := make([]forge.Commits, len(refs))
			for i, r := range refs {
				out[i] = forge.Commits{Ref: r, Err: forge.ErrNotFound}
				if r == contributed {
					out[i] = forge.Commits{Ref: r, Detection: det, OIDs: []string{pushed}}
				}
			}
			return out, nil
		}
		fg.DetectStub = func(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
			out := make([]forge.Detection, len(ids))
			for i := range ids {
				out[i] = det
			}
			return out, forge.Budget{Remaining: 5000, ResetAt: time.Now().Add(time.Hour)}, nil
		}
		fg.ContentReturns(content(), nil)
		fg.ChecksReturns(map[string]forge.HeadChecks{"PR_18903": {HeadOID: head1, Checks: green}}, nil)

		live := session.Registration{ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock", Cwd: dir, RegisteredAt: time.Now()}
		sessions := &deliverfakes.FakeSessions{}
		sessions.GetReturns(live, true)
		directory := &daemonfakes.FakeDirectory{}
		directory.GetReturns(live, true)
		lister := &deliverfakes.FakeLister{}
		lister.LiveReturns([]session.Live{{PID: 101, SessionID: sid, Status: session.StatusIdle}}, nil)
		transcripts := &daemonfakes.FakeLookup{}
		transcripts.LinkedReturns(map[string][]lookup.Reference{sid: {{Ref: contributed}}}, nil)
		reflog := &daemonfakes.FakeReflog{}
		reflog.MadeHereStub = func(_ context.Context, in string, oids []string) (bool, error) {
			return in == dir && slices.Contains(oids, pushed), nil
		}
		var mu sync.Mutex
		now := time.Now()
		clock := &daemonfakes.FakeClock{}
		clock.NowStub = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		logger := slog.New(slog.DiscardHandler)
		pol := githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, "me", nil)
		dl := deliver.New(deliver.Deps{
			Sender: &deliverfakes.FakeSender{}, Lister: lister, Sessions: sessions, Budget: pol, Trust: pol, Store: store,
			Authors: pol, Logger: logger,
		}, deliver.DefaultOptions())
		d, err := daemon.New(daemon.Deps{
			Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: fg, Account: "me", Legacy: true}},
			Store: store, Policy: pol, Deliverer: dl, Sessions: directory, Lookup: transcripts,
			Reflog: reflog, Clock: clock, Logger: logger, Recovery: rec,
		}, daemon.Defaults())
		Expect(err).NotTo(HaveOccurred())

		Expect(d.Cycle(ctx)).To(Succeed())
		Expect(d.Handle(ctx, request(control.OpAssign, "", daemon.ThreadBody{
			Host: "github.com", Repo: "rook/rook", Number: 18903, Target: target,
		}))).To(HaveField("Outcome", daemon.OutcomeOK))
		mu.Lock()
		now = now.Add(daemon.Defaults().InferEvery)
		mu.Unlock()
		Expect(d.Cycle(ctx)).To(Succeed())

		Expect(store.Bindings()).To(ConsistOf(SatisfyAll(
			HaveField("Thread", contributed), HaveField("Session", target), HaveField("Origin", registry.OriginCommand))))
		Expect(store.OptedOut(sid, contributed)).To(BeTrue())
	})
})
