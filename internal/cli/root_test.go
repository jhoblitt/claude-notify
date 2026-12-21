package cli_test

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
)

var _ = Describe("Run", func() {
	It("lists every command in its help", func(ctx SpecContext) {
		var stdout, stderr bytes.Buffer

		err := cli.Run(ctx, []string{"--help"}, &bytes.Buffer{}, &stdout, &stderr)

		Expect(err).NotTo(HaveOccurred())
		for _, name := range []string{
			"daemon", "hook", "subscribe", "watch", "unsubscribe", "mute", "unmute", "assign", "status", "doctor",
		} {
			Expect(stdout.String()).To(MatchRegexp(`(?m)^  %s\s`, name), "command %q", name)
		}
	})

	It("says what it does, and what subscribe does, in the words of the roles", func(ctx SpecContext) {
		var root, subscribe bytes.Buffer

		Expect(cli.Run(ctx, []string{"--help"}, &bytes.Buffer{}, &root, &bytes.Buffer{})).To(Succeed())
		Expect(cli.Run(ctx, []string{"subscribe", "--help"}, &bytes.Buffer{}, &subscribe, &bytes.Buffer{})).To(Succeed())

		Expect(root.String()).To(HavePrefix("Routes GitHub pull request and issue activity, and GitLab merge request " +
			"and issue activity, to the Claude Code sessions bound to each thread\n"))
		Expect(root.String()).To(MatchRegexp(`(?m)^  subscribe\s+Bind a session to a thread as a subscriber, which a change can wake$`))
		Expect(subscribe.String()).To(HavePrefix("Bind a session to a thread as a subscriber, which a change can wake. "))
	})

	It("rejects an unknown log format", func(ctx SpecContext) {
		err := cli.Run(ctx, []string{"--log-format", "xml", "status"}, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring(`unknown log format "xml"`)))
	})
})
