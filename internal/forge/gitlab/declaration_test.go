package gitlab_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// Each expected value below is written out, not derived from the code.
var _ = Describe("the declaration", func() {
	var d forge.Declaration

	BeforeEach(func() { d = gitlab.Declaration() })

	It("passes validation", func() {
		Expect(d.Validate()).To(Succeed())
	})

	It("is GitLab's vocabulary and words", func() {
		Expect([]string{d.Name, d.Title}).To(Equal([]string{"gitlab", "GitLab"}))
		Expect(d.Spaces).To(Equal([]forge.Space{{Name: "merge_request", Sigil: "!"}, {Name: "issue", Sigil: "#"}}))
		Expect(gitlab.Space).To(Equal("merge_request"))
		Expect(gitlab.IssueSpace).To(Equal("issue"))

		Expect(d.Kinds).To(Equal([]forge.Kind{
			{
				Kind: forge.Change, Space: "merge_request", Noun: "merge request", LinkPath: "-/merge_requests",
				Head: true, Reviews: true, Change: true,
			},
			{Kind: forge.Issue, Space: "issue", Noun: "issue", LinkPath: "-/issues"},
		}))
		Expect(d.OtherKind).To(Equal(forge.Kind{Noun: "thread", LinkPath: "-/merge_requests"}))

		Expect(d.States).To(Equal([]forge.State{
			{Value: "opened", Level: "OPEN", Change: "Reopened", Event: forge.Reopened, Open: true},
			{Value: "closed", Level: "CLOSED", Change: "Closed", Event: forge.Closed},
			{Value: "merged", Level: "MERGED", Change: "Merged", Event: forge.Merged},
		}))

		member := forge.Nouns{One: "a member of the project", Many: "members of the project"}
		Expect(d.Standings).To(Equal([]forge.Standing{
			{Value: "OWNER", Word: "owner", Description: member, Named: true},
			{Value: "MAINTAINER", Word: "maintainer", Description: member, Named: true},
			{Value: "DEVELOPER", Word: "developer", Description: member, Named: true},
			{Value: "REPORTER", Word: "reporter", Description: member},
			{Value: "PLANNER", Word: "planner", Description: member},
			{Value: "GUEST", Word: "guest", Description: member},
			{Value: "NONE"},
		}))
		Expect(d.DefaultWake).To(Equal([]string{"OWNER", "MAINTAINER", "DEVELOPER"}))
		Expect(d.Access).To(BeNil())

		Expect(d.Verdicts).To(Equal([]forge.Verdict{
			{Value: "approved", Lead: "Approved"},
			{Value: "withdrawn", Lead: "Approval withdrawn"},
		}))
		Expect(d.OtherVerdict).To(Equal(forge.Verdict{Lead: "Review", Word: "UNKNOWN"}))
		Expect(d.Withdrawal).To(Equal(&forge.Withdrawal{Of: []string{"approved"}, As: "withdrawn"}))
		Expect(d.Decisions).To(BeNil())

		Expect(d.Items).To(Equal([]forge.ItemWords{
			{Kind: forge.Comment, Noun: forge.Nouns{One: "comment", Many: "comments"}},
			{Kind: forge.InlineComment, Noun: forge.Nouns{One: "inline comment", Many: "inline comments"}},
			{Kind: forge.Review, Noun: forge.Nouns{One: "approval", Many: "approvals"}},
		}))

		Expect(d.Unmetered).To(BeTrue())
		Expect(d.Reread).To(Equal(10 * time.Minute))
		Expect(d.Lookup).To(Equal(&forge.MemberLookup{None: "NONE"}))
		Expect([]int{d.MaxLogin, d.MaxPath}).To(Equal([]int{255, 1024}))
		Expect(d.Derived).To(BeNil())
		Expect(d.Commits).To(BeNil())
	})

	It("classifies CI from the head pipeline's jobs", func() {
		statuses := []string{
			"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK", "PENDING", "RUNNING",
			"FAILED", "SUCCESS", "CANCELING", "CANCELED", "SKIPPED", "MANUAL", "SCHEDULED",
		}
		Expect(d.CI).To(Equal(&forge.CI{
			Rollups:          append([]string{""}, statuses...),
			FailingRollups:   []string{"FAILED"},
			Statuses:         statuses,
			Conclusions:      []string{"SUCCESS", "FAILED", "ALLOWED_FAILURE", "CANCELED", "SKIPPED", "OPTIONAL"},
			Passing:          []string{"SUCCESS", "ALLOWED_FAILURE", "SKIPPED", "OPTIONAL"},
			Failing:          []string{"FAILED"},
			RunningStatuses:  []string{"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK", "PENDING", "RUNNING", "SCHEDULED", "CANCELING"},
			AwaitingStatuses: []string{"MANUAL"},
			Awaiting:         forge.Nouns{One: "manual job waiting to be started", Many: "manual jobs waiting to be started"},
			NeutralRollups:   []string{"CANCELED", "SKIPPED"},
		}))
	})

	DescribeTable("places each job class",
		func(check forge.Check, want forge.CheckClass) {
			Expect(d.CI.Classify(check)).To(Equal(want))
		},
		Entry("a job that passed", forge.Check{Status: "SUCCESS", Conclusion: "SUCCESS"}, forge.CheckPassed),
		Entry("a skipped job", forge.Check{Status: "SKIPPED", Conclusion: "SKIPPED"}, forge.CheckPassed),
		Entry("a failed job", forge.Check{Status: "FAILED", Conclusion: "FAILED"}, forge.CheckFailed),
		Entry("a failed job allowed to fail", forge.Check{Status: "FAILED", Conclusion: "ALLOWED_FAILURE"}, forge.CheckPassed),
		Entry("a canceled job", forge.Check{Status: "CANCELED", Conclusion: "CANCELED"}, forge.CheckOther),
		Entry("an optional manual job", forge.Check{Status: "SKIPPED", Conclusion: "OPTIONAL"}, forge.CheckPassed),
		Entry("a blocking manual job", forge.Check{Status: "MANUAL"}, forge.CheckAwaiting),
		Entry("a running job", forge.Check{Status: "RUNNING"}, forge.CheckRunning),
		Entry("a canceling job", forge.Check{Status: "CANCELING"}, forge.CheckRunning),
	)

	It("is a fresh copy on every call", func() {
		d.Kinds[0].Noun = "changed"
		d.CI.Passing[0] = "changed"
		d.Withdrawal.Of[0] = "changed"
		d.Lookup.None = "changed"

		again := gitlab.Declaration()
		Expect(again.Kinds[0].Noun).To(Equal("merge request"))
		Expect(again.CI.Passing[0]).To(Equal("SUCCESS"))
		Expect(again.Withdrawal.Of[0]).To(Equal("approved"))
		Expect(again.Lookup.None).To(Equal("NONE"))
	})
})
