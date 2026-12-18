package toy_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var _ = Describe("a reader's memory", func() {
	var (
		r   *toy.Reader
		m   *toy.Memory
		now time.Time
		at  time.Time
	)

	put := func(n int, events ...forge.Event) forge.Detection {
		d := forge.Detection{NodeID: "T_" + string(rune('0'+n)), State: "active", Labels: []string{"b", "a"}, UpdatedAt: at}
		r.Put(d, forge.Content{Events: events})
		return d
	}

	BeforeEach(func() {
		r = toy.New().Reader("toy.test")
		now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
		at = now.Add(-time.Hour)
		m = toy.NewMemory(2, func() time.Time { return now })
		r.SetMemory(m)
	})

	It("reads a subject it holds no entry for while a slot of the minute is free, and defers one past them",
		func(ctx SpecContext) {
			for n := 1; n <= 2; n++ {
				_, err := r.Content(ctx, put(n), 50)
				Expect(err).NotTo(HaveOccurred())
			}
			_, err := r.Content(ctx, put(3), 50)
			Expect(err).To(MatchError(forge.ErrDeferred))
			Expect(m.Deferred()).To(Equal(1))

			now = now.Add(time.Minute)
			_, err = r.Content(ctx, put(3), 50)
			Expect(err).NotTo(HaveOccurred())
			Expect(m.Changes()).To(Equal(uint64(3)))
		})

	It("answers a subject that has not moved with the events it holds, and gives them to another memory",
		func(ctx SpecContext) {
			bob := forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", Standing: "captain"}}
			d := put(1, bob)
			_, err := r.Content(ctx, d, 50)
			Expect(err).NotTo(HaveOccurred())
			put(1, forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "carol"}})

			ct, err := r.Content(ctx, d, 50)
			Expect(err).NotTo(HaveOccurred())
			Expect(ct.Events).To(Equal([]forge.Event{bob}))

			kept := m.Export(func(string) bool { return true })
			Expect(kept).To(Equal([]forge.Remembered{{
				NodeID: "T_1", UpdatedAt: at, State: "active", Labels: []string{"a", "b"},
				Events: []forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob"}}},
			}}))
			other := toy.NewMemory(0, func() time.Time { return now })
			other.Import(kept)
			r.SetMemory(other)
			ct, err = r.Content(ctx, d, 50)
			Expect(err).NotTo(HaveOccurred(), "no slot needed")
			Expect(ct.Events).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{Login: "bob"}}}))
		})
})
