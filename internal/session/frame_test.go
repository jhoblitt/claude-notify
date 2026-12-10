package session_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/session"
)

// inbox stands in for a session's inbox socket: it accepts one connection
// and records every line written to it until the writer closes.
func inbox(ctx context.Context, socket string) <-chan []string {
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
		Expect(sc.Err()).NotTo(HaveOccurred())
		Expect(conn.Close()).To(Succeed())
		got <- lines
	}()
	return got
}

var _ = Describe("WriteFrame", func() {
	var socket string

	BeforeEach(func() {
		socket = filepath.Join(GinkgoT().TempDir(), "4242.sock")
	})

	It("writes the auth line and then one frame", func(ctx SpecContext) {
		got := inbox(ctx, socket)

		Expect(session.WriteFrame(ctx, socket, "tok", "claude-notify", "<digest 7>\nline two")).To(Succeed())

		var lines []string
		Eventually(got).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(&lines))
		Expect(lines).To(Equal([]string{
			`{"type":"auth","token":"tok"}`,
			`{"type":"user","from":"claude-notify","message":{"role":"user","content":"<digest 7>\nline two"}}`,
		}))
	})

	It("writes only the frame when the token is empty", func(ctx SpecContext) {
		got := inbox(ctx, socket)

		Expect(session.WriteFrame(ctx, socket, "", "claude-notify", "hello")).To(Succeed())

		var lines []string
		Eventually(got).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(&lines))
		Expect(lines).To(Equal([]string{
			`{"type":"user","from":"claude-notify","message":{"role":"user","content":"hello"}}`,
		}))
	})

	It("sends content as a JSON string whatever the text holds", func(ctx SpecContext) {
		got := inbox(ctx, socket)
		text := "[1,2] {\"a\":1}   \x00"

		Expect(session.WriteFrame(ctx, socket, "", "claude-notify", text)).To(Succeed())

		var lines []string
		Eventually(got).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(&lines))
		Expect(lines).To(HaveLen(1))
		var frame struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		Expect(json.Unmarshal([]byte(lines[0]), &frame)).To(Succeed())
		Expect(frame.Message.Content).To(Equal(text))
	})

	It("fails when no session listens on the socket", func(ctx SpecContext) {
		Expect(session.WriteFrame(ctx, socket, "tok", "claude-notify", "hello")).NotTo(Succeed())
	})

	It("fails when its context is already done", func(ctx SpecContext) {
		inbox(ctx, socket)
		canceled, cancel := context.WithCancel(ctx)
		cancel()

		Expect(session.WriteFrame(canceled, socket, "tok", "claude-notify", "hello")).NotTo(Succeed())
	})
})
