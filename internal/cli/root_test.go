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

	It("rejects an unknown log format", func(ctx SpecContext) {
		err := cli.Run(ctx, []string{"--log-format", "xml", "status"}, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring(`unknown log format "xml"`)))
	})
})
