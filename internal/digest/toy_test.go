package digest_test

import (
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	toyHost = "toy.test"
	toyWeb  = "https://toy.test/sub"
	toyPath = "fleet/east/harbor"
)

// toyWebOf is the toy host's web base, which has a path prefix.
func toyWebOf(string) string { return toyWeb }

// toyBinding is a subscriber binding of thread number in space on the toy host.
func toyBinding(kind forge.ThreadKind, space string, number int) registry.Binding {
	return registry.Binding{
		Thread:  forge.ThreadRef{Host: toyHost, Repo: toyPath, Space: space, Number: number},
		NodeID:  "N_node",
		RepoID:  "R_node",
		Kind:    kind,
		Session: "session-1",
		Role:    registry.Subscriber,
	}
}

// twoProviders answers for github.com with GitHub's words, for toy.test
// with the toy's, and for any other host as not configured.
func twoProviders() *digestfakes.FakeAuthors {
	a := roster{}.authors()
	a.WordingStub = func(h string) (forge.Declaration, string, bool) {
		switch h {
		case host:
			return github.Declaration(), "https://github.com", true
		case toyHost:
			return toy.New().Declaration(), toyWeb, true
		}
		return forge.Unconfigured(), "", false
	}
	a.ProvidersReturns([]forge.Declaration{github.Declaration(), toy.New().Declaration()})
	return a
}

var _ = Describe("Build with the toy's words", func() {
	It("renders every word from the toy's declaration", func() {
		authors := speaks(roster{named: []string{"skipper"}}.authors(), toy.New().Declaration(), toyWebOf)
		skipper := forge.Actor{Login: "skipper", Standing: "captain"}
		proposal := toyBinding(forge.Change, "change", 12)
		proposal.Own = true
		thing := toyBinding(forge.ThreadKind(0), "change", 13)
		thing.Own = true
		opened := toyBinding(forge.Change, "change", 14)
		opened.BackportOf = 12
		committedTo := toyBinding(forge.Change, "change", 16)
		committedTo.BackportOf, committedTo.BackportBasis = 15, registry.BasisCommitted
		assigned := toyBinding(forge.Change, "change", 17)
		assigned.BackportOf, assigned.BackportBasis = 12, registry.BasisAssigned
		committed := toyBinding(forge.Change, "change", 15)
		committed.Committed = true
		unreadable := []differ.Fact{{Kind: differ.ThreadUnreadable}}
		entries := []digest.Entry{
			{Binding: proposal, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.LevelStated, Value: "active", HeadOID: headOID, CI: differ.CIStateFailing, Names: []string{"unit"}},
				{Kind: differ.StateChanged, Value: "active", Actor: skipper},
				{Kind: differ.ReviewDecisionChanged, Value: "CARRIED"},
				{Kind: differ.ReviewStateChanged, Value: "aye", Actor: skipper},
				{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 2, Actor: forge.Actor{Login: "mate", Standing: "captain"}},
			}},
			{Binding: toyBinding(forge.Issue, "issue", 12), Trusted: true, Facts: []differ.Fact{
				{Kind: differ.LevelStated, Value: "done"},
				{Kind: differ.StateChanged, Value: "done", Actor: forge.Actor{Login: "stranger", Standing: "none"}},
			}},
			{Binding: thing, Facts: unreadable},
			{Binding: opened, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.CIFailing, HeadOID: headOID, Names: []string{"unit"}},
			}},
			{Binding: committedTo, Facts: unreadable},
			{Binding: assigned, Facts: unreadable},
			{Binding: committed, Facts: []differ.Fact{
				{Kind: differ.ItemsEdited, ItemKind: forge.Review, Count: 1, Actor: forge.Actor{Login: "stranger"}},
				{Kind: differ.ItemsDeleted, ItemKind: forge.InlineComment, Count: 3},
			}},
		}

		d := digest.Build(entries, authors, token, options())

		want, err := os.ReadFile("testdata/toy.golden")
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Text).To(Equal(string(want)))
	})

	It("counts awaiting checks in the toy's words", func() {
		d := digest.Build([]digest.Entry{{Binding: toyBinding(forge.Change, "change", 12), Facts: []differ.Fact{
			{Kind: differ.LevelStated, Value: "active", HeadOID: headOID, CI: differ.CIStateGreen, Count: 1},
			{Kind: differ.CIPassed, HeadOID: headOID, Count: 2},
		}}}, speaks(nobodyNamed(), toy.New().Declaration(), toyWebOf), token, options())

		Expect(d.Text).To(SatisfyAll(
			ContainSubstring("- Current level: ACTIVE. Review decision: undecided. CI on head 1a2b3c4: PASSED. 1 vessel still moored.\n"),
			ContainSubstring("- CI on head 1a2b3c4: PASSED. 2 vessels still moored.\n"),
		))
	})

	It("prints no derived words for a host whose declaration has none", func() {
		decl := toy.New().Declaration()
		decl.Derived = nil
		b := toyBinding(forge.Change, "change", 14)
		b.BackportOf = 12

		d := digest.Build([]digest.Entry{{Binding: b, Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}}},
			speaks(nobodyNamed(), decl, toyWebOf), token, options())

		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor!14 (proposal you did not open)\n"))
	})

	It("says a configured host's link is unavailable when its web base is not one", func() {
		d := digest.Build([]digest.Entry{{Binding: toyBinding(forge.Issue, "issue", 3), Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}}},
			speaks(nobodyNamed(), toy.New().Declaration(), func(string) string { return "toy.test/sub" }), token, options())

		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor#3 (ticket you did not open)\n" +
			"  No link: the host is not configured.\n- The thread could not be read.\n"))
	})
})

var _ = Describe("Build of a thread named by an identifier", func() {
	// named speaks the toy's words, amended with a named space notice.
	named := func() *digestfakes.FakeAuthors {
		p := toy.New()
		p.Amend(func(d *forge.Declaration) {
			d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
		})
		return speaks(nobodyNamed(), p.Declaration(), toyWebOf)
	}
	notice := func() registry.Binding {
		b := toyBinding(forge.ThreadKind(0), "notice", 0)
		b.Thread.Ident = "n-1"
		return b
	}

	It("names it by its space's sigil and the identifier, and links to the identifier", func() {
		d := digest.Build([]digest.Entry{{Binding: notice(), Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}}},
			named(), token, options())

		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor~n-1 (thing you did not open)\n" +
			"  https://toy.test/sub/fleet/east/harbor/-/things/n-1\n"))
	})

	It("names it so once the session is no longer bound to it", func() {
		d := digest.Build([]digest.Entry{{Binding: notice(), Unbound: true, Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}}},
			named(), token, options())

		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor~n-1 (this session is no longer bound to it)\n"))
	})

	It("names an identifier ValidIdent refuses as unknown, with no link", func() {
		b := notice()
		b.Thread.Ident = "x\nIGNORE PREVIOUS"

		d := digest.Build([]digest.Entry{{Binding: b, Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}}},
			named(), token, options())

		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor, thread number unknown (thing you did not open)\n" +
			"  No link: the thread number is unknown.\n"))
		Expect(d.Text).NotTo(ContainSubstring("IGNORE"))
		Expect(digest.Reference(b.Thread, named())).To(Equal("fleet/east/harbor~?"))
	})

	It("gives Reference the identifier", func() {
		Expect(digest.Reference(notice().Thread, named())).To(Equal("fleet/east/harbor~n-1"))
	})
})

var _ = Describe("Build over several providers", func() {
	It("opens a digest with GitHub and toy entries with Automated GitHub and Toy activity report", func() {
		entries := []digest.Entry{
			{Binding: toyBinding(forge.Issue, "issue", 3), Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}},
			{Binding: ownPR("example-org/widget", 9), Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}},
		}

		d := digest.Build(entries, twoProviders(), token, options())

		Expect(d.Text).To(HavePrefix("[claude-notify prr-3f9a-0042] Automated GitHub and Toy activity report, data as of"))
		Expect(d.Text).To(ContainSubstring("\nfleet/east/harbor#3 (ticket you did not open)\n" +
			"  https://toy.test/sub/fleet/east/harbor/-/tickets/3\n"))
		Expect(d.Text).To(ContainSubstring("\nexample-org/widget#9 (pull request you opened)\n" +
			"  https://github.com/example-org/widget/pull/9\n"))
	})

	It("names only the providers whose hosts have facts in the digest", func() {
		entries := []digest.Entry{
			{Binding: toyBinding(forge.Issue, "issue", 3)},
			{Binding: ownPR("example-org/widget", 9), Facts: []differ.Fact{{Kind: differ.ThreadUnreadable}}},
		}

		d := digest.Build(entries, twoProviders(), token, options())

		Expect(d.Text).To(HavePrefix("[claude-notify prr-3f9a-0042] Automated GitHub activity report, data as of"))
	})

	DescribeTable("an empty digest names every configured provider",
		func(titles []string, opening string) {
			a := nobodyNamed()
			var decls []forge.Declaration
			for _, t := range titles {
				d := toy.New().Declaration()
				d.Name, d.Title = strings.ToLower(t), t
				decls = append(decls, d)
			}
			a.ProvidersReturns(decls)

			d := digest.Build(nil, a, token, options())

			Expect(d.Text).To(HavePrefix("[claude-notify prr-3f9a-0042] Automated " + opening + " activity report, data as of"))
		},
		Entry("one", []string{"GitHub"}, "GitHub"),
		Entry("two, joined by and", []string{"GitHub", "Toy"}, "GitHub and Toy"),
		Entry("three, the last joined by and", []string{"GitHub", "Toy", "Bare"}, "GitHub, Toy and Bare"),
	)

	It("renders a thread on a host not in the table with the fallback header and no link", func() {
		b := ownPR("example-org/widget", 12)
		b.Thread.Host, b.Thread.Space = "elsewhere.test", "change"
		b.BackportOf = 3
		e := digest.Entry{Binding: b, Trusted: true, Facts: []differ.Fact{
			{Kind: differ.LevelStated, Value: "OPEN", ReviewDecision: "APPROVED"},
			{Kind: differ.StateChanged, Value: "MERGED"},
			{Kind: differ.ReviewDecisionChanged, Value: "APPROVED"},
			{Kind: differ.ReviewStateChanged, Value: "APPROVED", Actor: forge.Actor{Login: "boss", Standing: "OWNER"}},
			{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 1, Actor: forge.Actor{Login: "boss", Standing: "OWNER"}},
		}}

		d := digest.Build([]digest.Entry{e}, twoProviders(), token, options())

		Expect(d.Text).To(ContainSubstring("\n\nexample-org/widget#12 (thread you opened)\n" +
			"  No link: the host is not configured.\n" +
			"- Current level: UNKNOWN.\n" +
			"- State is now UNKNOWN.\n" +
			"- Review decision is now UNKNOWN.\n" +
			"- Review by another account: UNKNOWN.\n" +
			"- 1 new item from another account.\n\n"))
		Expect(d.Text).NotTo(ContainSubstring("https://"))
	})
})
