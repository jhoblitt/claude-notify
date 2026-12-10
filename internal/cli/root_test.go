package cli_test

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
)

var _ = Describe("Run", func() {
	It("greets the name given by --name on stdout", func(ctx SpecContext) {
		var stdout, stderr bytes.Buffer

		err := cli.Run(ctx, []string{"--name", "gopher"}, &bytes.Buffer{}, &stdout, &stderr)

		Expect(err).NotTo(HaveOccurred())
		Expect(stdout.String()).To(Equal("hello, gopher\n"))
	})
})
