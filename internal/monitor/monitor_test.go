package monitor_test

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/monitor"
)

var t0 = time.Date(2026, 12, 9, 16, 42, 7, 0, time.UTC)

// sweep is the n-th sweep event, told apart by its count.
func sweep(n int) monitor.Event { return monitor.Event{Kind: monitor.Sweep, Outcome: "ok", Count: n} }

// counts returns each event's count, in order.
func counts(es []monitor.Event) []int {
	out := make([]int, len(es))
	for i := range es {
		out[i] = es[i].Count
	}
	return out
}

// next takes the monitor's next item within a second.
func next(m *monitor.Monitor) monitor.Item {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	it, ok := m.Next(ctx)
	Expect(ok).To(BeTrue(), "an item arrives")
	return it
}

var _ = Describe("the event log", func() {
	var (
		mu  sync.Mutex
		now time.Time
		l   *monitor.Log
	)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	BeforeEach(func() {
		now = t0
		l = monitor.New(clock, monitor.Options{Keep: 3, Monitors: 2, Buffer: 2})
	})

	It("keeps the newest events up to its bound, oldest dropped, and replays the last N in order", func() {
		for n := 1; n <= 5; n++ {
			l.Emit(sweep(n))
		}

		m, replay, err := l.Attach(10, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		Expect(counts(replay)).To(Equal([]int{3, 4, 5}))

		m2, replay, err := l.Attach(2, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m2.Close)
		Expect(counts(replay)).To(Equal([]int{4, 5}))
	})

	It("replays nothing for zero, and only the events the monitor matches", func() {
		for n := 1; n <= 3; n++ {
			l.Emit(sweep(n))
		}
		m, replay, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		m.Close()
		Expect(replay).To(BeEmpty())

		odd := func(e *monitor.Event) bool { return e.Count%2 == 1 }
		m, replay, err = l.Attach(5, odd)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		Expect(counts(replay)).To(Equal([]int{1, 3}))
		l.Emit(sweep(4))
		l.Emit(sweep(5))
		Expect(next(m).Event.Count).To(Equal(5))
	})

	It("stamps each event with its clock, and copies the names a fact carries", func() {
		names := []string{"unit"}
		l.Emit(monitor.Event{Kind: monitor.Fact, Fact: differ.Fact{Kind: differ.CIFailing, Names: names}})
		names[0] = "changed"

		_, replay, err := l.Attach(1, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(replay[0].At).To(Equal(t0))
		Expect(replay[0].Fact.Names).To(Equal([]string{"unit"}))
	})

	It("sends each event after the replay to every monitor, none lost or doubled", func() {
		l.Emit(sweep(1))
		m, replay, err := l.Attach(5, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		l.Emit(sweep(2))

		Expect(counts(replay)).To(Equal([]int{1}))
		it := next(m)
		Expect(it.Missed).To(BeZero())
		Expect(it.Event.Count).To(Equal(2))
	})

	It("refuses a monitor past its limit, and a closed one frees its place", func() {
		a, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		b, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())

		_, _, err = l.Attach(0, nil)
		Expect(err).To(MatchError(monitor.ErrFull))

		a.Close()
		a.Close()
		Expect(l.Attached()).To(Equal(1))
		c, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		b.Close()
		c.Close()
		Expect(l.Attached()).To(BeZero())
	})

	It("never waits on a monitor that does not read: it counts what it drops and says so once caught up", func() {
		m, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)

		for n := 1; n <= 5; n++ {
			l.Emit(sweep(n))
		}

		Expect(next(m).Event.Count).To(Equal(1))
		Expect(next(m).Event.Count).To(Equal(2))
		it := next(m)
		Expect(it.Missed).To(Equal(3))
		Expect(it.Event).To(BeNil())
		l.Emit(sweep(6))
		it = next(m)
		Expect(it.Missed).To(BeZero())
		Expect(it.Event.Count).To(Equal(6))
	})

	It("tells of what it dropped before the first event that follows", func() {
		m, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		for n := 1; n <= 5; n++ {
			l.Emit(sweep(n))
		}
		Expect(next(m).Event.Count).To(Equal(1))

		l.Emit(sweep(6))

		Expect(next(m).Event.Count).To(Equal(2))
		it := next(m)
		Expect(it.Missed).To(Equal(3))
		Expect(it.Event.Count).To(Equal(6))
	})

	It("ends Next when its context ends", func() {
		m, _, err := l.Attach(0, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, ok := m.Next(ctx)
		Expect(ok).To(BeFalse())
	})

	It("does nothing as a nil log", func() {
		var none *monitor.Log
		Expect(func() { none.Emit(sweep(1)) }).NotTo(Panic())
	})

	It("serves monitors attaching, reading and closing while events are emitted", func() {
		l = monitor.New(clock, monitor.Options{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for n := range 300 {
					l.Emit(sweep(n))
				}
			})
		}
		for range 2 * monitor.MaxMonitors {
			wg.Go(func() {
				for range 20 {
					m, _, err := l.Attach(5, nil)
					if err != nil {
						continue
					}
					rctx, rcancel := context.WithTimeout(ctx, time.Millisecond)
					for {
						if _, ok := m.Next(rctx); !ok {
							break
						}
					}
					rcancel()
					m.Close()
				}
			})
		}
		wg.Wait()
		Expect(l.Attached()).To(BeZero())
		m, replay, err := l.Attach(monitor.Keep+1, nil)
		Expect(err).NotTo(HaveOccurred())
		m.Close()
		Expect(replay).To(HaveLen(monitor.Keep))
	})
})
