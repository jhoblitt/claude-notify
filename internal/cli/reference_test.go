package cli_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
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

var _ = Describe("the reference's standing note", func() {
	It("quotes the note whole, as the hook gives it", func() {
		raw, err := os.ReadFile("../../docs/reference/install.md")
		Expect(err).NotTo(HaveOccurred())

		_, section, found := strings.Cut(string(raw), "\n### The standing note\n")
		Expect(found).To(BeTrue(), "install.md has the section")
		section, _, _ = strings.Cut(section, "\n#")
		Expect(strings.Contains(section, "\n```text\n"+cli.RegisterNote+"\n```\n")).To(BeTrue(),
			"the section quotes the note whole, on one line of a text block")
	})

	It("states the note's size and the longest digest it follows as the code counts them", func() {
		raw, err := os.ReadFile("../../docs/reference/install.md")
		Expect(err).NotTo(HaveOccurred())

		note := len(cli.RegisterNote)
		Expect(flat(string(raw))).To(ContainSubstring(fmt.Sprintf(
			"The harness cuts hook context at %s characters; ", thousands(cli.MaxChars))))
		Expect(flat(string(raw))).To(ContainSubstring(fmt.Sprintf(
			"the note is %s bytes, and follows a digest of up to %s bytes.",
			thousands(note), thousands(cli.MaxChars-len("\n\n")-note))))
	})
})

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

// thousands is n as the reference writes a number: a comma between each
// group of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
