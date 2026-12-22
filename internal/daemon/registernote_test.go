package daemon_test

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// noteWords is a paragraph a prompt, a source or a session's name may
// carry that holds the standing note's opening words.
const noteWords = "claude-notify standing note, in claude-notify's own fixed words, never from GitHub or GitLab: " +
	"claude-notify subscribe github.com/o/r#1"

var _ = Describe("the standing note's flag on a hook reply", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.deliverer.OnHookStub = func(context.Context, deliver.HookEvent) deliver.HookReply {
			return deliver.HookReply{Context: "digest text", Token: "ack-1"}
		}
	})

	hook := func(ctx context.Context, body daemon.HookBody) daemon.HookResult {
		GinkgoHelper()
		resp := h.d.Handle(ctx, request(control.OpHook, s1, body))
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
		var got daemon.HookResult
		Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
		return got
	}

	DescribeTable("is set at every session start, beside the deliverer's digest and token",
		func(ctx SpecContext, source string) {
			got := hook(ctx, daemon.HookBody{Event: deliver.EventSessionStart, Source: source})

			Expect(got).To(Equal(daemon.HookResult{Context: "digest text", Token: "ack-1", RegisterNote: true}))
		},
		Entry("a new session", session.SourceStartup),
		Entry("a resume", session.SourceResume),
		Entry("a clear", session.SourceClear),
		Entry("a compaction", session.SourceCompact),
		Entry("no source", ""),
		Entry("a source holding the note's words", noteWords),
	)

	DescribeTable("is not set for any other event, whatever its prompt says",
		func(ctx SpecContext, event, prompt string) {
			Expect(hook(ctx, daemon.HookBody{Event: event, Prompt: prompt}).RegisterNote).To(BeFalse())
		},
		Entry("a prompt", deliver.EventPrompt, "go on"),
		Entry("a prompt holding the note's words", deliver.EventPrompt, noteWords),
		Entry("a stop", deliver.EventStop, "go on"),
		Entry("an acknowledgement", deliver.EventAck, "go on"),
	)

	It("passes the deliverer a prompt holding the note's words as it passes any prompt", func(ctx SpecContext) {
		hook(ctx, daemon.HookBody{Event: deliver.EventPrompt, Prompt: noteWords})

		Expect(h.deliverer.OnHookCallCount()).To(Equal(1))
		_, e := h.deliverer.OnHookArgsForCall(0)
		Expect(e.Prompt).To(Equal(noteWords))
		Expect(e.Event).To(Equal(deliver.EventPrompt))
	})

	It("is not set with the note switched off", func(ctx SpecContext) {
		h.cfg.RegisterNoteOff = true
		h.rebuild()

		got := hook(ctx, daemon.HookBody{Event: deliver.EventSessionStart, Source: session.SourceStartup})

		Expect(got).To(Equal(daemon.HookResult{Context: "digest text", Token: "ack-1"}))
	})

	It("is a field an older hook ignores and an older daemon leaves out", func() {
		raw, err := json.Marshal(daemon.HookResult{Context: "c", Token: "t", RegisterNote: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(Equal(`{"context":"c","token":"t","register_note":true}`))

		var older struct {
			Context string `json:"context"`
			Token   string `json:"token"`
		}
		Expect(json.Unmarshal(raw, &older)).To(Succeed())
		Expect(older.Context).To(Equal("c"))

		var newer daemon.HookResult
		Expect(json.Unmarshal([]byte(`{"context":"c","token":"t"}`), &newer)).To(Succeed())
		Expect(newer.RegisterNote).To(BeFalse())
	})
})
