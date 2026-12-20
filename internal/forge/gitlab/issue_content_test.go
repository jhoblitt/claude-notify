package gitlab_test

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// issueDetectionOf is the detection a content read is given for the issue
// id.
func issueDetectionOf(id, state string, labels ...string) forge.Detection {
	return forge.Detection{NodeID: id, Kind: forge.Issue, State: state, Labels: labels}
}

// i4Notes is findings item I4's read of issue grp/sub/app#5's comments
// named name. Its document adds `id fullPath` on the project, so its answer
// holds those beside everything the client's own document selects.
func i4Notes(name string) recordedRead {
	GinkgoHelper()
	return recordedReadAt("i4-notes.json", "reads", name)
}

// clientContentQuery is the issue content document as the disposable GitLab
// answered it (findings, item I5).
func clientContentQuery() string {
	GinkgoHelper()
	return recordedQueryText("i5b-query-complexity.json", "client_content", "issue_1_last_100")
}

// answeredIssue is the one issue node a content answer's data holds.
func answeredIssue(data map[string]any) map[string]any {
	GinkgoHelper()
	return firstOf(as[map[string]any](firstOf(as[map[string]any](data["projects"])["nodes"])["issues"])["nodes"])
}

// answeredNotes is the list of notes of the one issue a content answer's
// data holds.
func answeredNotes(data map[string]any) []any {
	GinkgoHelper()
	return as[[]any](as[map[string]any](answeredIssue(data)["notes"])["nodes"])
}

// commentsOf is a content answer of issue iid with no comment: i5b's
// recorded answer for #1 with its number made iid and its notes left out.
// The issues whose events findings item I6 recorded have only system notes,
// which the comments-only filter leaves out.
func commentsOf(iid int) []byte {
	GinkgoHelper()
	return editedBody(recordedReadAt("i5b-query-complexity.json", "client_content", "issue_1_last_100").Body,
		func(d map[string]any) {
			is := answeredIssue(d)
			is["iid"] = strconv.Itoa(iid)
			as[map[string]any](is["notes"])["nodes"] = []any{}
		})
}

var noEvents = answer{Status: http.StatusOK, Body: []byte("[]")}

// issueServer is a fake server that answers the content query with content
// and the REST events of issue iid of project 1 with states and labels.
func issueServer(content []byte, iid int, states, labels answer) *fakeGitLab {
	f := serving(content)
	base := fmt.Sprintf("/api/v4/projects/1/issues/%d/", iid)
	f.on(http.MethodGet, base+"resource_state_events", states)
	f.on(http.MethodGet, base+"resource_label_events", labels)
	return f
}

// textSelected is a selection of a note's or an issue's text.
var textSelected = regexp.MustCompile(`\b(body|bodyHtml|title|description)\b`)

var _ = Describe("an issue's content from the recorded answers", func() {
	read := func(ctx SpecContext, f *fakeGitLab, iid, window int) (forge.Content, error) {
		return f.client().Content(ctx, issueDetectionOf(issueID(1, iid), "opened"), window)
	}

	It("reads every user note as a comment with its author's standing, sending the document the instance answered",
		func(ctx SpecContext) {
			rec := i4Notes("notify_last_100")
			f := issueServer(rec.Body, 5, noEvents, noEvents)

			ct, err := read(ctx, f, 5, 100)

			Expect(err).NotTo(HaveOccurred())
			comment := func(n int, actor forge.Actor, created string) forge.Item {
				return forge.Item{ID: fmt.Sprintf("gid://gitlab/Note/%d", n), Kind: forge.Comment, Actor: actor, CreatedAt: at(created)}
			}
			bob := forge.Actor{Login: "bob", Standing: "MAINTAINER"}
			alice := forge.Actor{Login: "alice", Standing: "DEVELOPER"}
			Expect(ct.Items).To(Equal([]forge.Item{
				// bob's thread, a DiscussionNote, under its note's number.
				comment(3, bob, "2026-12-19T21:12:21Z"),
				comment(4, alice, "2026-12-19T21:12:22Z"),
				comment(5, forge.Actor{Login: "carol", Standing: "REPORTER"}, "2026-12-19T21:12:24Z"),
				comment(6, forge.Actor{Login: "dave", Standing: "NONE"}, "2026-12-19T21:12:26Z"),
				comment(7, forge.Actor{Login: "project_1_bot_e7ab0002091923e0b7fa74e153eb542a", IsBot: true, Standing: "MAINTAINER"},
					"2026-12-19T21:12:27Z"),
				// alice's reply in bob's thread.
				comment(8, alice, "2026-12-19T21:12:29Z"),
				// bob's internal note, which a member reads.
				comment(9, bob, "2026-12-19T21:12:30Z"),
			}))
			Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 7}))
			Expect(ct.Overflow).To(BeFalse())
			Expect(ct.ReviewsComplete).To(BeFalse())
			Expect(ct.Events).To(BeEmpty())

			sent := f.seen()
			Expect(sent).To(HaveLen(3))
			doc, vars := sentQuery(sent[0])
			Expect(doc).To(Equal(clientContentQuery()))
			Expect(vars).To(Equal(rec.Variables))
			Expect(doc).To(ContainSubstring("issues(iids:"))
			Expect(doc).NotTo(ContainSubstring("mergeRequests("))
			Expect(doc).NotTo(ContainSubstring("approvedBy"))
			Expect(doc).To(ContainSubstring("filter: ONLY_COMMENTS"))
			Expect(textSelected.FindAllString(doc, -1)).To(BeEmpty(), "no text of a note or of the issue is asked for")
			Expect([]string{sent[1].Method + " " + sent[1].Path, sent[2].Method + " " + sent[2].Path}).To(Equal([]string{
				"GET /api/v4/projects/1/issues/5/resource_state_events", "GET /api/v4/projects/1/issues/5/resource_label_events",
			}))
			Expect(sent[1].Query).To(Equal("page=1&per_page=100"))
		})

	// GitLab answered I4's notes oldest first; here alice's and carol's are
	// swapped, and the bot's moved ahead of dave's and given its time, so
	// two notes share a second.
	It("reads comments oldest first whatever order they are answered in, a tie by id", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) {
			notes := answeredNotes(d)
			notes[1], notes[2] = notes[2], notes[1]
			notes[3], notes[4] = notes[4], notes[3]
			as[map[string]any](notes[3])["createdAt"] = "2026-12-19T21:12:26Z"
		}), 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		var ids []string
		for _, it := range ct.Items {
			ids = append(ids, it.ID)
		}
		Expect(ids).To(Equal([]string{
			"gid://gitlab/Note/3", "gid://gitlab/Note/4", "gid://gitlab/Note/5", "gid://gitlab/Note/6",
			"gid://gitlab/Note/7", "gid://gitlab/Note/8", "gid://gitlab/Note/9",
		}))
		Expect(ct.Items[4].CreatedAt).To(Equal(ct.Items[3].CreatedAt))
	})

	It("reads no internal note for a reader who may not see it, and no error", func(ctx SpecContext) {
		f := issueServer(i4Notes("dave_last_100").Body, 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveLen(6))
		Expect(ct.Items).NotTo(ContainElement(HaveField("ID", "gid://gitlab/Note/9")))
		Expect(ct.Items[3].Actor).To(Equal(forge.Actor{Login: "dave", IsViewer: true, Standing: "NONE"}))
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 6}))
	})

	It("sets no totals and Overflow when an older comment precedes those read", func(ctx SpecContext) {
		rec := i4Notes("notify_last_3")
		f := issueServer(rec.Body, 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 3)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveExactElements(
			HaveField("ID", "gid://gitlab/Note/7"), HaveField("ID", "gid://gitlab/Note/8"), HaveField("ID", "gid://gitlab/Note/9")))
		Expect(ct.Totals).To(BeNil())
		Expect(ct.Overflow).To(BeTrue())
		_, vars := sentQuery(f.seen()[0])
		Expect(vars).To(Equal(rec.Variables))
	})

	// I4's issue had no owner among its authors; item 1 found an owner's
	// note answered "Owner" on a merge request, set here on bob's.
	It("reads an owner's comment as OWNER", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) {
			as[map[string]any](answeredNotes(d)[0])["maxAccessLevelOfAuthor"] = "Owner"
		}), 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items[0].Actor).To(Equal(forge.Actor{Login: "bob", Standing: "OWNER"}))
	})

	// I4's notes were never edited; these are two of them edited, one with
	// its editor named and one without.
	It("reads an edit only when GitLab names who edited", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) {
			notes := answeredNotes(d)
			edited, touched := as[map[string]any](notes[0]), as[map[string]any](notes[1])
			edited["lastEditedAt"], edited["lastEditedBy"] = "2026-12-19T21:20:00Z", map[string]any{"username": "bob"}
			touched["lastEditedAt"] = "2026-12-19T21:21:00Z"
		}), 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items[0].EditedAt).To(Equal(at("2026-12-19T21:20:00Z")))
		Expect(ct.Items[1].EditedAt).To(BeZero())
	})

	// An issue has no diff; I4's notes all answered position null. One with
	// a position is a comment all the same.
	It("reads a note carrying a position as a comment", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) {
			as[map[string]any](answeredNotes(d)[2])["position"] = map[string]any{"positionType": "text"}
		}), 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items[2].Kind).To(Equal(forge.Comment))
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 7}))
	})

	// The comments-only filter answers no system note (findings, items I4
	// and I6); this one is I6's duplicate note, by carol, made hostile and
	// answered anyway.
	It("makes no item of a system note, whose text it never asked for", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) {
			nodes := as[map[string]any](answeredIssue(d)["notes"])
			nodes["nodes"] = append(answeredNotes(d), map[string]any{
				"id": "gid://gitlab/Note/15", "createdAt": "2026-12-19T21:12:31Z", "lastEditedAt": "2026-12-19T21:12:31Z",
				"lastEditedBy": nil, "system": true, "author": map[string]any{"username": "carol " + injected, "bot": false},
				"maxAccessLevelOfAuthor": "Reporter", "position": nil, "body": injected, "bodyHtml": injected,
			})
		}), 5, noEvents, noEvents)

		ct, err := read(ctx, f, 5, 100)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveLen(7))
		Expect(ct.Items).NotTo(ContainElement(HaveField("ID", "gid://gitlab/Note/15")))
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 7}))
		Expect(fmt.Sprintf("%#v", ct)).NotTo(ContainSubstring(injected))
		doc, _ := sentQuery(f.seen()[0])
		Expect(textSelected.FindAllString(doc, -1)).To(BeEmpty())
	})

	It("fails a hostile answer without quoting it", func(ctx SpecContext) {
		f := issueServer(hostile(i4Notes("notify_last_100").Body), 5, noEvents, noEvents)

		_, err := read(ctx, f, 5, 100)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(HavePrefix("reading an issue's content: "))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
	})

	DescribeTable("finds what the connection does not answer as not found, never as closed, reading no events",
		func(ctx SpecContext, file string, keys []string, iid, window int) {
			rec := recordedReadAt(file, keys...)
			f := issueServer(rec.Body, iid, noEvents, noEvents)

			ct, err := read(ctx, f, iid, window)

			Expect(err).To(MatchError(forge.ErrNotFound))
			Expect(err).To(MatchError("reading an issue's content: the issue: not found"))
			Expect(ct).To(Equal(forge.Content{}))
			Expect(f.seen()).To(HaveLen(1))
			_, vars := sentQuery(f.seen()[0])
			Expect(vars).To(Equal(rec.Variables))
		},
		Entry("a number that is no issue's, the client's document", "i5b-query-complexity.json",
			[]string{"client_content", "absent_9999_last_50"}, 9999, 50),
		Entry("a number that is no issue's", "i8-not-there.json", []string{"reads", "absent_content"}, 9999, 50),
		Entry("a confidential issue the account cannot see", "i7-moved-deleted-unseen.json",
			[]string{"confidential", "reads", "dave", "content"}, 10, 50),
	)

	It("finds an issue deleted between its comments and its events as not found", func(ctx SpecContext) {
		f := issueServer(commentsOf(9), 9,
			recordedAnswer("i7-moved-deleted-unseen.json", "/api/v4/projects/1/issues/9/resource_state_events"), noEvents)

		_, err := read(ctx, f, 9, 50)

		Expect(err).To(MatchError(forge.ErrNotFound))
		Expect(err).To(MatchError(
			"reading an issue's content: reading state events: requesting /v4/projects/1/issues/9/resource_state_events: status 404 Not Found"))
	})

	DescribeTable("fails an answer that is not of the issue asked as malformed",
		func(ctx SpecContext, edit func(data map[string]any)) {
			f := issueServer(editedBody(i4Notes("notify_last_100").Body, edit), 5, noEvents, noEvents)

			_, err := read(ctx, f, 5, 100)

			Expect(err).To(MatchError(forge.ErrMalformed))
			Expect(err).NotTo(MatchError(forge.ErrNotFound))
			Expect(err.Error()).To(HavePrefix("reading an issue's content: "))
			Expect(f.seen()).To(HaveLen(1))
		},
		Entry("another number", func(d map[string]any) { answeredIssue(d)["iid"] = "6" }),
		Entry("two issues", func(d map[string]any) {
			issues := as[map[string]any](firstOf(as[map[string]any](d["projects"])["nodes"])["issues"])
			issues["nodes"] = append(as[[]any](issues["nodes"]), answeredIssue(d))
		}),
		Entry("two projects", func(d map[string]any) {
			projects := as[map[string]any](d["projects"])
			projects["nodes"] = append(as[[]any](projects["nodes"]), firstOf(projects["nodes"]))
		}),
	)

	It("fails an answer made to no user", func(ctx SpecContext) {
		f := issueServer(editedBody(i4Notes("notify_last_100").Body, func(d map[string]any) { d["currentUser"] = nil }), 5,
			noEvents, noEvents)

		_, err := read(ctx, f, 5, 100)

		Expect(err).To(MatchError(ContainSubstring("no user")))
		Expect(err.Error()).To(HavePrefix("reading an issue's content: "))
	})

	It("refuses a window it cannot read in one page, sending nothing", func(ctx SpecContext) {
		f := issueServer(i4Notes("notify_last_100").Body, 5, noEvents, noEvents)

		_, err := read(ctx, f, 5, forge.MaxWindow+1)

		Expect(err).To(MatchError("reading an issue's content: window 101 is not in 1..100"))
		Expect(f.seen()).To(BeEmpty())
	})
})

// recordedAnswer is the one response at path in the evidence file name.
func recordedAnswer(name, path string) answer {
	GinkgoHelper()
	return recordedIn(name, func(r recorded) bool { return r.Path == path }).answer()
}

var _ = Describe("an issue's events from the recorded answers", func() {
	unknownBot := func(login string) forge.Actor { return forge.Actor{Login: login, BotUnknown: true} }

	It("reads I6's close, reopen, labels, close by a merge and close as a duplicate, oldest first", func(ctx SpecContext) {
		f := issueServer(commentsOf(7), 7,
			recordedAnswer("i6-events.json", "/api/v4/projects/1/issues/7/resource_state_events"),
			recordedAnswer("i6-events.json", "/api/v4/projects/1/issues/7/resource_label_events"))

		ct, err := f.client().Content(ctx, issueDetectionOf(issueID(1, 7), "closed", "feature"), 50)

		Expect(err).NotTo(HaveOccurred())
		carol, bob := unknownBot("carol"), unknownBot("bob")
		Expect(ct.Events).To(Equal([]forge.Event{
			{Kind: forge.Closed, Actor: carol},
			{Kind: forge.Reopened, Actor: bob},
			// Added in one request, with one time.
			{Kind: forge.Labeled, Actor: carol, Name: "bug"},
			{Kind: forge.Labeled, Actor: carol, Name: "feature"},
			{Kind: forge.Unlabeled, Actor: bob, Name: "bug"},
			// By the merge of a merge request that closes it, bob merging.
			{Kind: forge.Closed, Actor: bob},
			{Kind: forge.Reopened, Actor: carol},
			// As a duplicate, by carol's quick action.
			{Kind: forge.Closed, Actor: carol},
		}))
		Expect(ct.Items).To(BeEmpty())
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 0}))
	})

	It("reads a moved issue's last state event as a close by the mover", func(ctx SpecContext) {
		f := issueServer(commentsOf(8), 8,
			recordedAnswer("i7-moved-deleted-unseen.json", "/api/v4/projects/1/issues/8/resource_state_events"), noEvents)

		ct, err := f.client().Content(ctx, issueDetectionOf(issueID(1, 8), "closed"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: unknownBot("bob")}}))
	})

	It("marks the account's own events", func(ctx SpecContext) {
		f := issueServer(editedBody(commentsOf(7), func(d map[string]any) { d["currentUser"] = map[string]any{"username": "Carol"} }), 7,
			recordedAnswer("i6-events.json", "/api/v4/projects/1/issues/7/resource_state_events"), noEvents)

		ct, err := f.client().Content(ctx, issueDetectionOf(issueID(1, 7), "closed"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events[0].Actor).To(Equal(forge.Actor{Login: "carol", IsViewer: true, BotUnknown: true}))
		Expect(ct.Events[1].Actor.IsViewer).To(BeFalse())
	})

	// 101 copies of I6's first state event, each with its own id, time and
	// user, served in pages of 100 as GitLab pages a list.
	It("reads the newest 100 of 101 events, the last page short, from the last two pages", func(ctx SpecContext) {
		w := newWorld()
		recordedEvent := nodesAt("i6-events.json", "reads", "resource_state_events", "body")[0]
		is := &issue{Project: 1, IID: 7, State: "closed"}
		for i := range 101 {
			e := maps.Clone(recordedEvent)
			e["id"] = i + 1
			e["created_at"] = time.Date(2026, 12, 19, 21, 14, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
			e["user"] = map[string]any{"username": fmt.Sprintf("user%d", i+1)}
			is.StateEvents = append(is.StateEvents, e)
		}
		id := w.addIssue("grp/sub/app", is)

		ct, err := w.client().Content(ctx, issueDetectionOf(id, "closed"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(100))
		Expect(ct.Events[0].Actor).To(Equal(unknownBot("user2")))
		Expect(ct.Events[99].Actor).To(Equal(unknownBot("user101")))
		var pages []string
		for _, c := range w.seen() {
			if c.Kind == "/v4/projects/1/issues/7/resource_state_events" {
				pages = append(pages, c.Query.Get("page"))
			}
		}
		Expect(pages).To(Equal([]string{"1", "2"}))
	})
})

var _ = Describe("an issue and a merge request of one number", func() {
	var (
		w      *world
		is, mr string
		clock  time.Time
		m      forge.Memory
		c      *gitlab.Client
	)

	BeforeEach(func() {
		w = newWorld()
		is = w.addIssue("grp/app", &issue{Project: 1, IID: 4, State: "closed", StateEvents: []map[string]any{stateEvent(1, "closed", "carol")}})
		mr = w.add("grp/app", &mergeRequest{
			Project: 1, IID: 4, State: "closed", Head: head,
			StateEvents: []map[string]any{stateEvent(2, "closed", "bob")},
		})
		clock = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
		m = gitlab.New().NewMemory()
		c = w.clientWith(m)
		gitlab.SetClock(c, func() time.Time { return clock })
	})

	// readContent reads the content of id, of kind, at state, and returns it
	// with the requests it sent.
	readContent := func(ctx SpecContext, client *gitlab.Client, id string, kind forge.ThreadKind) (forge.Content, []call) {
		GinkgoHelper()
		sent := len(w.seen())
		d := forge.Detection{NodeID: id, Kind: kind, State: "closed", UpdatedAt: clock.Add(-time.Hour)}
		ct, err := client.Content(ctx, d, 50)
		Expect(err).NotTo(HaveOccurred())
		return ct, w.seen()[sent:]
	}
	paths := func(calls []call) []string {
		var out []string
		for _, c := range calls {
			if isREST(c.Kind) {
				out = append(out, c.Kind)
			}
		}
		return out
	}

	It("are read each through its own space, documents and paths alike", func(ctx SpecContext) {
		_, issueCalls := readContent(ctx, c, is, forge.Issue)
		_, mrCalls := readContent(ctx, c, mr, forge.Change)

		Expect(issueCalls[0].Kind).To(Equal("content"))
		Expect(issueCalls[0].Document).To(ContainSubstring("issues(iids:"))
		Expect(issueCalls[0].Document).NotTo(ContainSubstring("mergeRequests("))
		Expect(issueCalls[0].Variables).To(Equal(map[string]any{"p": []any{"gid://gitlab/Project/1"}, "i": []any{"4"}, "n": float64(50)}))
		Expect(paths(issueCalls)).To(Equal([]string{
			"/v4/projects/1/issues/4/resource_state_events", "/v4/projects/1/issues/4/resource_label_events",
		}))
		Expect(mrCalls[0].Kind).To(Equal("content"))
		Expect(mrCalls[0].Document).To(ContainSubstring("mergeRequests(iids:"))
		Expect(mrCalls[0].Document).NotTo(ContainSubstring("issues("))
		Expect(paths(mrCalls)).To(Equal([]string{
			"/v4/projects/1/merge_requests/4/resource_state_events", "/v4/projects/1/merge_requests/4/resource_label_events",
		}))
		for _, call := range issueCalls {
			Expect(call.Kind).NotTo(ContainSubstring("/merge_requests/"))
		}
	})

	It("are remembered apart, neither's events answering the other's read", func(ctx SpecContext) {
		issueEvents := []forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "carol", BotUnknown: true}}}
		mrEvents := []forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", BotUnknown: true}}}

		ct, sent := readContent(ctx, c, is, forge.Issue)
		Expect(ct.Events).To(Equal(issueEvents))
		Expect(paths(sent)).To(HaveLen(2))
		ct, sent = readContent(ctx, c, mr, forge.Change)
		Expect(ct.Events).To(Equal(mrEvents))
		Expect(paths(sent)).To(HaveLen(2), "the issue's memory does not answer the merge request")

		ct, sent = readContent(ctx, c, is, forge.Issue)
		Expect(ct.Events).To(Equal(issueEvents))
		Expect(paths(sent)).To(BeEmpty())
		ct, sent = readContent(ctx, c, mr, forge.Change)
		Expect(ct.Events).To(Equal(mrEvents))
		Expect(paths(sent)).To(BeEmpty())

		Expect(m.Export(everything)).To(HaveExactElements(HaveField("NodeID", is), HaveField("NodeID", mr)))
	})

	It("share one backfill cap: the fifth backfill in a minute, of either kind, is deferred, sending nothing", func(ctx SpecContext) {
		var issues, mrs []string
		for n := 10; n < 13; n++ {
			issues = append(issues, w.addIssue("grp/app", &issue{Project: 1, IID: n}))
			mrs = append(mrs, w.add("grp/app", &mergeRequest{Project: 1, IID: n, Head: head}))
		}
		readContent(ctx, c, issues[0], forge.Issue)
		readContent(ctx, c, mrs[0], forge.Change)
		readContent(ctx, c, issues[1], forge.Issue)
		readContent(ctx, c, mrs[1], forge.Change)
		sent := len(w.seen())
		clock = clock.Add(59 * time.Second)

		for _, tc := range []struct {
			id, noun string
			kind     forge.ThreadKind
		}{{issues[2], "an issue", forge.Issue}, {mrs[2], "a merge request", forge.Change}} {
			_, err := c.Content(ctx, forge.Detection{NodeID: tc.id, Kind: tc.kind, State: "opened"}, 50)

			Expect(err).To(MatchError(forge.ErrDeferred))
			Expect(err.Error()).To(HavePrefix("reading " + tc.noun + "'s content: backfill beyond 4 a minute"))
		}
		Expect(w.seen()).To(HaveLen(sent))

		clock = clock.Add(time.Second)
		_, err := c.Content(ctx, forge.Detection{NodeID: issues[2], Kind: forge.Issue, State: "opened"}, 50)
		Expect(err).NotTo(HaveOccurred())
	})

	It("keeps an issue's entry through an export and an import, answering its read with no request", func(ctx SpecContext) {
		readContent(ctx, c, is, forge.Issue)
		readContent(ctx, c, mr, forge.Change)
		exported := m.Export(everything)
		Expect(exported).To(ContainElement(forge.Remembered{
			NodeID: is, UpdatedAt: clock.Add(-time.Hour), State: "closed",
			Events: []forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "carol"}}},
		}))

		after := gitlab.New().NewMemory()
		after.Import(exported)
		restarted := w.clientWith(after)
		gitlab.SetClock(restarted, func() time.Time { return clock })

		ct, sent := readContent(ctx, restarted, is, forge.Issue)
		Expect(paths(sent)).To(BeEmpty())
		Expect(ct.Events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "carol", BotUnknown: true}}}))
		ct, sent = readContent(ctx, restarted, mr, forge.Change)
		Expect(paths(sent)).To(BeEmpty())
		Expect(ct.Events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", BotUnknown: true}}}))
		Expect(after.Export(everything)).To(Equal(exported))
	})
})

var _ = Describe("an issue's content", func() {
	It("names the issue in a failed read's error", func(ctx SpecContext) {
		w := newWorld()
		id := w.addIssue("grp/app", &issue{Project: 1, IID: 1})
		w.onRequest(func(c call, _ int) *answer {
			if strings.HasSuffix(c.Kind, "label_events") {
				return status(http.StatusInternalServerError)
			}
			return nil
		})

		_, err := w.client().Content(ctx, issueDetectionOf(id, "opened"), 50)

		Expect(err).To(MatchError(
			"reading an issue's content: reading label events: requesting /v4/projects/1/issues/1/resource_label_events: status 500 Internal Server Error"))
	})
})
