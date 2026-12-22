package registry_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// v2Bindings and v2State are JSON files as the releases that know number
// spaces write them for a directory holding a thread in one: version 2.
const (
	v2Bindings = `{
  "version": 2,
  "bindings": [
    {
      "thread": {"host": "toy.test", "repo": "fleet/east/harbor", "space": "change", "number": 5},
      "node_id": "N_change", "repo_id": "R_harbor", "kind": 1, "own": true, "session": "s1",
      "role": "owner", "explicit": true, "muted": false
    }
  ],
  "opt_outs": [{"host": "toy.test", "repo": "fleet/east/harbor", "space": "issue", "number": 5}]
}`
	v2State = `{
  "version": 2,
  "delivered": [],
  "pending": {
    "s1": [{"kind": 2, "thread": {"host": "toy.test", "repo": "fleet/east/harbor", "space": "change", "number": 5},
            "value": "done"}]
  }
}`
)

// toyRef is thread 5 in space on a path of the toy's host three segments
// deep.
func toyRef(space string) forge.ThreadRef {
	return forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: space, Number: 5}
}

func toyBinding(session, space string, role registry.Role) registry.Binding {
	return registry.Binding{
		Thread: toyRef(space), NodeID: "N_" + space, RepoID: "R_harbor", Kind: forge.Change,
		Own: true, Session: session, Role: role, Origin: registry.OriginCommand,
	}
}

// v060Bindings are the bindings testdata/v060/bindings.json holds, as
// v0.6.0 wrote them: a subscriber binding the account opened, a backport of it,
// a pull request bound as committed to, a backport of that one, and a
// backport assigned to the account.
func v060Bindings() []registry.Binding {
	b := func(n int, mutate func(*registry.Binding)) registry.Binding {
		out := registry.Binding{
			Thread: ref(n), NodeID: fmt.Sprintf("PR_%d", n), RepoID: "R_repo", Kind: forge.Change,
			Session: "s1", Role: registry.Subscriber,
		}
		mutate(&out)
		return out
	}
	return []registry.Binding{
		b(1, func(b *registry.Binding) { b.Own, b.Origin = true, registry.OriginCommand }),
		b(2, func(b *registry.Binding) { b.BackportOf = 1 }),
		b(4, func(b *registry.Binding) { b.Committed = true }),
		b(3, func(b *registry.Binding) { b.BackportOf, b.Basis = 4, registry.BasisCommitted }),
		b(5, func(b *registry.Binding) {
			b.Session, b.BackportOf, b.Basis = "s2", 9, registry.BasisAssigned
		}),
	}
}

// convertedState is testdata/state.v3.yaml, a version 3 file, as this build
// writes the same state: at version 5, with nothing learned, under the
// header that says it may hold what the daemon learned.
func convertedState() string {
	GinkgoHelper()
	golden := string(readFile(filepath.Join("testdata", "state.v3.yaml")))
	golden = strings.Replace(golden, "\nversion: 3\n", "\nversion: 5\n", 1)
	const (
		was = "and the facts waiting to be told. "
		is  = "the facts waiting to be told, and what the daemon learned while it ran. "
	)
	return strings.Replace(golden, was, is, 1)
}

// convertedBindings is testdata/bindings.v3.yaml, a version 3 file, as this
// build writes the same bindings: at version 4, the subscriber made by a
// command, and the watcher's explicit: false left out.
func convertedBindings() string {
	GinkgoHelper()
	out := string(readFile(filepath.Join("testdata", "bindings.v3.yaml")))
	for _, edit := range [][2]string{
		{"\nversion: 3\n", "\nversion: 4\n"},
		{"    role: owner\n    explicit: true\n    muted: false\n", "    role: subscriber\n    muted: false\n    origin: command\n"},
		{"    explicit: false\n", ""},
	} {
		next := strings.Replace(out, edit[0], edit[1], 1)
		Expect(next).NotTo(Equal(out), "edit %q", edit[0])
		out = next
	}
	return out
}

// goldenBindings is testdata/bindings.yaml.golden, the pinned version 4 file.
func goldenBindings() string {
	GinkgoHelper()
	return string(readFile(filepath.Join("testdata", "bindings.yaml.golden")))
}

// pinnedYAML is the content this build writes for name when it converts
// the pinned JSON file of the same name.
func pinnedYAML(name string) string {
	GinkgoHelper()
	if name == "state.yaml" {
		return convertedState()
	}
	return convertedBindings()
}

// names lists dir.
func names(dir string) []string {
	GinkgoHelper()
	entries, err := os.ReadDir(dir)
	Expect(err).NotTo(HaveOccurred())
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

var _ = Describe("converting a state directory an earlier release wrote in JSON", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	It("converts a v0.3.0 directory unchanged into the pinned YAML, and moves the JSON files aside", func() {
		Expect(os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "v030")))).To(Succeed())

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true}))
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Origin = registry.OriginCommand
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bindings()).To(Equal([]registry.Binding{subscriber, watcher}))
		Expect(s.OptedOut("", ref(2))).To(BeTrue(), "thread %s", ref(2))
		got, ok := s.Delivered("s1", ref(1))
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(fullDelivered()))
		Expect(s.Pending("s1")).To(Equal(facts()))
		for _, name := range []string{"bindings.yaml", "state.yaml"} {
			Expect(string(readFile(filepath.Join(dir, name)))).To(Equal(pinnedYAML(name)), "file %s", name)
		}
		for _, name := range []string{"bindings.json", "state.json"} {
			Expect(readFile(filepath.Join(dir, name+".migrated"))).
				To(Equal(readFile(filepath.Join("testdata", "v030", name))), "file %s", name)
		}
		Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock", "bindings.json.migrated", "state.json.migrated"))
	})

	It("converts the pinned JSON files into the pinned YAML files", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		for _, name := range []string{"bindings.json", "state.json"} {
			Expect(os.WriteFile(filepath.Join(dir, name), readFile(filepath.Join("testdata", name+".golden")), 0o600)).
				To(Succeed())
		}

		open(dir)

		for _, name := range []string{"bindings.yaml", "state.yaml"} {
			Expect(string(readFile(filepath.Join(dir, name)))).To(Equal(pinnedYAML(name)), "file %s", name)
		}
	})

	It("converts a v0.6.0 directory unchanged, writing the YAML a store binding the same writes", func() {
		Expect(os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "v060")))).To(Succeed())
		fresh := filepath.Join(GinkgoT().TempDir(), "fresh")
		f := open(fresh)
		for _, b := range v060Bindings() {
			Expect(f.Bind(b)).To(Succeed())
		}
		want := readFile(filepath.Join(fresh, "bindings.yaml"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true, StateReset: true}), "the directory held no state.json")
		Expect(s.Bindings()).To(Equal(v060Bindings()))
		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(Equal(string(want)))
		Expect(readFile(filepath.Join(dir, "bindings.json.migrated"))).
			To(Equal(readFile(filepath.Join("testdata", "v060", "bindings.json"))))
	})

	It("converts version 2 files, keeping each thread's space", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "bindings.json"), []byte(v2Bindings), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "state.json"), []byte(v2State), 0o600)).To(Succeed())

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true}))
		Expect(s.Bindings()).To(Equal([]registry.Binding{toyBinding("s1", "change", registry.Subscriber)}))
		Expect(s.OptedOut("", toyRef("issue"))).To(BeTrue())
		Expect(s.Pending("s1")).To(Equal([]differ.Fact{{Kind: differ.StateChanged, Thread: toyRef("change"), Value: "done"}}))
		r := open(dir)
		Expect(r.Bindings()).To(Equal(s.Bindings()), "the YAML holds what was converted")
		Expect(r.Pending("s1")).To(Equal(s.Pending("s1")))
	})
})

var _ = Describe("the format version of the YAML files", func() {
	It("is 4 for bindings.yaml and 5 for state.yaml, with or without a thread in a number space", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "state")
		version := map[string]string{"bindings.yaml": "\nversion: 4\n", "state.yaml": "\nversion: 5\n"}
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		for _, name := range []string{"bindings.yaml", "state.yaml"} {
			Expect(string(readFile(filepath.Join(dir, name)))).To(ContainSubstring(version[name]), "file %s", name)
		}

		Expect(s.Bind(toyBinding("s1", "issue", registry.Watcher))).To(Succeed())
		Expect(s.SetPending("s1", []differ.Fact{{Kind: differ.StateChanged, Thread: toyRef("issue"), Value: "done"}})).
			To(Succeed())
		Expect(s.Flush()).To(Succeed())

		for _, name := range []string{"bindings.yaml", "state.yaml"} {
			raw := string(readFile(filepath.Join(dir, name)))
			Expect(raw).To(ContainSubstring(version[name]), "file %s", name)
			Expect(raw).To(ContainSubstring("space: issue\n"), "file %s", name)
		}
	})
})

var _ = Describe("two threads differing only in space", func() {
	It("are two bindings, two records and two opt-outs", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "state")
		s := open(dir)
		issue, change := toyBinding("s1", "issue", registry.Subscriber), toyBinding("s1", "change", registry.Subscriber)
		Expect(s.Bind(issue)).To(Succeed())
		Expect(s.Bind(change)).To(Succeed(), "one subscriber each")
		closed := differ.Delivered{State: "done"}
		Expect(s.SetDelivered("s1", issue.Thread, fullDelivered())).To(Succeed())
		Expect(s.SetDelivered("s1", change.Thread, closed)).To(Succeed())

		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{issue, change}))
		got, ok := r.Delivered("s1", issue.Thread)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(fullDelivered()), "the issue's record")
		got, ok = r.Delivered("s1", change.Thread)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(closed), "the change's record")

		Expect(r.Unbind("s1", issue.Thread)).To(Succeed())
		Expect(r.OptedOut("s1", issue.Thread)).To(BeTrue(), "the issue is opted out")
		Expect(r.OptedOut("s1", change.Thread)).To(BeFalse(), "the change is not")
		Expect(r.Unbind("s1", change.Thread)).To(Succeed())

		o := open(dir)
		Expect(o.Bindings()).To(BeEmpty())
		Expect(o.OptedOut("s1", issue.Thread)).To(BeTrue(), "issue after reopen")
		Expect(o.OptedOut("s1", change.Thread)).To(BeTrue(), "change after reopen")
		Expect(o.OptedOut("s1", toyRef(""))).To(BeFalse(), "no space")
	})
})
