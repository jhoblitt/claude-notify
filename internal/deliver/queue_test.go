package deliver_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

func fact(kind differ.FactKind, n int, mutate ...func(*differ.Fact)) differ.Fact {
	f := differ.Fact{Kind: kind, Thread: ref(n)}
	for _, m := range mutate {
		m(&f)
	}
	return f
}

func value(v string) func(*differ.Fact) { return func(f *differ.Fact) { f.Value = v } }
func actor(a forge.Actor) func(*differ.Fact) {
	return func(f *differ.Fact) { f.Actor = a }
}
func count(n int) func(*differ.Fact) { return func(f *differ.Fact) { f.Count = n } }
func itemKind(k forge.ItemKind) func(*differ.Fact) {
	return func(f *differ.Fact) { f.ItemKind = k }
}
func names(ns ...string) func(*differ.Fact) { return func(f *differ.Fact) { f.Names = ns } }
func onHead(oid string) func(*differ.Fact)  { return func(f *differ.Fact) { f.HeadOID = oid } }

var _ = Describe("the queue", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.start()
	})

	DescribeTable("folds each cycle's facts into the waiting ones",
		func(cycles [][]policy.Decision, want []differ.Fact) {
			for _, ds := range cycles {
				h.offer(s1, ds...)
			}
			Expect(h.reg.Pending(s1)).To(Equal(want))
		},
		Entry("a newer state replaces the older one in its place",
			[][]policy.Decision{
				{hold(state(1, "CLOSED")), hold(comments(1, bob, 1))},
				{hold(state(1, "OPEN"))},
			},
			[]differ.Fact{state(1, "OPEN"), comments(1, bob, 1)}),
		Entry("a newer draft change replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.DraftChanged, 1, value(differ.ValueDraft)))},
				{hold(fact(differ.DraftChanged, 1, value(differ.ValueReady)))},
			},
			[]differ.Fact{fact(differ.DraftChanged, 1, value(differ.ValueReady))}),
		Entry("a newer review decision replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.ReviewDecisionChanged, 1, value("CHANGES_REQUESTED")))},
				{hold(fact(differ.ReviewDecisionChanged, 1, value("APPROVED")))},
			},
			[]differ.Fact{fact(differ.ReviewDecisionChanged, 1, value("APPROVED"))}),
		Entry("a newer head replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.HeadChanged, 1, onHead(head1), value(differ.ValuePushed)))},
				{hold(fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)))},
			},
			[]differ.Fact{fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed))}),
		Entry("a reviewer's newer review state replaces that reviewer's older one only",
			[][]policy.Decision{
				{
					hold(fact(differ.ReviewStateChanged, 1, actor(alice), value("COMMENTED"))),
					hold(fact(differ.ReviewStateChanged, 1, actor(bob), value("COMMENTED"))),
				},
				{hold(fact(differ.ReviewStateChanged, 1, actor(alice), value("APPROVED")))},
			},
			[]differ.Fact{
				fact(differ.ReviewStateChanged, 1, actor(alice), value("APPROVED")),
				fact(differ.ReviewStateChanged, 1, actor(bob), value("COMMENTED")),
			}),
		Entry("a newer thread-unreadable fact replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.ThreadUnreadable, 1))},
				{hold(fact(differ.ThreadUnreadable, 1))},
			},
			[]differ.Fact{fact(differ.ThreadUnreadable, 1)}),
		Entry("a newer level replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.LevelStated, 1, value("OPEN")))},
				{hold(fact(differ.LevelStated, 1, value("MERGED")))},
			},
			[]differ.Fact{fact(differ.LevelStated, 1, value("MERGED"))}),
		Entry("a newer binding change replaces the older one",
			[][]policy.Decision{
				{hold(fact(differ.BindingChanged, 1, value("a")))},
				{hold(fact(differ.BindingChanged, 1, value("b")))},
			},
			[]differ.Fact{fact(differ.BindingChanged, 1, value("b"))}),
		Entry("the newest CI fact replaces every other one of the thread",
			[][]policy.Decision{
				{hold(ciFailing(1, head1, "unit"))},
				{hold(fact(differ.CIPassed, 1, onHead(head1)))},
			},
			[]differ.Fact{fact(differ.CIPassed, 1, onHead(head1))}),
		Entry("a head change removes waiting CI facts for any other head",
			[][]policy.Decision{
				{hold(ciFailing(1, head1, "unit")), hold(comments(1, bob, 1)), hold(ciFailing(2, head1, "unit"))},
				{hold(fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)))},
			},
			[]differ.Fact{
				comments(1, bob, 1),
				ciFailing(2, head1, "unit"),
				fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)),
			}),
		Entry("a head change keeps waiting CI facts for its own head",
			[][]policy.Decision{
				{hold(ciFailing(1, head2, "unit"))},
				{hold(fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)))},
			},
			[]differ.Fact{
				ciFailing(1, head2, "unit"),
				fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)),
			}),
		Entry("a level statement removes a waiting thread-unreadable fact",
			[][]policy.Decision{
				{hold(fact(differ.ThreadUnreadable, 1))},
				{hold(fact(differ.LevelStated, 1, value("OPEN")))},
			},
			[]differ.Fact{fact(differ.LevelStated, 1, value("OPEN"))}),
		Entry("item counts add per kind of fact, kind of item and author",
			[][]policy.Decision{
				{
					hold(comments(1, alice, 2)),
					hold(fact(differ.ItemsAdded, 1, actor(alice), count(1), itemKind(forge.Review))),
					hold(comments(1, bob, 1)),
					hold(fact(differ.ItemsEdited, 1, actor(alice), count(1), itemKind(forge.Comment))),
				},
				{
					hold(comments(1, alice, 3)),
					hold(fact(differ.ItemsEdited, 1, actor(alice), count(4), itemKind(forge.Comment))),
				},
			},
			[]differ.Fact{
				comments(1, alice, 5),
				fact(differ.ItemsAdded, 1, actor(alice), count(1), itemKind(forge.Review)),
				comments(1, bob, 1),
				fact(differ.ItemsEdited, 1, actor(alice), count(5), itemKind(forge.Comment)),
			}),
		Entry("deleted counts add per kind of item",
			[][]policy.Decision{
				{hold(fact(differ.ItemsDeleted, 1, count(1), itemKind(forge.Comment)))},
				{
					hold(fact(differ.ItemsDeleted, 1, count(2), itemKind(forge.Comment))),
					hold(fact(differ.ItemsDeleted, 1, count(1), itemKind(forge.Review))),
				},
			},
			[]differ.Fact{
				fact(differ.ItemsDeleted, 1, count(3), itemKind(forge.Comment)),
				fact(differ.ItemsDeleted, 1, count(1), itemKind(forge.Review)),
			}),
		Entry("unexamined counts add",
			[][]policy.Decision{
				{hold(fact(differ.ActivityUnexamined, 1, count(10)))},
				{hold(fact(differ.ActivityUnexamined, 1, count(5)))},
			},
			[]differ.Fact{fact(differ.ActivityUnexamined, 1, count(15))}),
		Entry("label names merge per kind and author",
			[][]policy.Decision{
				{
					hold(fact(differ.LabelsAdded, 1, actor(alice), names("bug", "ci"))),
					hold(fact(differ.LabelsRemoved, 1, actor(alice), names("wip"))),
				},
				{
					hold(fact(differ.LabelsAdded, 1, actor(alice), names("ci", "p1"))),
					hold(fact(differ.LabelsAdded, 1, actor(bob), names("docs"))),
				},
			},
			[]differ.Fact{
				fact(differ.LabelsAdded, 1, actor(alice), names("bug", "ci", "p1")),
				fact(differ.LabelsRemoved, 1, actor(alice), names("wip")),
				fact(differ.LabelsAdded, 1, actor(bob), names("docs")),
			}),
		Entry("a folded fact is a wake fact when the older part was",
			[][]policy.Decision{
				{wake(state(1, "CLOSED"))},
				{hold(state(1, "OPEN"))},
			},
			[]differ.Fact{woken(state(1, "OPEN"))}),
		Entry("a folded fact is a wake fact when the newer part was",
			[][]policy.Decision{
				{hold(comments(1, alice, 1))},
				{wake(comments(1, alice, 1))},
			},
			[]differ.Fact{woken(comments(1, alice, 2))}),
		Entry("a suppressed fact removes the waiting fact it would have replaced and is not queued",
			[][]policy.Decision{
				{wake(fact(differ.DraftChanged, 1, value(differ.ValueReady))), hold(comments(1, bob, 1))},
				{suppress(fact(differ.DraftChanged, 1, value(differ.ValueDraft)))},
			},
			[]differ.Fact{comments(1, bob, 1)}),
		Entry("a suppressed fact with nothing to replace leaves the queue as it was",
			[][]policy.Decision{
				{hold(comments(1, bob, 1))},
				{suppress(fact(differ.LabelsAdded, 1, names("mine")))},
			},
			[]differ.Fact{comments(1, bob, 1)}),
		Entry("a suppressed head change still removes CI facts for another head",
			[][]policy.Decision{
				{hold(ciFailing(1, head1, "unit"))},
				{suppress(fact(differ.HeadChanged, 1, onHead(head2), value(differ.ValuePushed)))},
			},
			[]differ.Fact(nil)),
		Entry("facts of different threads never fold",
			[][]policy.Decision{
				{hold(state(1, "CLOSED"))},
				{hold(state(2, "CLOSED"))},
			},
			[]differ.Fact{state(1, "CLOSED"), state(2, "CLOSED")}),
	)

	It("folds nothing into a fact that is in flight", func() {
		h.offer(s1, wake(state(1, "CLOSED")), hold(comments(1, bob, 1)))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))

		h.offer(s1, hold(state(1, "OPEN")), hold(comments(1, bob, 2)), suppress(fact(differ.LabelsAdded, 1)))

		Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{
			woken(state(1, "CLOSED")), comments(1, bob, 1),
			state(1, "OPEN"), comments(1, bob, 2),
		}))
	})

	It("does not let a suppressed fact remove a fact that is in flight", func() {
		h.offer(s1, wake(fact(differ.DraftChanged, 1, value(differ.ValueReady))))
		h.flush()

		h.offer(s1, suppress(fact(differ.DraftChanged, 1, value(differ.ValueDraft))))

		Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{
			woken(fact(differ.DraftChanged, 1, value(differ.ValueReady))),
		}))
	})

	It("refolds facts that come back from a digest with the ones that waited", func() {
		h.offer(s1, wake(state(1, "CLOSED")), hold(comments(1, bob, 1)))
		h.flush()
		h.offer(s1, hold(state(1, "OPEN")), hold(comments(1, bob, 2)))

		h.hook(s1, deliver.EventSessionStart)

		Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{woken(state(1, "OPEN")), comments(1, bob, 3)}))
	})

	It("has the facts on disk before Offer returns", func() {
		h.offer(s1, wake(state(1, "CLOSED")))

		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{woken(state(1, "CLOSED"))}))
	})

	It("returns the store's error and keeps the queue as it was", func() {
		h.offer(s1, hold(comments(1, bob, 1)))
		boom := errors.New("disk full")
		h.store.SetPendingStub = func(string, []differ.Fact) error { return boom }

		err := h.d.Offer(context.Background(), s1, []policy.Decision{wake(state(1, "CLOSED"))})

		Expect(err).To(MatchError(boom))
		h.delegateStore()
		h.flush()
		Expect(h.sender.SendCallCount()).To(BeZero(), "the refused wake fact is not waiting")
		Expect(h.status(s1).Waiting).To(Equal(1))
	})

	It("writes nothing when a cycle changes nothing", func() {
		h.offer(s1, hold(comments(1, bob, 1)))
		writes := h.store.SetPendingCallCount()

		h.offer(s1)
		h.offer(s1, suppress(fact(differ.LabelsAdded, 1, names("mine"))))

		Expect(h.store.SetPendingCallCount()).To(Equal(writes))
	})
})
