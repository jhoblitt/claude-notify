package gitlab_test

import (
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// detectionOf is the detection a content read is given for the merge
// request id.
func detectionOf(id, state string, labels ...string) forge.Detection {
	return forge.Detection{NodeID: id, Kind: forge.Change, State: state, Labels: labels}
}

func at(s string) time.Time {
	GinkgoHelper()
	t, err := time.Parse(time.RFC3339, s)
	Expect(err).NotTo(HaveOccurred())
	return t
}

func note(id, author, created string) map[string]any {
	return map[string]any{
		"id": id, "createdAt": created, "system": false, "author": map[string]any{"username": author, "bot": false},
		"maxAccessLevelOfAuthor": "Developer", "position": nil,
	}
}

var _ = Describe("Content", func() {
	var (
		w  *world
		mr *mergeRequest
		id string
	)

	BeforeEach(func() {
		w = newWorld()
		mr = &mergeRequest{Project: 3, IID: 58, Head: head}
		id = w.add("grp/bulk-a", mr)
	})

	It("reads the recorded comments, threads and diff notes of the comments-only filter", func(ctx SpecContext) {
		mr.Comments = nodesAt("04-notes.json", "filter_comments", "body", "data", "project", "mergeRequest", "notes", "nodes")
		// The probe asked for no author's bot flag; GitLab answers it when
		// asked.
		for _, n := range mr.Comments {
			as[map[string]any](n["author"])["bot"] = false
		}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		standing := func(login string) forge.Actor { return forge.Actor{Login: login, Standing: "NONE"} }
		Expect(ct.Items).To(Equal([]forge.Item{
			{ID: "gid://gitlab/Note/189", Kind: forge.Comment, Actor: standing("alice"), CreatedAt: at("2026-12-15T16:06:15Z")},
			{ID: "gid://gitlab/Note/190", Kind: forge.Comment, Actor: standing("bob"), CreatedAt: at("2026-12-15T16:06:16Z")},
			{ID: "gid://gitlab/Note/191", Kind: forge.InlineComment, Actor: standing("bob"), CreatedAt: at("2026-12-15T16:06:18Z")},
			{ID: "gid://gitlab/Note/192", Kind: forge.Comment, Actor: standing("carol"), CreatedAt: at("2026-12-15T16:06:19Z")},
			{ID: "gid://gitlab/Note/193", Kind: forge.InlineComment, Actor: standing("alice"), CreatedAt: at("2026-12-15T16:06:20Z")},
			{ID: "gid://gitlab/Note/195", Kind: forge.Comment, Actor: standing("bob"), CreatedAt: at("2026-12-15T16:06:23Z")},
		}))
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 4, forge.InlineComment: 2}))
		Expect(ct.Overflow).To(BeFalse())
		Expect(ct.ReviewsComplete).To(BeTrue())
		content := w.seen()[0]
		Expect(content.Kind).To(Equal("content"))
		Expect(content.Document).To(ContainSubstring("filter: ONLY_COMMENTS"))
		Expect(content.Document).NotTo(ContainSubstring("body"))
		Expect(content.Variables).To(Equal(map[string]any{
			"p": []any{"gid://gitlab/Project/3"}, "i": []any{"58"}, "n": float64(50),
		}))
	})

	// That GitLab filters before it takes the window is pinned live.
	It("keeps the one comment a comments-only answer holds", func(ctx SpecContext) {
		mr.Comments = []map[string]any{note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z")}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveLen(1))
		Expect(ct.Totals).To(HaveKeyWithValue(forge.Comment, 1))
		Expect(ct.Overflow).To(BeFalse())
	})

	It("makes no item of a system note in a comments-only answer, and reads no body", func(ctx SpecContext) {
		system := note("gid://gitlab/Note/2", "mallory", "2026-12-15T16:00:01Z")
		system["system"] = true
		system["body"] = injected
		mr.Comments = []map[string]any{note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z"), system}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveLen(1))
		Expect(ct.Items[0].Actor.Login).To(Equal("bob"))
		Expect(ct.Totals).To(HaveKeyWithValue(forge.Comment, 1))
	})

	It("reads an edit only when GitLab names who edited", func(ctx SpecContext) {
		edited := note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z")
		edited["lastEditedAt"], edited["lastEditedBy"] = "2026-12-15T16:05:00Z", map[string]any{"username": "bob"}
		touched := note("gid://gitlab/Note/2", "bob", "2026-12-15T16:01:00Z")
		touched["lastEditedAt"], touched["lastEditedBy"] = "2026-12-15T16:06:00Z", nil
		mr.Comments = []map[string]any{edited, touched}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items[0].EditedAt).To(Equal(at("2026-12-15T16:05:00Z")))
		Expect(ct.Items[1].EditedAt).To(BeZero())
	})

	It("keeps a comment's id when a reply makes it a thread", func(ctx SpecContext) {
		plain := note("gid://gitlab/Note/190", "bob", "2026-12-15T16:00:00Z")
		mr.Comments = []map[string]any{plain}
		c := w.client()
		before, err := c.Content(ctx, detectionOf(id, "opened"), 50)
		Expect(err).NotTo(HaveOccurred())

		plain["id"] = "gid://gitlab/DiscussionNote/190"
		after, err := c.Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(after.Items[0].ID).To(Equal(before.Items[0].ID))
	})

	It("reads the recorded maxAccessLevelOfAuthor strings as standings, and a non-member as NONE", func(ctx SpecContext) {
		recordedNotes := nodesAt("01-max-access-level.json", "as_notify", "body", "data", "project", "mergeRequest", "notes", "nodes")
		for i, n := range recordedNotes {
			n["id"] = fmt.Sprintf("gid://gitlab/Note/%d", i+1)
			n["createdAt"] = fmt.Sprintf("2026-12-15T16:00:%02dZ", i)
		}
		mr.Comments = recordedNotes

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		standings := map[string]forge.Actor{}
		for _, it := range ct.Items {
			standings[it.Actor.Login] = it.Actor
		}
		Expect(standings).To(Equal(map[string]forge.Actor{
			"olivia": {Login: "olivia", Standing: "OWNER"},
			"bob":    {Login: "bob", Standing: "MAINTAINER"},
			"alice":  {Login: "alice", Standing: "DEVELOPER"},
			"carol":  {Login: "carol", Standing: "REPORTER"},
			"gary":   {Login: "gary", Standing: "GUEST"},
			"dave":   {Login: "dave", Standing: "NONE"},
			"adam":   {Login: "adam", Standing: "NONE"},
			"root":   {Login: "root", Standing: "OWNER"},
			"project_1_bot_ed33d1981bda7030dba1dfa16ae68026": {
				Login: "project_1_bot_ed33d1981bda7030dba1dfa16ae68026", IsBot: true, Standing: "MAINTAINER",
			},
			"sharon": {Login: "sharon", Standing: "DEVELOPER"},
		}))
	})

	DescribeTable("reads a role string",
		func(ctx SpecContext, role any, standing string) {
			n := note("gid://gitlab/Note/1", "x", "2026-12-15T16:00:00Z")
			n["maxAccessLevelOfAuthor"] = role
			mr.Comments = []map[string]any{n}

			ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(ct.Items[0].Actor.Standing).To(Equal(standing))
		},
		Entry("Planner, of a later GitLab", "Planner", "PLANNER"),
		Entry("Superuser, which is no role", "Superuser", forge.Unknown),
		Entry("an enum name rather than a title", "OWNER", forge.Unknown),
		Entry("hostile text", injected, forge.Unknown),
		Entry("none", nil, "NONE"),
	)

	It("marks the viewer's comments", func(ctx SpecContext) {
		mr.Comments = []map[string]any{note("gid://gitlab/Note/1", "Notify", "2026-12-15T16:00:00Z")}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items[0].Actor.IsViewer).To(BeTrue())
	})

	It("sets no totals and Overflow when an older comment precedes those read", func(ctx SpecContext) {
		mr.Comments = []map[string]any{note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z")}
		mr.Earlier = true

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Totals).To(BeNil())
		Expect(ct.Overflow).To(BeTrue())
	})

	It("reads the newest of more comments than the window, with Overflow", func(ctx SpecContext) {
		for i := range 3 {
			mr.Comments = append(mr.Comments, note(fmt.Sprintf("gid://gitlab/Note/%d", i+1), "bob", fmt.Sprintf("2026-12-15T16:00:%02dZ", i)))
		}

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 2)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveLen(2))
		Expect(ct.Items[1].ID).To(Equal("gid://gitlab/Note/3"))
		Expect(ct.Overflow).To(BeTrue())
	})

	It("refuses a window it cannot read in one page, sending nothing", func(ctx SpecContext) {
		_, err := w.client().Content(ctx, detectionOf(id, "opened"), forge.MaxWindow+1)

		Expect(err).To(HaveOccurred())
		Expect(w.seen()).To(BeEmpty())
	})

	Describe("approvals", func() {
		It("are Review items of every approver, read in pages, complete", func(ctx SpecContext) {
			mr.Approvers = approversOf(120)

			ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(ct.ReviewsComplete).To(BeTrue())
			Expect(ct.Items).To(HaveLen(120))
			Expect(ct.Items).To(ContainElement(forge.Item{
				ID: "gid://gitlab/User/101", Kind: forge.Review, ReviewState: "approved",
				Actor: forge.Actor{Login: "user1", IsBot: true},
			}))
			Expect(w.kinds()).To(HaveExactElements("content", "approvers", HaveSuffix("state_events"), HaveSuffix("label_events")))
			Expect(ct.Totals).NotTo(HaveKey(forge.Review))
		})

		It("are not complete when a later page fails, and the read keeps what it read", func(ctx SpecContext) {
			mr.Approvers = approversOf(120)
			w.onRequest(func(c call, _ int) *answer {
				if c.Kind == "approvers" {
					return status(http.StatusInternalServerError)
				}
				return nil
			})

			ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(ct.ReviewsComplete).To(BeFalse())
			Expect(ct.Items).To(HaveLen(100))
		})

		It("are not complete beyond ten pages", func(ctx SpecContext) {
			mr.Approvers = approversOf(1001)

			ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(ct.ReviewsComplete).To(BeFalse())
			Expect(ct.Items).To(HaveLen(1000))
		})

		It("come back with nothing when the answer holds an error with its data", func(ctx SpecContext) {
			mr.Approvers = approversOf(3)
			w.onRequest(func(c call, _ int) *answer {
				if c.Kind == "content" {
					return &answer{Status: http.StatusOK, Body: []byte(`{"data": {"currentUser": {"username": "notify"},
						"projects": {"nodes": [{"mergeRequests": {"nodes": [{"notes": {"pageInfo": {}, "nodes": []},
						"approvedBy": {"pageInfo": {"hasNextPage": false}, "nodes": [{"id": "gid://gitlab/User/1", "username": "a"}]}}]}}]}},
						"errors": [{"message": "` + injected + `", "path": ["projects", "nodes", 0, "approvedBy"]}]}`)}
				}
				return nil
			})

			ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

			Expect(err).To(MatchError(ContainSubstring("graphql error")))
			Expect(err.Error()).NotTo(ContainSubstring(injected))
			Expect(ct).To(Equal(forge.Content{}))
		})
	})

	It("fails an answer made to no user", func(ctx SpecContext) {
		w.viewer = nil

		_, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).To(MatchError(ContainSubstring("no user")))
	})

	It("finds a merge request it did not name as forge.ErrNotFound, sending nothing", func(ctx SpecContext) {
		_, err := w.client().Content(ctx, detectionOf("gid://gitlab/MergeRequest/1", "opened"), 50)

		Expect(err).To(MatchError(forge.ErrNotFound))
		Expect(w.seen()).To(BeEmpty())
	})
})
