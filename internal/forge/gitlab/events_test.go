package gitlab_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// recordedEvents returns the recorded state or label events of 06-events.json,
// every page in order.
func recordedEvents(key string) []map[string]any {
	GinkgoHelper()
	var out []map[string]any
	pages, ok := recordedAt("06-events.json", key).([]any)
	Expect(ok).To(BeTrue())
	for i := range pages {
		out = append(out, nodesAt("06-events.json", key, strconv.Itoa(i), "body")...)
	}
	return out
}

func stateEvent(id int, state, by string) map[string]any {
	return map[string]any{
		"id": id, "user": map[string]any{"username": by}, "state": state,
		"created_at": time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Second).Format(time.RFC3339),
	}
}

func eventsOf(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range n {
		out[i] = stateEvent(i+1, "closed", fmt.Sprintf("user%d", i+1))
	}
	return out
}

func isREST(kind string) bool { return strings.HasPrefix(kind, "/v4/") }

func restKinds(w *world) []string {
	var out []string
	for _, k := range w.kinds() {
		if isREST(k) {
			out = append(out, k[strings.LastIndex(k, "/")+1:])
		}
	}
	return out
}

var _ = Describe("Content's events", func() {
	var (
		w     *world
		mr    *mergeRequest
		id    string
		c     *gitlab.Client
		clock time.Time
	)

	BeforeEach(func() {
		w = newWorld()
		mr = &mergeRequest{Project: 3, IID: 56, Head: head}
		id = w.add("grp/bulk-a", mr)
		c = w.client()
		clock = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
		gitlab.SetClock(c, func() time.Time { return clock })
	})

	It("reads the recorded state and label events on a first read, oldest first, actors of unknown bot-ness", func(ctx SpecContext) {
		mr.StateEvents = recordedEvents("resource_state_events")
		mr.LabelEvents = recordedEvents("resource_label_events")
		bob := forge.Actor{Login: "bob", BotUnknown: true}

		ct, err := c.Content(ctx, detectionOf(id, "opened", "bug", "docs", "feature"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(Equal([]forge.Event{
			{Kind: forge.Closed, Actor: bob},
			{Kind: forge.Reopened, Actor: bob},
			{Kind: forge.Labeled, Actor: bob, Name: "bug"},
			{Kind: forge.Labeled, Actor: bob, Name: "feature"},
			{Kind: forge.Unlabeled, Actor: bob, Name: "bug"},
			{Kind: forge.Closed, Actor: bob},
			{Kind: forge.Reopened, Actor: bob},
			{Kind: forge.Labeled, Actor: bob, Name: "docs"},
			{Kind: forge.Labeled, Actor: bob, Name: "bug"},
		}))
		Expect(restKinds(w)).To(Equal([]string{"resource_state_events", "resource_label_events"}))
		Expect(w.seen()[1].Query.Encode()).To(Equal("page=1&per_page=100"))
	})

	It("answers from memory, with the same events, while the state and labels are the same", func(ctx SpecContext) {
		mr.StateEvents = recordedEvents("resource_state_events")
		mr.LabelEvents = recordedEvents("resource_label_events")
		first, err := c.Content(ctx, detectionOf(id, "opened", "feature", "bug"), 50)
		Expect(err).NotTo(HaveOccurred())

		// A read whose result the caller dropped, deferring the thread,
		// changes nothing: the next read gets the same events.
		second, err := c.Content(ctx, detectionOf(id, "opened", "bug", "feature"), 50)
		Expect(err).NotTo(HaveOccurred())
		third, err := c.Content(ctx, detectionOf(id, "opened", "bug", "feature"), 50)
		Expect(err).NotTo(HaveOccurred())

		Expect(second.Events).To(Equal(first.Events))
		Expect(third.Events).To(Equal(first.Events))
		Expect(restKinds(w)).To(HaveLen(2))
	})

	It("reads the events again after the state or the labels changed", func(ctx SpecContext) {
		mr.StateEvents = []map[string]any{stateEvent(1, "closed", "bob")}
		_, err := c.Content(ctx, detectionOf(id, "closed"), 50)
		Expect(err).NotTo(HaveOccurred())

		mr.LabelEvents = []map[string]any{{
			"id": 1, "user": map[string]any{"username": "carol"}, "created_at": "2026-12-15T16:00:05Z",
			"action": "add", "label": map[string]any{"name": "bug"},
		}}
		ct, err := c.Content(ctx, detectionOf(id, "closed", "bug"), 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(2))

		mr.StateEvents = append(mr.StateEvents, stateEvent(9, "reopened", "bob"))
		ct, err = c.Content(ctx, detectionOf(id, "opened", "bug"), 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(3))
		Expect(restKinds(w)).To(HaveLen(6))
	})

	It("does not remember events when one of the call's reads failed", func(ctx SpecContext) {
		mr.StateEvents = []map[string]any{stateEvent(1, "closed", "bob")}
		var failLabels atomic.Bool
		failLabels.Store(true)
		w.onRequest(func(call call, _ int) *answer {
			if strings.HasSuffix(call.Kind, "label_events") && failLabels.Load() {
				return status(http.StatusInternalServerError)
			}
			return nil
		})

		_, err := c.Content(ctx, detectionOf(id, "closed"), 50)
		Expect(err).To(MatchError(ContainSubstring("status 500")))
		Expect(err.Error()).NotTo(ContainSubstring(injected))

		failLabels.Store(false)
		ct, err := c.Content(ctx, detectionOf(id, "closed"), 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(1))
		Expect(restKinds(w)).To(Equal([]string{
			"resource_state_events", "resource_label_events", "resource_state_events", "resource_label_events",
		}))
	})

	It("does not remember events when a page of approvers failed", func(ctx SpecContext) {
		mr.Approvers = approversOf(101)
		w.onRequest(func(call call, n int) *answer {
			if call.Kind == "approvers" && n == 0 {
				return status(http.StatusInternalServerError)
			}
			return nil
		})

		_, err := c.Content(ctx, detectionOf(id, "opened"), 50)
		Expect(err).NotTo(HaveOccurred())
		_, err = c.Content(ctx, detectionOf(id, "opened"), 50)
		Expect(err).NotTo(HaveOccurred())

		Expect(restKinds(w)).To(HaveLen(4))
	})

	It("defers a fifth backfill within a minute, sending nothing for it", func(ctx SpecContext) {
		var ids []string
		for i := range 5 {
			ids = append(ids, w.add("grp/bulk-a", &mergeRequest{Project: 3, IID: 100 + i, Head: head}))
		}
		for _, id := range ids[:4] {
			_, err := c.Content(ctx, detectionOf(id, "opened"), 50)
			Expect(err).NotTo(HaveOccurred())
		}
		sent := len(w.seen())
		clock = clock.Add(59 * time.Second)

		_, err := c.Content(ctx, detectionOf(ids[4], "opened"), 50)

		Expect(err).To(MatchError(forge.ErrDeferred))
		Expect(w.seen()).To(HaveLen(sent))

		// A remembered merge request whose labels changed is no backfill.
		_, err = c.Content(ctx, detectionOf(ids[0], "opened", "new"), 50)
		Expect(err).NotTo(HaveOccurred())

		clock = clock.Add(time.Second)
		_, err = c.Content(ctx, detectionOf(ids[4], "opened"), 50)
		Expect(err).NotTo(HaveOccurred())
	})

	It("reads the newest 100 of 101 events, the last page short, from the last two pages", func(ctx SpecContext) {
		mr.StateEvents = eventsOf(101)

		ct, err := c.Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(100))
		Expect(ct.Events[0].Actor.Login).To(Equal("user2"))
		Expect(ct.Events[99].Actor.Login).To(Equal("user101"))
		var pages []string
		for _, call := range w.seen() {
			if strings.HasSuffix(call.Kind, "state_events") {
				pages = append(pages, call.Query.Get("page"))
			}
		}
		Expect(pages).To(Equal([]string{"1", "2"}))
	})

	It("reads the newest 100 of 250 events from the last page by number and the tail of the one before", func(ctx SpecContext) {
		mr.StateEvents = eventsOf(250)

		ct, err := c.Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(100))
		Expect(ct.Events[0].Actor.Login).To(Equal("user151"))
		Expect(ct.Events[99].Actor.Login).To(Equal("user250"))
		var pages []string
		for _, call := range w.seen() {
			if strings.HasSuffix(call.Kind, "state_events") {
				pages = append(pages, call.Query.Get("page"))
			}
		}
		Expect(pages).To(Equal([]string{"1", "3", "2"}))
	})

	DescribeTable("reads the page count",
		func(ctx SpecContext, total string, ok bool) {
			mr.StateEvents = eventsOf(3)
			w.onRequest(func(call call, _ int) *answer {
				if !strings.HasSuffix(call.Kind, "state_events") {
					return nil
				}
				a := pagedREST(mr.StateEvents, call.Query)
				delete(a.Header, "X-Total-Pages")
				if total != "" {
					a.Header["X-Total-Pages"] = total
				}
				return a
			})

			ct, err := c.Content(ctx, detectionOf(id, "opened"), 50)

			if ok {
				Expect(err).NotTo(HaveOccurred())
				Expect(ct.Events).To(HaveLen(3))
				return
			}
			Expect(err).To(MatchError(forge.ErrMalformed))
		},
		Entry("absent: one page", "", true),
		Entry("zero", "0", false),
		Entry("not a number", "abc", false),
		Entry("negative", "-1", false),
	)

	It("drops events it does not report: locked, an unknown action, a deleted label", func(ctx SpecContext) {
		mr.StateEvents = []map[string]any{stateEvent(1, "locked", "bob"), stateEvent(2, "merged", "bob")}
		mr.LabelEvents = []map[string]any{
			{"id": 1, "user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z", "action": "rename", "label": map[string]any{"name": "x"}},
			{"id": 2, "user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z", "action": "add", "label": nil},
		}

		ct, err := c.Content(ctx, detectionOf(id, "merged"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(Equal([]forge.Event{{Kind: forge.Merged, Actor: forge.Actor{Login: "bob", BotUnknown: true}}}))
	})

	It("marks the viewer's events", func(ctx SpecContext) {
		mr.StateEvents = []map[string]any{stateEvent(1, "closed", "NOTIFY")}

		ct, err := c.Content(ctx, detectionOf(id, "closed"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events[0].Actor.IsViewer).To(BeTrue())
	})

	It("forgets the least recently used merge request, one at a time", func(ctx SpecContext) {
		gitlab.SetMemoryCap(c, 2)
		a := w.add("grp/bulk-a", &mergeRequest{Project: 3, IID: 1, Head: head})
		b := w.add("grp/bulk-a", &mergeRequest{Project: 3, IID: 2, Head: head})
		third := w.add("grp/bulk-a", &mergeRequest{Project: 3, IID: 3, Head: head})
		read := func(id string) int {
			GinkgoHelper()
			before := len(restKinds(w))
			_, err := c.Content(ctx, detectionOf(id, "opened"), 50)
			Expect(err).NotTo(HaveOccurred())
			return len(restKinds(w)) - before
		}

		Expect(read(a)).To(Equal(2))
		Expect(read(b)).To(Equal(2))
		Expect(read(a)).To(Equal(0))
		Expect(read(third)).To(Equal(2))
		Expect(read(a)).To(Equal(0))
		clock = clock.Add(time.Minute)
		Expect(read(b)).To(Equal(2))
	})

	It("never requests a Link header's URL, even one off the API root", func(ctx SpecContext) {
		var offHost atomic.Int32
		other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { offHost.Add(1) }))
		DeferCleanup(other.Close)
		pages := map[string]recorded{}
		for _, n := range []string{"1", "2"} {
			pages[n] = recordedIn("06-events.json", func(r recorded) bool {
				return strings.HasSuffix(r.Path, "resource_state_events?per_page=2&page="+n)
			})
		}
		w.onRequest(func(call call, _ int) *answer {
			if !strings.HasSuffix(call.Kind, "state_events") {
				return nil
			}
			a := pages[call.Query.Get("page")].answer()
			a.Header["Link"] = strings.ReplaceAll(a.Header["Link"], "https://gitlab.instance.invalid:8943", other.URL)
			Expect(a.Header["Link"]).To(ContainSubstring(other.URL))
			return &a
		})

		ct, err := c.Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Events).To(HaveLen(4))
		Expect(offHost.Load()).To(BeZero())
		for _, call := range w.seen() {
			Expect(call.Query.Get("eventable_id")).To(BeEmpty())
		}
	})
})
