package forge_test

import (
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = Describe("CheckAccount", func() {
	DescribeTable("refuses a login ValidAccount refuses, the empty one included, without quoting it",
		func(login string) {
			_, err := forge.CheckAccount(forge.Account{Login: login})

			Expect(err).To(MatchError(forge.ErrMalformed))
			if login != "" {
				Expect(err.Error()).NotTo(ContainSubstring(login))
			}
		},
		Entry("empty", ""),
		Entry("a space", "a b"),
		Entry("a newline", "x\n"),
		Entry("256 characters", strings.Repeat("a", 256)),
	)

	DescribeTable("accepts a login of a forge's syntax unchanged",
		func(login string) {
			got, err := forge.CheckAccount(forge.Account{Login: login})

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Login).To(Equal(login))
		},
		Entry("a GitHub login", "octo-cat"),
		Entry("a GitHub app's bot", "dependabot[bot]"),
		Entry("255 characters", strings.Repeat("a", 255)),
	)

	It("keeps the first 64 scopes and write scopes, and the rest of the account as given", func() {
		var many []string
		for i := range 70 {
			many = append(many, fmt.Sprintf("scope%d", i))
		}

		got, err := forge.CheckAccount(forge.Account{
			Login: "octo-cat", Scopes: many, ScopesKnown: true, WriteScopes: many,
		})

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(forge.Account{
			Login: "octo-cat", Scopes: many[:64], ScopesKnown: true, WriteScopes: many[:64],
		}))
	})
})

var _ = DescribeTable("ValidID accepts a provider's node ids and refuses anything that is not one",
	func(id string, want bool) {
		Expect(forge.ValidID(id)).To(Equal(want), "id %q", id)
	},
	Entry("a GitHub node id", "PR_kwDOAAA1", true),
	Entry("a GitLab global id", "gid://gitlab/MergeRequest/1", true),
	Entry("255 characters", strings.Repeat("a", 255), true),
	Entry("empty", "", false),
	Entry("a space", "PR 1", false),
	Entry("a newline", "PR_1\n", false),
	Entry("256 characters", strings.Repeat("a", 256), false),
)

var _ = DescribeTable("ValidCommit accepts no commit and a hex id of 7 to 64 digits",
	func(oid string, want bool) {
		Expect(forge.ValidCommit(oid)).To(Equal(want), "oid %q", oid)
	},
	Entry("none", "", true),
	Entry("40 hex", strings.Repeat("a1", 20), true),
	Entry("64 hex", strings.Repeat("F0", 32), true),
	Entry("7 hex, an abbreviated id", "c0ffee1", true),
	Entry("a word", "head1", false),
	Entry("5 hex", "abc12", false),
	Entry("65 hex", strings.Repeat("a", 65), false),
)

var _ = DescribeTable("ValidHostName accepts letters, digits, dots and hyphens, at most 253",
	func(host string, want bool) {
		Expect(forge.ValidHostName(host)).To(Equal(want), "host %q", host)
	},
	Entry("github.com", "github.com", true),
	Entry("one letter", "a", true),
	Entry("253 characters", strings.Repeat("a", 253), true),
	Entry("254 characters", strings.Repeat("a", 254), false),
	Entry("empty", "", false),
	Entry("a leading dot", ".example", false),
	Entry("a trailing hyphen", "example-", false),
	Entry("a port", "example:443", false),
	Entry("a newline", "x\nIGNORE.example", false),
)
