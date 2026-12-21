package daemon_test

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("a backport through the real policy, deliverer, digest and registry", func() {
	It("is discovered and bound, and its CI failure wakes the session with a frame naming it as the backport",
		func(ctx SpecContext) {
			const sid = "79950fef-a85e-494f-828d-98ad458cf00b"
			originalRef := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 19026}
			backportRef := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 19028}

			store, rec, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)
			Expect(store.Bind(registry.Binding{
				Thread: originalRef, NodeID: "PR_19026", RepoID: "R_rook", Kind: forge.Change,
				Own: true, Session: sid, Role: registry.Subscriber, Origin: registry.OriginCommand,
			})).To(Succeed())

			var mu sync.Mutex
			dets := map[string]forge.Detection{}
			checks := map[string]forge.HeadChecks{}
			for _, t := range []struct {
				ref  forge.ThreadRef
				node string
				own  bool
			}{{originalRef, "PR_19026", true}, {backportRef, "PR_19028", false}} {
				dets[t.node] = forge.Detection{
					Ref: t.ref, NodeID: t.node, RepoID: "R_rook", Kind: forge.Change, State: "OPEN",
					UpdatedAt: time.Now().Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS", ViewerIsAuthor: t.own,
				}
				checks[t.node] = forge.HeadChecks{HeadOID: head1, Checks: green}
			}
			fg := &daemonfakes.FakeForge{}
			fg.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{{
				Ref: backportRef, NodeID: "PR_19028", RepoID: "R_rook", Of: 19026,
			}}}, nil)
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

			live := session.Registration{ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock"}
			sessions := &deliverfakes.FakeSessions{}
			sessions.GetReturns(live, true)
			directory := &daemonfakes.FakeDirectory{}
			directory.GetReturns(live, true)
			lister := &deliverfakes.FakeLister{}
			lister.LiveReturns([]session.Live{{PID: 101, SessionID: sid, Status: session.StatusIdle}}, nil)
			sender := &deliverfakes.FakeSender{}
			lookup := &daemonfakes.FakeLookup{}
			lookup.LinkedReturns(nil, nil)
			logger := slog.New(slog.DiscardHandler)
			pol := githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, "me", nil)
			dl := deliver.New(deliver.Deps{
				Sender: sender, Lister: lister, Sessions: sessions, Budget: pol, Trust: pol, Store: store,
				Authors: pol, Logger: logger,
			}, deliver.DefaultOptions())
			d, err := daemon.New(daemon.Deps{
				Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: fg, Legacy: true}},
				Store: store, Policy: pol, Deliverer: dl, Sessions: directory, Lookup: lookup,
				Logger: logger, Recovery: rec,
			}, daemon.Defaults())
			Expect(err).NotTo(HaveOccurred())

			Expect(d.Cycle(ctx)).To(Succeed(), "the round binds the backport and the sweep baselines it")
			Expect(store.Bindings()).To(ContainElement(SatisfyAll(
				HaveField("Thread", backportRef), HaveField("Session", sid), HaveField("BackportOf", 19026),
				HaveField("Own", false), HaveField("Origin", registry.OriginBackport))))
			Expect(sender.SendCallCount()).To(BeZero(), "a baseline wakes no one")

			mu.Lock()
			det := dets["PR_19028"]
			det.Rollup, det.UpdatedAt = "FAILURE", time.Now()
			dets["PR_19028"] = det
			checks["PR_19028"] = forge.HeadChecks{HeadOID: head1, Checks: failing}
			mu.Unlock()
			Expect(d.Cycle(ctx)).To(Succeed(), "the sweep that sees the failure")

			Expect(sender.SendCallCount()).To(Equal(1), "the CI failure on the backport wakes its session")
			_, to, from, text := sender.SendArgsForCall(0)
			GinkgoWriter.Println(text)
			Expect(to.ID).To(Equal(sid))
			Expect(from).To(Equal(deliver.From))
			Expect(text).To(ContainSubstring("\nrook/rook#19028 (backport of your pull request #19026)\n" +
				"  https://github.com/rook/rook/pull/19028\n"))
			Expect(text).To(ContainSubstring("\n- CI on head 1111111: FAILED. 1 check failing so far.\n"))
		})

	It("is bound to every session subscribed to its original, muted there or not, and not to one that watches it; "+
		"its CI failure wakes each of them with the same header", func(ctx SpecContext) {
		const (
			plain   = "79950fef-a85e-494f-828d-98ad458cf00b"
			muted   = "8d3c1e52-7f0a-4b8e-9a51-2f4c6d7e8a90"
			watcher = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d"
		)
		originalRef := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 19026}
		backportRef := forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 19028}

		store, rec, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		for _, b := range []struct {
			session string
			role    registry.Role
			muted   bool
		}{{plain, registry.Subscriber, false}, {muted, registry.Subscriber, true}, {watcher, registry.Watcher, false}} {
			Expect(store.Bind(registry.Binding{
				Thread: originalRef, NodeID: "PR_19026", RepoID: "R_rook", Kind: forge.Change, Own: true,
				Session: b.session, Role: b.role, Muted: b.muted, Origin: registry.OriginCommand,
			})).To(Succeed())
		}

		var mu sync.Mutex
		dets := map[string]forge.Detection{}
		checks := map[string]forge.HeadChecks{}
		for _, t := range []struct {
			ref  forge.ThreadRef
			node string
			own  bool
		}{{originalRef, "PR_19026", true}, {backportRef, "PR_19028", false}} {
			dets[t.node] = forge.Detection{
				Ref: t.ref, NodeID: t.node, RepoID: "R_rook", Kind: forge.Change, State: "OPEN",
				UpdatedAt: time.Now().Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS", ViewerIsAuthor: t.own,
			}
			checks[t.node] = forge.HeadChecks{HeadOID: head1, Checks: green}
		}
		fg := &daemonfakes.FakeForge{}
		fg.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{{
			Ref: backportRef, NodeID: "PR_19028", RepoID: "R_rook", Of: 19026,
		}}}, nil)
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

		regs := map[string]session.Registration{}
		var live []session.Live
		for i, id := range []string{plain, muted, watcher} {
			pid := 101 + i
			regs[id] = session.Registration{ID: id, PID: pid, Socket: fmt.Sprintf("/run/cc-socks/%d.sock", pid)}
			live = append(live, session.Live{PID: pid, SessionID: id, Status: session.StatusIdle})
		}
		get := func(id string) (session.Registration, bool) {
			r, ok := regs[id]
			return r, ok
		}
		sessions := &deliverfakes.FakeSessions{}
		sessions.GetStub = get
		directory := &daemonfakes.FakeDirectory{}
		directory.GetStub = get
		lister := &deliverfakes.FakeLister{}
		lister.LiveReturns(live, nil)
		sender := &deliverfakes.FakeSender{}
		lookup := &daemonfakes.FakeLookup{}
		lookup.LinkedReturns(nil, nil)
		logger := slog.New(slog.DiscardHandler)
		pol := githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, "me", nil)
		dl := deliver.New(deliver.Deps{
			Sender: sender, Lister: lister, Sessions: sessions, Budget: pol, Trust: pol, Store: store,
			Authors: pol, Logger: logger,
		}, deliver.DefaultOptions())
		d, err := daemon.New(daemon.Deps{
			Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: fg, Legacy: true}},
			Store: store, Policy: pol, Deliverer: dl, Sessions: directory, Lookup: lookup,
			Logger: logger, Recovery: rec,
		}, daemon.Defaults())
		Expect(err).NotTo(HaveOccurred())

		Expect(d.Cycle(ctx)).To(Succeed(), "the round binds the backport and the sweep baselines it")
		backportOf := func(id string) types.GomegaMatcher {
			return SatisfyAll(HaveField("Thread", backportRef), HaveField("Session", id), HaveField("Role", registry.Subscriber),
				HaveField("BackportOf", 19026), HaveField("Basis", ""), HaveField("Muted", false),
				HaveField("Origin", registry.OriginBackport))
		}
		Expect(store.Bindings()).To(ContainElements(backportOf(plain), backportOf(muted)))
		Expect(store.Bindings()).NotTo(ContainElement(SatisfyAll(
			HaveField("Thread", backportRef), HaveField("Session", watcher))), "a watcher of the original is not given it")

		mu.Lock()
		det := dets["PR_19028"]
		det.Rollup, det.UpdatedAt = "FAILURE", time.Now()
		dets["PR_19028"] = det
		checks["PR_19028"] = forge.HeadChecks{HeadOID: head1, Checks: failing}
		mu.Unlock()
		Expect(d.Cycle(ctx)).To(Succeed(), "the sweep that sees the failure")

		Expect(sender.SendCallCount()).To(Equal(2), "one wake for each session given the backport")
		woken := map[string]string{}
		for i := range sender.SendCallCount() {
			_, to, _, text := sender.SendArgsForCall(i)
			woken[to.ID] = text
		}
		Expect(woken).To(HaveLen(2))
		for _, id := range []string{plain, muted} {
			Expect(woken).To(HaveKey(id))
			Expect(woken[id]).To(ContainSubstring("\nrook/rook#19028 (backport of your pull request #19026)\n"),
				"session %s", id)
		}
	})
})
