package daemon_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
)

var _ = Describe("HookBody", func() {
	body := func() daemon.HookBody {
		b := promptBody()
		b.Prompt = "PRIVATE-PROMPT-TEXT"
		return b
	}

	DescribeTable("never renders the token or the prompt",
		func(render func(daemon.HookBody) string) {
			out := render(body())
			Expect(out).To(ContainSubstring("4242.sock"), "the rendering must carry the other fields")
			Expect(out).NotTo(ContainSubstring(secretToken))
			Expect(out).NotTo(ContainSubstring("PRIVATE-PROMPT-TEXT"))
		},
		Entry("slog's JSON handler", func(b daemon.HookBody) string {
			var buf bytes.Buffer
			slog.New(slog.NewJSONHandler(&buf, nil)).Info("hook", slog.Any("body", b))
			return buf.String()
		}),
		Entry("slog's text handler", func(b daemon.HookBody) string {
			var buf bytes.Buffer
			slog.New(slog.NewTextHandler(&buf, nil)).Info("hook", slog.Any("body", b))
			return buf.String()
		}),
		Entry("%v", func(b daemon.HookBody) string { return fmt.Sprintf("%v", b) }),
		Entry("%+v", func(b daemon.HookBody) string { return fmt.Sprintf("%+v", b) }),
		Entry("%#v", func(b daemon.HookBody) string { return fmt.Sprintf("%#v", b) }),
		Entry("a pointer printed", func(b daemon.HookBody) string { return fmt.Sprint(&b) }),
	)

	It("carries the token on the wire, where the directory needs it", func() {
		raw, err := json.Marshal(body())
		Expect(err).NotTo(HaveOccurred())
		var back daemon.HookBody
		Expect(json.Unmarshal(raw, &back)).To(Succeed())
		Expect(back).To(Equal(body()))
	})
})
