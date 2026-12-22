package registry_test

import (
	"os"
	"path/filepath"
	"strings"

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
		It("binds two subscribers of one thread, writes them and loads them again", func() {
			first := binding("s1", 1, registry.Subscriber)
			second := binding("s2", 1, registry.Subscriber)
			second.Origin = registry.OriginCommand
			Expect(s.Bind(first)).To(Succeed())
			Expect(s.Bind(second)).To(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{first, second}))

			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{first, second}))
		})

		It("allows watchers beside a subscriber", func() {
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

		It("lets a session's watcher binding become a subscriber binding", func() {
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

		It("refuses an inferred binding for the session that opted out, and makes one for another", func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut))
			Expect(s.Bindings()).To(BeEmpty())
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())

			Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue(), "another session's binding leaves the opt-out")
		})

		It("clears the opt-out for the session's own explicit subscriber binding", func() {
			b := binding("s1", 1, registry.Subscriber)
			b.Origin = registry.OriginCommand
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
			Expect(open(dir).OptedOut("s1", ref(1))).To(BeFalse(), "after reopen")
		})

		It("keeps the opt-out for the session's explicit watcher binding", func() {
			b := binding("s1", 1, registry.Watcher)
			b.Origin = registry.OriginCommand
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())
		})

		It("lets the session rewrite an automatic binding it already holds, keeping its opt-out", func() {
			Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Rebind(ref(1), "s2", "s1")).To(Succeed())
			held := binding("s1", 1, registry.Subscriber)

			for _, muted := range []bool{true, false} {
				held.Muted = muted
				Expect(s.Bind(held)).To(Succeed(), "muted %t", muted)
				Expect(s.Bindings()).To(Equal([]registry.Binding{held}))
			}
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())
			Expect(open(dir).OptedOut("s1", ref(1))).To(BeTrue(), "after reopen")
		})

		It("refuses an automatic binding in place of one the session holds under the name of another node", func() {
			other := binding("s1", 1, registry.Watcher)
			other.NodeID, other.Origin = "PR_other", registry.OriginCommand
			Expect(s.Bind(other)).To(Succeed())

			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut))
			Expect(s.Bindings()).To(Equal([]registry.Binding{other}))
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())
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
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())

			Expect(open(dir).OptedOut("s1", ref(1))).To(BeTrue(), "after reopen")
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
			Expect(s.OptedOut("s2", ref(1))).To(BeFalse())
			Expect(open(dir).OptedOut("s2", ref(1))).To(BeFalse(), "after reopen")
		})

		It("refuses a thread the session is not bound to and records no opt-out", func() {
			Expect(s.Unbind("s3", ref(1))).To(MatchError(registry.ErrNotBound))
			Expect(s.Unbind("s1", ref(2))).To(MatchError(registry.ErrNotBound))
			Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
			Expect(s.OptedOut("s1", ref(2))).To(BeFalse())
		})
	})

	Describe("Rebind", func() {
		// renamed is thread 1 under the name its repository had before a
		// rename: the same node.
		renamed := func() forge.ThreadRef {
			t := ref(1)
			t.Repo = "octo/old-name"
			return t
		}
		// elsewhere is a binding of another node.
		elsewhere := func() registry.Binding {
			b := binding("s2", 2, registry.Watcher)
			b.NodeID = "PR_other"
			return b
		}

		BeforeEach(func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		})

		It("moves the binding to another session, which starts with no delivered record", func() {
			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			want := binding("s2", 1, registry.Subscriber)
			Expect(s.Bindings()).To(Equal([]registry.Binding{want}))
			_, ok := s.Delivered("s2", ref(1))
			Expect(ok).To(BeFalse(), "the session moved to")
			_, ok = s.Delivered("s1", ref(1))
			Expect(ok).To(BeFalse(), "the session moved from")
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{want}), "after reopen")
		})

		It("moves the binding as it is: its role, mute, origin, basis and records", func() {
			moved := binding("s1", 1, registry.Subscriber)
			moved.Own, moved.Muted, moved.Origin = false, true, registry.OriginCreation
			moved.Committed, moved.BackportOf, moved.Basis = true, 19026, registry.BasisCommitted
			Expect(s.Bind(moved)).To(Succeed())

			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			moved.Session = "s2"
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{moved}))
		})

		It("moves a watcher binding as a watcher, recording no opt-out for the session moved from", func() {
			Expect(s.Bind(binding("s3", 1, registry.Watcher))).To(Succeed())

			Expect(s.Rebind(ref(1), "s3", "s2")).To(Succeed())

			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.Bindings()).To(ConsistOf(binding("s1", 1, registry.Subscriber), binding("s2", 1, registry.Watcher)))
				Expect(st.OptedOut("s3", ref(1))).To(BeFalse())
			}
		})

		It("records the opt-out of the session a subscriber's binding moved from, which its subscribe ends", func() {
			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			Expect(s.OptedOut("s1", ref(1))).To(BeTrue())
			Expect(open(dir).OptedOut("s1", ref(1))).To(BeTrue(), "after reopen")
			Expect(s.OptedOut("s2", ref(1))).To(BeFalse())
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut))

			explicit := binding("s1", 1, registry.Subscriber)
			explicit.Origin = registry.OriginCommand
			Expect(s.Bind(explicit)).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
		})

		It("records it under the moved binding's name when a watcher's binding moves and a subscriber's of the node "+
			"is removed", func() {
			also := binding("s1", 1, registry.Watcher)
			also.Thread = renamed()
			Expect(s.Bind(also)).To(Succeed())

			Expect(s.Rebind(renamed(), "s1", "s2")).To(Succeed())

			Expect(s.OptedOut("s1", renamed())).To(BeTrue())
			Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
		})

		DescribeTable("replaces every binding the session moved to has of the node, recording no opt-out for it",
			func(name forge.ThreadRef, role registry.Role) {
				b := binding("s3", 1, role)
				b.Thread = name
				Expect(s.Bind(b)).To(Succeed())
				Expect(s.SetDelivered("s3", name, fullDelivered())).To(Succeed())
				Expect(s.Bind(elsewhere())).To(Succeed())

				Expect(s.Rebind(ref(1), "s1", "s3")).To(Succeed())

				for _, st := range []*registry.Store{s, open(dir)} {
					Expect(st.Bindings()).To(ConsistOf(binding("s3", 1, registry.Subscriber), elsewhere()))
					Expect(st.OptedOut("s3", ref(1))).To(BeFalse())
					Expect(st.OptedOut("s3", name)).To(BeFalse())
					got, ok := st.Delivered("s3", ref(1))
					Expect(ok).To(BeTrue(), "the delivered record of the session moved to is kept")
					Expect(got).To(Equal(fullDelivered()))
				}
			},
			Entry("a watcher under the same name", ref(1), registry.Watcher),
			Entry("a watcher under the name before a rename", renamed(), registry.Watcher),
			Entry("a subscriber under the name before a rename", renamed(), registry.Subscriber),
		)

		It("leaves the session moved from no binding of the node, when it held the node under two names, and "+
			"one opt-out, under the moved binding's name", func() {
			also := binding("s1", 1, registry.Watcher)
			also.Thread = renamed()
			Expect(s.Bind(also)).To(Succeed())
			Expect(s.SetDelivered("s1", renamed(), fullDelivered())).To(Succeed())

			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.Bindings()).To(Equal([]registry.Binding{binding("s2", 1, registry.Subscriber)}))
				Expect(st.OptedOut("s1", ref(1))).To(BeTrue())
				Expect(st.OptedOut("s1", renamed())).To(BeFalse())
				for _, name := range []forge.ThreadRef{ref(1), renamed()} {
					_, ok := st.Delivered("s1", name)
					Expect(ok).To(BeFalse(), "the moved-from session's record under %s", name.Repo)
				}
			}
		})

		It("refuses a session not bound to the thread under that name", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())

			Expect(s.Rebind(ref(1), "s3", "s4")).To(MatchError(registry.ErrNotBound))
			Expect(s.Rebind(ref(2), "s1", "s3")).To(MatchError(registry.ErrNotBound))
			Expect(s.Rebind(renamed(), "s1", "s3")).To(MatchError(registry.ErrNotBound))
			Expect(s.Bindings()).To(Equal([]registry.Binding{
				binding("s1", 1, registry.Subscriber),
				binding("s2", 1, registry.Watcher),
			}))
		})

		It("refuses an empty or unchanged target session", func() {
			Expect(s.Rebind(ref(1), "s1", "")).To(MatchError(registry.ErrInvalid))
			Expect(s.Rebind(ref(1), "s1", "s1")).To(MatchError(registry.ErrInvalid))
		})

		It("replaces the binding the session moved to holds under the same name of another node, and drops "+
			"that node's delivered record", func() {
			other := binding("s2", 1, registry.Watcher)
			other.NodeID = "PR_other"
			Expect(s.Bind(other)).To(Succeed())
			Expect(s.SetDelivered("s2", ref(1), fullDelivered())).To(Succeed())

			Expect(s.Rebind(ref(1), "s1", "s2")).To(Succeed())

			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.Bindings()).To(Equal([]registry.Binding{binding("s2", 1, registry.Subscriber)}))
				_, ok := st.Delivered("s2", ref(1))
				Expect(ok).To(BeFalse(), "the other node's record is not the moved binding's")
			}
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

		It("carries the session's opt-outs to the new id, keeping one the new id already holds for the thread "+
			"as one, and leaves every other session's", func() {
			for _, b := range []registry.Binding{
				binding("old", 4, registry.Subscriber), binding("old", 5, registry.Subscriber),
				binding("new", 5, registry.Subscriber), binding("other", 4, registry.Subscriber),
			} {
				Expect(s.Bind(b)).To(Succeed())
				Expect(s.Unbind(b.Session, b.Thread)).To(Succeed())
			}

			Expect(s.MoveSession("old", "new")).To(Succeed())

			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.OptedOut("new", ref(4))).To(BeTrue())
				Expect(st.OptedOut("new", ref(5))).To(BeTrue())
				Expect(st.OptedOut("old", ref(4))).To(BeFalse())
				Expect(st.OptedOut("old", ref(5))).To(BeFalse())
				Expect(st.OptedOut("other", ref(4))).To(BeTrue())
				Expect(st.OptedOut("other", ref(5))).To(BeFalse())
			}
			_, optOuts, ok := strings.Cut(string(readFile(filepath.Join(dir, "bindings.yaml"))), "\nopt_outs:\n")
			Expect(ok).To(BeTrue())
			Expect(strings.Count(optOuts, "    session: new\n")).To(Equal(2), "one opt-out each of threads 4 and 5")
		})

		It("carries the opt-outs of a session that holds no binding", func() {
			Expect(s.Bind(binding("gone", 4, registry.Subscriber))).To(Succeed())
			Expect(s.Unbind("gone", ref(4))).To(Succeed())

			Expect(s.MoveSession("gone", "new")).To(Succeed())

			for _, st := range []*registry.Store{s, open(dir)} {
				Expect(st.OptedOut("new", ref(4))).To(BeTrue())
				Expect(st.OptedOut("gone", ref(4))).To(BeFalse())
			}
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
