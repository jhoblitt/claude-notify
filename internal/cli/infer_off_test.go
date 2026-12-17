package cli_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
)

var _ = Describe("infer", func() {
	It("switches the daemon's binding without a command off, at creation as well", func(ctx SpecContext) {
		writeFile(configPath(), "infer: false\n")

		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.InferOff).To(BeTrue())
	})

	It("leaves it on by default", func(ctx SpecContext) {
		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.InferOff).To(BeFalse())
	})
})
