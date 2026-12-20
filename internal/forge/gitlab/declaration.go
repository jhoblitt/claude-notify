package gitlab

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Space is the number space of merge requests, written with "!".
const Space = "merge_request"

// IssueSpace is the number space of issues, written with "#".
const IssueSpace = "issue"

// statuses are GitLab's pipeline and job statuses, the 13 values of
// PipelineStatusEnum and CiJobStatus alike.
var statuses = []string{
	"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK", "PENDING", "RUNNING",
	"FAILED", "SUCCESS", "CANCELING", "CANCELED", "SKIPPED", "MANUAL", "SCHEDULED",
}

// Declaration returns GitLab's vocabulary and words, a fresh copy on every
// call.
func Declaration() forge.Declaration {
	member := forge.Nouns{One: "a member of the project", Many: "members of the project"}
	return forge.Declaration{
		Name:   "gitlab",
		Title:  "GitLab",
		Spaces: []forge.Space{{Name: Space, Sigil: "!"}, {Name: IssueSpace, Sigil: "#"}},
		Kinds: []forge.Kind{
			{
				Kind: forge.Change, Space: Space, Noun: "merge request", LinkPath: "-/merge_requests",
				Head: true, Reviews: true, Change: true,
			},
			{Kind: forge.Issue, Space: IssueSpace, Noun: "issue", LinkPath: "-/issues"},
		},
		OtherKind: forge.Kind{Noun: "thread", LinkPath: "-/merge_requests"},
		States: []forge.State{
			{Value: "opened", Level: "OPEN", Change: "Reopened", Event: forge.Reopened, Open: true},
			{Value: "closed", Level: "CLOSED", Change: "Closed", Event: forge.Closed},
			{Value: "merged", Level: "MERGED", Change: "Merged", Event: forge.Merged},
		},
		Standings: []forge.Standing{
			{Value: "OWNER", Word: "owner", Description: member, Named: true},
			{Value: "MAINTAINER", Word: "maintainer", Description: member, Named: true},
			{Value: "DEVELOPER", Word: "developer", Description: member, Named: true},
			{Value: "REPORTER", Word: "reporter", Description: member},
			// Planner arrived in GitLab 17.7.
			{Value: "PLANNER", Word: "planner", Description: member},
			{Value: "GUEST", Word: "guest", Description: member},
			{Value: "NONE"},
		},
		DefaultWake: []string{"OWNER", "MAINTAINER", "DEVELOPER"},
		Verdicts: []forge.Verdict{
			{Value: "approved", Lead: "Approved"},
			{Value: "withdrawn", Lead: "Approval withdrawn"},
		},
		OtherVerdict: forge.Verdict{Lead: "Review", Word: forge.Unknown},
		Withdrawal:   &forge.Withdrawal{Of: []string{"approved"}, As: "withdrawn"},
		CI: &forge.CI{
			Rollups:        append([]string{""}, statuses...),
			FailingRollups: []string{"FAILED"},
			Statuses:       slices.Clone(statuses),
			Conclusions:    []string{"SUCCESS", "FAILED", "ALLOWED_FAILURE", "CANCELED", "SKIPPED", "OPTIONAL"},
			Passing:        []string{"SUCCESS", "ALLOWED_FAILURE", "SKIPPED", "OPTIONAL"},
			Failing:        []string{"FAILED"},
			RunningStatuses: []string{
				"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK", "PENDING", "RUNNING", "SCHEDULED", "CANCELING",
			},
			// A blocking manual job; an optional one is SKIPPED, OPTIONAL.
			AwaitingStatuses: []string{"MANUAL"},
			Awaiting:         forge.Nouns{One: "manual job waiting to be started", Many: "manual jobs waiting to be started"},
			NeutralRollups:   []string{"CANCELED", "SKIPPED"},
		},
		Items: []forge.ItemWords{
			{Kind: forge.Comment, Noun: forge.Nouns{One: "comment", Many: "comments"}},
			{Kind: forge.InlineComment, Noun: forge.Nouns{One: "inline comment", Many: "inline comments"}},
			{Kind: forge.Review, Noun: forge.Nouns{One: "approval", Many: "approvals"}},
		},
		MaxLogin:  255,
		MaxPath:   1024,
		Unmetered: true,
		Reread:    10 * time.Minute,
		Lookup:    &forge.MemberLookup{None: "NONE"},
	}
}
