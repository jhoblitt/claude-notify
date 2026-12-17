package control_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
)

var _ = Describe("a nominate request", func() {
	It("is handed to the handler", func(ctx SpecContext) {
		path := control.SocketPath(GinkgoT().TempDir())
		handler := &controlfakes.FakeHandler{}
		handler.HandleReturns(control.Response{OK: true, Outcome: "ok"})
		serving(path, handler)

		resp, err := control.Call(ctx, path, control.Request{Op: control.OpNominate, Session: "s1"})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Outcome).To(Equal("ok"))
		Expect(handler.HandleCallCount()).To(Equal(1))
	})
})
