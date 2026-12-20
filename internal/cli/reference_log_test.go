package cli_test

import (
	"os"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// daemonReference is the reference's file that holds its log section.
const daemonReference = "../../docs/reference/daemon.md"

// tableWords returns the first column's words of the table in section that
// follows the line header, each a code span, up to the table's end.
func tableWords(section, header string) []string {
	GinkgoHelper()
	_, table, found := strings.Cut(section, "\n"+header+"\n")
	Expect(found).To(BeTrue(), "the table headed %q", header)
	table, _, _ = strings.Cut(table, "\n\n")
	row := regexp.MustCompile("^\\| `([a-z_]+)` \\|")
	var words []string
	for line := range strings.Lines(table) {
		if m := row.FindStringSubmatch(line); m != nil {
			words = append(words, m[1])
		}
	}
	return words
}

var _ = Describe("the reference's log section", func() {
	var section string

	BeforeEach(func() {
		raw, err := os.ReadFile(daemonReference)
		Expect(err).NotTo(HaveOccurred())
		var found bool
		_, section, found = strings.Cut(string(raw), "\n### The log\n")
		Expect(found).To(BeTrue(), "the reference has a log section")
		section, _, _ = strings.Cut(section, "\n### ")
	})

	It("has a row for every reason Classify gives, in its order, and no other", func() {
		want := make([]string, 0, len(forge.Reasons()))
		for _, r := range forge.Reasons() {
			want = append(want, string(r))
		}

		Expect(tableWords(section, "| `reason` | The failure |")).To(Equal(want))
	})

	It("has a row for every reason a failed live listing is given, and no other", func() {
		Expect(tableWords(section, "| Listing `reason` | The failure |")).To(ConsistOf(session.ListingReasons()))
	})
})
