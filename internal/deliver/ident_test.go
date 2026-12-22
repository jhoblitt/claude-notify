package deliver_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = Describe("waiting facts of two threads that differ only in the identifier", func() {
	var h *harness

	notice := func(ident string) differ.Fact {
		return differ.Fact{
			Kind: differ.StateChanged, Actor: alice, Value: "CLOSED",
			Thread: forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Space: "notice", Ident: ident},
		}
	}

	BeforeEach(func() {
		h = newHarness()
		h.start()
		h.offer(s1, wake(notice("n-1")), wake(notice("n-2")))
	})

	It("are dropped for the one the session leaves alone", func() {
		Expect(h.d.Drop(context.Background(), s1, notice("n-1").Thread)).To(Succeed())

		Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{woken(notice("n-2"))}))
	})

	It("are held for the one muted alone", func() {
		Expect(h.d.Hold(context.Background(), s1, notice("n-1").Thread)).To(Succeed())

		Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{notice("n-1"), woken(notice("n-2"))}))
	})
})
