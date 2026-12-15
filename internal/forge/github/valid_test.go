package github_test

import (
	"math"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

var _ = DescribeTable("ValidLogin",
	func(login string, want bool) {
		Expect(github.ValidLogin(login)).To(Equal(want), "login %q", login)
	},
	Entry("one character", "a", true),
	Entry("thirty-nine characters", strings.Repeat("a", 39), true),
	Entry("single hyphens", "octo-cat-9", true),
	Entry("an app bot", "renovate[bot]", true),
	Entry("empty", "", false),
	Entry("forty characters", strings.Repeat("a", 40), false),
	Entry("a leading hyphen", "-a", false),
	Entry("a trailing hyphen", "a-", false),
	Entry("a double hyphen", "a--b", false),
	Entry("an underscore", "a_b", false),
	Entry("a bot suffix in the middle", "a[bot]b", false),
)

var _ = DescribeTable("ValidRef",
	func(repo string, number int, want bool) {
		Expect(github.ValidRef(repo, number)).To(Equal(want), "reference %q #%d", repo, number)
	},
	Entry("owner/name", "octo-cat/repo.go_x-1", 7, true),
	Entry("the largest number", "octo/repo", math.MaxInt32, true),
	Entry("a hundred-character name", "octo/"+strings.Repeat("r", 100), 1, true),
	Entry("no owner", "repo", 1, false),
	Entry("an empty owner", "/repo", 1, false),
	Entry("an owner that is no login", "-octo/repo", 1, false),
	Entry("a bot owner", "app[bot]/repo", 1, false),
	Entry("an empty name", "octo/", 1, false),
	Entry("a name of one dot", "octo/.", 1, false),
	Entry("a name of two dots", "octo/..", 1, false),
	Entry("a name with a space", "octo/a b", 1, false),
	Entry("a nested path", "octo/repo/x", 1, false),
	Entry("a name over a hundred characters", "octo/"+strings.Repeat("r", 101), 1, false),
	Entry("number zero", "octo/repo", 0, false),
	Entry("a negative number", "octo/repo", -1, false),
	Entry("a number past GitHub's", "octo/repo", math.MaxInt32+1, false),
)
