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

var _ = Describe("ThreadBody", func() {
	It("encodes a GitHub reference as it always has, with no space key", func() {
		raw, err := json.Marshal(daemon.ThreadBody{Host: "github.com", Repo: "octo/repo", Number: 7})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(Equal(`{"host":"github.com","repo":"octo/repo","number":7}`))
	})

	It("carries a space when there is one", func() {
		b := daemon.ThreadBody{Host: "toy.test", Repo: "fleet/east/harbor", Space: "change", Number: 5}
		raw, err := json.Marshal(b)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(ContainSubstring(`"space":"change"`))
		var back daemon.ThreadBody
		Expect(json.Unmarshal(raw, &back)).To(Succeed())
		Expect(back).To(Equal(b))
		Expect(b.String()).To(Equal("toy.test/fleet/east/harbor#5 (change)"))
	})

	It("carries an identifier when there is one, and writes it in place of the number", func() {
		b := daemon.ThreadBody{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-1"}
		raw, err := json.Marshal(b)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(Equal(`{"host":"toy.test","repo":"fleet/east/harbor","space":"notice","number":0,"ident":"n-1"}`))
		var back daemon.ThreadBody
		Expect(json.Unmarshal(raw, &back)).To(Succeed())
		Expect(back).To(Equal(b))
		Expect(b.String()).To(Equal("toy.test/fleet/east/harbor#n-1 (notice)"))
	})
})

var _ = Describe("StatusResult", func() {
	It("encodes a legacy-host binding, and an answer listing no hosts, as before hosts", func() {
		raw, err := json.Marshal(daemon.StatusResult{Sessions: []daemon.SessionStatus{{
			Session: "s1", Bindings: []daemon.BindingStatus{{Thread: "github.com/octo/repo#1", Role: daemon.RoleSubscriber}},
		}}})
		Expect(err).NotTo(HaveOccurred())

		var keys map[string]json.RawMessage
		Expect(json.Unmarshal(raw, &keys)).To(Succeed())
		Expect(keys).NotTo(HaveKey("hosts"))
		Expect(string(raw)).To(ContainSubstring(
			`"bindings":[{"thread":"github.com/octo/repo#1","role":"subscriber","own":false,"explicit":false,"muted":false}]`))
	})

	It("encodes a binding's origin after explicit, which stays for a command that predates the origin", func() {
		raw, err := json.Marshal(daemon.BindingStatus{
			Thread: "github.com/octo/repo#1", Role: daemon.RoleSubscriber, Own: true, Origin: "creation",
		})
		Expect(err).NotTo(HaveOccurred())

		Expect(string(raw)).To(Equal(
			`{"thread":"github.com/octo/repo#1","role":"subscriber","own":true,"explicit":false,"origin":"creation","muted":false}`))
	})
})
