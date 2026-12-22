package daemon_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// The made-up advisory on octo/demo, its repository's node id and its
// composite node id.
const (
	demoGHSA     = "GHSA-2c3m-9v4x-q7rw"
	demoRepoID   = "R_kgDOdemo"
	advisoryNode = demoRepoID + "/" + demoGHSA
)

// advisoryBody is the body a binding command sends for the advisory.
func advisoryBody() daemon.ThreadBody {
	return daemon.ThreadBody{Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: demoGHSA}
}

var _ = Describe("a command naming a security advisory", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.regs[s1] = session.Registration{ID: s1, PID: 1}
		h.forge.ResolveReturns(forge.Detection{
			Ref:    forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: demoGHSA},
			NodeID: advisoryNode,
			RepoID: demoRepoID,
			Kind:   forge.Advisory,
			State:  "DRAFT",
		}, nil)
	})

	It("binds it after one read, with kind 3 and the composite node id", func(ctx SpecContext) {
		resp := h.d.Handle(ctx, request(control.OpBind, s1, advisoryBody()))

		Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
		Expect(h.forge.ResolveCallCount()).To(Equal(1))
		_, asked := h.forge.ResolveArgsForCall(0)
		Expect(asked).To(Equal(forge.ThreadRef{
			Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: demoGHSA,
		}))
		Expect(h.store.BindCallCount()).To(Equal(1))
		b := h.store.BindArgsForCall(0)
		Expect(int(b.Kind)).To(Equal(3))
		Expect(b.NodeID).To(Equal(advisoryNode))
		Expect(b.RepoID).To(Equal(demoRepoID))
		Expect(b.Thread).To(Equal(asked))
	})

	DescribeTable("refuses a body before reading anything",
		func(ctx SpecContext, mutate func(*daemon.ThreadBody)) {
			body := advisoryBody()
			mutate(&body)

			Expect(h.d.Handle(ctx, request(control.OpBind, s1, body))).
				To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))

			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(h.store.BindCallCount()).To(BeZero())
		},
		Entry("with the id in lower case, which GitHub's provider does not give",
			func(b *daemon.ThreadBody) { b.Ident = "ghsa-2c3m-9v4x-q7rw" }),
		Entry("with a number beside the id", func(b *daemon.ThreadBody) { b.Number = 5 }),
		Entry("with an id GitHub never gives an advisory",
			func(b *daemon.ThreadBody) { b.Ident = "n-1" }),
	)

	It("refuses one on another host GitHub's provider reads, before reading anything", func(ctx SpecContext) {
		ghe := &daemonfakes.FakeForge{}
		h.extra = []daemon.Host{{Name: "ghe.example.com", Provider: github.New(), Reader: ghe, Account: "ghe-me"}}
		h.rebuild()
		body := advisoryBody()
		body.Host = "ghe.example.com"

		Expect(h.d.Handle(ctx, request(control.OpBind, s1, body))).
			To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))

		Expect(ghe.ResolveCallCount()).To(BeZero())
		Expect(h.forge.ResolveCallCount()).To(BeZero())
		Expect(h.store.BindCallCount()).To(BeZero())
	})
})
