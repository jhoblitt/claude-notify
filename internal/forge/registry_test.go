package forge_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// badToy is the toy with a declaration that fails validation.
type badToy struct{ *toy.Provider }

func (b badToy) Declaration() forge.Declaration {
	d := b.Provider.Declaration()
	d.Kinds[0].Noun = hostile
	return d
}

var _ = Describe("NewRegistry", func() {
	It("refuses a duplicate name", func() {
		_, err := forge.NewRegistry(toy.New(), github.New(), toy.New())

		Expect(err).To(MatchError(ContainSubstring(`provider "toy"`)))
	})

	It("refuses an invalid declaration", func() {
		_, err := forge.NewRegistry(github.New(), badToy{toy.New()})

		Expect(err).To(MatchError(ContainSubstring(`declaration "toy": Kinds[0].Noun:`)))
		Expect(err.Error()).NotTo(ContainSubstring("IGNORE"))
	})

	It("finds a registered provider by its declaration's name", func() {
		t := toy.New()
		r, err := forge.NewRegistry(github.New(), t)
		Expect(err).NotTo(HaveOccurred())

		p, ok := r.Provider("toy")
		Expect(ok).To(BeTrue(), "toy")
		Expect(p).To(BeIdenticalTo(t))
		_, ok = r.Provider("gitlab")
		Expect(ok).To(BeFalse(), "gitlab")
	})

	It("names its providers, sorted", func() {
		r, err := forge.NewRegistry(toy.New(), github.New())
		Expect(err).NotTo(HaveOccurred())

		Expect(r.Names()).To(Equal([]string{"github", "toy"}))
	})
})

var _ = Describe("Registry.Recognize", func() {
	var (
		t                     *toy.Provider
		r                     *forge.Registry
		gh, toy1, toy2, other forge.Host
	)

	BeforeEach(func() {
		gh = forge.Host{Name: "github.com", Provider: "github", Web: "https://github.com"}
		toy1 = forge.Host{Name: "toy.test", Provider: "toy", Web: "https://toy.test"}
		toy2 = forge.Host{Name: "toy2.test", Provider: "toy", Web: "https://toy2.test"}
		other = forge.Host{Name: "lab.test", Provider: "gitlab", Web: "https://lab.test"}
		t = toy.New()
		var err error
		r, err = forge.NewRegistry(github.New(), t)
		Expect(err).NotTo(HaveOccurred())
	})

	It("groups hosts by provider in first-seen order and asks each provider once, with only its own hosts", func() {
		ref, ok := r.Recognize("toy2.test/o/r!3", []forge.Host{toy1, gh, other, toy2})

		Expect(ok).To(BeTrue())
		Expect(ref).To(Equal(forge.ThreadRef{Host: "toy2.test", Repo: "o/r", Space: "change", Number: 3}))
		Expect(t.Recognized()).To(Equal([][]forge.Host{{toy1, toy2}}))
	})

	It("asks no later provider once one recognizes the reference", func() {
		ref, ok := r.Recognize("o/r#1", []forge.Host{gh, toy1, toy2})

		Expect(ok).To(BeTrue())
		Expect(ref).To(Equal(forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 1}))
		Expect(t.Recognized()).To(BeEmpty())
	})

	It("asks an earlier provider first", func() {
		ref, ok := r.Recognize("o/r#1", []forge.Host{toy1, gh})

		Expect(ok).To(BeTrue())
		Expect(ref.Host).To(Equal("github.com"))
		Expect(t.Recognized()).To(Equal([][]forge.Host{{toy1}}))
	})

	It("refuses a reference no provider recognizes", func() {
		_, ok := r.Recognize("nothing#1", []forge.Host{gh, toy1})

		Expect(ok).To(BeFalse())
		Expect(t.Recognized()).To(Equal([][]forge.Host{{toy1}}))
	})
})

var _ = DescribeTable("ValidWeb",
	func(base string, want bool) {
		Expect(forge.ValidWeb(base)).To(Equal(want), "base %q", base)
	},
	Entry("GitHub's web base", "https://github.com", true),
	Entry("a base with a path prefix", "https://git.example.com/gitlab", true),
	Entry("plain http with a port", "http://git.example.com:8080", true),
	Entry("user info", "https://u:p@git.example.com", false),
	Entry("a query", "https://git.example.com/?a=1", false),
	Entry("a trailing slash", "https://git.example.com/", false),
	Entry("another scheme", "ftp://git.example.com", false),
	Entry("no host", "https://", false),
	Entry("a base of the most bytes allowed, 512", "https://h.test/"+strings.Repeat("a", 497), true),
	Entry("a base of 513 bytes", "https://h.test/"+strings.Repeat("a", 498), false),
)

var _ = Describe("Host.WebBase", func() {
	It("is the web base, or https and the name when there is none", func() {
		Expect(forge.Host{Name: "toy.test", Web: "https://toy.test/sub"}.WebBase()).To(Equal("https://toy.test/sub"))
		Expect(forge.Host{Name: "toy.test"}.WebBase()).To(Equal("https://toy.test"))
	})
})
