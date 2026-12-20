package cli_test

import (
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// commandsReference is the reference's file whose monitor section lists the
// words a monitor's lines carry.
const commandsReference = "../../docs/reference/commands.md"

// monitorSection is the reference's monitor section, from its heading to
// the next.
func monitorSection() string {
	GinkgoHelper()
	raw, err := os.ReadFile(commandsReference)
	Expect(err).NotTo(HaveOccurred())
	_, section, found := strings.Cut(string(raw), "\n## monitor\n")
	Expect(found).To(BeTrue(), "the reference has a monitor section")
	section, _, _ = strings.Cut(section, "\n## ")
	return flat(section)
}

var _ = Describe("the reference's monitor section", func() {
	It("quotes every reason a decision is given and every sweep outcome a monitor shows", func() {
		reference := monitorSection()

		reasons := 0
		for r := policy.Reason(1); r.String() != ""; r++ {
			Expect(reference).To(ContainSubstring("`"+r.String()+"`"), "the reason %q", r.String())
			reasons++
		}
		Expect(reasons).To(BeNumerically(">", 10), "the reasons were read")
		Expect(daemon.SweepOutcomes()).NotTo(BeEmpty(), "the outcomes were read")
		for _, outcome := range daemon.SweepOutcomes() {
			Expect(reference).To(ContainSubstring("`"+outcome+"`"), "the sweep outcome %q", outcome)
		}
	})
})
