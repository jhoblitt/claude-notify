package github_test

import (
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

// Each expected value below is a literal copy of the v0.6.0 table the
// declaration replaces, cited at faa6284.
var _ = Describe("the declaration", func() {
	var d forge.Declaration

	BeforeEach(func() { d = github.Declaration() })

	It("is today's vocabulary", func() {
		Expect([]string{d.Name, d.Title}).To(Equal([]string{"github", "GitHub"}))
		// The advisory space shares the numbered space's sigil.
		Expect(d.Spaces).To(Equal([]forge.Space{{Name: "", Sigil: "#"}, {Name: "advisory", Sigil: "#", Named: true}}))

		// internal/digest/build.go:231-237; internal/digest/facts.go:330.
		Expect(d.Kinds).To(Equal([]forge.Kind{
			{
				Kind: forge.Change, Noun: "pull request", LinkPath: "pull", Head: true, Reviews: true, Change: true,
				States: []string{"OPEN", "CLOSED", "MERGED"},
			},
			{Kind: forge.Issue, Noun: "issue", LinkPath: "issues", States: []string{"OPEN", "CLOSED"}},
			{
				Kind: forge.Advisory, Space: "advisory", Noun: "security advisory", LinkPath: "security/advisories",
				States: []string{"TRIAGE", "DRAFT", "PUBLISHED", "CLOSED", "WITHDRAWN"}, DecidedAsOwn: true,
				Bases: []forge.BasisWords{{Basis: "fork", Part: "its private fork held a pull request this session subscribed to"}},
			},
		}))
		Expect(d.OtherKind).To(Equal(forge.Kind{Noun: "thread", LinkPath: "issues", Reviews: true}))

		// internal/digest/facts.go:269, 325.
		Expect(d.States).To(Equal([]forge.State{
			{Value: "OPEN", Level: "OPEN", Change: "Reopened", Event: forge.Reopened, Open: true},
			{Value: "CLOSED", Level: "CLOSED", Change: "Closed", Event: forge.Closed},
			{Value: "MERGED", Level: "MERGED", Change: "Merged", Event: forge.Merged},
			{Value: "TRIAGE", Level: "TRIAGE", Change: "Returned to triage", Open: true},
			{Value: "DRAFT", Level: "DRAFT", Change: "Moved to draft", Open: true},
			{Value: "PUBLISHED", Level: "PUBLISHED", Change: "Published"},
			{Value: "WITHDRAWN", Level: "WITHDRAWN", Change: "Withdrawn"},
		}))

		// internal/forge/types.go:58-60; internal/digest/facts.go:46-52, 82, 115-123.
		maintainer := forge.Nouns{One: "a maintainer of the repository", Many: "maintainers of the repository"}
		firstTimer := forge.Nouns{One: "a first-time contributor", Many: "first-time contributors"}
		Expect(d.Standings).To(Equal([]forge.Standing{
			{Value: "OWNER", Word: "owner", Description: maintainer, Named: true},
			{Value: "MEMBER", Word: "member", Description: maintainer, Named: true},
			{Value: "COLLABORATOR", Word: "collaborator", Description: maintainer, Named: true},
			{Value: "CONTRIBUTOR", Description: forge.Nouns{One: "a contributor", Many: "contributors"}},
			{Value: "FIRST_TIME_CONTRIBUTOR", Description: firstTimer},
			{Value: "FIRST_TIMER", Description: firstTimer},
			{Value: "MANNEQUIN"},
			{Value: "NONE"},
			{
				Value:       "ADVISORY_COLLABORATOR",
				Description: forge.Nouns{One: "a collaborator on the advisory", Many: "collaborators on the advisory"},
				Named:       true, Wakes: true,
			},
		}))

		// internal/policy/associations.go:28-30.
		Expect(d.DefaultWake).To(Equal([]string{"OWNER", "MEMBER", "COLLABORATOR"}))
		// internal/policy/classify.go:16, 67-69; internal/digest/facts.go:116.
		Expect(d.Access).To(Equal(&forge.Access{WakesAs: "COLLABORATOR", Remember: 90 * 24 * time.Hour, Description: maintainer}))

		// internal/digest/facts.go:351-362; internal/forge/content.go:70;
		// internal/differ/diff.go:216-220; internal/policy/classify.go:242-248.
		Expect(d.Verdicts).To(Equal([]forge.Verdict{
			{Value: "PENDING", Lead: "Review", Word: "PENDING", Unsubmitted: true},
			{Value: "COMMENTED", Lead: "Review", Word: "COMMENTED"},
			{Value: "APPROVED", Lead: "Review", Word: "APPROVED"},
			{Value: "CHANGES_REQUESTED", Lead: "Review", Word: "CHANGES_REQUESTED"},
			{Value: "DISMISSED", Lead: "Review", Word: "DISMISSED", Imposed: true},
		}))
		Expect(d.OtherVerdict).To(Equal(forge.Verdict{Lead: "Review", Word: "UNKNOWN"}))

		// internal/digest/facts.go:517-522.
		Expect(d.Decisions).To(Equal(&forge.Decisions{Values: []string{"APPROVED", "CHANGES_REQUESTED", "REVIEW_REQUIRED"}, None: "none"}))

		// internal/forge/detect.go:45; internal/forge/checks.go:27-41;
		// internal/differ/ci.go:14-21, 26-28, 63-70, 87.
		Expect(d.CI).To(Equal(&forge.CI{
			Rollups:        []string{"", "SUCCESS", "FAILURE", "PENDING", "ERROR", "EXPECTED"},
			FailingRollups: []string{"FAILURE", "ERROR"},
			Statuses:       []string{"REQUESTED", "QUEUED", "IN_PROGRESS", "COMPLETED", "WAITING", "PENDING"},
			Conclusions: []string{
				"", "ACTION_REQUIRED", "TIMED_OUT", "CANCELLED", "FAILURE", "SUCCESS", //nolint:misspell // GitHub's spelling
				"NEUTRAL", "SKIPPED", "STARTUP_FAILURE", "STALE", "ERROR",
			},
			Passing:             []string{"SUCCESS", "NEUTRAL", "SKIPPED"},
			Failing:             []string{"FAILURE", "TIMED_OUT", "CANCELLED", "STARTUP_FAILURE", "ERROR"}, //nolint:misspell // GitHub's spelling
			AwaitingConclusions: []string{"ACTION_REQUIRED"},
			RunningStatuses:     []string{"IN_PROGRESS"},
			AwaitingStatuses:    []string{"WAITING"},
			// The digest's words before a provider declared them.
			Awaiting: forge.Nouns{One: "check awaiting approval", Many: "checks awaiting approval"},
		}))

		// internal/digest/facts.go:538-548; internal/differ/diff.go:254-262.
		Expect(d.Items).To(Equal([]forge.ItemWords{
			{Kind: forge.Comment, Noun: forge.Nouns{One: "comment", Many: "comments"}},
			{Kind: forge.Review, Noun: forge.Nouns{One: "review", Many: "reviews"}},
			{Kind: forge.InlineComment, Noun: forge.Nouns{One: "inline review comment", Many: "inline review comments"}, LateSubmitted: true},
		}))

		// internal/digest/build.go:40-46.
		Expect([]int{d.MaxLogin, d.MaxPath}).To(Equal([]int{39, 140}))

		// internal/digest/build.go:206-217; internal/cli/status.go:229;
		// internal/daemon/backport.go:175-176; internal/forge/backport.go:25-30.
		Expect(d.Derived).To(Equal(&forge.DerivedWords{
			Opened:    forge.Phrase{Before: "backport of your pull request"},
			Committed: forge.Phrase{Before: "backport of pull request", After: "which you committed to"},
			Assigned:  forge.Phrase{Before: "backport of pull request", After: "assigned to you"},
			Status:    "backport of",
			Unread: "a round makes at most 5 backport search requests of up to 100 pull requests each; " +
				"open Mergify pull requests beyond what a round reads may not be found",
			Requests:   5,
			PerRequest: 100,
		}))

		// internal/forge/commits.go:13-16.
		Expect(d.Commits).To(Equal(&forge.CommitReports{Batch: 20}))
	})

	It("declares none of the parts a forge unlike GitHub needs", func() {
		Expect(d.Unmetered).To(BeFalse(), "Unmetered")
		Expect(d.Reread).To(BeZero(), "Reread")
		Expect(d.Lookup).To(BeNil(), "Lookup")
		Expect(d.Withdrawal).To(BeNil(), "Withdrawal")
		Expect(d.CI.NeutralRollups).To(BeNil(), "CI.NeutralRollups")
	})

	It("renders v0.6.0's three backport headers from the derived phrases", func() {
		sigil := d.Spaces[0].Sigil
		render := func(p forge.Phrase, n int) string {
			s := p.Before + " " + sigil + strconv.Itoa(n)
			if p.After != "" {
				s += ", " + p.After
			}
			return s
		}

		// internal/digest/build.go:212, 214, 216.
		Expect(render(d.Derived.Opened, 18903)).To(Equal("backport of your pull request #18903"))
		Expect(render(d.Derived.Committed, 18903)).To(Equal("backport of pull request #18903, which you committed to"))
		Expect(render(d.Derived.Assigned, 18903)).To(Equal("backport of pull request #18903, assigned to you"))
		// internal/cli/status.go:229.
		Expect(d.Derived.Status + " " + sigil + "18903").To(Equal("backport of #18903"))
	})

	It("gives the private fork's header words without you, which a digest means as the account", func() {
		for _, b := range d.Kinds[2].Bases {
			Expect(b.Part).NotTo(MatchRegexp(`(?i)\byour?\b`))
		}
	})

	It("validates", func() {
		Expect(d.Validate()).To(Succeed())
	})

	It("is a fresh copy on every call", func() {
		d.Kinds[0].Noun = "changed"
		d.CI.Passing[0] = "changed"
		d.Kinds[2].Bases[0].Part = "changed"

		again := github.Declaration()
		Expect(again.Kinds[0].Noun).To(Equal("pull request"))
		Expect(again.CI.Passing[0]).To(Equal("SUCCESS"))
		Expect(again.Kinds[2].Bases[0].Part).To(Equal("its private fork held a pull request this session subscribed to"))
	})
})
