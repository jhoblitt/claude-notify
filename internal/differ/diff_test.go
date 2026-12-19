package differ_test

import (
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// addItems appends items to the read and its totals. An item with no
// creation time is created after everything already delivered.
func addItems(in *differ.Input, items ...forge.Item) {
	for _, it := range items {
		if it.CreatedAt.IsZero() {
			it.CreatedAt = now.Add(-30*time.Minute + time.Duration(len(in.Content.Items))*time.Second)
		}
		in.Content.Items = append(in.Content.Items, it)
		in.Content.Totals[it.Kind]++
	}
}

func addEvents(in *differ.Input, events ...forge.Event) {
	in.Content.Events = append(in.Content.Events, events...)
}

// inline is an inline comment by bob created well before anything else.
func inline(id string) forge.Item {
	return forge.Item{ID: id, Kind: forge.InlineComment, Actor: bob, CreatedAt: hourAgo.Add(-5 * time.Hour)}
}

// inlineWindow makes the read's inline-comment window hold i10 and i11, the
// two most recently updated of thirty, both already delivered.
func inlineWindow(in *differ.Input) {
	in.Prev.SeenItems["i10"] = time.Time{}
	in.Prev.SeenItems["i11"] = time.Time{}
	in.Prev.Totals[forge.InlineComment] = 30
	in.Content.Items = append(in.Content.Items, inline("i10"), inline("i11"))
	in.Content.Totals[forge.InlineComment] = 30
}

var _ = Describe("Diff", func() {
	DescribeTable("reports one change as its fact, and nothing once delivered",
		func(mutate func(*differ.Input), want []differ.Fact) {
			in := input(mutate)

			got, next := diff(in)

			Expect(got).To(Equal(want))

			in.Prev = next
			again, _ := diff(in)
			Expect(again).To(BeEmpty(), "the same state after delivery")
		},
		Entry("nothing changed", nil, []differ.Fact(nil)),
		Entry("closed by alice", func(in *differ.Input) {
			in.Cur.State = "CLOSED"
			addEvents(in, forge.Event{Kind: forge.Closed, Actor: alice})
		}, []differ.Fact{{Kind: differ.StateChanged, Thread: ref, Actor: alice, Value: "CLOSED"}}),
		Entry("merged by bob", func(in *differ.Input) {
			in.Cur.State = "MERGED"
			addEvents(in, forge.Event{Kind: forge.Merged, Actor: bob})
		}, []differ.Fact{{Kind: differ.StateChanged, Thread: ref, Actor: bob, Value: "MERGED"}}),
		Entry("reopened, actor from the latest reopen", func(in *differ.Input) {
			in.Prev.State = "CLOSED"
			addEvents(in,
				forge.Event{Kind: forge.Reopened, Actor: bob},
				forge.Event{Kind: forge.Closed, Actor: bob},
				forge.Event{Kind: forge.Reopened, Actor: alice},
			)
		}, []differ.Fact{{Kind: differ.StateChanged, Thread: ref, Actor: alice, Value: "OPEN"}}),
		Entry("state changed with no content read", func(in *differ.Input) {
			in.Cur.State = "CLOSED"
			in.Content = nil
		}, []differ.Fact{{Kind: differ.StateChanged, Thread: ref, Value: "CLOSED"}}),
		Entry("marked draft", func(in *differ.Input) {
			in.Cur.Draft = true
			addEvents(in, forge.Event{Kind: forge.ConvertedToDraft, Actor: me})
		}, []differ.Fact{{Kind: differ.DraftChanged, Thread: ref, Actor: me, Value: differ.ValueDraft}}),
		Entry("marked ready", func(in *differ.Input) {
			in.Prev.Draft = true
			addEvents(in, forge.Event{Kind: forge.ReadyForReview, Actor: alice})
		}, []differ.Fact{{Kind: differ.DraftChanged, Thread: ref, Actor: alice, Value: differ.ValueReady}}),
		Entry("review decision changed", func(in *differ.Input) {
			in.Cur.ReviewDecision = "CHANGES_REQUESTED"
		}, []differ.Fact{{Kind: differ.ReviewDecisionChanged, Thread: ref, Value: "CHANGES_REQUESTED"}}),
		Entry("a reviewer's latest review state changed", func(in *differ.Input) {
			in.Prev.ReviewStates["alice"] = "COMMENTED"
			addItems(in,
				forge.Item{ID: "r1", Kind: forge.Review, Actor: alice, ReviewState: "COMMENTED"},
				forge.Item{ID: "r2", Kind: forge.Review, Actor: alice, ReviewState: "CHANGES_REQUESTED", InlineCount: 3},
			)
		}, []differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: ref, Actor: alice, Value: "CHANGES_REQUESTED", Count: 3},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: alice, Count: 2, ItemKind: forge.Review},
		}),
		Entry("a new review with an unchanged state", func(in *differ.Input) {
			in.Prev.ReviewStates["alice"] = "COMMENTED"
			addItems(in, forge.Item{ID: "r1", Kind: forge.Review, Actor: alice, ReviewState: "COMMENTED"})
		}, []differ.Fact{{Kind: differ.ItemsAdded, Thread: ref, Actor: alice, Count: 1, ItemKind: forge.Review}}),
		Entry("a known review dismissed", func(in *differ.Input) {
			in.Prev.ReviewStates["alice"] = "APPROVED"
			in.Prev.SeenItems["r1"] = time.Time{}
			in.Prev.Totals[forge.Review] = 1
			in.Content.Items = append(in.Content.Items, forge.Item{
				ID: "r1", Kind: forge.Review, Actor: alice, ReviewState: "DISMISSED", CreatedAt: hourAgo.Add(-time.Minute),
			})
			in.Content.Totals[forge.Review] = 1
		}, []differ.Fact{{Kind: differ.ReviewStateChanged, Thread: ref, Actor: alice, Value: "DISMISSED"}}),
		Entry("a review submitted with inline comments drafted before the newest item", func(in *differ.Input) {
			addItems(in,
				forge.Item{ID: "i1", Kind: forge.InlineComment, Actor: bob, CreatedAt: hourAgo.Add(-time.Hour)},
				forge.Item{ID: "i2", Kind: forge.InlineComment, Actor: bob, CreatedAt: hourAgo.Add(-time.Hour)},
				forge.Item{ID: "r1", Kind: forge.Review, Actor: bob, ReviewState: "COMMENTED", InlineCount: 2},
			)
		}, []differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: ref, Actor: bob, Value: "COMMENTED", Count: 2},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Review},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 2, ItemKind: forge.InlineComment},
		}),
		// The inline-comment window holds two of thirty: i10 and i11 were
		// seen, the rest are older and never were.
		Entry("an old, never-seen inline comment edited into the window", func(in *differ.Input) {
			inlineWindow(in)
			in.Content.Items = append(in.Content.Items[:1],
				forge.Item{ID: "i5", Kind: forge.InlineComment, Actor: bob, CreatedAt: hourAgo.Add(-5 * time.Hour), EditedAt: now},
				inline("i11"),
			)
		}, []differ.Fact(nil)),
		Entry("an old, already-seen inline comment edited", func(in *differ.Input) {
			inlineWindow(in)
			in.Content.Items[1].EditedAt = now
		}, []differ.Fact{{Kind: differ.ItemsEdited, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.InlineComment}}),
		Entry("inline growth smaller than the unseen inline comments counts the newest of them", func(in *differ.Input) {
			inlineWindow(in)
			carol := forge.Actor{Login: "carol", Standing: "MEMBER"}
			older := inline("i8")
			newer := inline("i9")
			newer.Actor, newer.CreatedAt = carol, older.CreatedAt.Add(time.Minute)
			in.Content.Items = append(in.Content.Items, older, newer)
			in.Content.Totals[forge.InlineComment] = 31
		}, []differ.Fact{{Kind: differ.ItemsAdded, Thread: ref, Actor: forge.Actor{Login: "carol", Standing: "MEMBER"}, Count: 1, ItemKind: forge.InlineComment}}),
		Entry("an inline comment deleted, pulling an older one into the window", func(in *differ.Input) {
			inlineWindow(in)
			in.Content.Items = append(in.Content.Items[:1], inline("i9"), inline("i10"))
			in.Content.Totals[forge.InlineComment] = 29
		}, []differ.Fact{{Kind: differ.ItemsDeleted, Thread: ref, Count: 1, ItemKind: forge.InlineComment}}),
		Entry("labels complete again after a truncated read: replaced silently", func(in *differ.Input) {
			in.Prev.LabelsUnknown = true
			in.Cur.Labels = []string{"urgent", "bug"}
		}, []differ.Fact(nil)),
		Entry("labels truncated: nothing reported", func(in *differ.Input) {
			in.Cur.Labels = []string{"urgent"}
			in.Cur.LabelsTruncated = true
		}, []differ.Fact(nil)),
		Entry("the viewer's pending review", func(in *differ.Input) {
			in.Content.Items = append(in.Content.Items, forge.Item{
				ID: "r1", Kind: forge.Review, Actor: me, ReviewState: "PENDING",
			})
		}, []differ.Fact(nil)),
		Entry("new comments and inline comments, counted per author and kind", func(in *differ.Input) {
			addItems(in,
				forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob},
				forge.Item{ID: "i1", Kind: forge.InlineComment, Actor: alice},
				forge.Item{ID: "c3", Kind: forge.Comment, Actor: bob},
				forge.Item{ID: "i2", Kind: forge.InlineComment, Actor: alice},
			)
		}, []differ.Fact{
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 2, ItemKind: forge.Comment},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: alice, Count: 2, ItemKind: forge.InlineComment},
		}),
		Entry("a comment created in the same second as the newest one read", func(in *differ.Input) {
			addItems(in, forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: hourAgo})
		}, []differ.Fact{{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Comment}}),
		Entry("a known comment edited", func(in *differ.Input) {
			in.Content.Items[0].EditedAt = now.Add(-time.Minute)
		}, []differ.Fact{{Kind: differ.ItemsEdited, Thread: ref, Actor: alice, Count: 1, ItemKind: forge.Comment}}),
		Entry("a comment deleted", func(in *differ.Input) {
			in.Content.Items = nil
			in.Content.Totals[forge.Comment] = 0
		}, []differ.Fact{{Kind: differ.ItemsDeleted, Thread: ref, Count: 1, ItemKind: forge.Comment}}),
		Entry("edit, new and deleted in one cycle with an unchanged total", func(in *differ.Input) {
			in.Prev.SeenItems["c2"] = time.Time{}
			in.Prev.Totals[forge.Comment] = 2
			in.Content.Items = []forge.Item{
				{ID: "c1", Kind: forge.Comment, Actor: alice, CreatedAt: hourAgo, EditedAt: now.Add(-time.Minute)},
				{ID: "c3", Kind: forge.Comment, Actor: bob, CreatedAt: now.Add(-time.Minute)},
			}
			in.Content.Totals[forge.Comment] = 2
		}, []differ.Fact{
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Comment},
			{Kind: differ.ItemsEdited, Thread: ref, Actor: alice, Count: 1, ItemKind: forge.Comment},
			{Kind: differ.ItemsDeleted, Thread: ref, Count: 1, ItemKind: forge.Comment},
		}),
		Entry("a deletion pulls an older, never-seen item into the window", func(in *differ.Input) {
			// Seen c2 and c3 of three; c3 deleted; the window of two now
			// holds c1 and c2.
			c2At, c3At := hourAgo.Add(-time.Hour), hourAgo
			in.Prev.SeenItems = map[string]time.Time{"c2": {}, "c3": {}}
			in.Prev.Totals[forge.Comment] = 3
			in.Prev.NewestItemAt = c3At
			in.Content.Items = []forge.Item{
				{ID: "c1", Kind: forge.Comment, Actor: bob, CreatedAt: c2At.Add(-time.Hour)},
				{ID: "c2", Kind: forge.Comment, Actor: alice, CreatedAt: c2At},
			}
			in.Content.Totals[forge.Comment] = 2
		}, []differ.Fact{{Kind: differ.ItemsDeleted, Thread: ref, Count: 1, ItemKind: forge.Comment}}),
		Entry("a long quiet thread whose window does not hold every item", func(in *differ.Input) {
			in.Prev.Totals[forge.Comment] = 50
			in.Content.Totals[forge.Comment] = 50
			in.Content.Overflow = true
		}, []differ.Fact(nil)),
		Entry("growth the window holds in full", func(in *differ.Input) {
			in.Prev.Totals[forge.Comment] = 50
			in.Content.Totals[forge.Comment] = 50
			in.Content.Overflow = true
			addItems(in, forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob})
		}, []differ.Fact{{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Comment}}),
		Entry("growth larger than the window", func(in *differ.Input) {
			addItems(in,
				forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob},
				forge.Item{ID: "i1", Kind: forge.InlineComment, Actor: bob},
			)
			in.Content.Totals[forge.Comment] = 5
			in.Content.Totals[forge.InlineComment] = 3
			in.Content.Overflow = true
		}, []differ.Fact{
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Comment},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.InlineComment},
			{Kind: differ.ActivityUnexamined, Thread: ref, Count: 5},
		}),
		Entry("labels added and removed, grouped by actor", func(in *differ.Input) {
			in.Cur.Labels = []string{"urgent", "wip", "area/ci"}
			addEvents(in,
				forge.Event{Kind: forge.Labeled, Actor: alice, Name: "urgent"},
				forge.Event{Kind: forge.Labeled, Actor: me, Name: "wip"},
				forge.Event{Kind: forge.Labeled, Actor: alice, Name: "area/ci"},
				forge.Event{Kind: forge.Unlabeled, Actor: bob, Name: "bug"},
			)
		}, []differ.Fact{
			{Kind: differ.LabelsAdded, Thread: ref, Actor: alice, Names: []string{"area/ci", "urgent"}},
			{Kind: differ.LabelsAdded, Thread: ref, Actor: me, Names: []string{"wip"}},
			{Kind: differ.LabelsRemoved, Thread: ref, Actor: bob, Names: []string{"bug"}},
		}),
		Entry("a label added with no event naming who", func(in *differ.Input) {
			in.Cur.Labels = []string{"bug", "urgent"}
			addEvents(in, forge.Event{Kind: forge.Unlabeled, Actor: alice, Name: "urgent"})
		}, []differ.Fact{{Kind: differ.LabelsAdded, Thread: ref, Names: []string{"urgent"}}}),
		Entry("a label older than any event removed, with no content read", func(in *differ.Input) {
			in.Cur.Labels = nil
			in.Content = nil
		}, []differ.Fact{{Kind: differ.LabelsRemoved, Thread: ref, Names: []string{"bug"}}}),
		Entry("a label added and removed within one cycle", func(in *differ.Input) {
			addEvents(in,
				forge.Event{Kind: forge.Labeled, Actor: alice, Name: "urgent"},
				forge.Event{Kind: forge.Unlabeled, Actor: alice, Name: "urgent"},
			)
		}, []differ.Fact(nil)),
		Entry("head changed by an ordinary push", func(in *differ.Input) {
			in.Cur.HeadOID = "head2"
			addEvents(in, forge.Event{Kind: forge.Committed, Actor: alice, Name: "head2"})
		}, []differ.Fact{{Kind: differ.HeadChanged, Thread: ref, Value: differ.ValuePushed, HeadOID: "head2"}}),
		Entry("head changed by a force-push names the pusher", func(in *differ.Input) {
			in.Cur.HeadOID = "head2"
			addEvents(in, forge.Event{Kind: forge.ForcePushed, Actor: bob, After: "head2"})
		}, []differ.Fact{{Kind: differ.HeadChanged, Thread: ref, Actor: bob, Value: differ.ValueForcePushed, HeadOID: "head2"}}),
		Entry("a force-push to an earlier head does not name the latest pusher", func(in *differ.Input) {
			in.Cur.HeadOID = "head3"
			addEvents(in, forge.Event{Kind: forge.ForcePushed, Actor: bob, After: "head2"})
		}, []differ.Fact{{Kind: differ.HeadChanged, Thread: ref, Value: differ.ValuePushed, HeadOID: "head3"}}),
		Entry("thread became unreadable", func(in *differ.Input) {
			in.Cur = forge.Detection{Ref: ref, Err: errors.New("not found")}
			in.Content = nil
		}, []differ.Fact{{Kind: differ.ThreadUnreadable, Thread: ref}}),
	)

	It("leaves the delivered labels alone while the label set is truncated", func() {
		in := input(func(in *differ.Input) {
			in.Cur.Labels = []string{"urgent"}
			in.Cur.LabelsTruncated = true
		})

		_, next := diff(in)

		Expect(next.Labels).To(Equal([]string{"bug"}))
		Expect(next.LabelsUnknown).To(BeTrue())
	})

	It("replaces labels last read truncated with the next complete set", func() {
		in := input(func(in *differ.Input) {
			in.Prev.LabelsUnknown = true
			in.Cur.Labels = []string{"urgent", "bug"}
		})

		_, next := diff(in)

		Expect(next.Labels).To(Equal([]string{"bug", "urgent"}))
		Expect(next.LabelsUnknown).To(BeFalse())
	})

	It("counts a review once, when it is submitted, though GitHub's total includes it while pending", func() {
		in := input(func(in *differ.Input) {
			in.Content.Items = append(in.Content.Items, forge.Item{
				ID: "r1", Kind: forge.Review, Actor: me, ReviewState: "PENDING",
			})
			in.Content.Totals[forge.Review] = 1
		})

		got, next := diff(in)
		Expect(got).To(BeEmpty(), "draft review started")
		Expect(next.SeenItems).NotTo(HaveKey("r1"))
		Expect(next.Totals).To(HaveKeyWithValue(forge.Review, 0))

		in.Prev = next
		in.Content.Items[1] = forge.Item{ID: "r1", Kind: forge.Review, Actor: me, ReviewState: "APPROVED", CreatedAt: now}
		got, _ = diff(in)
		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: ref, Actor: me, Value: "APPROVED"},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: me, Count: 1, ItemKind: forge.Review},
		}))
	})

	It("states the level again when a thread reported unreadable is read, and keeps what was delivered", func() {
		in := input(func(in *differ.Input) {
			in.Prev.Unreadable = true
			in.Cur.State = "CLOSED"
			addEvents(in, forge.Event{Kind: forge.Closed, Actor: alice})
		})

		got, next := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{
				Kind: differ.LevelStated, Thread: ref, Value: "CLOSED", ReviewDecision: "REVIEW_REQUIRED",
				HeadOID: "head1", CI: differ.CIStateUnknown,
			},
			{Kind: differ.StateChanged, Thread: ref, Actor: alice, Value: "CLOSED"},
		}))
		Expect(next.Unreadable).To(BeFalse())
		Expect(next.Labels).To(Equal([]string{"bug"}))

		in.Prev = next
		again, _ := diff(in)
		Expect(again).To(BeEmpty())
	})

	It("keeps the delivered state while the thread is unreadable", func() {
		in := input(func(in *differ.Input) {
			in.Cur = forge.Detection{Ref: ref, Err: errors.New("not found")}
			in.Content = nil
		})

		_, next := diff(in)

		want := in.Prev
		want.Unreadable = true
		Expect(next).To(Equal(want))
	})

	It("records every item id it has seen and the newest creation time", func() {
		in := input(func(in *differ.Input) {
			in.Content.Items = []forge.Item{{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: now}}
			in.Content.Totals[forge.Comment] = 2
		})

		_, next := diff(in)

		Expect(next.SeenItems).To(Equal(map[string]time.Time{"c1": {}, "c2": {}}))
		Expect(next.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 2}))
		Expect(next.NewestItemAt).To(Equal(now))
	})

	It("carries items and review states over when no content read happened", func() {
		in := input(func(in *differ.Input) {
			in.Prev.ReviewStates["alice"] = "APPROVED"
			in.Content = nil
		})

		got, next := diff(in)

		Expect(got).To(BeEmpty())
		Expect(next.SeenItems).To(Equal(in.Prev.SeenItems))
		Expect(next.Totals).To(Equal(in.Prev.Totals))
		Expect(next.NewestItemAt).To(Equal(hourAgo))
		Expect(next.ReviewStates).To(Equal(map[string]string{"alice": "APPROVED"}))
	})

	It("does not modify the previous state it was given", func() {
		in := input(func(in *differ.Input) {
			in.Cur.HeadOID = "head2"
			in.Cur.Labels = []string{"urgent"}
			in.Prev.FailingChecks = []string{"unit"}
			addItems(in, forge.Item{ID: "r1", Kind: forge.Review, Actor: alice, ReviewState: "APPROVED"})
			addEvents(in, forge.Event{Kind: forge.Labeled, Actor: alice, Name: "urgent"})
		})
		before := input(func(in *differ.Input) { in.Prev.FailingChecks = []string{"unit"} }).Prev

		_, _ = diff(in)

		Expect(in.Prev).To(Equal(before))
	})

	Describe("a baseline", func() {
		var in differ.Input

		BeforeEach(func() {
			in = input(func(in *differ.Input) {
				in.HavePrev = false
				in.Prev = differ.Delivered{}
				in.Cur.Draft = true
				in.Cur.Labels = []string{"bug", "area/ci"}
				addItems(in,
					forge.Item{ID: "r1", Kind: forge.Review, Actor: alice, ReviewState: "APPROVED", CreatedAt: now.Add(-2 * time.Hour)},
					forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: now.Add(-time.Minute), EditedAt: now},
				)
				addEvents(in, forge.Event{Kind: forge.ForcePushed, Actor: bob, After: "head1"})
				in.Content.Totals[forge.Comment] = 40
				in.Checks = []forge.Check{failed("unit"), running("e2e"), passed("lint")}
			})
		})

		It("produces exactly one fact stating the whole level", func() {
			got, _ := diff(in)

			Expect(got).To(Equal([]differ.Fact{{
				Kind: differ.LevelStated, Thread: ref, Value: "OPEN", Draft: true,
				ReviewDecision: "REVIEW_REQUIRED", HeadOID: "head1",
				CI: differ.CIStateFailing, Names: []string{"unit"}, Count: 1,
			}}))
		})

		It("records the current level, CI included, so nothing is replayed", func() {
			_, next := diff(in)

			Expect(next).To(Equal(differ.Delivered{
				State:          "OPEN",
				ReviewDecision: "REVIEW_REQUIRED",
				HeadOID:        "head1",
				Draft:          true,
				SeenItems:      map[string]time.Time{"c1": {}, "r1": {}, "c2": now},
				Totals:         map[forge.ItemKind]int{forge.Comment: 40, forge.Review: 1},
				Labels:         []string{"area/ci", "bug"},
				ReviewStates:   map[string]string{"alice": "APPROVED"},
				NewestItemAt:   now.Add(-time.Minute),
				FailingChecks:  []string{"unit"},
				HeadChecks:     []string{"e2e", "lint", "unit"},
			}))

			in.HavePrev = true
			in.Prev = next
			again, _ := diff(in)
			Expect(again).To(BeEmpty())
		})

		It("on an all-green head records green as delivered", func() {
			in.Checks = []forge.Check{passed("unit"), passed("lint"), awaitApproval("deploy")}

			got, next := diff(in)

			Expect(got).To(HaveExactElements(SatisfyAll(
				HaveField("CI", differ.CIStateGreen),
				HaveField("Count", 1),
				HaveField("Names", BeEmpty()),
			)))
			Expect(next.GreenReported).To(BeTrue())
			Expect(next.GreenSince).To(Equal(now))

			in.HavePrev = true
			in.Prev = next
			in.Now = now.Add(time.Hour)
			again, _ := diff(in)
			Expect(again).To(BeEmpty())
		})

		It("on a head with checks still running states CI as pending", func() {
			in.Checks = []forge.Check{passed("unit"), running("e2e")}

			got, next := diff(in)

			Expect(got).To(HaveExactElements(HaveField("CI", differ.CIStatePending)))
			Expect(next.GreenReported).To(BeFalse())
		})

		DescribeTable("states the head's CI summary",
			func(checks []forge.Check, want string) {
				in.Checks = checks

				got, _ := diff(in)

				Expect(got).To(HaveExactElements(HaveField("CI", want)))
			},
			Entry("no check has reported", []forge.Check{}, differ.CIStateNoChecks),
			Entry("a check queued", []forge.Check{queued("unit")}, differ.CIStatePending),
			Entry("a check running", []forge.Check{running("unit")}, differ.CIStatePending),
			Entry("a check awaiting approval", []forge.Check{awaitApproval("deploy")}, differ.CIStatePending),
			Entry("a check failing", []forge.Check{failed("unit")}, differ.CIStateFailing),
			Entry("every check passed", []forge.Check{passed("unit")}, differ.CIStateGreen),
		)

		It("without a CI read states CI as unknown", func() {
			in.Checks = nil

			got, next := diff(in)

			Expect(got).To(HaveExactElements(HaveField("CI", differ.CIStateUnknown)))
			Expect(next.HeadChecks).To(BeEmpty())
		})

		It("of an issue, which has no head, states no CI", func() {
			in.Cur.Kind = forge.Issue
			in.Cur.HeadOID = ""
			in.Checks = nil

			got, _ := diff(in)

			Expect(got).To(HaveExactElements(HaveField("CI", "")))
		})

		It("with a truncated label set records the labels as unknown", func() {
			in.Cur.LabelsTruncated = true

			_, next := diff(in)
			Expect(next.LabelsUnknown).To(BeTrue())

			in.HavePrev = true
			in.Prev = next
			in.Cur.LabelsTruncated = false
			in.Cur.Labels = append(in.Cur.Labels, "older")
			again, next := diff(in)
			Expect(again).To(BeEmpty(), "a label there all along is not news")
			Expect(next.Labels).To(Equal([]string{"area/ci", "bug", "older"}))
		})

		It("treats a record that never stated a level as a baseline", func() {
			in.HavePrev = true
			in.Prev = differ.Delivered{Unreadable: true}

			got, _ := diff(in)

			Expect(got).To(HaveExactElements(HaveField("Kind", differ.LevelStated)))
		})

		It("of an unreadable thread reports it unreadable instead", func() {
			in.Cur = forge.Detection{Ref: ref, Err: errors.New("not found")}

			got, next := diff(in)

			Expect(got).To(Equal([]differ.Fact{{Kind: differ.ThreadUnreadable, Thread: ref}}))
			Expect(next).To(Equal(differ.Delivered{Unreadable: true}))
		})
	})

	It("clones a delivered state without sharing any map or slice", func() {
		orig := differ.Delivered{
			SeenItems:      map[string]time.Time{"c1": {}},
			Totals:         map[forge.ItemKind]int{forge.Comment: 1},
			Labels:         []string{"bug"},
			FailingChecks:  []string{"unit"},
			ReviewStates:   map[string]string{"alice": "APPROVED"},
			HeadChecks:     []string{"unit"},
			PrevHeadChecks: []string{"lint"},
		}
		want := differ.Delivered{
			SeenItems:      map[string]time.Time{"c1": {}},
			Totals:         map[forge.ItemKind]int{forge.Comment: 1},
			Labels:         []string{"bug"},
			FailingChecks:  []string{"unit"},
			ReviewStates:   map[string]string{"alice": "APPROVED"},
			HeadChecks:     []string{"unit"},
			PrevHeadChecks: []string{"lint"},
		}

		c := orig.Clone()
		Expect(c).To(Equal(orig))
		c.SeenItems["c2"] = now
		c.Totals[forge.Comment] = 9
		c.Labels[0] = "x"
		c.FailingChecks[0] = "x"
		c.ReviewStates["alice"] = "x"
		c.HeadChecks[0] = "x"
		c.PrevHeadChecks[0] = "x"

		Expect(orig).To(Equal(want))
	})
})

// Forge timestamps are whole seconds, so two items can share one creation
// time and a read can fall between them.
var _ = Describe("Diff of an item created in the same second as the newest one read", func() {
	It("reports the second of two comments made in one second as added, by its author", func() {
		in := input(func(in *differ.Input) {
			addItems(in, forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: hourAgo})
		})

		got, next := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Comment},
		}), "explained by the addition, not reported as unexamined activity")
		Expect(next.NewestItemAt).To(Equal(hourAgo))
	})

	It("reports it as added where the read gives no total for its kind", func() {
		in := toyInput(func(in *differ.Input) {
			in.Prev.Totals = nil
			in.Content.Totals = nil
			in.Content.Items = append(in.Content.Items, forge.Item{ID: "n2", Kind: forge.Comment, Actor: ben, CreatedAt: hourAgo})
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ben, Count: 1, ItemKind: forge.Comment},
		}))
	})

	It("still does not report an unseen item one second older as added", func() {
		in := input(func(in *differ.Input) {
			addItems(in, forge.Item{ID: "c0", Kind: forge.Comment, Actor: bob, CreatedAt: hourAgo.Add(-time.Second)})
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{{Kind: differ.ActivityUnexamined, Thread: ref, Count: 1}}))
	})

	It("does not report a known item at the same instant again", func() {
		in := input(func(in *differ.Input) {
			in.Prev.SeenItems["c2"] = time.Time{}
			in.Prev.Totals[forge.Comment] = 2
			addItems(in, forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: hourAgo})
		})

		got, _ := diff(in)

		Expect(got).To(BeEmpty())
	})

	// The inline-comment window holds i10 and i11 of thirty, all created in
	// the second the newest item read was, as a large review's are.
	tiedWindow := func(in *differ.Input) {
		inlineWindow(in)
		for i := range in.Content.Items {
			if in.Content.Items[i].Kind == forge.InlineComment {
				in.Content.Items[i].CreatedAt = hourAgo
			}
		}
	}
	tied := func(id string) forge.Item {
		it := inline(id)
		it.CreatedAt = hourAgo
		return it
	}

	It("reports only the deletion when it pulls items of that second into the window", func() {
		in := input(func(in *differ.Input) {
			tiedWindow(in)
			in.Content.Items = append(in.Content.Items[:1], tied("i8"), tied("i9"))
			in.Content.Totals[forge.InlineComment] = 28
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{{Kind: differ.ItemsDeleted, Thread: ref, Count: 2, ItemKind: forge.InlineComment}}))
	})

	It("reports nothing for a comment of that second whose id changed", func() {
		in := input(func(in *differ.Input) {
			in.Content.Items[0].ID = "c1-renamed"
		})

		got, _ := diff(in)

		Expect(got).To(BeEmpty())
	})

	It("judges each kind's ties by that kind's own total", func() {
		in := input(func(in *differ.Input) {
			tiedWindow(in)
			in.Content.Items = append(in.Content.Items,
				tied("i8"), tied("i12"),
				forge.Item{ID: "r1", Kind: forge.Review, Actor: bob, ReviewState: "COMMENTED", InlineCount: 1, CreatedAt: hourAgo},
			)
			in.Content.Totals[forge.InlineComment] = 31
			in.Content.Totals[forge.Review] = 1
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: ref, Actor: bob, Value: "COMMENTED", Count: 1},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.Review},
			{Kind: differ.ItemsAdded, Thread: ref, Actor: bob, Count: 1, ItemKind: forge.InlineComment},
		}))
	})

	It("lets ties and items submitted late share one kind's growth, ties first, the one read last first", func() {
		carol := forge.Actor{Login: "carol", Standing: "MEMBER"}
		dave := forge.Actor{Login: "dave", Standing: "MEMBER"}
		in := input(func(in *differ.Input) {
			tiedWindow(in)
			older := inline("i5")
			older.Actor = carol
			last := tied("i12")
			last.Actor = dave
			in.Content.Items = append(in.Content.Items, older, tied("i8"), last)
			in.Content.Totals[forge.InlineComment] = 31
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: ref, Actor: dave, Count: 1, ItemKind: forge.InlineComment},
		}))
	})

	It("counts every tie where the read gives no total for its kind", func() {
		in := toyInput(func(in *differ.Input) {
			in.Prev.Totals = nil
			in.Content.Totals = nil
			in.Content.Items = append(in.Content.Items,
				forge.Item{ID: "n2", Kind: forge.Comment, Actor: ben, CreatedAt: hourAgo},
				forge.Item{ID: "n3", Kind: forge.Comment, Actor: ben, CreatedAt: hourAgo},
			)
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ben, Count: 2, ItemKind: forge.Comment},
		}))
	})

	// GitLab's approvals are reviews made at no known time; a record that has
	// seen no comment has no newest item either.
	It("does not count an item with no creation time as added when no item was read before", func() {
		in := toyInput(func(in *differ.Input) {
			in.Prev.SeenItems = map[string]time.Time{}
			in.Prev.Totals = nil
			in.Prev.NewestItemAt = time.Time{}
			in.Content.Items = []forge.Item{{ID: "v-ann", Kind: forge.Review, Actor: ann, ReviewState: "aye"}}
			in.Content.Totals = nil
		})

		got, next := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: toyRef, Actor: ann, Value: "aye"},
		}))
		Expect(next.SeenItems).To(HaveKey("v-ann"))
	})

	It("baselines two comments made in one second as before", func() {
		in := input(func(in *differ.Input) {
			in.HavePrev = false
			in.Prev = differ.Delivered{}
			addItems(in, forge.Item{ID: "c2", Kind: forge.Comment, Actor: bob, CreatedAt: hourAgo})
		})

		got, next := diff(in)

		Expect(got).To(Equal([]differ.Fact{{
			Kind: differ.LevelStated, Thread: ref, Value: "OPEN", ReviewDecision: "REVIEW_REQUIRED",
			HeadOID: "head1", CI: differ.CIStateUnknown,
		}}))
		Expect(next.SeenItems).To(Equal(map[string]time.Time{"c1": {}, "c2": {}}))
		Expect(next.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 2}))
		Expect(next.NewestItemAt).To(Equal(hourAgo))
	})
})

var _ = Describe("Diff with a verdict withdrawn by absence", func() {
	voter := func(login string) forge.Actor { return forge.Actor{Login: login, Standing: "deckhand"} }
	// vote is login's review, made at no known time, as GitLab's approvals
	// are.
	vote := func(login, state string) forge.Item {
		return forge.Item{ID: "v-" + login, Kind: forge.Review, Actor: voter(login), ReviewState: state}
	}
	// record makes the record hold each login's review state, its review
	// already seen.
	record := func(in *differ.Input, states map[string]string) {
		in.Prev.ReviewStates = states
		for login := range states {
			in.Prev.SeenItems["v-"+login] = time.Time{}
		}
	}
	// voted is a toy proposal, whose declaration withdraws an aye as a nay,
	// recording ayes by alice and bob, and read completely with bob's aye
	// alone and no review total, as GitLab reports none. mutate applies the
	// change under test.
	voted := func(mutate func(*differ.Input)) differ.Input {
		return toyInput(func(in *differ.Input) {
			amendToy(in, func(d *forge.Declaration) {
				d.Withdrawal = &forge.Withdrawal{Of: []string{"aye"}, As: "nay"}
			})
			record(in, map[string]string{"alice": "aye", "bob": "aye"})
			in.Content.Items = append(in.Content.Items, vote("bob", "aye"))
			in.Content.ReviewsComplete = true
			if mutate != nil {
				mutate(in)
			}
		})
	}
	withdrawn := func(login string) differ.Fact {
		return differ.Fact{Kind: differ.ReviewStateChanged, Thread: toyRef, Actor: forge.Actor{Login: login}, Value: "nay"}
	}

	DescribeTable("reports a missing reviewer's verdict withdrawn only from a complete read",
		func(mutate func(*differ.Input), want []differ.Fact, wantStates map[string]string) {
			got, next := diff(voted(mutate))

			Expect(got).To(Equal(want))
			Expect(next.ReviewStates).To(Equal(wantStates))
		},
		Entry("a missing aye, its reviewer named by login alone", nil,
			[]differ.Fact{withdrawn("alice")},
			map[string]string{"alice": "nay", "bob": "aye"}),
		Entry("every missing aye, in order of login", func(in *differ.Input) {
			record(in, map[string]string{"erin": "aye", "bob": "aye", "dave": "aye", "alice": "aye"})
		},
			[]differ.Fact{withdrawn("alice"), withdrawn("dave"), withdrawn("erin")},
			map[string]string{"alice": "nay", "bob": "aye", "dave": "nay", "erin": "nay"}),
		Entry("nothing from a read that may lack reviews", func(in *differ.Input) {
			in.Content.ReviewsComplete = false
		},
			[]differ.Fact(nil),
			map[string]string{"alice": "aye", "bob": "aye"}),
		Entry("nothing for a missing verdict the declaration does not withdraw", func(in *differ.Input) {
			record(in, map[string]string{"bob": "aye", "carol": "nay"})
		},
			[]differ.Fact(nil),
			map[string]string{"bob": "aye", "carol": "nay"}),
		Entry("nothing with the toy unamended", func(in *differ.Input) {
			decl := toy.New().Declaration()
			in.Decl = &decl
		},
			[]differ.Fact(nil),
			map[string]string{"alice": "aye", "bob": "aye"}),
	)

	It("reports a verdict given again after its withdrawal as a review-state change, not an item", func() {
		in := voted(nil)
		got, next := diff(in)
		Expect(got).To(Equal([]differ.Fact{withdrawn("alice")}))

		in.Prev = next
		in.Content.Items = append(in.Content.Items, vote("alice", "aye"))
		got, _ = diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: toyRef, Actor: voter("alice"), Value: "aye"},
		}))
	})
})
