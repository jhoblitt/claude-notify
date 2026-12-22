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

var _ = Describe("a maintainer's commit on a contributor's pull request, through the real registry, policy, "+
	"deliverer and digest", func() {
	It("binds the pull request to the session that pushed to it, then binds its Mergify backport assigned to the "+
		"account to the same session, whose CI failure wakes it with a header naming the backport",
		func(ctx SpecContext) {
			const (
				sid = "79950fef-a85e-494f-828d-98ad458cf00b"
				dir = "/home/me/github/rook/.claude/worktrees/pr-18903-n3"
			)
			contributed := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 18903}
			backport := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 19044}

			store, rec, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)

			var mu sync.Mutex
			dets := map[string]forge.Detection{}
			checks := map[string]forge.HeadChecks{}
			var backports []forge.Derived
			for _, t := range []struct {
				ref  forge.ThreadRef
				node string
			}{{contributed, "PR_18903"}, {backport, "PR_19044"}} {
				dets[t.node] = forge.Detection{
					Ref: t.ref, NodeID: t.node, RepoID: "R_rook", Kind: forge.Change, State: "OPEN",
					UpdatedAt: time.Now().Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS",
				}
				checks[t.node] = forge.HeadChecks{HeadOID: head1, Checks: green}
			}
			fg := &daemonfakes.FakeForge{}
			fg.CommitsByStub = func(_ context.Context, refs []forge.ThreadRef, login string) ([]forge.Commits, error) {
				Expect(login).To(Equal("me"))
				mu.Lock()
				defer mu.Unlock()
				out := make([]forge.Commits, len(refs))
				for i, r := range refs {
					out[i] = forge.Commits{Ref: r, Err: forge.ErrNotFound}
					if r == contributed {
						out[i] = forge.Commits{Ref: r, Detection: dets["PR_18903"], OIDs: []string{pushed}}
					}
				}
				return out, nil
			}
			fg.DerivedStub = func(_ context.Context, _ [][]string, assignee string, _ time.Duration) (
				forge.DerivedSearch, error,
			) {
				mu.Lock()
				defer mu.Unlock()
				if assignee != "me" {
					return forge.DerivedSearch{}, nil
				}
				return forge.DerivedSearch{Found: slices.Clone(backports)}, nil
			}
			fg.DetectStub = func(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
				mu.Lock()
				defer mu.Unlock()
				out := make([]forge.Detection, len(ids))
				for i, id := range ids {
					out[i] = dets[id]
				}
				return out, forge.Budget{Remaining: 5000, ResetAt: time.Now().Add(time.Hour)}, nil
			}
			fg.ContentReturns(content(), nil)
			fg.ChecksStub = func(_ context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
				mu.Lock()
				defer mu.Unlock()
				out := map[string]forge.HeadChecks{}
				for _, d := range ds {
					out[d.NodeID] = checks[d.NodeID]
				}
				return out, nil
			}

			live := session.Registration{
				ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock", Cwd: dir, RegisteredAt: time.Now(),
			}
			sessions := &deliverfakes.FakeSessions{}
			sessions.GetReturns(live, true)
			directory := &daemonfakes.FakeDirectory{}
			directory.GetReturns(live, true)
			lister := &deliverfakes.FakeLister{}
			lister.LiveReturns([]session.Live{{PID: 101, SessionID: sid, Status: session.StatusIdle}}, nil)
			sender := &deliverfakes.FakeSender{}
			transcripts := &daemonfakes.FakeLookup{}
			transcripts.LinkedReturns(map[string][]lookup.Reference{sid: {{Ref: contributed}}}, nil)
			reflog := &daemonfakes.FakeReflog{}
			reflog.MadeHereStub = func(_ context.Context, in string, oids []string) (bool, error) {
				return in == dir && slices.Contains(oids, pushed), nil
			}
			clock := &daemonfakes.FakeClock{}
			now := time.Now()
			clock.NowStub = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}
			logger := slog.New(slog.DiscardHandler)
			pol := githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, "me", nil)
			dl := deliver.New(deliver.Deps{
				Sender: sender, Lister: lister, Sessions: sessions, Budget: pol, Trust: pol, Store: store,
				Authors: pol, Logger: logger,
			}, deliver.DefaultOptions())
			d, err := daemon.New(daemon.Deps{
				Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: fg, Account: "me", Legacy: true}},
				Store: store, Policy: pol, Deliverer: dl, Sessions: directory, Lookup: transcripts,
				Reflog: reflog, Clock: clock, Logger: logger, Recovery: rec,
			}, daemon.Defaults())
			Expect(err).NotTo(HaveOccurred())
			nextRound := func() {
				mu.Lock()
				defer mu.Unlock()
				now = now.Add(daemon.Defaults().InferEvery)
			}

			Expect(d.Cycle(ctx)).To(Succeed(), "the round binds the pull request and the sweep baselines it")
			Expect(store.Bindings()).To(ConsistOf(SatisfyAll(
				HaveField("Thread", contributed), HaveField("Session", sid), HaveField("Committed", true),
				HaveField("Own", false), HaveField("Origin", registry.OriginCommitted))))
			Expect(sender.SendCallCount()).To(BeZero(), "a baseline wakes no one")

			mu.Lock()
			det := dets["PR_18903"]
			det.State, det.UpdatedAt = "MERGED", time.Now()
			dets["PR_18903"] = det
			backports = []forge.Derived{{
				Ref: backport, NodeID: "PR_19044", RepoID: "R_rook", Assigned: true, Of: 18903,
			}}
			mu.Unlock()
			nextRound()
			Expect(d.Cycle(ctx)).To(Succeed(), "the round binds the backport; the sweep sees the merge")

			Expect(store.Bindings()).To(ContainElement(SatisfyAll(
				HaveField("Thread", backport), HaveField("Session", sid), HaveField("BackportOf", 18903),
				HaveField("Basis", registry.BasisCommitted), HaveField("Own", false))))
			Expect(sender.SendCallCount()).To(Equal(1), "the merge of a pull request the account committed to wakes")
			_, _, _, merged := sender.SendArgsForCall(0)
			Expect(merged).To(ContainSubstring("\nrook/rook#18903 (pull request you committed to)\n"))
			dl.OnHook(ctx, deliver.HookEvent{Session: sid, Event: deliver.EventPrompt, Prompt: merged, At: time.Now()})
			dl.OnHook(ctx, deliver.HookEvent{Session: sid, Event: deliver.EventStop, At: time.Now()})

			mu.Lock()
			det = dets["PR_19044"]
			det.Rollup, det.UpdatedAt = "FAILURE", time.Now()
			dets["PR_19044"] = det
			checks["PR_19044"] = forge.HeadChecks{HeadOID: head1, Checks: failing}
			mu.Unlock()
			Expect(d.Cycle(ctx)).To(Succeed(), "the sweep that sees the backport's failure")

			Expect(sender.SendCallCount()).To(Equal(2), "the CI failure on the backport wakes its session")
			_, to, from, text := sender.SendArgsForCall(1)
			GinkgoWriter.Println(text)
			Expect(to.ID).To(Equal(sid))
			Expect(from).To(Equal(deliver.From))
			Expect(text).To(ContainSubstring("\nrook/rook#19044 (backport of pull request #18903, which you committed to)\n" +
				"  https://github.com/rook/rook/pull/19044\n"))
			Expect(text).To(ContainSubstring("\n- CI on head 1111111: FAILED. 1 check failing so far.\n"))
		})
})
