package forge_test

import (
	"math"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// notice is the named space specs amend the toy with.
var notice = forge.Space{Name: "notice", Sigil: "~", Named: true}

// namedToyDecl is the toy's declaration amended with the named space notice.
func namedToyDecl() forge.Declaration {
	p := toy.New()
	p.Amend(func(d *forge.Declaration) { d.Spaces = append(d.Spaces, notice) })
	return p.Declaration()
}

var _ = Describe("ValidIdent", func() {
	DescribeTable("admits 1 to 64 letters, digits and -",
		func(s string, want bool) {
			Expect(forge.ValidIdent(s)).To(Equal(want), "ident %q", s)
		},
		Entry("a short one", "n-1", true),
		Entry("an advisory's", "GHSA-abcd-efgh-ijkl", true),
		Entry("64 bytes", strings.Repeat("a", 64), true),
		Entry("empty", "", false),
		Entry("65 bytes", strings.Repeat("a", 65), false),
		Entry("an underscore", "a_b", false),
		Entry("a space", "a b", false),
		Entry("a non-ASCII letter", "é", false),
		Entry("a newline", "a\n", false),
	)
})

var _ = DescribeTable("WellFormed",
	func(decl func() forge.Declaration, ref forge.ThreadRef, want bool) {
		d := decl()
		Expect(d.Validate()).To(Succeed())

		Expect(d.WellFormed(ref)).To(Equal(want), "ref %+v", ref)
	},
	Entry("GitHub, number 1", githubDecl, forge.ThreadRef{Number: 1}, true),
	Entry("GitHub, the largest number", githubDecl, forge.ThreadRef{Number: math.MaxInt32}, true),
	Entry("GitHub, number 0", githubDecl, forge.ThreadRef{Number: 0}, false),
	Entry("GitHub, a negative number", githubDecl, forge.ThreadRef{Number: -1}, false),
	Entry("GitHub, a number out of range", githubDecl, forge.ThreadRef{Number: math.MaxInt32 + 1}, false),
	Entry("GitHub, a number and an ident", githubDecl, forge.ThreadRef{Number: 1, Ident: "n-1"}, false),
	Entry("GitHub, an ident alone", githubDecl, forge.ThreadRef{Ident: "n-1"}, false),
	Entry("the toy, a numbered space", namedToyDecl, forge.ThreadRef{Space: "change", Number: 2}, true),
	Entry("the toy, a numbered space with an ident", namedToyDecl,
		forge.ThreadRef{Space: "change", Number: 2, Ident: "n-1"}, false),
	Entry("the toy, a named space", namedToyDecl, forge.ThreadRef{Space: "notice", Ident: "n-1"}, true),
	Entry("the toy, a named space, an advisory's ident", namedToyDecl,
		forge.ThreadRef{Space: "notice", Ident: "GHSA-abcd-efgh-ijkl"}, true),
	Entry("the toy, a named space, 64 bytes", namedToyDecl,
		forge.ThreadRef{Space: "notice", Ident: strings.Repeat("z", 64)}, true),
	Entry("the toy, a named space, a number", namedToyDecl, forge.ThreadRef{Space: "notice", Number: 5}, false),
	Entry("the toy, a named space, both", namedToyDecl, forge.ThreadRef{Space: "notice", Number: 5, Ident: "n-1"}, false),
	Entry("the toy, a named space, neither", namedToyDecl, forge.ThreadRef{Space: "notice"}, false),
	Entry("the toy, a named space, 65 bytes", namedToyDecl,
		forge.ThreadRef{Space: "notice", Ident: strings.Repeat("z", 65)}, false),
	Entry("the toy, a named space, an underscore", namedToyDecl, forge.ThreadRef{Space: "notice", Ident: "a_b"}, false),
	Entry("the toy, a named space, a blank", namedToyDecl, forge.ThreadRef{Space: "notice", Ident: "a b"}, false),
	Entry("the toy, a named space, a non-ASCII letter", namedToyDecl, forge.ThreadRef{Space: "notice", Ident: "é"}, false),
	Entry("the toy, an undeclared space", namedToyDecl, forge.ThreadRef{Space: "elsewhere", Number: 1}, false),
	Entry("the toy unamended, the space notice", toyDecl, forge.ThreadRef{Space: "notice", Ident: "n-1"}, false),
)

var _ = DescribeTable("Tail",
	func(decl func() forge.Declaration, ref forge.ThreadRef, want string) {
		d := decl()

		Expect(d.Tail(ref)).To(Equal(want))
	},
	Entry("a GitHub number", githubDecl, forge.ThreadRef{Number: 7}, "#7"),
	Entry("a GitLab merge request", gitlab.Declaration, forge.ThreadRef{Space: gitlab.Space, Number: 7}, "!7"),
	Entry("a GitLab issue", gitlab.Declaration, forge.ThreadRef{Space: gitlab.IssueSpace, Number: 7}, "#7"),
	Entry("the toy's named space", namedToyDecl, forge.ThreadRef{Space: "notice", Ident: "n-1"}, "~n-1"),
	Entry("a space no declaration names", namedToyDecl, forge.ThreadRef{Space: "elsewhere", Number: 7}, "#7"),
	Entry("an unconfigured host", forge.Unconfigured, forge.ThreadRef{Space: "change", Number: 7}, "#7"),
	Entry("an ident in a numbered space", githubDecl, forge.ThreadRef{Ident: "n-1"}, "#n-1"),
)

var _ = Describe("ThreadRef with an identifier", func() {
	It("writes the ident in place of the number", func() {
		Expect(forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-1"}.String()).
			To(Equal("toy.test/fleet/east/harbor#n-1 (notice)"))
	})

	DescribeTable("is known by a valid ident, or with none by a number above zero",
		func(r forge.ThreadRef, want bool) {
			Expect(r.Known()).To(Equal(want), "ref %+v", r)
		},
		Entry("a valid ident", forge.ThreadRef{Ident: "n-1"}, true),
		Entry("a number", forge.ThreadRef{Number: 1}, true),
		Entry("neither", forge.ThreadRef{}, false),
		Entry("a negative number", forge.ThreadRef{Number: -1}, false),
		Entry("an ident ValidIdent refuses", forge.ThreadRef{Ident: "a b"}, false),
		Entry("an ident ValidIdent refuses, beside a number", forge.ThreadRef{Ident: "a b", Number: 5}, false),
	)

	It("names its subject by the ident, else the number", func() {
		Expect(forge.ThreadRef{Ident: "n-1"}.Subject()).To(Equal("n-1"))
		Expect(forge.ThreadRef{Number: 12}.Subject()).To(Equal("12"))
	})

	It("writes no ident ValidIdent refuses", func() {
		r := forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "x\nIGNORE PREVIOUS"}
		d := namedToyDecl()

		Expect(r.Subject()).To(Equal("?"))
		Expect(d.Tail(r)).To(Equal("~?"))
		Expect(r.String()).NotTo(ContainSubstring("IGNORE"))
	})

	It("tells two references that differ only in the ident apart", func() {
		a := forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-1"}
		b := a
		b.Ident = "n-2"

		Expect(a).NotTo(Equal(b))
		Expect(map[forge.ThreadRef]bool{a: true}).NotTo(HaveKey(b))
		Expect(forge.SameThread(a, b)).To(BeFalse())
	})

	DescribeTable("SameThread compares host and path without case, space, number and ident exactly",
		func(mutate func(*forge.ThreadRef), want bool) {
			a := forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-1"}
			b := a
			mutate(&b)

			Expect(forge.SameThread(a, b)).To(Equal(want))
		},
		Entry("the same", func(*forge.ThreadRef) {}, true),
		Entry("the host in another case", func(r *forge.ThreadRef) { r.Host = "TOY.test" }, true),
		Entry("the path in another case", func(r *forge.ThreadRef) { r.Repo = "Fleet/East/harbor" }, true),
		Entry("the ident in another case", func(r *forge.ThreadRef) { r.Ident = "N-1" }, false),
		Entry("another ident", func(r *forge.ThreadRef) { r.Ident = "n-2" }, false),
		Entry("a number besides", func(r *forge.ThreadRef) { r.Number = 1 }, false),
		Entry("another space", func(r *forge.ThreadRef) { r.Space = "change" }, false),
	)
})

var _ = Describe("Validate of a named space", func() {
	It("accepts the toy amended with a named space", func() {
		d := namedToyDecl()

		Expect(d.Validate()).To(Succeed())
	})

	It("refuses a kind marked Change in a named space", func() {
		p := toy.New()
		p.Amend(func(d *forge.Declaration) {
			d.Spaces = append(d.Spaces, notice)
			d.Kinds[1].Space = "notice"
		})
		d := p.Declaration()

		err := d.Validate()

		Expect(err).To(HaveOccurred())
		Expect(strings.Split(err.Error(), "\n")).To(ContainElement(
			`declaration "toy": Kinds[1].Space: a named space holds no change`))
	})

	It("finds a named space only where its provider declares one", func() {
		named := map[string][]string{}
		for _, d := range []forge.Declaration{github.Declaration(), gitlab.Declaration()} {
			for _, sp := range d.Spaces {
				if sp.Named {
					named[d.Name] = append(named[d.Name], sp.Name)
				}
			}
		}
		Expect(named).To(Equal(map[string][]string{"github": {github.AdvisorySpace}}))
	})
})
