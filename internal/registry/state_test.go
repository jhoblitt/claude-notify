package registry_test

import (
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("State", func() {
	var s *registry.Store

	BeforeEach(func() {
		s = open(filepath.Join(GinkgoT().TempDir(), "state"))
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
	})

	Describe("SetDelivered", func() {
		It("refuses a session not bound to the thread", func() {
			Expect(s.SetDelivered("s2", ref(1), fullDelivered())).To(MatchError(registry.ErrNotBound))
			Expect(s.SetDelivered("s1", ref(2), fullDelivered())).To(MatchError(registry.ErrNotBound))
			_, ok := s.Delivered("s2", ref(1))
			Expect(ok).To(BeFalse())
		})

		It("keeps the cursor of each binding on a thread apart", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.SetDelivered("s2", ref(1), differ.Delivered{State: "CLOSED"})).To(Succeed())

			got, _ := s.Delivered("s1", ref(1))
			Expect(got).To(Equal(fullDelivered()))
			got, _ = s.Delivered("s2", ref(1))
			Expect(got).To(Equal(differ.Delivered{State: "CLOSED"}))
		})

		It("is not changed through the value passed in or the value returned", func() {
			in := fullDelivered()
			Expect(s.SetDelivered("s1", ref(1), in)).To(Succeed())
			in.SeenItems["IC_9"] = time.Time{}
			in.Totals[forge.Comment] = 99
			in.Labels[0] = "changed"

			out, _ := s.Delivered("s1", ref(1))
			out.ReviewStates["bob"] = "COMMENTED"
			out.HeadChecks[0] = "changed"

			got, _ := s.Delivered("s1", ref(1))
			Expect(got).To(Equal(fullDelivered()))
		})
	})

	Describe("SetPending", func() {
		It("replaces the session's pending facts", func() {
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.SetPending("s1", facts()[:1])).To(Succeed())
			Expect(s.Pending("s1")).To(Equal(facts()[:1]))
		})

		It("clears the session's pending facts when given none", func() {
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.SetPending("s1", nil)).To(Succeed())
			Expect(s.Pending("s1")).To(BeEmpty())
		})

		It("lists the sessions with facts waiting, and no session whose facts were cleared", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.SetPending("s2", facts())).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.PendingSessions()).To(Equal([]string{"s1", "s2"}))

			Expect(s.SetPending("s1", nil)).To(Succeed())
			Expect(s.PendingSessions()).To(Equal([]string{"s2"}))
		})

		It("is not changed through the slice passed in or the slice returned", func() {
			in := facts()
			Expect(s.SetPending("s1", in)).To(Succeed())
			in[0].Count = 99
			in[1].Names[0] = "changed"

			out := s.Pending("s1")
			out[0].Count = 42
			out[1].Names[0] = "changed"

			Expect(s.Pending("s1")).To(Equal(facts()))
		})
	})
})
