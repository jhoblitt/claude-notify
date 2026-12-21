package registry_test

import (
	"bytes"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// v040Bindings is a bindings.json as v0.4.0 writes it: a subscriber binding the
// account opened and a backport of it.
const v040Bindings = `{
  "version": 1,
  "bindings": [
    {
      "thread": {
        "host": "github.com",
        "repo": "octo/repo",
        "number": 1
      },
      "node_id": "PR_node",
      "repo_id": "R_repo",
      "kind": 1,
      "own": true,
      "session": "s1",
      "role": "owner",
      "explicit": true,
      "muted": false
    },
    {
      "thread": {
        "host": "github.com",
        "repo": "octo/repo",
        "number": 2
      },
      "node_id": "PR_backport",
      "repo_id": "R_repo",
      "kind": 1,
      "own": false,
      "session": "s1",
      "role": "owner",
      "explicit": false,
      "muted": false,
      "backport_of": 1
    }
  ],
  "opt_outs": []
}`

var _ = Describe("a binding the account committed to, and a backport's basis", func() {
	var dir string

	committed := func() registry.Binding {
		b := binding("s1", 3, registry.Subscriber)
		b.NodeID, b.Own, b.Committed = "PR_committed", false, true
		return b
	}
	backport := func(basis registry.Basis) registry.Binding {
		b := binding("s1", 2, registry.Subscriber)
		b.NodeID, b.Own, b.BackportOf, b.BackportBasis = "PR_backport", false, 1, basis
		return b
	}

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	DescribeTable("is written under its own key and read back through a reopen",
		func(b registry.Binding, written string) {
			s := open(dir)
			Expect(s.Bind(b)).To(Succeed())

			Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(ContainSubstring(written))
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{b}))
		},
		Entry("committed", committed(), "\n    committed: true\n"),
		Entry("a backport whose original the account committed to", backport(registry.BasisCommitted),
			"\n    backport_of: 1\n    backport_basis: committed\n"),
		Entry("a backport assigned to the account", backport(registry.BasisAssigned),
			"\n    backport_of: 1\n    backport_basis: assigned\n"),
	)

	It("converts a file v0.4.0 wrote unchanged, its backport's original the account's own, writing no basis",
		func() {
			Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
			path := filepath.Join(dir, "bindings.json")
			Expect(os.WriteFile(path, []byte(v040Bindings), 0o600)).To(Succeed())

			s, rec := openRec(dir)

			Expect(rec.BindingsRestored).To(BeFalse())
			Expect(rec.Migrated).To(BeTrue())
			subscriber := binding("s1", 1, registry.Subscriber)
			subscriber.Explicit = true
			Expect(s.Bindings()).To(Equal([]registry.Binding{subscriber, backport(registry.BasisOpened)}))
			Expect(string(readFile(path + ".migrated"))).To(Equal(v040Bindings))
			yaml := string(readFile(filepath.Join(dir, "bindings.yaml")))
			Expect(yaml).To(ContainSubstring("\n    backport_of: 1\n"))
			Expect(yaml).NotTo(ContainSubstring("backport_basis"))
		})

	It("writes no new key for bindings that have none of the new records, as the pinned format", func() {
		s := open(dir)
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Explicit = true
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bind(subscriber)).To(Succeed())
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", ref(2))).To(Succeed())

		Expect(readFile(filepath.Join(dir, "bindings.yaml"))).
			To(Equal(readFile(filepath.Join("testdata", "bindings.yaml.golden"))))
	})

	DescribeTable("makes a stored file fail to open, naming the binding's line and what it breaks",
		func(b registry.Binding, from, to, reason string) {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(b)).To(Succeed())
			path := filepath.Join(dir, "bindings.yaml")
			raw := readFile(path)
			edited := bytes.Replace(raw, []byte(from), []byte(to), 1)
			Expect(edited).NotTo(Equal(raw))
			Expect(os.WriteFile(path, edited, 0o600)).To(Succeed())

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: line 17: " + reason +
				"; fix that line, or copy bindings.yaml.bak over the file"))
			Expect(readFile(path)).To(Equal(edited))
		},
		Entry("a basis it does not know", backport(registry.BasisAssigned),
			"backport_basis: assigned", "backport_basis: bogus", "backport_basis is not a basis this build knows"),
		Entry("a basis with no backport record", backport(registry.BasisAssigned),
			"    backport_of: 1\n", "", "backport_basis is set without backport_of"),
		Entry("committed on a pull request the account opened", committed(),
			"own: false\n    session: s1\n    role: owner\n    explicit: false\n    muted: false\n    committed",
			"own: true\n    session: s1\n    role: owner\n    explicit: false\n    muted: false\n    committed",
			"committed is set on a thread the account opened"),
		Entry("committed on a watcher binding", committed(),
			"role: owner\n    explicit: false\n    muted: false\n    committed",
			"role: watcher\n    explicit: false\n    muted: false\n    committed",
			"committed is set on a watcher binding"),
		Entry("committed on an issue", committed(),
			"kind: 1\n    own: false\n    session: s1\n    role: owner\n    explicit: false\n    muted: false\n    committed",
			"kind: 2\n    own: false\n    session: s1\n    role: owner\n    explicit: false\n    muted: false\n    committed",
			"committed is set on a thread that is not a change"),
	)

	It("treats a committed pull request as the account's own, while Own says who opened it", func() {
		b := committed()
		Expect(b.Own).To(BeFalse())
		Expect(b.IsCommitted()).To(BeTrue())
		Expect(b.TreatedAsOwn()).To(BeTrue())

		b.Kind = forge.Issue
		Expect(b.IsCommitted()).To(BeFalse(), "an issue is never one")
		Expect(b.TreatedAsOwn()).To(BeFalse())
	})

	It("moves the records with a binding that is assigned to another session or follows a cleared session", func() {
		s := open(dir)
		Expect(s.Bind(committed())).To(Succeed())
		Expect(s.Bind(backport(registry.BasisAssigned))).To(Succeed())

		Expect(s.Rebind(ref(3), "s1", "s2")).To(Succeed())
		Expect(s.MoveSession("s1", "s3")).To(Succeed())

		moved := committed()
		moved.Session, moved.Explicit = "s2", true
		bp := backport(registry.BasisAssigned)
		bp.Session = "s3"
		Expect(open(dir).Bindings()).To(ConsistOf(moved, bp))
	})
})
