package digest_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = Describe("Line", func() {
	It("renders one fact in the words a digest's line for it has", func() {
		b := ownPR("octo/repo", 7)
		f := differ.Fact{Kind: differ.CIFailing, Thread: b.Thread, HeadOID: "a1b6251ffffffffffffffffffffffffffffffff", Names: []string{"unit"}}

		line, ok := digest.Line(digest.Entry{Binding: b, Facts: []differ.Fact{f}, Trusted: true}, 0, nobodyNamed())
		Expect(ok).To(BeTrue())
		Expect(line).To(Equal(`CI on head a1b6251: FAILED. Failing so far: "unit".`))
		line, _ = digest.Line(digest.Entry{Binding: b, Facts: []differ.Fact{f}}, 0, nobodyNamed())
		Expect(line).To(Equal("CI on head a1b6251: FAILED. 1 check failing so far."), "no check names off a trusted path")
	})

	It("describes an author it may not name", func() {
		b := ownPR("octo/repo", 7)
		f := differ.Fact{
			Kind: differ.ItemsAdded, Thread: b.Thread, ItemKind: forge.Comment, Count: 2,
			Actor: forge.Actor{Login: "rando", Standing: "NONE"},
		}
		line, ok := digest.Line(digest.Entry{Binding: b, Facts: []differ.Fact{f}}, 0, nobodyNamed())
		Expect(ok).To(BeTrue())
		Expect(line).To(Equal("2 new comments from another account."))
	})

	It("renders a fact beside the facts decided with it, and gives no line for one a digest prints none for", func() {
		b := ownPR("octo/repo", 7)
		rando := forge.Actor{Login: "rando", Standing: "NONE"}
		other := forge.Actor{Login: "drive-by", Standing: "NONE"}
		facts := []differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: b.Thread, Actor: rando, Value: "APPROVED"},
			{Kind: differ.ItemsAdded, Thread: b.Thread, Actor: rando, ItemKind: forge.Review, Count: 1},
			{Kind: differ.ItemsAdded, Thread: b.Thread, Actor: rando, ItemKind: forge.Comment, Count: 1},
			{Kind: differ.ItemsAdded, Thread: b.Thread, Actor: other, ItemKind: forge.Comment, Count: 2},
		}
		e := digest.Entry{Binding: b, Facts: facts}

		lines := make([]string, len(facts))
		shown := make([]bool, len(facts))
		for i := range facts {
			lines[i], shown[i] = digest.Line(e, i, nobodyNamed())
		}

		Expect(shown).To(Equal([]bool{true, false, true, false}),
			"the review the review-state line tells, and the comments counted on the first line, have none")
		Expect(lines[0]).To(Equal("Review by another account: APPROVED."))
		Expect(lines[1]).To(BeEmpty())
		Expect(lines[2]).To(Equal("3 new comments from 2 other accounts."))
		Expect(lines[3]).To(BeEmpty())
	})

	It("renders nothing for a fact the entry does not have", func() {
		Expect(digest.Line(digest.Entry{Binding: ownPR("octo/repo", 7)}, 0, nobodyNamed())).To(BeEmpty())
	})
})

var _ = Describe("Reference", func() {
	It("names a thread by its path, reduced under its host's cap, its space's sigil and its number", func() {
		a := twoProviders()
		Expect(digest.Reference(forge.ThreadRef{Host: toyHost, Repo: toyPath, Space: "change", Number: 3}, a)).
			To(Equal("fleet/east/harbor!3"))
		Expect(digest.Reference(forge.ThreadRef{Host: host, Repo: "octo/re po\n", Number: 19027}, a)).
			To(Equal("octo/re-po-#19027"))
		Expect(digest.Reference(forge.ThreadRef{Host: "elsewhere.test", Repo: "a/b"}, a)).
			To(Equal("a/b#?"), "an unconfigured host's sigil, and an unknown number")
	})
})
