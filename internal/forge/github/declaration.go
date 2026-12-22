package github

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// DefaultHost is GitHub's host, the one the short form OWNER/REPO#N names.
const DefaultHost = "github.com"

// Declaration returns GitHub's vocabulary and words, a fresh copy on every
// call.
func Declaration() forge.Declaration {
	maintainer := forge.Nouns{One: "a maintainer of the repository", Many: "maintainers of the repository"}
	firstTimer := forge.Nouns{One: "a first-time contributor", Many: "first-time contributors"}
	return forge.Declaration{
		Name:   "github",
		Title:  "GitHub",
		Spaces: []forge.Space{{Name: "", Sigil: "#"}, {Name: AdvisorySpace, Sigil: "#", Named: true}},
		Kinds: []forge.Kind{
			{
				Kind: forge.Change, Noun: "pull request", LinkPath: "pull", Head: true, Reviews: true, Change: true,
				States: slices.Clone(pullRequestStates),
			},
			{Kind: forge.Issue, Noun: "issue", LinkPath: "issues", States: slices.Clone(issueStates)},
			{
				Kind: forge.Advisory, Space: AdvisorySpace, Noun: "security advisory", LinkPath: "security/advisories",
				States:       []string{"TRIAGE", "DRAFT", "PUBLISHED", "CLOSED", "WITHDRAWN"},
				DecidedAsOwn: true,
				Bases:        []forge.BasisWords{{Basis: "fork", Part: "its private fork held a pull request this session subscribed to"}},
			},
		},
		OtherKind: forge.Kind{Noun: "thread", LinkPath: "issues", Reviews: true},
		States: []forge.State{
			{Value: "OPEN", Level: "OPEN", Change: "Reopened", Event: forge.Reopened, Open: true},
			{Value: "CLOSED", Level: "CLOSED", Change: "Closed", Event: forge.Closed},
			{Value: "MERGED", Level: "MERGED", Change: "Merged", Event: forge.Merged},
			{Value: "TRIAGE", Level: "TRIAGE", Change: "Returned to triage", Open: true},
			{Value: "DRAFT", Level: "DRAFT", Change: "Moved to draft", Open: true},
			{Value: "PUBLISHED", Level: "PUBLISHED", Change: "Published"},
			{Value: "WITHDRAWN", Level: "WITHDRAWN", Change: "Withdrawn"},
		},
		Standings: []forge.Standing{
			{Value: "OWNER", Word: "owner", Description: maintainer, Named: true},
			{Value: "MEMBER", Word: "member", Description: maintainer, Named: true},
			{Value: "COLLABORATOR", Word: "collaborator", Description: maintainer, Named: true},
			{Value: "CONTRIBUTOR", Description: forge.Nouns{One: "a contributor", Many: "contributors"}},
			{Value: "FIRST_TIME_CONTRIBUTOR", Description: firstTimer},
			{Value: "FIRST_TIMER", Description: firstTimer},
			{Value: "MANNEQUIN"},
			{Value: "NONE"},
			{
				Value:       AdvisoryCollaborator,
				Description: forge.Nouns{One: "a collaborator on the advisory", Many: "collaborators on the advisory"},
				Named:       true, Wakes: true,
			},
		},
		DefaultWake: []string{"OWNER", "MEMBER", "COLLABORATOR"},
		Access:      &forge.Access{WakesAs: "COLLABORATOR", Remember: 90 * 24 * time.Hour, Description: maintainer},
		Verdicts: []forge.Verdict{
			{Value: "PENDING", Lead: "Review", Word: "PENDING", Unsubmitted: true},
			{Value: "COMMENTED", Lead: "Review", Word: "COMMENTED"},
			{Value: "APPROVED", Lead: "Review", Word: "APPROVED"},
			{Value: "CHANGES_REQUESTED", Lead: "Review", Word: "CHANGES_REQUESTED"},
			{Value: "DISMISSED", Lead: "Review", Word: "DISMISSED", Imposed: true},
		},
		OtherVerdict: forge.Verdict{Lead: "Review", Word: forge.Unknown},
		Decisions:    &forge.Decisions{Values: []string{"APPROVED", "CHANGES_REQUESTED", "REVIEW_REQUIRED"}, None: "none"},
		CI: &forge.CI{
			Rollups:        slices.Clone(rollupStates),
			FailingRollups: []string{"FAILURE", "ERROR"},
			Statuses:       slices.Clone(checkStatuses),
			// A commit status's ERROR state becomes a conclusion no check
			// run has.
			Conclusions:         append(slices.Clone(checkConclusions), "ERROR"),
			Passing:             []string{"SUCCESS", "NEUTRAL", "SKIPPED"},
			Failing:             []string{"FAILURE", "TIMED_OUT", "CANCELLED", "STARTUP_FAILURE", "ERROR"}, //nolint:misspell // GitHub's spelling
			AwaitingConclusions: []string{"ACTION_REQUIRED"},
			RunningStatuses:     []string{"IN_PROGRESS"},
			AwaitingStatuses:    []string{"WAITING"},
			Awaiting:            forge.Nouns{One: "check awaiting approval", Many: "checks awaiting approval"},
		},
		Items: []forge.ItemWords{
			{Kind: forge.Comment, Noun: forge.Nouns{One: "comment", Many: "comments"}},
			{Kind: forge.Review, Noun: forge.Nouns{One: "review", Many: "reviews"}},
			{Kind: forge.InlineComment, Noun: forge.Nouns{One: "inline review comment", Many: "inline review comments"}, LateSubmitted: true},
		},
		MaxLogin: 39,
		MaxPath:  140,
		Derived: &forge.DerivedWords{
			Opened:    forge.Phrase{Before: "backport of your pull request"},
			Committed: forge.Phrase{Before: "backport of pull request", After: "which you committed to"},
			Assigned:  forge.Phrase{Before: "backport of pull request", After: "assigned to you"},
			Status:    "backport of",
			Unread: "a round makes at most 5 backport search requests of up to 100 pull requests each; " +
				"open Mergify pull requests beyond what a round reads may not be found",
			Requests:   MaxBackportRequests,
			PerRequest: BackportPageSize,
		},
		Commits: &forge.CommitReports{Batch: CommitBatchSize},
	}
}
