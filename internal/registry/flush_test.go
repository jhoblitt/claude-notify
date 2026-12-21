package registry_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("Flush", func() {
	var (
		dir    string
		s      *registry.Store
		writes func() int
	)

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		s = open(dir)
		for n := 1; n <= 3; n++ {
			Expect(s.Bind(binding("s1", n, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s2", n, registry.Watcher))).To(Succeed())
		}
		var restore func()
		writes, restore = registry.CountWrites("state.yaml")
		DeferCleanup(restore)
	})

	stateFile := func() []byte {
		GinkgoHelper()
		return readFile(filepath.Join(dir, "state.yaml"))
	}

	It("writes nothing for a set, and the state file once for many", func() {
		before := stateFile()
		for n := 1; n <= 3; n++ {
			Expect(s.SetDelivered("s1", ref(n), fullDelivered())).To(Succeed())
			Expect(s.SetDelivered("s2", ref(n), fullDelivered())).To(Succeed())
		}
		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.SetPending("s2", facts()[:1])).To(Succeed())

		Expect(writes()).To(BeZero(), "the sets write nothing")
		Expect(stateFile()).To(Equal(before))
		got, ok := s.Delivered("s2", ref(3))
		Expect(ok).To(BeTrue(), "a reader sees a set at once")
		Expect(got).To(Equal(fullDelivered()))
		Expect(s.Pending("s1")).To(Equal(facts()))

		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(Equal(1))
		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(Equal(1), "a flush with nothing unsaved writes nothing")

		r := open(dir)
		Expect(deliveredOf(r, "s2", ref(3))).To(Equal(fullDelivered()))
		Expect(r.Pending("s2")).To(Equal(facts()[:1]))
	})

	It("counts the changes to the state, which a bind and a flush leave alone", func() {
		n := s.Changes()
		Expect(s.Bind(binding("s3", 9, registry.Subscriber))).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		Expect(s.Changes()).To(Equal(n))

		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.Changes()).NotTo(Equal(n))
		n = s.Changes()
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.Changes()).NotTo(Equal(n))
		n = s.Changes()
		Expect(s.Unbind("s3", ref(9))).To(Succeed())
		Expect(s.Changes()).NotTo(Equal(n))
		n = s.Changes()
		Expect(s.SetDelivered("s9", ref(1), fullDelivered())).NotTo(Succeed())
		Expect(s.Changes()).To(Equal(n), "a refused set changes nothing")
	})

	It("writes the same bytes a write of each set used to", func() {
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		flushed := stateFile()

		other := filepath.Join(GinkgoT().TempDir(), "other")
		o := open(other)
		for n := 1; n <= 3; n++ {
			Expect(o.Bind(binding("s1", n, registry.Subscriber))).To(Succeed())
			Expect(o.Bind(binding("s2", n, registry.Watcher))).To(Succeed())
		}
		Expect(o.SetPending("s1", facts())).To(Succeed())
		Expect(o.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(o.Flush()).To(Succeed())

		Expect(readFile(filepath.Join(other, "state.yaml"))).To(Equal(flushed))
	})

	It("loses, after a crash, only what was set since the last flush", func() {
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		Expect(s.SetDelivered("s1", ref(1), differ.Delivered{State: "MERGED"})).To(Succeed())
		Expect(s.SetDelivered("s1", ref(2), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", nil)).To(Succeed())
		Expect(s.SetPending("s2", facts())).To(Succeed())

		Expect(registry.Crash(s)).To(Succeed())
		r := open(dir)

		Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
		_, ok := r.Delivered("s1", ref(2))
		Expect(ok).To(BeFalse())
		Expect(r.Pending("s1")).To(Equal(facts()))
		Expect(r.Pending("s2")).To(BeEmpty())
		Expect(writes()).To(Equal(1))
	})

	It("is written by Close, and not again by a second Close", func() {
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())

		Expect(s.Close()).To(Succeed())
		Expect(writes()).To(Equal(1))
		Expect(s.Close()).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(Equal(1))

		r := open(dir)
		Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
		Expect(r.Pending("s1")).To(Equal(facts()))
	})

	It("writes nothing at Close when nothing is unsaved", func() {
		Expect(s.Close()).To(Succeed())
		Expect(writes()).To(BeZero())
	})

	It("carries unsaved sets in the state a bindings change writes", func() {
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())

		Expect(s.Unbind("s2", ref(3))).To(Succeed())
		Expect(writes()).To(Equal(1))
		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(Equal(1), "the unbind's write saved them")

		Expect(registry.Crash(s)).To(Succeed())
		r := open(dir)
		Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
		Expect(r.Pending("s1")).To(Equal(facts()))
	})

	Context("when the write fails", func() {
		var failing func()

		BeforeEach(func() {
			failing = registry.FailWrite("state.yaml", errors.New("disk full"))
			DeferCleanup(func() { failing() })
		})

		It("reports it, keeps memory and the file as they were, and writes at the next flush", func() {
			before := stateFile()
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())

			Expect(s.Flush()).To(MatchError("writing state: disk full"))
			Expect(stateFile()).To(Equal(before))
			Expect(deliveredOf(s, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(s.Pending("s1")).To(Equal(facts()))

			failing()
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1))
			Expect(registry.Crash(s)).To(Succeed())
			r := open(dir)
			Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(r.Pending("s1")).To(Equal(facts()))
		})

		It("reports it from Close, which still releases the directory", func() {
			Expect(s.SetPending("s1", facts())).To(Succeed())

			Expect(s.Close()).To(MatchError("writing state: disk full"))
			failing()
			r, _, err := registry.Open(dir)
			Expect(err).NotTo(HaveOccurred())
			Expect(r.Close()).To(Succeed())
		})
	})

	It("counts a write that could not be synced as saved, and says so", func() {
		Expect(s.SetPending("s1", facts())).To(Succeed())
		restore := registry.FailDirSync(os.ErrInvalid)

		Expect(s.Flush()).To(MatchError(registry.ErrNotDurable))
		restore()
		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(Equal(1), "nothing was left unsaved")
		Expect(open(dir).Pending("s1")).To(Equal(facts()))
	})

	DescribeTable("refuses at the set a time it could not write, leaving memory and the file as they were",
		func(year int) {
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			before := stateFile()
			d := fullDelivered()
			d.NewestItemAt = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)

			err := s.SetDelivered("s1", ref(1), d)

			Expect(err).To(MatchError(fmt.Sprintf("encoding state: a time in the year %d has no RFC 3339 form", year)))
			Expect(deliveredOf(s, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1), "the refused set left nothing unsaved")
			Expect(stateFile()).To(Equal(before))
		},
		Entry("after 9999", 10000),
		Entry("before 0", -1),
	)

	It("refuses, before anything else, a record for a session not bound to the thread", func() {
		d := fullDelivered()
		d.NewestItemAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)

		Expect(s.SetDelivered("s9", ref(1), d)).To(MatchError(registry.ErrNotBound))
		Expect(s.Flush()).To(Succeed())
		Expect(writes()).To(BeZero())
	})

	It("takes sets from several goroutines while flushes run, and keeps the last of each", func() {
		const n = 8
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				defer GinkgoRecover()
				for r := range 20 {
					d := differ.Delivered{State: fmt.Sprintf("S%d", r)}
					Expect(s.SetDelivered("s1", ref(1+i%3), d)).To(Succeed())
					Expect(s.SetPending(fmt.Sprintf("p%d", i), facts()[:1+r%2])).To(Succeed())
				}
			})
		}
		wg.Go(func() {
			defer GinkgoRecover()
			for range 20 {
				Expect(s.Flush()).To(Succeed())
			}
		})
		wg.Wait()
		Expect(s.Flush()).To(Succeed())

		Expect(registry.Crash(s)).To(Succeed())
		r := open(dir)
		for i := range 3 {
			Expect(deliveredOf(r, "s1", ref(1+i)).State).To(Equal("S19"))
		}
		for i := range n {
			Expect(r.Pending(fmt.Sprintf("p%d", i))).To(Equal(facts()[:2]))
		}
	})
})
