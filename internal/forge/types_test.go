package forge_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = DescribeTable("ValidPath accepts paths of any depth and refuses empty, dot and dot-dot segments, "+
	"a single segment and 1025 bytes",
	func(path string, want bool) {
		Expect(forge.ValidPath(path)).To(Equal(want), "path %q", path)
	},
	Entry("a GitHub owner/name", "octo-cat/repo.go_x-1", true),
	Entry("the longest GitHub owner/name", strings.Repeat("o", 39)+"/"+strings.Repeat("r", 100), true),
	Entry("three segments", "fleet/east/harbor", true),
	Entry("a deep path", "a/b/c/d/e/f/g/h", true),
	Entry("dots inside a segment", "a/.b/c..", true),
	Entry("1024 bytes", "a/"+strings.Repeat("b", 1022), true),
	Entry("1025 bytes", "a/"+strings.Repeat("b", 1023), false),
	Entry("a single segment", "repo", false),
	Entry("empty", "", false),
	Entry("an empty first segment", "/repo", false),
	Entry("an empty last segment", "octo/", false),
	Entry("an empty middle segment", "a//b", false),
	Entry("a dot segment", "a/./b", false),
	Entry("a dot-dot segment", "a/../b", false),
	Entry("a last segment of two dots", "octo/..", false),
	Entry("a space", "octo/a b", false),
	Entry("a newline", "octo/a\nb", false),
	Entry("a non-ASCII letter", "octo/rép", false),
)

var _ = Describe("ThreadRef.String", func() {
	It("is unchanged without a space", func() {
		Expect(forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7}.String()).
			To(Equal("github.com/octo/repo#7"))
	})

	It("names a space after the number", func() {
		Expect(forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "change", Number: 5}.String()).
			To(Equal("toy.test/fleet/east/harbor#5 (change)"))
	})
})
