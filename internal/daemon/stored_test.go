package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// succeeded is a request's answer when it succeeded.
var succeeded = control.Response{OK: true, Outcome: daemon.OutcomeOK}

var _ = Describe("a thread named by an identifier, through the real registry, policy and deliverer", func() {
	const harbor = "fleet/east/harbor"
	var w *watched

	notice := func(ident string) forge.ThreadRef {
		return forge.ThreadRef{Host: toyHost, Repo: harbor, Space: "notice", Ident: ident}
	}
	noticeDetection := func(ident string) forge.Detection {
		return forge.Detection{
			Ref: notice(ident), NodeID: "N_" + ident, RepoID: "R_harbor", State: "active",
			UpdatedAt: t0.Add(-time.Hour), HeadOID: head1, Rollup: "CALM", ViewerIsAuthor: true,
		}
	}
	body := func(ident string) daemon.ThreadBody {
		return daemon.ThreadBody{Host: toyHost, Repo: harbor, Space: "notice", Ident: ident}
	}
	bindingsFile := func() string {
		GinkgoHelper()
		raw, err := os.ReadFile(filepath.Join(w.dir, "bindings.yaml"))
		Expect(err).NotTo(HaveOccurred())
		return string(raw)
	}

	BeforeEach(func() {
		w = newWatched()
		w.p.Amend(func(d *forge.Declaration) {
			d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
		})
		w.renewPolicy()
		for _, ident := range []string{"n-1", "n-2"} {
			w.tr.Put(noticeDetection(ident), forge.Content{Totals: map[forge.ItemKind]int{}})
		}
		w.start()
	})

	It("is bound, stored, shown, swept and unbound by its identifier, apart from another of the same path",
		func(ctx SpecContext) {
			Expect(w.d.Handle(ctx, request(control.OpBind, sidA, body("n-1")))).To(Equal(succeeded))
			Expect(w.d.Handle(ctx, request(control.OpBind, sidA, body("n-2")))).To(Equal(succeeded))

			Expect(w.store.Bindings()).To(HaveExactElements(
				SatisfyAll(HaveField("Thread", notice("n-1")), HaveField("Origin", registry.OriginCommand)),
				SatisfyAll(HaveField("Thread", notice("n-2")), HaveField("Origin", registry.OriginCommand)),
			))
			raw := bindingsFile()
			Expect(raw).To(ContainSubstring("      space: notice\n      ident: n-1\n    node_id: N_n-1\n"))
			Expect(raw).To(ContainSubstring("      space: notice\n      ident: n-2\n    node_id: N_n-2\n"))
			Expect(raw).NotTo(ContainSubstring("number:"))

			Expect(statusOf(ctx, w.d).Sessions).To(HaveExactElements(HaveField("Bindings", HaveExactElements(
				HaveField("Thread", "toy.test/fleet/east/harbor~n-1"),
				HaveField("Thread", "toy.test/fleet/east/harbor~n-2"),
			))))

			w.cycle(ctx)
			for _, ident := range []string{"n-1", "n-2"} {
				det := noticeDetection(ident)
				det.State, det.UpdatedAt = "done", t0
				w.tr.Put(det, forge.Content{Totals: map[forge.ItemKind]int{}})
			}
			w.cycle(ctx)
			Expect(w.sender.SendCallCount()).To(Equal(1))
			_, _, _, text := w.sender.SendArgsForCall(0)
			Expect(text).To(ContainSubstring("\nfleet/east/harbor~n-1 ("))
			Expect(text).To(ContainSubstring("\nfleet/east/harbor~n-2 ("))

			Expect(w.d.Handle(ctx, request(control.OpUnbind, sidA, body("n-2")))).To(Equal(succeeded))

			Expect(w.store.Bindings()).To(HaveExactElements(HaveField("Thread", notice("n-1"))))
			Expect(w.store.OptedOut(sidA, notice("n-2"))).To(BeTrue())
			Expect(w.store.OptedOut(sidA, notice("n-1"))).To(BeFalse())
			raw = bindingsFile()
			_, optOuts, _ := strings.Cut(raw, "\nopt_outs:\n")
			Expect(optOuts).To(Equal("  - host: toy.test\n    repo: fleet/east/harbor\n    space: notice\n    ident: n-2\n" +
				"    session: " + sidA + "\n"))
		})

	DescribeTable("refuses a body its host's declaration does not find well formed, binding nothing",
		func(ctx SpecContext, b daemon.ThreadBody) {
			Expect(w.d.Handle(ctx, request(control.OpBind, sidA, b))).
				To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
			Expect(w.store.Bindings()).To(BeEmpty())
		},
		Entry("a number beside an identifier", daemon.ThreadBody{Host: toyHost, Repo: harbor, Space: "notice", Number: 3, Ident: "n-1"}),
		Entry("an identifier in a numbered space", daemon.ThreadBody{Host: toyHost, Repo: harbor, Space: "issue", Ident: "n-1"}),
		Entry("an identifier of another form", daemon.ThreadBody{Host: toyHost, Repo: harbor, Space: "notice", Ident: "n_1"}),
	)

	It("refuses as unresolved a thread its reader answers with another identifier than asked", func(ctx SpecContext) {
		w.tr.PutResolve(notice("n-1"), noticeDetection("n-3"))

		Expect(w.d.Handle(ctx, request(control.OpBind, sidA, body("n-1")))).
			To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))
		Expect(w.store.Bindings()).To(BeEmpty())
		Expect(w.logs.String()).To(ContainSubstring(`"level":"WARN","msg":"resolved thread has another identifier than asked",` +
			`"host":"toy.test","thread":"toy.test/fleet/east/harbor~n-1"`))
		Expect(w.logs.String()).NotTo(ContainSubstring("another number space"))
	})
})

var _ = Describe("the origin a binding records", func() {
	It("is kept by a mute and an unmute", func(ctx SpecContext) {
		h := newHarness()
		h.bind(s1, 1, registry.Subscriber)
		h.bindings[0].Origin = registry.OriginCreation

		Expect(h.d.Handle(ctx, threadReq(control.OpMute, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(HaveField("Muted", true), HaveField("Origin", registry.OriginCreation)))

		h.bindings[0].Muted = true
		Expect(h.d.Handle(ctx, threadReq(control.OpUnmute, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		Expect(h.store.BindArgsForCall(1)).To(SatisfyAll(HaveField("Muted", false), HaveField("Origin", registry.OriginCreation)))
	})

	It("is a command's for subscribe and watch, made by a command", func(ctx SpecContext) {
		h := newHarness()
		h.dets[node(1)], h.dets[node(2)] = detection(1), detection(2)
		h.forge.ResolveCalls(func(_ context.Context, t forge.ThreadRef) (forge.Detection, error) {
			return detection(t.Number), nil
		})

		Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(HaveField("OK", true))
		Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s1, 2))).To(HaveField("OK", true))

		Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(HaveField("Role", registry.Subscriber), HaveField("Origin", registry.OriginCommand)))
		Expect(h.store.BindArgsForCall(1)).To(SatisfyAll(HaveField("Role", registry.Watcher), HaveField("Origin", registry.OriginCommand)))
	})
})
