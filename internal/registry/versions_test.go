package registry_test

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// goldenBackport is the backport binding testdata/bindings.yaml.golden
// holds: thread 4, a backport of 3, whose original the account committed to.
func goldenBackport() registry.Binding {
	b := binding("s1", 4, registry.Subscriber)
	b.NodeID, b.Own, b.Origin, b.BackportOf, b.Basis = "PR_backport", false, registry.OriginBackport, 3, registry.BasisCommitted
	return b
}

// goldenSubscriber and goldenWatcher are the two bindings of thread 1 that
// testdata/bindings.yaml.golden and bindings.v3.yaml hold.
func goldenSubscriber() registry.Binding {
	b := binding("s1", 1, registry.Subscriber)
	b.Origin = registry.OriginCommand
	return b
}

func goldenWatcher() registry.Binding {
	b := binding("s2", 1, registry.Watcher)
	b.Own, b.Muted = false, true
	return b
}

var _ = Describe("bindings.yaml at each version", func() {
	var dir, path string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		path = filepath.Join(dir, "bindings.yaml")
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
	})

	put := func(body string) {
		GinkgoHelper()
		Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
	}
	v3 := func() string {
		GinkgoHelper()
		return string(readFile(filepath.Join("testdata", "bindings.v3.yaml")))
	}
	// edited is body with each pair of edits made once, failing the spec
	// when one finds nothing to replace.
	edited := func(body string, edits ...string) string {
		GinkgoHelper()
		for i := 0; i+1 < len(edits); i += 2 {
			next := strings.Replace(body, edits[i], edits[i+1], 1)
			Expect(next).NotTo(Equal(body), "edit %q", edits[i])
			body = next
		}
		return body
	}

	It("reads version 3, and writes version 4 as pinned at the next binding change, which loads back the same", func() {
		put(v3())

		s := open(dir)

		Expect(s.Bindings()).To(Equal([]registry.Binding{goldenSubscriber(), goldenWatcher()}),
			"explicit: true is made by a command; explicit: false is of an unknown origin")
		Expect(s.OptedOut("", ref(2))).To(BeTrue())
		Expect(string(readFile(path))).To(Equal(v3()), "opening writes nothing")

		Expect(s.Bind(binding("s1", 3, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(goldenBackport())).To(Succeed())
		Expect(s.Unbind("s1", ref(3))).To(Succeed())

		Expect(string(readFile(path))).To(Equal(goldenBindings()))
		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{goldenSubscriber(), goldenWatcher(), goldenBackport()}))
		Expect(r.OptedOut("", ref(2))).To(BeTrue(), "the opt-out of every session")
		Expect(r.OptedOut("s1", ref(3))).To(BeTrue(), "the opt-out of s1")
	})

	It("reads a version 3 backport_basis as the binding's basis", func() {
		put(edited(v3(), "    muted: false\n", "    muted: false\n    backport_of: 7\n    backport_basis: committed\n"))

		b := open(dir).Bindings()[0]

		Expect(b.Basis).To(Equal(registry.BasisCommitted))
		Expect(b.BackportOf).To(Equal(7))
	})

	DescribeTable("refuses a version 3 file as that release refused it, naming the line",
		func(want string, edits ...string) {
			put(edited(v3(), edits...))

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: " + want + "; fix that line"))
		},
		Entry("an origin", "line 17: unknown key", "    muted: false\n", "    muted: false\n    origin: command\n"),
		Entry("a basis", "line 17: unknown key", "    muted: false\n", "    muted: false\n    basis: committed\n"),
		Entry("an identifier", "line 9: unknown key", "      number: 1\n", "      number: 1\n      ident: n-1\n"),
		Entry("an opt-out's session", "line 33: unknown key", "    number: 2\n", "    number: 2\n    session: s1\n"),
		Entry("the role word of version 4", "line 5: the role is not one this version of the file holds",
			"role: owner", "role: subscriber"),
		Entry("a role it does not know", "line 5: the role is not one this version of the file holds",
			"role: owner", "role: boss"),
		Entry("two subscribers of one thread", "line 17: a second subscriber binding of the thread",
			"role: watcher", "role: owner"),
		Entry("a thread numbered zero", "line 5: the thread's number is not above zero", "number: 1", "number: 0"),
		Entry("a basis that release did not know", "line 5: backport_basis is not a basis this build knows",
			"    muted: false\n", "    muted: false\n    backport_of: 7\n    backport_basis: fork\n"),
		Entry("a basis with no backport_of", "line 5: backport_basis is set without backport_of",
			"    muted: false\n", "    muted: false\n    backport_basis: assigned\n"),
	)

	DescribeTable("refuses a version 4 file that breaks one of its rules, naming the line",
		func(want string, edits ...string) {
			put(edited(goldenBindings(), edits...))

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: " + want + "; fix that line"))
		},
		Entry("explicit", "line 16: unknown key", "    muted: false\n", "    muted: false\n    explicit: true\n"),
		Entry("backport_basis", "line 16: unknown key", "    muted: false\n", "    muted: false\n    backport_basis: committed\n"),
		Entry("the role word of version 3", "line 5: the role is neither subscriber nor watcher",
			"role: subscriber", "role: owner"),
		Entry("an origin it does not know", "line 5: the origin is not one this build knows",
			"origin: command", "origin: forked"),
		Entry("a basis of another form", "line 28: the basis is not 1 to 32 lowercase letters and _",
			"basis: committed", "basis: Fork!"),
		Entry("a basis on a watcher binding", "line 17: basis is set on a watcher binding",
			"    muted: true\n", "    muted: true\n    basis: fork\n"),
		Entry("a thread with neither a number nor an identifier", "line 5: the thread has neither a number nor an identifier",
			"      number: 1\n", ""),
		Entry("a thread with both", "line 5: the thread has both a number and an identifier",
			"      number: 1\n", "      number: 1\n      ident: n-1\n"),
		Entry("an identifier of 65 bytes", "line 5: the thread's identifier is not 1 to 64 letters, digits and -",
			"      number: 1\n", "      ident: "+strings.Repeat("a", 65)+"\n"),
		Entry("an identifier with a character it may not hold", "line 5: the thread's identifier is not 1 to 64 letters, digits and -",
			"      number: 1\n", "      ident: a_b\n"),
		Entry("an opt-out's session that is not a session id", "line 46: an opt-out's session is not a session id",
			"    number: 3\n    session: s1\n", "    number: 3\n"+`    session: "x y"`+"\n"),
		Entry("an opt-out's identifier with a character it may not hold",
			"line 43: the thread's identifier is not 1 to 64 letters, digits and -",
			"    number: 2\n", "    ident: a_b\n"),
	)

	DescribeTable("keeps on a pull request an origin and a basis no path of this build writes there, writing them back unchanged",
		func(check func(registry.Binding), edits ...string) {
			body := edited(goldenBindings(), edits...)
			put(body)

			s := open(dir)
			bs := s.Bindings()
			check(bs[len(bs)-1])
			Expect(s.Bind(bs[0])).To(Succeed(), "a binding change writes the file")

			Expect(string(readFile(path))).To(Equal(body))
		},
		Entry("origin: fork", func(b registry.Binding) {
			Expect(b.Origin).To(Equal(registry.OriginFork))
			Expect(b.Explicit()).To(BeFalse())
		}, "origin: backport", "origin: fork"),
		Entry("a basis on a binding with no backport_of", func(b registry.Binding) {
			Expect(b.Basis).To(Equal("fork"))
			Expect(b.IsBackport()).To(BeFalse())
		}, "    backport_of: 3\n    basis: committed\n", "    basis: fork\n"),
	)

	It("goes back to version 3 by the reference's steps with two subscribers of one thread, one a backport", func() {
		a := binding("s1", 4, registry.Subscriber)
		a.Origin = registry.OriginCommand
		b := binding("s2", 4, registry.Subscriber)
		b.Own, b.Origin, b.BackportOf, b.Basis = false, registry.OriginBackport, 3, registry.BasisCommitted
		s := open(dir)
		Expect(s.Bind(a)).To(Succeed())
		Expect(s.Bind(b)).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", ref(2))).To(Succeed())
		release()

		put(edited(string(readFile(path)),
			"version: 4", "version: 3",
			"    session: s1\n    role: subscriber\n", "    session: s1\n    role: owner\n",
			"    session: s2\n    role: subscriber\n    muted: false\n    origin: backport\n    backport_of: 3\n    basis: committed\n",
			"    session: s2\n    role: watcher\n    muted: false\n",
			"    origin: command\n", "    explicit: true\n",
			"    number: 2\n    session: s1\n", "    number: 2\n"))

		watcher := binding("s2", 4, registry.Watcher)
		watcher.Own = false
		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{a, watcher}))
		Expect(r.OptedOut("", ref(2))).To(BeTrue())
	})

	It("holds a thread named by an identifier, with no number", func() {
		b := binding("s1", 1, registry.Subscriber)
		b.Thread = forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-1"}
		s := open(dir)
		Expect(s.Bind(b)).To(Succeed())
		Expect(string(readFile(path))).To(ContainSubstring("      space: notice\n      ident: n-1\n    node_id:"))
		Expect(open(dir).Bindings()).To(Equal([]registry.Binding{b}))
		release()
		s = open(dir)
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", b.Thread)).To(Succeed())

		raw := string(readFile(path))
		Expect(raw).To(ContainSubstring("    space: notice\n    ident: n-1\n    session: s1\n"), "the opt-out")
		Expect(raw).NotTo(ContainSubstring("number: 0"))
		r := open(dir)
		Expect(r.OptedOut("s1", b.Thread)).To(BeTrue())
		Expect(r.OptedOut("s1", forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: "n-2"})).
			To(BeFalse())
	})
})

var _ = Describe("a file whose version is not one", func() {
	DescribeTable("is refused for its version, before any other key is judged",
		func(version, want string) {
			for _, name := range []string{"bindings", "state"} {
				dir := filepath.Join(GinkgoT().TempDir(), "state")
				Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
				golden := string(readFile(filepath.Join("testdata", name+".yaml.golden")))
				_, rest, ok := strings.Cut(golden, "\nversion: ")
				Expect(ok).To(BeTrue())
				_, rest, _ = strings.Cut(rest, "\n")
				head, _, _ := strings.Cut(golden, "version: ")
				body := head + version + rest
				Expect(os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(body), 0o600)).To(Succeed())

				_, _, err := registry.Open(dir)

				Expect(err).To(MatchError(registry.ErrUnloadable), "file %s", name)
				Expect(err).To(MatchError(ContainSubstring(name+".yaml does not load: "+want+"; ")), "file %s", name)
			}
		},
		Entry("missing", "", "line 3: format version missing or below 3"),
		Entry("empty", "version:\n", "line 3: format version missing or below 3"),
		Entry("null", "version: null\n", "line 3: format version missing or below 3"),
		Entry("zero", "version: 0\n", "line 3: format version missing or below 3"),
		Entry("negative", "version: -4\n", "line 3: format version missing or below 3"),
		Entry("a word", "version: four\n", "line 3: wrong type: want a whole number"),
		Entry("a fraction", "version: 4.5\n", "line 3: wrong type: want a whole number"),
		Entry("a list", "version: [4]\n", "line 3: wrong type: want a whole number"),
		Entry("an alias", "kind: &v 4\nversion: *v\n", "line 4: alias: these files use none"),
	)

	DescribeTable("is refused as the wrong type when its top level is not a mapping",
		func(body, want string) {
			for _, name := range []string{"bindings", "state"} {
				dir := filepath.Join(GinkgoT().TempDir(), "state")
				Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(body), 0o600)).To(Succeed())

				_, _, err := registry.Open(dir)

				Expect(err).To(MatchError(registry.ErrUnloadable), "file %s", name)
				Expect(err).To(MatchError(ContainSubstring(name+".yaml does not load: "+want+"; ")), "file %s", name)
			}
		},
		Entry("a list", "- version: 4\n", "line 1: wrong type: want a mapping"),
		Entry("a word", "four\n", "line 1: wrong type: want a mapping"),
	)
})

var _ = Describe("threads that differ only in their identifier", func() {
	It("are written in the same order whatever order they were set in", func() {
		idents := []string{"n-1", "n-2", "n-3", "n-4", "n-5", "n-6"}
		files := map[string]string{}
		for _, order := range [][]string{idents, {"n-6", "n-4", "n-2", "n-5", "n-3", "n-1"}} {
			dir := filepath.Join(GinkgoT().TempDir(), "state")
			s := open(dir)
			wakes := registry.Wakes{Threads: map[registry.WakeKey][]time.Time{}, Exempt: map[registry.WakeKey]time.Time{}}
			for _, ident := range order {
				b := binding("s1", 1, registry.Subscriber)
				b.Thread = forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "notice", Ident: ident}
				b.NodeID = "N_" + ident
				Expect(s.Bind(b)).To(Succeed())
				Expect(s.SetDelivered("s1", b.Thread, fullDelivered())).To(Succeed())
				k := registry.WakeKey{Thread: b.Thread, Session: "s1"}
				wakes.Threads[k], wakes.Exempt[k] = []time.Time{t9}, t9
			}
			s.SetPolicyMemory(registry.PolicyMemory{Wakes: wakes})
			Expect(s.Close()).To(Succeed())
			files[strings.Join(order, ",")] = string(readFile(filepath.Join(dir, "state.yaml")))
		}

		Expect(files).To(HaveLen(2))
		var got []string
		for _, f := range files {
			got = append(got, f)
		}
		Expect(got[0]).To(Equal(got[1]))
		Expect(strings.Index(got[0], "ident: n-1")).To(BeNumerically("<", strings.Index(got[0], "ident: n-2")))
	})
})

var _ = Describe("opt-outs", func() {
	var s *registry.Store
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		s = open(dir)
	})

	// explicit is session's binding to thread n made by a command, in role.
	explicit := func(session string, n int, role registry.Role) registry.Binding {
		b := binding(session, n, role)
		b.Origin = registry.OriginCommand
		return b
	}

	It("are recorded for the session whose subscriber binding is unbound, and hold for that session only", func() {
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())

		Expect(s.Unbind("s1", ref(1))).To(Succeed())

		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).
			To(HaveSuffix("opt_outs:\n  - host: github.com\n    repo: octo/repo\n    number: 1\n    session: s1\n"))
		Expect(s.OptedOut("s1", ref(1))).To(BeTrue())
		Expect(s.OptedOut("s2", ref(1))).To(BeFalse())
		Expect(s.OptedOut("", ref(1))).To(BeFalse(), "no opt-out of every session")
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut),
			"a binding not made by a command, for the session that opted out")
		Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(Succeed(), "the same, for another session")
	})

	It("leave every other session's binding, delivered record and pending facts as they were", func() {
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(binding("s2", 1, registry.Subscriber))).To(Succeed())
		for _, id := range []string{"s1", "s2"} {
			Expect(s.SetDelivered(id, ref(1), fullDelivered())).To(Succeed())
			Expect(s.SetPending(id, facts())).To(Succeed())
		}

		Expect(s.Unbind("s1", ref(1))).To(Succeed())

		for _, st := range []*registry.Store{s, open(dir)} {
			Expect(st.Bindings()).To(Equal([]registry.Binding{binding("s2", 1, registry.Subscriber)}))
			got, ok := st.Delivered("s2", ref(1))
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(fullDelivered()))
			Expect(st.Pending("s2")).To(Equal(facts()))
			Expect(st.OptedOut("s1", ref(1))).To(BeTrue())
			Expect(st.OptedOut("s2", ref(1))).To(BeFalse())
		}
	})

	It("are cleared by the session's own subscribe only: never by its watch, nor by another session's command",
		func() {
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Unbind("s1", ref(1))).To(Succeed())

			Expect(s.Bind(explicit("s2", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(explicit("s3", 1, registry.Watcher))).To(Succeed())
			Expect(s.Bind(explicit("s1", 1, registry.Watcher))).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeTrue(), "after another's subscribe, another's watch and its own watch")

			Expect(s.Bind(explicit("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
			Expect(open(dir).OptedOut("s1", ref(1))).To(BeFalse(), "after reopen")
		})

	It("of two sessions on one thread are cleared one at a time, each by its own session's subscribe", func() {
		for _, id := range []string{"s1", "s2"} {
			Expect(s.Bind(binding(id, 1, registry.Subscriber))).To(Succeed())
			Expect(s.Unbind(id, ref(1))).To(Succeed())
		}

		Expect(s.Bind(explicit("s1", 1, registry.Subscriber))).To(Succeed())

		Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
		Expect(s.OptedOut("s2", ref(1))).To(BeTrue())
		r := open(dir)
		Expect(r.OptedOut("s1", ref(1))).To(BeFalse(), "after reopen")
		Expect(r.Bind(binding("s2", 1, registry.Subscriber))).To(MatchError(registry.ErrOptedOut), "after reopen")
	})

	It("read from version 3 hold for every session; a subscribe clears only the subscriber's own", func() {
		Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), readFile(filepath.Join("testdata", "bindings.v3.yaml")),
			0o600)).To(Succeed())
		release()
		s = open(dir)
		for _, id := range []string{"", "s1", "s2", "s9"} {
			Expect(s.OptedOut(id, ref(2))).To(BeTrue(), "session %q", id)
		}
		for _, id := range []string{"s1", "s9"} {
			Expect(s.Bind(binding(id, 2, registry.Subscriber))).To(MatchError(registry.ErrOptedOut), "session %s", id)
		}
		Expect(s.Bind(binding("s1", 3, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", ref(3))).To(Succeed())

		Expect(s.Bind(explicit("s2", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(explicit("s1", 3, registry.Subscriber))).To(Succeed())

		for _, st := range []*registry.Store{s, open(dir)} {
			Expect(st.OptedOut("s2", ref(2))).To(BeTrue(), "the opt-out of every session stays")
			Expect(st.OptedOut("s1", ref(3))).To(BeFalse(), "the subscriber's own is cleared")
		}
		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).
			To(HaveSuffix("opt_outs:\n  - host: github.com\n    repo: octo/repo\n    number: 2\n"))
	})

	It("are not recorded when a watcher binding is unbound", func() {
		Expect(s.Bind(binding("s1", 1, registry.Watcher))).To(Succeed())

		Expect(s.Unbind("s1", ref(1))).To(Succeed())

		Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(HaveSuffix("opt_outs: []\n"))
	})

	It("are not recorded beside an opt-out of every session", func() {
		v3 := string(readFile(filepath.Join("testdata", "bindings.v3.yaml")))
		Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), []byte(strings.Replace(v3, "    number: 2\n", "    number: 1\n", 1)),
			0o600)).To(Succeed())
		release()
		s = open(dir)

		Expect(s.Unbind("s1", ref(1))).To(Succeed())

		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).
			To(HaveSuffix("opt_outs:\n  - host: github.com\n    repo: octo/repo\n    number: 1\n"))
	})
})
