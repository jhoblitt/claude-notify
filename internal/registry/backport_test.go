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
		b := binding("s1", 2, registry.Owner)
		b.NodeID, b.Own, b.BackportOf = "PR_backport", false, 19026
		return b
	}

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	It("is written as backport_of and read back through a reopen", func() {
		s := open(dir)
		Expect(s.Bind(backport())).To(Succeed())

		Expect(string(readFile(filepath.Join(dir, "bindings.json")))).To(ContainSubstring(`"backport_of": 19026`))
		Expect(open(dir).Bindings()).To(Equal([]registry.Binding{backport()}))
	})

	It("is absent from a file v0.3.0 wrote, which loads unchanged", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		golden := readFile(filepath.Join("testdata", "bindings.json.golden"))
		Expect(golden).NotTo(ContainSubstring("backport_of"))
		Expect(os.WriteFile(filepath.Join(dir, "bindings.json"), golden, 0o600)).To(Succeed())

		s, rec := openRec(dir)

		Expect(rec.BindingsRestored).To(BeFalse())
		owner := binding("s1", 1, registry.Owner)
		owner.Explicit = true
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bindings()).To(Equal([]registry.Binding{owner, watcher}))
	})

	DescribeTable("makes a stored file unreadable, so the backup is used",
		func(from, to string) {
			first := binding("s1", 1, registry.Owner)
			s := open(dir)
			Expect(s.Bind(first)).To(Succeed())
			Expect(s.Bind(backport())).To(Succeed())
			path := filepath.Join(dir, "bindings.json")
			raw := readFile(path)
			edited := bytes.Replace(raw, []byte(from), []byte(to), 1)
			Expect(edited).NotTo(Equal(raw))
			Expect(os.WriteFile(path, edited, 0o600)).To(Succeed())

			r, rec := openRec(dir)

			Expect(rec.BindingsRestored).To(BeTrue())
			Expect(r.Bindings()).To(Equal([]registry.Binding{first}))
		},
		Entry("when it is negative", `"backport_of": 19026`, `"backport_of": -19026`),
		Entry("when it is past the thread-number range", `"backport_of": 19026`, `"backport_of": 2147483648`),
		Entry("when it is set on an issue", `"kind": 1,
      "own": false`, `"kind": 2,
      "own": false`),
		Entry("when it is set on a watcher binding", `"role": "owner",
      "explicit": false,
      "muted": false,
      "backport_of"`, `"role": "watcher",
      "explicit": false,
      "muted": false,
      "backport_of"`),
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
