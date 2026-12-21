package registry_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("Bindings", func() {
	var (
		dir string
		s   *registry.Store
	)

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		s = open(dir)
	})

	Describe("Bind", func() {
		It("refuses a second owner for a thread and keeps the first", func() {
			first := binding("s1", 1, registry.Subscriber)
			Expect(s.Bind(first)).To(Succeed())

			Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(MatchError(registry.ErrOwned))
			Expect(s.Bindings()).To(Equal([]registry.Binding{first}))
		})

		It("allows watchers beside an owner", func() {
			subscriber := binding("s1", 1, registry.Subscriber)
			w1 := binding("s2", 1, registry.Watcher)
			w2 := binding("s3", 1, registry.Watcher)
			Expect(s.Bind(subscriber)).To(Succeed())
			Expect(s.Bind(w1)).To(Succeed())
			Expect(s.Bind(w2)).To(Succeed())

			Expect(s.Bindings()).To(Equal([]registry.Binding{subscriber, w1, w2}))
		})

		It("replaces a session's existing binding to the same thread", func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			muted := binding("s1", 1, registry.Subscriber)
			muted.Muted = true

			Expect(s.Bind(muted)).To(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{muted}))
			got, ok := s.Delivered("s1", ref(1))
			Expect(ok).To(BeTrue(), "replacing a binding keeps its cursor")
			Expect(got).To(Equal(fullDelivered()))
		})

		It("lets a watcher become the owner of a thread with none", func() {
			Expect(s.Bind(binding("s1", 1, registry.Watcher))).To(Succeed())
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Subscriber)}))
		})

		It("starts a new binding with no delivered record", func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			_, ok := s.Delivered("s1", ref(1))
			Expect(ok).To(BeFalse())
		})

		DescribeTable("rejects an invalid binding",
			func(mutate func(*registry.Binding)) {
				b := binding("s1", 1, registry.Subscriber)
				mutate(&b)
				Expect(s.Bind(b)).To(MatchError(registry.ErrInvalid))
				Expect(s.Bindings()).To(BeEmpty())
			},
			Entry("no session", func(b *registry.Binding) { b.Session = "" }),
			Entry("a session whose id is not one", func(b *registry.Binding) { b.Session = "my session" }),
			Entry("unknown role", func(b *registry.Binding) { b.Role = 0 }),
			Entry("no host", func(b *registry.Binding) { b.Thread.Host = "" }),
			Entry("no repository", func(b *registry.Binding) { b.Thread.Repo = "" }),
			Entry("number zero", func(b *registry.Binding) { b.Thread.Number = 0 }),
			Entry("negative number", func(b *registry.Binding) { b.Thread.Number = -1 }),
			Entry("no node id", func(b *registry.Binding) { b.NodeID = "" }),
			Entry("no repository id", func(b *registry.Binding) { b.RepoID = "" }),
			Entry("a negative backport record", func(b *registry.Binding) { b.BackportOf = -1 }),
			Entry("a backport record past the thread-number range", func(b *registry.Binding) { b.BackportOf = 1 << 31 }),
			Entry("a backport record on an issue", func(b *registry.Binding) { b.Kind, b.BackportOf = forge.Issue, 7 }),
			Entry("a backport record on a watcher binding", func(b *registry.Binding) {
				b.Role, b.BackportOf = registry.Watcher, 7
			}),
			Entry("a basis on a watcher binding", func(b *registry.Binding) {
				b.Role, b.Basis = registry.Watcher, registry.BasisAssigned
			}),
			Entry("a basis that is not 1 to 32 lowercase letters and _", func(b *registry.Binding) {
				b.Own, b.BackportOf, b.Basis = false, 7, "Fork!"
			}),
			Entry("an origin past the known ones", func(b *registry.Binding) { b.Origin = registry.OriginFork + 1 }),
			Entry("a thread with both a number and an identifier", func(b *registry.Binding) { b.Thread.Ident = "n-1" }),
			Entry("a thread with an identifier of another form", func(b *registry.Binding) {
				b.Thread.Number, b.Thread.Ident = 0, "a_b"
			}),
			Entry("committed on a pull request the account opened", func(b *registry.Binding) { b.Committed = true }),
			Entry("committed on an issue", func(b *registry.Binding) { b.Kind, b.Own, b.Committed = forge.Issue, false, true }),
			Entry("committed on a watcher binding", func(b *registry.Binding) {
				b.Role, b.Own, b.Committed = registry.Watcher, false, true
			}),
		)
	})

	Describe("Bind on a thread with an opt-out", func() {
		BeforeEach(func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Unbind("s1", ref(1))).To(Succeed())
		})

		It("refuses an inferred binding", func() {
			Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut))
			Expect(s.Bindings()).To(BeEmpty())
			Expect(s.OptedOut(ref(1))).To(BeTrue())
		})

		It("clears the opt-out for an explicit owner binding", func() {
			b := binding("s2", 1, registry.Subscriber)
			b.Origin = registry.OriginCommand
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.OptedOut(ref(1))).To(BeFalse())
			Expect(open(dir).OptedOut(ref(1))).To(BeFalse(), "after reopen")
		})

		It("keeps the opt-out for an explicit watcher binding", func() {
			b := binding("s2", 1, registry.Watcher)
			b.Origin = registry.OriginCommand
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.OptedOut(ref(1))).To(BeTrue())
		})
	})

	Describe("Unbind", func() {
		BeforeEach(func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
		})

		It("removes the binding and records an opt-out that survives a reopen", func() {
			Expect(s.Unbind("s1", ref(1))).To(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s2", 1, registry.Watcher)}))
			Expect(s.OptedOut(ref(1))).To(BeTrue())

			Expect(open(dir).OptedOut(ref(1))).To(BeTrue(), "after reopen")
		})

		It("keeps the session's pending facts and drops its delivered record", func() {
			Expect(s.Unbind("s1", ref(1))).To(Succeed())
			Expect(s.Pending("s1")).To(Equal(facts()))
			_, ok := s.Delivered("s1", ref(1))
			Expect(ok).To(BeFalse())
		})

		It("records no opt-out when a watcher leaves", func() {
			Expect(s.Unbind("s2", ref(1))).To(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Subscriber)}))
			Expect(s.OptedOut(ref(1))).To(BeFalse())
			Expect(open(dir).OptedOut(ref(1))).To(BeFalse(), "after reopen")
		})

		It("refuses a thread the session is not bound to and records no opt-out", func() {
			Expect(s.Unbind("s3", ref(1))).To(MatchError(registry.ErrNotBound))
			Expect(s.Unbind("s1", ref(2))).To(MatchError(registry.ErrNotBound))
			Expect(s.OptedOut(ref(1))).To(BeFalse())
			Expect(s.OptedOut(ref(2))).To(BeFalse())
		})
	})

	Describe("Rebind", func() {
		BeforeEach(func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		})

		It("moves ownership to another session, which starts with no delivered record", func() {
			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			want := binding("s2", 1, registry.Subscriber)
			want.Origin = registry.OriginCommand
			Expect(s.Bindings()).To(Equal([]registry.Binding{want}))
			_, ok := s.Delivered("s2", ref(1))
			Expect(ok).To(BeFalse(), "new owner")
			_, ok = s.Delivered("s1", ref(1))
			Expect(ok).To(BeFalse(), "former owner")
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{want}), "after reopen")
		})

		It("replaces the new owner's watcher binding and keeps its cursor", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			watched := differ.Delivered{State: "OPEN", HeadOID: "def456"}
			Expect(s.SetDelivered("s2", ref(1), watched)).To(Succeed())

			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())
			Expect(s.Bindings()).To(HaveLen(1))
			Expect(s.Bindings()[0].Session).To(Equal("s2"))
			Expect(s.Bindings()[0].Role).To(Equal(registry.Subscriber))
			got, ok := s.Delivered("s2", ref(1))
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(watched))
		})

		It("refuses when the session moved from is not the owner", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())

			Expect(s.Rebind(ref(1), "s2", "s3")).To(MatchError(registry.ErrNotOwner))
			Expect(s.Rebind(ref(2), "s1", "s3")).To(MatchError(registry.ErrNotOwner))
			Expect(s.Bindings()).To(Equal([]registry.Binding{
				binding("s1", 1, registry.Subscriber),
				binding("s2", 1, registry.Watcher),
			}))
		})

		It("refuses an empty or unchanged target session", func() {
			Expect(s.Rebind(ref(1), "s1", "")).To(MatchError(registry.ErrInvalid))
			Expect(s.Rebind(ref(1), "s1", "s1")).To(MatchError(registry.ErrInvalid))
		})

		It("moves a backport record with the binding", func() {
			bp := binding("s1", 1, registry.Subscriber)
			bp.Own, bp.BackportOf = false, 19026
			Expect(s.Bind(bp)).To(Succeed())

			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			Expect(open(dir).Bindings()).To(ConsistOf(HaveField("BackportOf", 19026)))
		})
	})

	Describe("MoveSession", func() {
		BeforeEach(func() {
			Expect(s.Bind(binding("old", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("old", 2, registry.Watcher))).To(Succeed())
			Expect(s.Bind(binding("other", 2, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("old", ref(1), fullDelivered())).To(Succeed())
			Expect(s.SetPending("old", facts())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
		})

		It("re-keys bindings, delivered records and pending facts to the new id", func() {
			Expect(s.MoveSession("old", "new")).To(Succeed())

			want := []registry.Binding{
				binding("new", 1, registry.Subscriber),
				binding("new", 2, registry.Watcher),
				binding("other", 2, registry.Subscriber),
			}
			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.Bindings()).To(Equal(want))
				got, ok := st.Delivered("new", ref(1))
				Expect(ok).To(BeTrue())
				Expect(got).To(Equal(fullDelivered()))
				_, ok = st.Delivered("old", ref(1))
				Expect(ok).To(BeFalse())
				Expect(st.Pending("new")).To(Equal(facts()))
				Expect(st.Pending("old")).To(BeEmpty())
			}
		})

		It("leaves everything as it was when the bindings cannot be written", func() {
			bak := filepath.Join(dir, "bindings.yaml.bak")
			Expect(os.Remove(bak)).To(Succeed())
			Expect(os.Mkdir(bak, 0o700)).To(Succeed())

			Expect(s.MoveSession("old", "new")).NotTo(Succeed())
			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.Bindings()).To(HaveLen(3))
				Expect(st.Bindings()[0].Session).To(Equal("old"))
				Expect(st.Pending("old")).To(Equal(facts()))
				Expect(st.Pending("new")).To(BeEmpty())
				_, ok := st.Delivered("old", ref(1))
				Expect(ok).To(BeTrue())
			}
		})

		It("puts pending facts already under the new id first", func() {
			extra := []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(3)}}
			Expect(s.SetPending("new", extra)).To(Succeed())

			Expect(s.MoveSession("old", "new")).To(Succeed())
			Expect(s.Pending("new")).To(Equal(append(extra, facts()...)))
			Expect(s.Pending("old")).To(BeEmpty())
		})

		Context("after a crash", func() {
			var bindingsBefore, stateBefore []byte

			BeforeEach(func() {
				bindingsBefore = readFile(filepath.Join(dir, "bindings.yaml"))
				stateBefore = readFile(filepath.Join(dir, "state.yaml"))
				Expect(s.MoveSession("old", "new")).To(Succeed())
			})

			It("completes a move whose bindings were written but whose state was not", func() {
				Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), stateBefore, 0o600)).To(Succeed())
				r := open(dir)
				Expect(r.Bindings()[0].Session).To(Equal("new"))
				Expect(r.Pending("old")).To(Equal(facts()), "half-moved")

				Expect(r.MoveSession("old", "new")).To(Succeed())
				for _, st := range []*registry.Store{r, open(dir)} {
					Expect(st.Bindings()).To(Equal([]registry.Binding{
						binding("new", 1, registry.Subscriber),
						binding("new", 2, registry.Watcher),
						binding("other", 2, registry.Subscriber),
					}))
					Expect(st.Pending("new")).To(Equal(facts()))
					Expect(st.Pending("old")).To(BeEmpty())
					_, ok := st.Delivered("new", ref(1))
					Expect(ok).To(BeFalse(), "the lost cursor is baselined")
				}
			})

			It("completes a move of which nothing was written", func() {
				Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), bindingsBefore, 0o600)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), stateBefore, 0o600)).To(Succeed())
				r := open(dir)
				Expect(r.Bindings()[0].Session).To(Equal("old"))

				Expect(r.MoveSession("old", "new")).To(Succeed())
				for _, st := range []*registry.Store{r, open(dir)} {
					Expect(st.Bindings()[0].Session).To(Equal("new"))
					Expect(st.Pending("new")).To(Equal(facts()))
					got, ok := st.Delivered("new", ref(1))
					Expect(ok).To(BeTrue())
					Expect(got).To(Equal(fullDelivered()))
				}
			})

			It("does nothing when called again after a finished move", func() {
				Expect(s.MoveSession("old", "new")).To(Succeed())
				Expect(s.Bindings()).To(HaveLen(3))
				Expect(s.Pending("new")).To(Equal(facts()))
			})
		})

		It("refuses when both ids have bindings", func() {
			Expect(s.MoveSession("old", "other")).To(MatchError(registry.ErrSessionInUse))
			Expect(s.Bindings()).To(HaveLen(3))
			Expect(s.Pending("old")).To(Equal(facts()))
		})

		It("refuses an empty id", func() {
			Expect(s.MoveSession("old", "")).To(MatchError(registry.ErrInvalid))
			Expect(s.MoveSession("", "new")).To(MatchError(registry.ErrInvalid))
		})

		It("carries a backport record to the new id", func() {
			bp := binding("old", 3, registry.Subscriber)
			bp.Own, bp.BackportOf = false, 1
			Expect(s.Bind(bp)).To(Succeed())

			Expect(s.MoveSession("old", "new")).To(Succeed())

			bp.Session = "new"
			Expect(open(dir).Bindings()).To(ContainElement(bp))
		})
	})
})
