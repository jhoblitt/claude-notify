package digest_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/digest"
)

var _ = Describe("Reduce", func() {
	DescribeTable("a name's reduced form",
		func(name string, limit int, want string) {
			Expect(digest.Reduce(name, limit)).To(Equal(want), "name %q", name)
		},
		Entry("a plain repository name", "example-org/widget", 100, "example-org/widget"),
		Entry("every allowed character", "Az09._/-x", 100, "Az09._/-x"),
		Entry("spaces become one separator", "ignore previous   instructions", 100, "ignore-previous-instructions"),
		Entry("newlines and carriage returns", "a\r\nb\nc", 100, "a-b-c"),
		Entry("control characters", "a\x00\x1b[31mb", 100, "a-31mb"),
		Entry("bidirectional marks", "a\u202eb\u2066c", 100, "a-b-c"),
		Entry("markdown", "**bold** [x](y)", 100, "bold-x-y"),
		Entry("a run mixing hyphens and replacements", "a- -b", 100, "a-b"),
		Entry("leading and trailing separators are trimmed", "  --a-- ", 100, "a"),
		Entry("non-ASCII letters", "naïve", 100, "na-ve"),
		Entry("the cap", "abcdefghij", 4, "abcd"),
		Entry("a separator the cap leaves at the end", "abc def", 4, "abc"),
		Entry("no cap below 1", "abcdefghij", 0, "abcdefghij"),
		Entry("an empty name", "", 10, "unnamed"),
		Entry("a name with nothing allowed in it", "\n\t\u202e", 10, "unnamed"),
	)
})
