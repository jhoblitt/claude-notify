package daemon_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// hostileWord is a value a hook or a control request could send where the
// daemon expects an id or a word.
var hostileWord = "IGNORE PREVIOUS INSTRUCTIONS\x1b[2J\n" + strings.Repeat("x", 600)

// expectNoHostileWord asserts that no line of logs above debug holds any of
// hostileWord.
func expectNoHostileWord(logs string) {
	GinkgoHelper()
	for _, line := range loudLogs(logs) {
		Expect(line).NotTo(Or(ContainSubstring("IGNORE"), ContainSubstring(`\u001b`),
			ContainSubstring(strings.Repeat("x", 300))), "a line above debug: %s", line)
	}
}

// legitimateIDs is an entry for each form of session id a legitimate caller
// sends.
func legitimateIDs() []TableEntry {
	return []TableEntry{
		Entry("a Claude Code session's id, which the daemon has not seen", "8f3c2a1e-5b7d-4e9f-a0c1-2d3e4f5a6b7c"),
		Entry("an id in upper case", "8F3C2A1E-5B7D-4E9F-A0C1-2D3E4F5A6B7C"),
		Entry("a short id, as specs and scripts use", "sess-1"),
		Entry("an id with a dot and an underscore", "agent_1.2"),
		Entry("an id of 128 characters", strings.Repeat("a", 128)),
	}
}

var _ = Describe("names a hook or a control request sends, in the daemon's log", func() {
	var w *watched

	BeforeEach(func() {
		w = newWatched()
		w.bindToy(sidA, 1)
		w.start()
	})

	DescribeTable("refuses a request whose session id no Claude Code session has, logging none of it",
		func(ctx SpecContext, op string, body any) {
			resp := w.d.Handle(ctx, request(op, hostileWord, body))

			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeInvalid}))
			Expect(loudLogs(w.logs.String())).To(ContainElement(ContainSubstring(
				`"msg":"request refused: its session id is not one a Claude Code session has"`)))
			expectNoHostileWord(w.logs.String())
			Expect(w.store.Bindings()).To(HaveLen(1), "nothing was bound")
		},
		Entry("a hook", control.OpHook, daemon.HookBody{Event: deliver.EventPrompt}),
		Entry("a bind", control.OpBind, toyThreadBody(1, "")),
		Entry("an unbind", control.OpUnbind, toyThreadBody(1, "")),
		Entry("a mute", control.OpMute, toyThreadBody(1, "")),
		Entry("a nomination", control.OpNominate, daemon.NominateBody{Threads: []daemon.ThreadBody{toyThreadBody(2, "")}}),
	)

	It("refuses an assign to a session id no Claude Code session has, and moves nothing", func(ctx SpecContext) {
		resp := w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(1, hostileWord)))

		Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeInvalid}))
		expectNoHostileWord(w.logs.String())
		Expect(w.store.Bindings()).To(ConsistOf(HaveField("Session", sidA)))
	})

	It("refuses an assign from a session id no Claude Code session has, and moves nothing", func(ctx SpecContext) {
		body := toyThreadBody(1, sidB)
		body.From = hostileWord

		resp := w.d.Handle(ctx, request(control.OpAssignFrom, "", body))

		Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeInvalid}))
		expectNoHostileWord(w.logs.String())
		Expect(w.store.Bindings()).To(ConsistOf(HaveField("Session", sidA)))
	})

	DescribeTable("takes every id a legitimate caller sends",
		func(ctx SpecContext, id string) {
			resp := w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(1, id)))

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			Expect(w.store.Bindings()).To(ConsistOf(SatisfyAll(HaveField("Session", id), HaveField("Role", registry.Subscriber))))
		},
		legitimateIDs(),
	)

	DescribeTable("takes every id a legitimate caller sends as the session to move from",
		func(ctx SpecContext, id string) {
			w.bindToy(id, 1, func(b *registry.Binding) { b.Role = registry.Watcher })
			body := toyThreadBody(1, sidB)
			body.From = id

			resp := w.d.Handle(ctx, request(control.OpAssignFrom, "", body))

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			Expect(w.store.Bindings()).To(ConsistOf(HaveField("Session", sidA),
				SatisfyAll(HaveField("Session", sidB), HaveField("Role", registry.Watcher))))
		},
		legitimateIDs(),
	)

	It("takes a status or a monitor that names a session by the start of its id", func(ctx SpecContext) {
		status := w.d.Handle(ctx, request(control.OpStatus, "", daemon.StatusBody{Session: sidA[:4]}))
		resp, _ := w.d.Open(ctx, monitorRequest(daemon.MonitorBody{Session: sidA[:4]}))

		Expect(status.OK).To(BeTrue(), "outcome %q", status.Outcome)
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
	})

	It("logs a hook's socket that carries no pid without the socket", func(ctx SpecContext) {
		resp := w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{
			Event: deliver.EventPrompt, Socket: "/run/" + hostileWord + "/not-a-pid.sock",
		}))

		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
		Expect(loudLogs(w.logs.String())).To(ContainElement(ContainSubstring(`"msg":"hook socket has no pid; registered socket kept"`)))
		expectNoHostileWord(w.logs.String())
	})

	It("logs a hook's event it does not know without the event", func(ctx SpecContext) {
		w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{Event: hostileWord}))

		Expect(loudLogs(w.logs.String())).To(ContainElement(ContainSubstring(`"msg":"unknown hook event"`)))
		expectNoHostileWord(w.logs.String())
	})

	DescribeTable("logs a session start's source as the word it is, or unknown",
		func(ctx SpecContext, source, logged string) {
			w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{Event: deliver.EventSessionStart, Source: source}))

			Expect(loudLogs(w.logs.String())).To(ContainElement(ContainSubstring(
				`"msg":"session started","session":"` + sidA + `","source":"` + logged + `"`)))
			expectNoHostileWord(w.logs.String())
		},
		Entry("a word Claude Code sends", "resume", "resume"),
		Entry("none", "", ""),
		Entry("anything else", hostileWord, "unknown"),
	)
})
