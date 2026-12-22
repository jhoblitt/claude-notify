package daemon_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// noticeRef is the toy thing ident on octo/repo, in the named space notice.
func noticeRef(ident string) forge.ThreadRef {
	return forge.ThreadRef{Host: toyHost, Repo: "octo/repo", Space: "notice", Ident: ident}
}

var _ = Describe("two references that differ only in the identifier", func() {
	var one, two forge.ThreadRef

	BeforeEach(func() {
		one, two = noticeRef("n-1"), noticeRef("n-2")
	})

	It("are two keys to inference, ordered by the identifier", func() {
		Expect(daemon.SameKey(one, two)).To(BeFalse())
		Expect(daemon.SameKey(one, noticeRef("n-1"))).To(BeTrue())
		Expect(daemon.CompareRefs(one, two)).To(Equal(-1))
		Expect(daemon.CompareRefs(two, one)).To(Equal(1))
	})

	It("are told apart when an automatic subscriber binding names one", func() {
		bs := []registry.Binding{{Thread: one, Session: s1, Role: registry.Subscriber, Origin: registry.OriginTranscript}}

		Expect(daemon.AutoBoundByName(bs, one)).To(BeTrue())
		Expect(daemon.AutoBoundByName(bs, two)).To(BeFalse())
	})

	It("have two names in status", func(ctx SpecContext) {
		h := newHarness()
		p := toy.New()
		p.Amend(func(d *forge.Declaration) {
			d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
		})
		h.extra = []daemon.Host{{Name: toyHost, Provider: p, Reader: p.Reader(toyHost), Account: "toy-me"}}
		h.rebuild()
		h.mu.Lock()
		h.bindings = append(h.bindings,
			registry.Binding{Thread: one, NodeID: "N_1", RepoID: "R_toy", Session: s1, Role: registry.Subscriber, Origin: registry.OriginCommand},
			registry.Binding{Thread: two, NodeID: "N_2", RepoID: "R_toy", Session: s1, Role: registry.Subscriber, Origin: registry.OriginCommand})
		h.mu.Unlock()

		st := statusOf(ctx, h.d)

		Expect(st.Sessions).To(HaveExactElements(HaveField("Bindings", ConsistOf(
			HaveField("Thread", "toy.test/octo/repo~n-1"),
			HaveField("Thread", "toy.test/octo/repo~n-2"),
		))))
	})
})
