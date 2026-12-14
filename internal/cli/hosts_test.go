package cli_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = Describe("the host table", func() {
	It("gives every host leaving it a web base, https://github.com for github.com", func() {
		_, hosts := cli.Providers()

		Expect(hosts).To(ContainElement(forge.Host{Name: "github.com", Provider: "github", Web: "https://github.com"}))
		for _, h := range hosts {
			Expect(h.Web).NotTo(BeEmpty(), "host %q", h.Name)
		}
	})
})
