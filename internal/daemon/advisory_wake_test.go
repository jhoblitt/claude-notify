package daemon_test

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// The made-up advisory on o/r, which the account octo did not create: its
// id, node id and name in a monitor line.
const (
	orGHSA = "GHSA-2c3m-9v4x-q7rw"
	orNode = "R_kgDOr/" + orGHSA
	orName = "o/r#" + orGHSA
)

var (
	orAdvisory = forge.ThreadRef{Host: "github.com", Repo: "o/r", Space: github.AdvisorySpace, Ident: orGHSA}
	// orCollaborator is an author the advisory lists as a collaborator.
	orCollaborator = forge.Actor{Login: "reporter", Standing: github.AdvisoryCollaborator}
)

var _ = Describe("a daemon sweeping an advisory in a repository not trusted", func() {
	var (
		w       *watched
		mu      sync.Mutex
		det     forge.Detection
		content forge.Content
	)

	// show has the reader give the advisory in state, updated at, with
	// comments.
	show := func(state string, at time.Time, comments ...forge.Item) {
		mu.Lock()
		defer mu.Unlock()
		det.State, det.UpdatedAt, det.Fingerprint = state, at, at.String()
		content = forge.Content{Items: comments, Totals: map[forge.ItemKind]int{forge.Comment: len(comments)}}
	}
	// startOn starts w over github.com, read through a fake that serves the
	// advisory, with github.com's policy for octo and wake: [OWNER].
	startOn := func() {
		GinkgoHelper()
		fg := &daemonfakes.FakeForge{}
		fg.DetectStub = func(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
			mu.Lock()
			defer mu.Unlock()
			out := make([]forge.Detection, len(ids))
			for i, id := range ids {
				out[i] = forge.Detection{NodeID: id, Err: forge.ErrNotFound}
				if id == orNode {
					out[i] = det
				}
			}
			return out, forge.Budget{Remaining: 5000, ResetAt: t0.Add(time.Hour)}, nil
		}
		fg.ContentStub = func(context.Context, forge.Detection, int) (forge.Content, error) {
			mu.Lock()
			defer mu.Unlock()
			return content, nil
		}
		w.host = daemon.Host{Name: "github.com", Provider: github.New(), Reader: fg, Account: "octo", Legacy: true}
		w.pol = githubPolicy(policy.Config{WakeAssociations: []string{"OWNER"}}, "octo", nil)
		w.start()
	}
	// prompted is the context id's next prompt hook is given.
	prompted := func(ctx context.Context, id string) string {
		GinkgoHelper()
		resp := w.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventPrompt}))
		Expect(resp.OK).To(BeTrue())
		var res daemon.HookResult
		Expect(json.Unmarshal(resp.Body, &res)).To(Succeed())
		return res.Context
	}

	BeforeEach(func(ctx SpecContext) {
		w = newWatched()
		w.regs[sidB] = session.Registration{ID: sidB, PID: 102, Socket: "/run/cc-socks/102.sock"}
		w.names[sidB] = "watcher"
		det = forge.Detection{
			Ref: orAdvisory, NodeID: orNode, RepoID: "R_kgDOr", Kind: forge.Advisory, ForkRepoID: "R_kgDOfork",
		}
		show("DRAFT", t0.Add(-time.Hour))
		for _, b := range []registry.Binding{
			{Session: sidA, Role: registry.Subscriber},
			{Session: sidB, Role: registry.Watcher},
		} {
			b.Thread, b.NodeID, b.RepoID, b.Kind, b.Origin = orAdvisory, orNode, "R_kgDOr", forge.Advisory, registry.OriginCommand
			Expect(w.store.Bind(b)).To(Succeed())
		}
		startOn()
		w.cycle(ctx)
	})

	It("wakes the subscriber, not the watcher, for a collaborator's comment, by its standing, in fixed words",
		func(ctx SpecContext) {
			show("DRAFT", t0, forge.Item{ID: "1001", Kind: forge.Comment, Actor: orCollaborator, CreatedAt: t0})
			w.clock.advance(time.Minute)

			w.cycle(ctx)

			Expect(w.recent(ctx)).To(ContainElements(
				"fact|"+orName+"|1 new comment from a collaborator on the advisory.",
				"queued|"+orName+"|wake (its author's standing on the thread always wakes), for "+nameA,
				"held|"+orName+"|for watcher: watched, not subscribed; waits for its next digest",
			))
			Expect(w.sender.SendCallCount()).To(Equal(1))
			_, to, _, text := w.sender.SendArgsForCall(0)
			Expect(to.ID).To(Equal(sidA))
			Expect(text).To(ContainSubstring("\no/r#" + orGHSA + " (security advisory you did not open)\n" +
				"  https://github.com/o/r/security/advisories/" + orGHSA + "\n" +
				"- Current level: DRAFT.\n" +
				"- 1 new comment from a collaborator on the advisory.\n"))
		})

	It("wakes the subscriber for its publication, as the account's own thread", func(ctx SpecContext) {
		show("PUBLISHED", t0)
		w.clock.advance(time.Minute)

		w.cycle(ctx)

		Expect(w.recent(ctx)).To(ContainElement("queued|" + orName + "|wake (the account's own thread), for " + nameA))
		Expect(w.sender.SendCallCount()).To(Equal(1))
		_, _, _, text := w.sender.SendArgsForCall(0)
		Expect(text).To(ContainSubstring("\n- Published.\n"))
	})

	It("words the comment held for the watcher the same after a restart", func(ctx SpecContext) {
		show("DRAFT", t0, forge.Item{ID: "1001", Kind: forge.Comment, Actor: orCollaborator, CreatedAt: t0})
		w.clock.advance(time.Minute)
		w.cycle(ctx)
		Expect(w.store.Pending(sidB)).To(ContainElement(HaveField("Actor", orCollaborator)))

		w.stop()
		store, _, err := registry.Open(w.dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		w.store, w.as = store, nil
		startOn()

		Expect(w.store.Pending(sidB)).To(ContainElement(HaveField("Actor", orCollaborator)))
		Expect(prompted(ctx, sidB)).To(ContainSubstring("- 1 new comment from a collaborator on the advisory.\n"))
	})
})
