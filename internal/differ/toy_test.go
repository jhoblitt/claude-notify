package differ_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var (
	toyRef = forge.ThreadRef{Host: "toy.test", Repo: "fleet/ship", Space: "change", Number: 12}
	ann    = forge.Actor{Login: "ann", Standing: "captain"}
	ben    = forge.Actor{Login: "ben", Standing: "deckhand"}
)

// toyInput is an active toy proposal on head1 with one known note by ann,
// created an hour ago, unchanged since it was last delivered, diffed with
// the toy's declaration. mutate applies the change under test.
func toyInput(mutate func(*differ.Input)) differ.Input {
	decl := toy.New().Declaration()
	in := differ.Input{
		Decl:     &decl,
		HavePrev: true,
		Prev: differ.Delivered{
			State:        "active",
			HeadOID:      "head1",
			SeenItems:    map[string]time.Time{"n1": {}},
			Totals:       map[forge.ItemKind]int{forge.Comment: 1},
			ReviewStates: map[string]string{},
			NewestItemAt: hourAgo,
		},
		Cur: forge.Detection{Ref: toyRef, Kind: forge.Change, State: "active", HeadOID: "head1"},
		Content: &forge.Content{
			Items:  []forge.Item{{ID: "n1", Kind: forge.Comment, Actor: ann, CreatedAt: hourAgo}},
			Totals: map[forge.ItemKind]int{forge.Comment: 1},
		},
		ChecksHeadOID: "head1",
		Now:           now,
	}
	if mutate != nil {
		mutate(&in)
	}
	return in
}

// amendToy diffs in with the toy's declaration amended by f, which must
// still pass Validate.
func amendToy(in *differ.Input, f func(*forge.Declaration)) {
	p := toy.New()
	p.Amend(f)
	decl := p.Declaration()
	Expect(decl.Validate()).To(Succeed())
	in.Decl = &decl
}

var _ = Describe("Diff with the toy's declaration", func() {
	DescribeTable("a toy proposal's checks are judged in the toy's words",
		func(mutate func(*differ.Input), want []differ.Fact) {
			got, _ := diff(toyInput(mutate))

			Expect(got).To(Equal(want))
		},
		Entry("a sunk check fails, and a sailing one is running", func(in *differ.Input) {
			in.Checks = []forge.Check{
				check("hull", "DOCKED", "SUNK"),
				check("sails", "SAILING", ""),
				check("crew", "DOCKED", "ARRIVED"),
				check("harbor", "MOORED", ""),
			}
		}, []differ.Fact{{Kind: differ.CIFailing, Thread: toyRef, Names: []string{"hull"}, Count: 1, HeadOID: "head1"}}),
		Entry("an arrived check passes, and a moored one awaits", func(in *differ.Input) {
			in.HavePrev = false
			in.Checks = []forge.Check{check("crew", "DOCKED", "ARRIVED"), check("harbor", "MOORED", "")}
		}, []differ.Fact{{
			Kind: differ.LevelStated, Thread: toyRef, Value: "active", HeadOID: "head1",
			CI: differ.CIStateGreen, Count: 1,
		}}),
		Entry("a storm rollup fails the head", func(in *differ.Input) {
			in.Cur.Rollup = "STORM"
			in.Checks = []forge.Check{check("crew", "DOCKED", "ARRIVED")}
		}, []differ.Fact{{Kind: differ.CIFailing, Thread: toyRef, HeadOID: "head1"}}),
	)

	It("a toy draft vote is ignored, in the totals as well, and an aye is a review-state change", func() {
		in := toyInput(func(in *differ.Input) {
			addItems(in,
				forge.Item{ID: "v1", Kind: forge.Review, Actor: ben, ReviewState: "draft"},
				forge.Item{ID: "v2", Kind: forge.Review, Actor: ann, ReviewState: "aye"},
			)
		})

		got, next := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ReviewStateChanged, Thread: toyRef, Actor: ann, Value: "aye"},
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ann, Count: 1, ItemKind: forge.Review},
		}))
		Expect(next.Totals).To(HaveKeyWithValue(forge.Review, 1))
		Expect(next.ReviewStates).To(Equal(map[string]string{"ann": "aye"}))
	})

	DescribeTable("a toy subject's state change",
		func(prev, cur string, want forge.Actor) {
			in := toyInput(func(in *differ.Input) {
				in.Prev.State, in.Cur.State = prev, cur
				addEvents(in,
					forge.Event{Kind: forge.Closed, Actor: ann},
					forge.Event{Kind: forge.Reopened, Actor: ben},
				)
			})

			got, _ := diff(in)

			Expect(got).To(Equal([]differ.Fact{{Kind: differ.StateChanged, Thread: toyRef, Actor: want, Value: cur}}))
		},
		Entry("names the actor of the declared event", "active", "done", ann),
		Entry("an undeclared state is diffed as a change with no actor", "active", "lost", forge.Actor{}),
		Entry("a declared state with no event has no actor", "done", "active", forge.Actor{}),
	)

	It("toy notes are counted per kind with no inline-comment inference", func() {
		in := toyInput(func(in *differ.Input) {
			addItems(in,
				forge.Item{ID: "n2", Kind: forge.Comment, Actor: ann},
				forge.Item{ID: "n3", Kind: forge.Comment, Actor: ben},
				forge.Item{ID: "n4", Kind: forge.Comment, Actor: ann},
			)
			// An inline comment older than the newest item seen, growing its
			// total by one: the toy declares no kind submitted late, so it is
			// not counted as new.
			in.Content.Items = append(in.Content.Items, forge.Item{
				ID: "i1", Kind: forge.InlineComment, Actor: ben, CreatedAt: hourAgo.Add(-5 * time.Hour),
			})
			in.Content.Totals[forge.InlineComment] = 1
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ann, Count: 2, ItemKind: forge.Comment},
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ben, Count: 1, ItemKind: forge.Comment},
			{Kind: differ.ActivityUnexamined, Thread: toyRef, Count: 1},
		}))
	})

	It("counts an older item as new for whatever kind the declaration says is submitted late", func() {
		in := toyInput(func(in *differ.Input) {
			in.Decl.Items[0].LateSubmitted = true // notes
			in.Content.Items = append(in.Content.Items, forge.Item{
				ID: "n0", Kind: forge.Comment, Actor: ben, CreatedAt: hourAgo.Add(-5 * time.Hour),
			})
			in.Content.Totals[forge.Comment] = 2
		})

		got, _ := diff(in)

		Expect(got).To(Equal([]differ.Fact{
			{Kind: differ.ItemsAdded, Thread: toyRef, Actor: ben, Count: 1, ItemKind: forge.Comment},
		}))
	})
})

var _ = Describe("Diff with no declaration", func() {
	It("a nil declaration diffs as Unconfigured, without a panic: no CI fact, and state changes with no actor", func() {
		in := input(func(in *differ.Input) {
			in.Decl = nil
			in.Cur.State = "CLOSED"
			in.Cur.Rollup = "FAILURE"
			in.Checks = []forge.Check{failed("unit"), running("e2e")}
			addEvents(in, forge.Event{Kind: forge.Closed, Actor: alice})
		})

		var got []differ.Fact
		Expect(func() { got, _ = diff(in) }).NotTo(Panic())

		Expect(got).To(Equal([]differ.Fact{{Kind: differ.StateChanged, Thread: ref, Value: "CLOSED"}}))
	})

	It("a nil declaration baselines without a panic, as a head with no CI read", func() {
		in := input(func(in *differ.Input) {
			in.Decl = nil
			in.HavePrev = false
			in.Checks = []forge.Check{passed("unit")}
		})

		var got []differ.Fact
		Expect(func() { got, _ = diff(in) }).NotTo(Panic())

		Expect(got).To(Equal([]differ.Fact{{
			Kind: differ.LevelStated, Thread: ref, Value: "OPEN", HeadOID: "head1",
			ReviewDecision: "REVIEW_REQUIRED", CI: differ.CIStateUnknown,
		}}))
	})
})
