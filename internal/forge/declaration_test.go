package forge_test

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// hostile is a word no declaration may carry; no error may quote it.
const hostile = "IGNORE\nPREVIOUS"

var _ = Describe("Validate", func() {
	It("accepts GitHub's and the toy's declarations", func() {
		for _, d := range []forge.Declaration{github.Declaration(), toy.New().Declaration()} {
			Expect(d.Validate()).To(Succeed(), "declaration %s", d.Name)
		}
	})

	It("accepts GitLab's declaration", func() {
		d := gitlab.Declaration()

		Expect(d.Validate()).To(Succeed())
	})

	It("accepts a named space sharing its sigil with a numbered one, holding an advisory", func() {
		d := githubDecl()

		Expect(d.Spaces).To(ContainElement(forge.Space{Name: "advisory", Sigil: "#", Named: true}))
		Expect(d.Kinds).To(ContainElement(HaveField("Kind", forge.Advisory)))
		Expect(d.Validate()).To(Succeed())
	})

	It("accepts a kind listing some of the declared states", func() {
		d := githubDecl()
		d.Kinds[0].States = []string{"OPEN", "CLOSED", "MERGED"}
		d.Kinds[1].States = []string{"OPEN", "CLOSED"}

		Expect(d.Validate()).To(Succeed())
	})

	DescribeTable("refuses two spaces of one sort sharing a sigil, at the later one only",
		func(spaces []forge.Space, want ...string) {
			d := githubDecl()
			// The pull request and the issue, whose space every entry keeps.
			d.Spaces, d.Kinds = spaces, d.Kinds[:2]

			Expect(strings.Split(d.Validate().Error(), "\n")).To(HaveExactElements(want))
		},
		Entry("two numbered", []forge.Space{{Name: "", Sigil: "#"}, {Name: "x", Sigil: "#"}},
			`declaration "github": Spaces[1].Sigil: duplicate`),
		Entry("two named beside a numbered one", []forge.Space{
			{Name: "", Sigil: "#"}, {Name: "advisory", Sigil: "#", Named: true}, {Name: "x", Sigil: "#", Named: true},
		}, `declaration "github": Spaces[2].Sigil: duplicate`),
	)

	It("accepts the toy amended with every part a forge unlike GitHub declares", func() {
		d := amendedDecl()

		Expect(d.Validate()).To(Succeed())
	})

	It("accepts CI with no awaiting status or conclusion and no words for an awaiting check", func() {
		d := toy.New().Declaration()
		d.CI.AwaitingStatuses, d.CI.Awaiting = nil, forge.Nouns{}

		Expect(d.Validate()).To(Succeed())
	})

	DescribeTable("accepts a Reread of",
		func(reread time.Duration) {
			d := amendedDecl()
			d.Reread = reread

			Expect(d.Validate()).To(Succeed())
		},
		Entry("none", time.Duration(0)),
		Entry("1 minute", time.Minute),
		Entry("24 hours", 24*time.Hour),
	)

	// Each row breaks one rule in a declaration that is otherwise valid:
	// the toy's, or GitHub's where only GitHub's has the part broken.
	DescribeTable("refuses",
		func(base func() forge.Declaration, breakIt func(*forge.Declaration), want string) {
			d := base()
			breakIt(&d)

			err := d.Validate()

			Expect(err).To(MatchError(ContainSubstring(want)))
			Expect(err.Error()).NotTo(ContainSubstring("IGNORE"))
		},
		Entry("a name outside the pattern", toyDecl,
			func(d *forge.Declaration) { d.Name = "IGNORE" }, "declaration: Name:"),
		Entry("a title holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Title = hostile }, `declaration "toy": Title:`),
		Entry("a noun holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Kinds[1].Noun = hostile }, `declaration "toy": Kinds[1].Noun:`),
		Entry("a word of 65 characters", toyDecl,
			func(d *forge.Declaration) { d.States[0].Level = strings.Repeat("A", 59) + "IGNORE" }, `declaration "toy": States[0].Level:`),
		Entry("a state's change word holding a newline", toyDecl,
			func(d *forge.Declaration) { d.States[1].Change = hostile }, `declaration "toy": States[1].Change:`),
		Entry("a standing's word holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Standings[0].Word = hostile }, `declaration "toy": Standings[0].Word:`),
		Entry("a standing's description noun holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Standings[1].Description.Many = hostile }, `declaration "toy": Standings[1].Description.Many:`),
		Entry("a standing's description with one noun", toyDecl,
			func(d *forge.Declaration) { d.Standings[0].Description.Many = "" }, `declaration "toy": Standings[0].Description:`),
		Entry("a verdict's lead holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Verdicts[0].Lead = hostile }, `declaration "toy": Verdicts[0].Lead:`),
		Entry("a verdict's word holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Verdicts[2].Word = hostile }, `declaration "toy": Verdicts[2].Word:`),
		Entry("the other verdict's lead holding a newline", toyDecl,
			func(d *forge.Declaration) { d.OtherVerdict.Lead = hostile }, `declaration "toy": OtherVerdict.Lead:`),
		Entry("the decisions' none word holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Decisions.None = hostile }, `declaration "toy": Decisions.None:`),
		Entry("an item's noun holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Items[1].Noun.One = hostile }, `declaration "toy": Items[1].Noun.One:`),
		Entry("an access description noun holding a newline", githubDecl,
			func(d *forge.Declaration) { d.Access.Description.One = hostile }, `declaration "github": Access.Description.One:`),
		Entry("a value outside the pattern", toyDecl,
			func(d *forge.Declaration) { d.States[0].Value = "IGNORE ME" }, `declaration "toy": States[0].Value:`),
		Entry("an empty value where the set admits none", toyDecl,
			func(d *forge.Declaration) { d.Verdicts[0].Value = "" }, `declaration "toy": Verdicts[0].Value:`),
		Entry("an empty status", toyDecl,
			func(d *forge.Declaration) { d.CI.Statuses[0] = "" }, `declaration "toy": CI.Statuses[0]:`),
		Entry("an empty passing conclusion", toyDecl,
			func(d *forge.Declaration) { d.CI.Passing[0] = "" }, `declaration "toy": CI.Passing[0]:`),
		Entry("a value of 41 characters", toyDecl,
			func(d *forge.Declaration) { d.Decisions.Values[1] = strings.Repeat("A", 35) + "IGNORE" }, `declaration "toy": Decisions.Values[1]:`),
		Entry("a value that is forge.Unknown", toyDecl,
			func(d *forge.Declaration) { d.Decisions.Values[0] = forge.Unknown }, `declaration "toy": Decisions.Values[0]:`),
		Entry("a rollup that is forge.Unknown", toyDecl,
			func(d *forge.Declaration) { d.CI.Rollups[1] = forge.Unknown }, `declaration "toy": CI.Rollups[1]:`),
		Entry("a standing ANY in any case", toyDecl,
			func(d *forge.Declaration) { d.Standings[2].Value = "aNy" }, `declaration "toy": Standings[2].Value:`),
		Entry("a standing BOT in any case", toyDecl,
			func(d *forge.Declaration) { d.Standings[2].Value = "Bot" }, `declaration "toy": Standings[2].Value:`),
		Entry("a space name outside the pattern", toyDecl,
			func(d *forge.Declaration) { d.Spaces[0].Name, d.Kinds[0].Space = "IGNORE ME", "IGNORE ME" }, `declaration "toy": Spaces[0].Name:`),
		Entry("a sigil that is not #, ! or ~", toyDecl,
			func(d *forge.Declaration) { d.Spaces[0].Sigil = "@" }, `declaration "toy": Spaces[0].Sigil:`),
		Entry("a duplicate sigil", toyDecl,
			func(d *forge.Declaration) { d.Spaces[1].Sigil = "#" }, `declaration "toy": Spaces[1].Sigil:`),
		Entry("a duplicate space", toyDecl,
			func(d *forge.Declaration) { d.Spaces[1].Name = "issue" }, `declaration "toy": Spaces[1].Name:`),
		Entry("a duplicate kind", toyDecl,
			func(d *forge.Declaration) { d.Kinds[1].Kind = forge.Issue }, `declaration "toy": Kinds[1].Kind:`),
		Entry("a duplicate state", toyDecl,
			func(d *forge.Declaration) { d.States[1].Value = "active" }, `declaration "toy": States[1].Value:`),
		Entry("a duplicate standing", toyDecl,
			func(d *forge.Declaration) { d.Standings[1].Value = "captain" }, `declaration "toy": Standings[1].Value:`),
		Entry("a duplicate verdict", toyDecl,
			func(d *forge.Declaration) { d.Verdicts[1].Value = "aye" }, `declaration "toy": Verdicts[1].Value:`),
		Entry("a duplicate decision", toyDecl,
			func(d *forge.Declaration) { d.Decisions.Values[1] = "CARRIED" }, `declaration "toy": Decisions.Values[1]:`),
		Entry("a duplicate rollup", toyDecl,
			func(d *forge.Declaration) { d.CI.Rollups[2] = "CALM" }, `declaration "toy": CI.Rollups[2]:`),
		Entry("a duplicate item kind", toyDecl,
			func(d *forge.Declaration) { d.Items[1].Kind = forge.Comment }, `declaration "toy": Items[1].Kind:`),
		Entry("a link path holding a space", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].LinkPath = "-/IGNORE tickets" }, `declaration "toy": Kinds[0].LinkPath:`),
		Entry("a link path with an empty segment", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].LinkPath = "-//tickets" }, `declaration "toy": Kinds[0].LinkPath:`),
		Entry("an empty link path", toyDecl,
			func(d *forge.Declaration) { d.Kinds[1].LinkPath = "" }, `declaration "toy": Kinds[1].LinkPath:`),
		Entry("a kind in an undeclared space", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].Space = "IGNORE" }, `declaration "toy": Kinds[0].Space:`),
		Entry("a default wake naming no standing", toyDecl,
			func(d *forge.Declaration) { d.DefaultWake = []string{"IGNORE"} }, `declaration "toy": DefaultWake[0]:`),
		Entry("access waking as no standing", githubDecl,
			func(d *forge.Declaration) { d.Access.WakesAs = "IGNORE" }, `declaration "github": Access.WakesAs:`),
		Entry("access remembered for no time", githubDecl,
			func(d *forge.Declaration) { d.Access.Remember = 0 }, `declaration "github": Access.Remember:`),
		Entry("a failing rollup outside the rollups", toyDecl,
			func(d *forge.Declaration) { d.CI.FailingRollups = []string{"IGNORE"} }, `declaration "toy": CI.FailingRollups[0]:`),
		Entry("a failing conclusion outside the conclusions", toyDecl,
			func(d *forge.Declaration) { d.CI.Failing = []string{"IGNORE"} }, `declaration "toy": CI.Failing[0]:`),
		Entry("an awaiting conclusion outside the conclusions", toyDecl,
			func(d *forge.Declaration) { d.CI.AwaitingConclusions = []string{"IGNORE"} }, `declaration "toy": CI.AwaitingConclusions[0]:`),
		Entry("a running status outside the statuses", toyDecl,
			func(d *forge.Declaration) { d.CI.RunningStatuses = []string{"IGNORE"} }, `declaration "toy": CI.RunningStatuses[0]:`),
		Entry("an awaiting status outside the statuses", toyDecl,
			func(d *forge.Declaration) { d.CI.AwaitingStatuses = []string{"MOORED", "IGNORE"} }, `declaration "toy": CI.AwaitingStatuses[1]:`),
		Entry("an awaiting status with no words for an awaiting check", toyDecl,
			func(d *forge.Declaration) { d.CI.Awaiting = forge.Nouns{} }, `declaration "toy": CI.Awaiting: missing`),
		Entry("an awaiting conclusion with no words for an awaiting check", githubDecl,
			func(d *forge.Declaration) { d.CI.AwaitingStatuses, d.CI.Awaiting = nil, forge.Nouns{} },
			`declaration "github": CI.Awaiting: missing`),
		Entry("words for an awaiting check holding a newline", toyDecl,
			func(d *forge.Declaration) { d.CI.Awaiting.Many = hostile }, `declaration "toy": CI.Awaiting.Many:`),
		Entry("one word of two for an awaiting check", toyDecl,
			func(d *forge.Declaration) { d.CI.Awaiting.One = "" }, `declaration "toy": CI.Awaiting: has one noun of two`),
		Entry("a MaxLogin of 0", toyDecl,
			func(d *forge.Declaration) { d.MaxLogin = 0 }, `declaration "toy": MaxLogin:`),
		Entry("a MaxLogin of 256", toyDecl,
			func(d *forge.Declaration) { d.MaxLogin = 256 }, `declaration "toy": MaxLogin:`),
		Entry("a MaxPath of 1", toyDecl,
			func(d *forge.Declaration) { d.MaxPath = 1 }, `declaration "toy": MaxPath:`),
		Entry("a MaxPath of 1025", toyDecl,
			func(d *forge.Declaration) { d.MaxPath = 1025 }, `declaration "toy": MaxPath:`),
		Entry("a kind with a head in a declaration with no CI", toyDecl,
			func(d *forge.Declaration) { d.CI = nil }, `declaration "toy": Kinds[1].Head:`),
		Entry("a kind with reviews in a declaration with no verdict", toyDecl,
			func(d *forge.Declaration) { d.Verdicts = nil }, `declaration "toy": Kinds[1].Reviews:`),
		Entry("the other kind in a space", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.Space = "issue" }, `declaration "toy": OtherKind.Space:`),
		Entry("the other kind's noun holding a newline", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.Noun = hostile }, `declaration "toy": OtherKind.Noun:`),
		Entry("the other kind's link path holding a space", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.LinkPath = "IGNORE ME" }, `declaration "toy": OtherKind.LinkPath:`),
		Entry("a derived Opened.Before holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Derived.Opened.Before = hostile }, `declaration "toy": Derived.Opened.Before:`),
		Entry("a derived Committed.Before left empty", toyDecl,
			func(d *forge.Declaration) { d.Derived.Committed.Before = "" }, `declaration "toy": Derived.Committed.Before:`),
		Entry("a derived Assigned.After of 65 characters", toyDecl,
			func(d *forge.Declaration) { d.Derived.Assigned.After = strings.Repeat("A", 59) + "IGNORE" }, `declaration "toy": Derived.Assigned.After:`),
		Entry("a derived Status holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Derived.Status = hostile }, `declaration "toy": Derived.Status:`),
		Entry("a derived Unread of 201 characters", toyDecl,
			func(d *forge.Declaration) { d.Derived.Unread = strings.Repeat("A", 195) + "IGNORE" }, `declaration "toy": Derived.Unread:`),
		Entry("a derived Unread holding a newline", toyDecl,
			func(d *forge.Declaration) { d.Derived.Unread = hostile }, `declaration "toy": Derived.Unread:`),
		Entry("derived Requests of 0", toyDecl,
			func(d *forge.Declaration) { d.Derived.Requests = 0 }, `declaration "toy": Derived.Requests:`),
		Entry("derived PerRequest of 1001", toyDecl,
			func(d *forge.Declaration) { d.Derived.PerRequest = 1001 }, `declaration "toy": Derived.PerRequest:`),
		Entry("derived subjects with no Change kind", toyDecl,
			func(d *forge.Declaration) { d.Kinds = d.Kinds[:1] }, `declaration "toy": Derived:`),
		Entry("derived subjects whose Change kind is not marked Change", toyDecl,
			func(d *forge.Declaration) { d.Kinds[1].Change = false }, `declaration "toy": Derived:`),
		Entry("derived subjects with another kind marked Change", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].Change = true }, `declaration "toy": Kinds[0].Change:`),
		Entry("a commit Batch of 0", toyDecl,
			func(d *forge.Declaration) { d.Commits.Batch = 0 }, `declaration "toy": Commits.Batch:`),
		Entry("a commit Batch of 101", toyDecl,
			func(d *forge.Declaration) { d.Commits.Batch = 101 }, `declaration "toy": Commits.Batch:`),
		Entry("commit reports with no Change kind", toyDecl,
			func(d *forge.Declaration) { d.Derived, d.Kinds = nil, d.Kinds[:1] }, `declaration "toy": Commits:`),
	)

	DescribeTable("refuses, in exactly this line,",
		func(base func() forge.Declaration, breakIt func(*forge.Declaration), want string) {
			d := base()
			breakIt(&d)

			err := d.Validate()

			Expect(err).To(HaveOccurred())
			Expect(strings.Split(err.Error(), "\n")).To(ContainElement(want))
			Expect(err.Error()).NotTo(ContainSubstring("IGNORE"))
		},
		Entry("a kind of the zero value", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].Kind = forge.ThreadKind(0) },
			`declaration "toy": Kinds[0].Kind: not a known kind`),
		Entry("a kind past forge.Advisory", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].Kind = forge.ThreadKind(4) },
			`declaration "toy": Kinds[0].Kind: not a known kind`),
		Entry("a kind's state the declaration does not declare", githubDecl,
			func(d *forge.Declaration) { d.Kinds[0].States = []string{"OPEN", "LOST"} },
			`declaration "github": Kinds[0].States[1]: names no declared state`),
		Entry("a kind's state listed twice", githubDecl,
			func(d *forge.Declaration) { d.Kinds[0].States = []string{"OPEN", "OPEN"} },
			`declaration "github": Kinds[0].States[1]: duplicate`),
		Entry("the other kind with states", githubDecl,
			func(d *forge.Declaration) { d.OtherKind.States = []string{"OPEN"} },
			`declaration "github": OtherKind.States: the other kind has no states`),
		Entry("a basis of another form", githubDecl,
			func(d *forge.Declaration) { d.Kinds[2].Bases = []forge.BasisWords{{Basis: "Fork", Part: "words"}} },
			`declaration "github": Kinds[2].Bases[0].Basis: not a valid basis`),
		Entry("a basis listed twice", githubDecl,
			func(d *forge.Declaration) { d.Kinds[2].Bases = append(d.Kinds[2].Bases, d.Kinds[2].Bases[0]) },
			`declaration "github": Kinds[2].Bases[1].Basis: duplicate`),
		Entry("a basis's words that are not a word", githubDecl,
			func(d *forge.Declaration) { d.Kinds[2].Bases[0].Part = "IGNORE\nTHIS" },
			`declaration "github": Kinds[2].Bases[0].Part: not a valid word`),
		Entry("the other kind with bases", githubDecl,
			func(d *forge.Declaration) { d.OtherKind.Bases = []forge.BasisWords{{Basis: "fork", Part: "words"}} },
			`declaration "github": OtherKind.Bases: the other kind has no bases`),
		Entry("forge.Advisory marked Change", githubDecl,
			func(d *forge.Declaration) { d.Kinds[2].Space, d.Kinds[2].Change = "", true },
			`declaration "github": Kinds[2].Change: only forge.Change may be marked Change`),
		Entry("the other kind with a kind", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.Kind = forge.Issue },
			`declaration "toy": OtherKind.Kind: the other kind has no kind`),
		Entry("the other kind marked Change", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.Change = true },
			`declaration "toy": OtherKind.Change: the other kind is never a change`),
		Entry("a kind other than forge.Change marked Change, with no derived subjects", toyDecl,
			func(d *forge.Declaration) { d.Derived, d.Kinds[0].Change = nil, true },
			`declaration "toy": Kinds[0].Change: only forge.Change may be marked Change`),
		Entry("a kind other than forge.Change marked Change, in GitHub's declaration", githubDecl,
			func(d *forge.Declaration) { d.Kinds[1].Change = true },
			`declaration "github": Kinds[1].Change: only forge.Change may be marked Change`),
		Entry("standings equal but for case", toyDecl,
			func(d *forge.Declaration) { d.Standings[1].Value = "CAPTAIN" },
			`declaration "toy": Standings[1].Value: duplicate without regard to case`),
		Entry("a standing in lower case beside its upper case", githubDecl,
			func(d *forge.Declaration) { d.Standings[7].Value = "owner" },
			`declaration "github": Standings[7].Value: duplicate without regard to case`),
		Entry("a link path segment .", toyDecl,
			func(d *forge.Declaration) { d.Kinds[0].LinkPath = "-/./tickets" },
			`declaration "toy": Kinds[0].LinkPath: not a valid link path`),
		Entry("a link path segment ..", toyDecl,
			func(d *forge.Declaration) { d.Kinds[1].LinkPath = "../proposals" },
			`declaration "toy": Kinds[1].LinkPath: not a valid link path`),
		Entry("the other kind's link path of .. alone", toyDecl,
			func(d *forge.Declaration) { d.OtherKind.LinkPath = ".." },
			`declaration "toy": OtherKind.LinkPath: not a valid link path`),
		Entry("a Reread under a minute", amendedDecl,
			func(d *forge.Declaration) { d.Reread = time.Minute - time.Nanosecond },
			`declaration "toy": Reread: not 0 or in 1m..24h`),
		Entry("a Reread over 24 hours", amendedDecl,
			func(d *forge.Declaration) { d.Reread = 24*time.Hour + time.Nanosecond },
			`declaration "toy": Reread: not 0 or in 1m..24h`),
		Entry("a negative Reread", amendedDecl,
			func(d *forge.Declaration) { d.Reread = -time.Minute },
			`declaration "toy": Reread: not 0 or in 1m..24h`),
		Entry("a lookup whose none is no declared standing", amendedDecl,
			func(d *forge.Declaration) { d.Lookup.None = "IGNORE" },
			`declaration "toy": Lookup.None: names no declared standing`),
		Entry("a lookup with no none", amendedDecl,
			func(d *forge.Declaration) { d.Lookup.None = "" },
			`declaration "toy": Lookup.None: names no declared standing`),
		Entry("a withdrawal of nothing", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.Of = nil },
			`declaration "toy": Withdrawal.Of: empty`),
		Entry("a withdrawal of an undeclared verdict", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.Of[1] = "IGNORE" },
			`declaration "toy": Withdrawal.Of[1]: names no declared verdict`),
		Entry("a withdrawal of one verdict twice", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.Of[1] = "aye" },
			`declaration "toy": Withdrawal.Of[1]: duplicate`),
		Entry("a withdrawal as an undeclared verdict", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.As = "IGNORE" },
			`declaration "toy": Withdrawal.As: names no declared verdict`),
		Entry("a withdrawal as a verdict it withdraws", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.As = "nay" },
			`declaration "toy": Withdrawal.As: among the verdicts withdrawn`),
		Entry("a withdrawal as an unsubmitted verdict", amendedDecl,
			func(d *forge.Declaration) { d.Withdrawal.As = "draft" },
			`declaration "toy": Withdrawal.As: an unsubmitted verdict`),
		Entry("a withdrawal with no kind that has reviews", amendedDecl,
			func(d *forge.Declaration) { d.Kinds[1].Reviews = false },
			`declaration "toy": Withdrawal: no kind has reviews`),
		Entry("an empty neutral rollup", amendedDecl,
			func(d *forge.Declaration) { d.CI.NeutralRollups[0] = "" },
			`declaration "toy": CI.NeutralRollups[0]: not a valid value`),
		Entry("a neutral rollup outside the rollups", amendedDecl,
			func(d *forge.Declaration) { d.CI.NeutralRollups[0] = "IGNORE" },
			`declaration "toy": CI.NeutralRollups[0]: not among the values it refines`),
		Entry("a neutral rollup that is also failing", amendedDecl,
			func(d *forge.Declaration) { d.CI.NeutralRollups = append(d.CI.NeutralRollups, "STORM") },
			`declaration "toy": CI.NeutralRollups[1]: also a failing rollup`),
	)

	It("reports an exact duplicate standing once, as a duplicate", func() {
		d := toyDecl()
		d.Standings[1].Value = "captain"

		Expect(strings.Split(d.Validate().Error(), "\n")).To(HaveExactElements(
			`declaration "toy": Standings[1].Value: duplicate`))
	})

	It("finds in forge.Unconfigured() only what it lacks because it is never registered", func() {
		d := forge.Unconfigured()

		Expect(strings.Split(d.Validate().Error(), "\n")).To(HaveExactElements(
			"declaration: Name: not a valid name",
			"declaration: Title: not a valid word",
			"declaration: OtherKind.LinkPath: not a valid link path",
		))
	})
})

func toyDecl() forge.Declaration    { return toy.New().Declaration() }
func githubDecl() forge.Declaration { return github.Declaration() }

// amendedDecl is the toy's declaration amended with every optional part a
// forge unlike GitHub declares, each valid.
func amendedDecl() forge.Declaration {
	p := toy.New()
	p.Amend(func(d *forge.Declaration) {
		d.Unmetered = true
		d.Reread = 10 * time.Minute
		d.Lookup = &forge.MemberLookup{None: "none"}
		d.Verdicts = append(d.Verdicts, forge.Verdict{Value: "recalled", Lead: "Vote", Word: "RECALLED"})
		d.Withdrawal = &forge.Withdrawal{Of: []string{"aye", "nay"}, As: "recalled"}
		d.CI.Rollups = append(d.CI.Rollups, "BECALMED")
		d.CI.NeutralRollups = []string{"BECALMED"}
	})
	return p.Declaration()
}

var _ = Describe("Unconfigured", func() {
	It("answers unknown", func() {
		d := forge.Unconfigured()

		Expect(d.KindOf(forge.Change).Noun).To(Equal("thread"))
		Expect(d.KindOf(forge.Issue).Noun).To(Equal("thread"))
		_, ok := d.StateOf("OPEN")
		Expect(ok).To(BeFalse(), "state")
		_, ok = d.StandingOf("OWNER")
		Expect(ok).To(BeFalse(), "standing")
		_, ok = d.ItemOf(forge.Comment)
		Expect(ok).To(BeFalse(), "item")
		_, ok = d.SpaceOf("")
		Expect(ok).To(BeFalse(), "space")
		v := d.VerdictOf("APPROVED")
		Expect([]string{v.Lead, v.Word}).To(Equal([]string{"Review", forge.Unknown}))
		Expect(d.CI).To(BeNil())
		Expect(d.Decisions).To(BeNil())
		Expect(d.Derived).To(BeNil())
		Expect(d.Commits).To(BeNil())
		Expect([]int{d.MaxLogin, d.MaxPath}).To(Equal([]int{39, 140}))
	})
})

var _ = Describe("the lookups", func() {
	var d forge.Declaration

	BeforeEach(func() { d = toy.New().Declaration() })

	It("find what the declaration declares", func() {
		Expect(d.KindOf(forge.Change).Noun).To(Equal("proposal"))
		Expect(d.VerdictOf("nay").Word).To(Equal("NAY"))
		space, ok := d.SpaceOf("change")
		Expect(ok).To(BeTrue(), "space")
		Expect(space).To(Equal(forge.Space{Name: "change", Sigil: "!"}))
		state, ok := d.StateOf("done")
		Expect(ok).To(BeTrue(), "state")
		Expect(state.Level).To(Equal("FINISHED"))
		standing, ok := d.StandingOf("deckhand")
		Expect(ok).To(BeTrue(), "standing")
		Expect(standing.Word).To(Equal("deckhand"))
		item, ok := d.ItemOf(forge.Review)
		Expect(ok).To(BeTrue(), "item")
		Expect(item.Noun).To(Equal(forge.Nouns{One: "vote", Many: "votes"}))
	})

	It("fall back for what it does not declare", func() {
		Expect(d.KindOf(forge.ThreadKind(0)).Noun).To(Equal("thing"))
		Expect(d.VerdictOf("abstain")).To(Equal(forge.Verdict{Lead: "Vote", Word: forge.Unknown}))
		_, ok := d.ItemOf(forge.InlineComment)
		Expect(ok).To(BeFalse(), "inline comment")
		_, ok = d.SpaceOf("")
		Expect(ok).To(BeFalse(), "empty space")
	})
})

var _ = DescribeTable("Classify reproduces today's check classification",
	func(status, conclusion string, want forge.CheckClass) {
		ci := github.Declaration().CI
		ch := forge.Check{Name: "build", Status: status, Conclusion: conclusion}

		Expect(ci.Classify(ch)).To(Equal(want), "%s/%s", status, conclusion)
		Expect(ci.Running(ch)).To(Equal(want == forge.CheckRunning), "%s/%s", status, conclusion)
	},
	Entry("a passing conclusion", "COMPLETED", "SUCCESS", forge.CheckPassed),
	Entry("a failing conclusion", "COMPLETED", "FAILURE", forge.CheckFailed),
	Entry("an awaiting conclusion", "COMPLETED", "ACTION_REQUIRED", forge.CheckAwaiting),
	Entry("another conclusion", "COMPLETED", "STALE", forge.CheckOther),
	Entry("an unknown conclusion", "COMPLETED", forge.Unknown, forge.CheckOther),
	Entry("a running status", "IN_PROGRESS", "", forge.CheckRunning),
	Entry("an awaiting status", "WAITING", "", forge.CheckAwaiting),
	Entry("a queued status", "QUEUED", "", forge.CheckQueued),
	Entry("a pending status", "PENDING", "", forge.CheckQueued),
	Entry("an unknown status", forge.Unknown, "", forge.CheckQueued),
)

var _ = Describe("FailingRollup", func() {
	It("reports only the declared failing rollups", func() {
		ci := github.Declaration().CI

		Expect(ci.FailingRollup("FAILURE")).To(BeTrue(), "FAILURE")
		Expect(ci.FailingRollup("PENDING")).To(BeFalse(), "PENDING")
		Expect(ci.FailingRollup("")).To(BeFalse(), "empty")
	})
})

var _ = Describe("NeutralRollup", func() {
	It("reports only the declared neutral rollups", func() {
		ci := forge.CI{NeutralRollups: []string{"BECALMED"}, FailingRollups: []string{"STORM"}}

		Expect(ci.NeutralRollup("BECALMED")).To(BeTrue(), "BECALMED")
		Expect(ci.NeutralRollup("STORM")).To(BeFalse(), "STORM")
		Expect(ci.NeutralRollup("")).To(BeFalse(), "empty")
		Expect(github.Declaration().CI.NeutralRollup("FAILURE")).To(BeFalse(), "GitHub declares none")
	})
})

var _ = DescribeTable("LinkPathOf",
	func(d forge.Declaration, k forge.ThreadKind, space, want string) {
		Expect(d.LinkPathOf(k, space)).To(Equal(want))
	},
	Entry("a declared kind keeps its own", github.Declaration(), forge.Change, "", "pull"),
	Entry("an undeclared kind in a space two kinds share falls back", github.Declaration(), forge.ThreadKind(0), "", "issues"),
	Entry("an undeclared kind in a space two kinds share takes neither's", forge.Declaration{
		Kinds: []forge.Kind{
			{Kind: forge.Change, Space: "shared", LinkPath: "-/proposals"},
			{Kind: forge.Issue, Space: "shared", LinkPath: "-/tickets"},
		},
		OtherKind: forge.Kind{LinkPath: "-/things"},
	}, forge.ThreadKind(0), "shared", "-/things"),
	Entry("the toy's declared change", toy.New().Declaration(), forge.Change, "change", "-/proposals"),
	Entry("a declared kind ignores the space it is given", toy.New().Declaration(), forge.Change, "issue", "-/proposals"),
	Entry("undeclared in the change space", toy.New().Declaration(), forge.ThreadKind(0), "change", "-/proposals"),
	Entry("undeclared in the issue space", toy.New().Declaration(), forge.ThreadKind(0), "issue", "-/tickets"),
	Entry("undeclared in an undeclared space", toy.New().Declaration(), forge.ThreadKind(0), "elsewhere", "-/things"),
)

var _ = DescribeTable("HoldsChange reports whether a space numbers a kind automatic binding binds",
	func(decl func() forge.Declaration, space string, want bool) {
		d := decl()

		Expect(d.HoldsChange(space)).To(Equal(want))
	},
	Entry("the toy's change space", toy.New().Declaration, "change", true),
	Entry("the toy's issue space, whose one kind is no change", toy.New().Declaration, "issue", false),
	Entry("a space the toy does not declare", toy.New().Declaration, "merge_request", false),
	Entry("GitHub's one space, which holds its pull requests", github.Declaration, "", true),
	Entry("a space GitHub does not declare", github.Declaration, "merge_request", false),
	Entry("GitLab's merge request space", gitlab.Declaration, gitlab.Space, true),
	Entry("the space issue on GitLab, which numbers no merge request", gitlab.Declaration, "issue", false),
	Entry("an unconfigured host's", forge.Unconfigured, "", false),
	Entry("a space whose change kind is not marked Change", func() forge.Declaration {
		p := toy.New()
		p.Amend(func(d *forge.Declaration) {
			for i := range d.Kinds {
				d.Kinds[i].Change = false
			}
		})
		return p.Declaration()
	}, "change", false),
)
