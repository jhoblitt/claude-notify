package gitlab_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// clientWith returns a client of the world, made as the cli makes one, that
// keeps m.
func (w *world) clientWith(m forge.Memory) *gitlab.Client {
	GinkgoHelper()
	token := &forgefakes.FakeTokenSource{}
	token.TokenReturns(testToken, nil)
	c, err := gitlab.New().Client(forge.HostConfig{
		Name: "gitlab.example.test", Web: w.URL, HTTP: w.Client(), Token: token, Memory: m,
	})
	Expect(err).NotTo(HaveOccurred())
	gc, ok := c.(*gitlab.Client)
	Expect(ok).To(BeTrue())
	return gc
}

func detectionAt(id, state string, updated time.Time, labels ...string) forge.Detection {
	d := detectionOf(id, state, labels...)
	d.UpdatedAt = updated
	return d
}

func everything(string) bool { return true }

var _ = Describe("a memory kept across a restart", func() {
	var (
		w       *world
		ids     []string
		clock   time.Time
		updated time.Time
		// before is the memory of the run before the restart, after is the
		// one the restarted run is given, and c reads with after.
		before, after forge.Memory
		c             *gitlab.Client
	)

	// read has c read the content of id with d's state at updated, and
	// returns its events and the REST requests it sent.
	read := func(ctx context.Context, client *gitlab.Client, d forge.Detection) ([]forge.Event, []string) {
		GinkgoHelper()
		sent := len(restKinds(w))
		ct, err := client.Content(ctx, d, 50)
		Expect(err).NotTo(HaveOccurred())
		return ct.Events, restKinds(w)[sent:]
	}

	// restart gives a new memory what before exports, and a client of it.
	restart := func() {
		after = gitlab.New().NewMemory()
		after.Import(before.Export(everything))
		c = w.clientWith(after)
		gitlab.SetClock(c, func() time.Time { return clock })
	}

	BeforeEach(func(ctx SpecContext) {
		w = newWorld()
		ids = nil
		for i := range 6 {
			mr := &mergeRequest{Project: 3, IID: 200 + i, Head: head, StateEvents: []map[string]any{stateEvent(1, "closed", "bob")}}
			ids = append(ids, w.add("grp/bulk-a", mr))
		}
		clock = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
		updated = time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
		before = gitlab.New().NewMemory()
		first := w.clientWith(before)
		gitlab.SetClock(first, func() time.Time { return clock })
		for _, id := range ids[:4] {
			read(ctx, first, detectionAt(id, "closed", updated, "bug"))
		}
		clock = clock.Add(time.Hour)
	})

	It("answers a merge request that has not moved with no event request and no backfill slot", func(ctx SpecContext) {
		restart()

		for _, id := range ids[:4] {
			events, sent := read(ctx, c, detectionAt(id, "closed", updated, "bug"))
			Expect(sent).To(BeEmpty(), "%s", id)
			Expect(events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", BotUnknown: true}}}))
		}
		// Four slots are still free in this minute.
		for _, id := range ids[4:] {
			_, sent := read(ctx, c, detectionAt(id, "closed", updated))
			Expect(sent).To(HaveLen(2), "%s is a backfill", id)
		}
	})

	It("reads as a backfill a merge request whose updated-at moved, deferring a fifth in a minute", func(ctx SpecContext) {
		restart()
		moved := updated.Add(time.Second)

		for _, id := range ids[:4] {
			_, sent := read(ctx, c, detectionAt(id, "closed", moved, "bug"))
			Expect(sent).To(Equal([]string{"resource_state_events", "resource_label_events"}), "%s", id)
		}
		sent := len(w.seen())
		_, err := c.Content(ctx, detectionAt(ids[4], "closed", updated), 50)
		Expect(err).To(MatchError(forge.ErrDeferred))
		Expect(w.seen()).To(HaveLen(sent))
	})

	It("drops an entry whose state and labels match again after a change, as A to B to A while it was down", func(ctx SpecContext) {
		restart()
		changes := after.Changes()

		_, sent := read(ctx, c, detectionAt(ids[0], "closed", updated.Add(time.Hour), "bug"))

		Expect(sent).To(HaveLen(2))
		Expect(after.Changes()).NotTo(Equal(changes))
	})

	It("reads as a backfill a merge request whose kept entry has no updated-at time, though it reports none either",
		func(ctx SpecContext) {
			first := w.clientWith(before)
			gitlab.SetClock(first, func() time.Time { return clock })
			read(ctx, first, detectionAt(ids[5], "closed", time.Time{}))
			restart()

			_, sent := read(ctx, c, detectionAt(ids[5], "closed", time.Time{}))

			Expect(sent).To(HaveLen(2))
		})

	It("follows today's rule for an entry once it has answered a read", func(ctx SpecContext) {
		restart()
		read(ctx, c, detectionAt(ids[0], "closed", updated, "bug"))

		_, sent := read(ctx, c, detectionAt(ids[0], "closed", updated.Add(time.Minute), "bug"))
		Expect(sent).To(BeEmpty(), "state and labels unchanged: answered")

		// Fill this minute's backfill slots: a change needs none.
		for _, id := range ids[4:] {
			read(ctx, c, detectionAt(id, "closed", updated))
		}
		read(ctx, c, detectionAt(ids[1], "closed", updated.Add(time.Second), "bug"))
		read(ctx, c, detectionAt(ids[2], "closed", updated.Add(time.Second), "bug"))
		_, sent = read(ctx, c, detectionAt(ids[0], "opened", updated.Add(2*time.Minute), "bug"))
		Expect(sent).To(HaveLen(2), "the state changed: read again, with no slot")
	})

	It("decides whether an event's actor is the account from the account when the entry is used", func(ctx SpecContext) {
		for _, e := range before.Export(everything) {
			for _, ev := range e.Events {
				Expect(ev.Actor.IsViewer).To(BeFalse(), "the account is not kept")
			}
		}
		w.mu.Lock()
		w.viewer = "Bob"
		w.mu.Unlock()
		restart()

		events, sent := read(ctx, c, detectionAt(ids[0], "closed", updated, "bug"))

		Expect(sent).To(BeEmpty())
		Expect(events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", IsViewer: true, BotUnknown: true}}}))
	})

	It("exports what it read: the updated-at time, the state, the sorted labels and the events", func() {
		Expect(before.Export(func(id string) bool { return id == ids[1] })).To(Equal([]forge.Remembered{{
			NodeID: ids[1], UpdatedAt: updated, State: "closed", Labels: []string{"bug"},
			Events: []forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob"}}},
		}}))
	})

	It("counts a read that learned something, and not one answered from memory or an import", func(ctx SpecContext) {
		restart()
		Expect(after.Changes()).To(BeZero(), "an import")

		read(ctx, c, detectionAt(ids[0], "closed", updated, "bug"))
		Expect(after.Changes()).To(BeZero(), "answered")

		read(ctx, c, detectionAt(ids[4], "closed", updated))
		Expect(after.Changes()).To(Equal(uint64(1)), "a backfill")

		read(ctx, c, detectionAt(ids[4], "closed", updated.Add(time.Minute)))
		Expect(after.Changes()).To(Equal(uint64(2)), "answered at a new updated-at, which it keeps")
		Expect(after.Export(func(id string) bool { return id == ids[4] })).To(ConsistOf(HaveField("UpdatedAt", updated.Add(time.Minute))))
	})

	It("keeps its cap on an import larger than it", func() {
		after = gitlab.New().NewMemory()
		c = w.clientWith(after)
		gitlab.SetMemoryCap(c, 2)

		after.Import(before.Export(everything))

		Expect(after.Export(everything)).To(HaveLen(2))
	})

	It("ignores an imported entry of a merge request it already holds", func(ctx SpecContext) {
		after = gitlab.New().NewMemory()
		c = w.clientWith(after)
		gitlab.SetClock(c, func() time.Time { return clock })
		read(ctx, c, detectionAt(ids[0], "opened", updated.Add(time.Hour)))

		after.Import(before.Export(everything))

		Expect(after.Export(func(id string) bool { return id == ids[0] })).To(ConsistOf(HaveField("State", "opened")))
	})
})
