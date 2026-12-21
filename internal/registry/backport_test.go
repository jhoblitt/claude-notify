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

var _ = Describe("a backport record", func() {
	var dir string

	backport := func() registry.Binding {
		b := binding("s1", 2, registry.Subscriber)
		b.NodeID, b.Own, b.BackportOf = "PR_backport", false, 19026
		return b
	}

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	It("is written as backport_of and read back through a reopen", func() {
		s := open(dir)
		Expect(s.Bind(backport())).To(Succeed())

		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(ContainSubstring("\n    backport_of: 19026\n"))
		Expect(open(dir).Bindings()).To(Equal([]registry.Binding{backport()}))
	})

	It("is absent from a file v0.3.0 wrote, which converts unchanged", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		golden := readFile(filepath.Join("testdata", "bindings.json.golden"))
		Expect(golden).NotTo(ContainSubstring("backport_of"))
		Expect(os.WriteFile(filepath.Join(dir, "bindings.json"), golden, 0o600)).To(Succeed())

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true, StateReset: true}), "the directory held no state.json")
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Explicit = true
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bindings()).To(Equal([]registry.Binding{subscriber, watcher}))
	})

	DescribeTable("makes a stored file fail to open, naming the binding's line and what it breaks, "+
		"and leaving the file and its backup as they were",
		func(from, to, reason string) {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(backport())).To(Succeed())
			path := filepath.Join(dir, "bindings.yaml")
			bak := readFile(path + ".bak")
			raw := readFile(path)
			edited := bytes.Replace(raw, []byte(from), []byte(to), 1)
			Expect(edited).NotTo(Equal(raw))
			Expect(os.WriteFile(path, edited, 0o600)).To(Succeed())

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: line 17: " + reason +
				"; fix that line, or copy bindings.yaml.bak over the file"))
			Expect(readFile(path)).To(Equal(edited))
			Expect(readFile(path + ".bak")).To(Equal(bak))
		},
		Entry("when it is negative", "backport_of: 19026", "backport_of: -19026",
			"backport_of is outside the thread-number range"),
		Entry("when it is past the thread-number range", "backport_of: 19026", "backport_of: 2147483648",
			"backport_of is outside the thread-number range"),
		Entry("when it is set on an issue", "kind: 1\n    own: false", "kind: 2\n    own: false",
			"backport_of is set on a thread that is not a change"),
		Entry("when it is set on a watcher binding", "role: owner\n    explicit: false\n    muted: false\n    backport_of",
			"role: watcher\n    explicit: false\n    muted: false\n    backport_of",
			"backport_of is set on a watcher binding"),
	)

	It("treats the thread as the account's own, while Own says who opened it", func() {
		b := backport()
		Expect(b.Own).To(BeFalse())
		Expect(b.IsBackport()).To(BeTrue())
		Expect(b.TreatedAsOwn()).To(BeTrue())

		b.BackportOf = 0
		Expect(b.TreatedAsOwn()).To(BeFalse())

		b.Kind, b.BackportOf = forge.Issue, 19026
		Expect(b.TreatedAsOwn()).To(BeFalse(), "a record on an issue is no backport")
	})
})
