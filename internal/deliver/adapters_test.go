package deliver_test

import (
	"bufio"
	"context"
	"net"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/session"
	"github.com/jhoblitt/claude-notify/internal/session/sessionfakes"
)

var _ = Describe("SocketSender", func() {
	It("writes the registration's auth line and one frame to its socket", func(ctx SpecContext) {
		socket := filepath.Join(GinkgoT().TempDir(), "101.sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "unix", socket)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)
		got := make(chan []string, 1)
		go func() {
			defer GinkgoRecover()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var lines []string
			sc := bufio.NewScanner(conn)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
			Expect(conn.Close()).To(Succeed())
			got <- lines
		}()

		r := session.Registration{ID: s1, PID: pid1, Socket: socket, Token: "tok"}
		Expect(deliver.SocketSender{}.Send(ctx, r, "claude-notify", "report")).To(Succeed())

		var lines []string
		Eventually(got).WithTimeout(wait).WithPolling(period).Should(Receive(&lines))
		Expect(lines).To(Equal([]string{
			`{"type":"auth","token":"tok"}`,
			`{"type":"user","from":"claude-notify","message":{"role":"user","content":"report"}}`,
		}))
	})
})

var _ = Describe("LiveLister", func() {
	It("reads the live listing through the command runner", func() {
		run := &sessionfakes.FakeCommandRunner{}
		run.OutputReturns([]byte(`[{"kind":"interactive","pid":101,"sessionId":"s1","status":"busy"}]`), nil)

		live, err := deliver.LiveLister{Run: run}.Live(context.Background())

		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{{PID: 101, SessionID: "s1", Status: session.StatusBusy}}))
		_, name, args := run.OutputArgsForCall(0)
		Expect(append([]string{name}, args...)).To(Equal([]string{"claude", "agents", "--json"}))
	})
})
