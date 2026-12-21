package registry_test

import (
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("the conversion from JSON", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
	})

	// put writes body as name in the state directory.
	put := func(name string, body []byte) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(dir, name), body, 0o600)).To(Succeed())
	}
	golden := func(name string) []byte {
		GinkgoHelper()
		return readFile(filepath.Join("testdata", name+".golden"))
	}
	// putJSON writes the pinned JSON files, as a release before YAML left
	// them.
	putJSON := func() {
		GinkgoHelper()
		put("bindings.json", golden("bindings.json"))
		put("state.json", golden("state.json"))
	}
	// expectGoldenState checks that s holds what the pinned files hold.
	expectGoldenState := func(s *registry.Store) {
		GinkgoHelper()
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Origin = registry.OriginCommand
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bindings()).To(Equal([]registry.Binding{subscriber, watcher}))
		Expect(s.OptedOut("", ref(2))).To(BeTrue())
		Expect(deliveredOf(s, "s1", ref(1))).To(Equal(fullDelivered()))
		Expect(s.Pending("s1")).To(Equal(facts()))
	}
	// yamlBindings and yamlState are the YAML files a conversion of the
	// pinned JSON files wrote: the bindings at version 4, and the state at
	// version 3, as an earlier release that wrote YAML converted it.
	yamlBindings := func() []byte { return []byte(pinnedYAML("bindings.yaml")) }
	yamlState := func() []byte { return readFile(filepath.Join("testdata", "state.v3.yaml")) }
	// expectGoldenYAML checks that the YAML files are the pinned ones, the
	// state as state says: pinnedYAML for one this build wrote, yamlState
	// for one it kept.
	expectGoldenYAML := func(state string) {
		GinkgoHelper()
		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(Equal(pinnedYAML("bindings.yaml")))
		Expect(string(readFile(filepath.Join(dir, "state.yaml")))).To(Equal(state))
	}

	It("restores bindings.json from its backup when it is corrupt, as the release that wrote it did", func() {
		put("bindings.json", []byte("{not json"))
		put("bindings.json.bak", golden("bindings.json"))
		put("state.json", golden("state.json"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true, BindingsRestored: true}))
		expectGoldenState(s)
		expectGoldenYAML(pinnedYAML("state.yaml"))
		Expect(string(readFile(filepath.Join(dir, "bindings.json.migrated")))).To(Equal("{not json"))
		Expect(readFile(filepath.Join(dir, "bindings.json.bak.migrated"))).To(Equal(golden("bindings.json")))
		Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock",
			"bindings.json.migrated", "bindings.json.bak.migrated", "state.json.migrated"))
	})

	It("converts a directory that holds only the backup of bindings.json", func() {
		put("bindings.json.bak", golden("bindings.json"))
		put("state.json", golden("state.json"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true, BindingsRestored: true}))
		expectGoldenState(s)
	})

	It("converts a directory that holds only state.json, keeping its pending facts", func() {
		put("state.json", golden("state.json"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true}))
		Expect(s.Bindings()).To(BeEmpty())
		Expect(s.Pending("s1")).To(Equal(facts()))
		Expect(open(dir).Pending("s1")).To(Equal(facts()))
	})

	It("opens a corrupt state.json as empty and reports it, as the release that wrote it did", func() {
		put("bindings.json", golden("bindings.json"))
		put("state.json", []byte("{not json"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{Migrated: true, StateReset: true}))
		Expect(s.Bindings()).To(HaveLen(2))
		Expect(s.Pending("s1")).To(BeEmpty())
		Expect(string(readFile(filepath.Join(dir, "state.json.migrated")))).To(Equal("{not json"))
		Expect(open(dir).Pending("s1")).To(BeEmpty(), "the YAML holds the empty state")
	})

	It("refuses a JSON file written by a newer version, and writes nothing", func() {
		put("bindings.json", []byte(`{"version": 3, "bindings": [], "opt_outs": []}`))

		_, _, err := registry.Open(dir)

		Expect(err).To(MatchError(registry.ErrNewerFormat))
		Expect(names(dir)).To(ConsistOf("bindings.json", "lock"))
	})

	It("never reads the JSON files again once converted", func() {
		putJSON()
		open(dir)
		put("bindings.json.migrated", []byte("{not json"))
		put("state.json.migrated", []byte("{not json"))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{}))
		expectGoldenState(s)
	})

	It("numbers a JSON file moved aside when its .migrated name is taken, keeping the older copy", func() {
		putJSON()
		put("bindings.json.migrated", []byte("older"))
		put("bindings.json.migrated.2", []byte("older still"))

		open(dir)

		Expect(string(readFile(filepath.Join(dir, "bindings.json.migrated")))).To(Equal("older"))
		Expect(string(readFile(filepath.Join(dir, "bindings.json.migrated.2")))).To(Equal("older still"))
		Expect(readFile(filepath.Join(dir, "bindings.json.migrated.3"))).To(Equal(golden("bindings.json")))
		Expect(readFile(filepath.Join(dir, "state.json.migrated"))).To(Equal(golden("state.json")))
	})

	Context("after a crash", func() {
		It("converts again when only state.yaml was written, not reading it", func() {
			putJSON()
			put("state.yaml", []byte("{not yaml"))

			s, rec := openRec(dir)

			Expect(rec).To(Equal(registry.Recovery{Migrated: true}))
			expectGoldenState(s)
			expectGoldenYAML(pinnedYAML("state.yaml"))
		})

		It("keeps the YAML files and moves the JSON ones aside when both YAML files were written "+
			"and no JSON file was moved", func() {
			putJSON()
			put("bindings.yaml", yamlBindings())
			put("state.yaml", yamlState())

			s, rec := openRec(dir)

			Expect(rec).To(Equal(registry.Recovery{SetAside: true}))
			expectGoldenState(s)
			expectGoldenYAML(string(yamlState()))
			Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock",
				"bindings.json.migrated", "state.json.migrated"))
		})

		It("moves the rest aside when some JSON files were moved", func() {
			put("bindings.json.migrated", golden("bindings.json"))
			put("state.json", golden("state.json"))
			put("bindings.yaml", yamlBindings())
			put("state.yaml", yamlState())

			s, rec := openRec(dir)

			Expect(rec).To(Equal(registry.Recovery{SetAside: true}))
			expectGoldenState(s)
			Expect(readFile(filepath.Join(dir, "bindings.json.migrated"))).To(Equal(golden("bindings.json")))
			Expect(readFile(filepath.Join(dir, "state.json.migrated"))).To(Equal(golden("state.json")))
			Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock",
				"bindings.json.migrated", "state.json.migrated"))
		})

		It("keeps the YAML bindings, reports the state lost, and moves the JSON files aside unread "+
			"when bindings.yaml stands beside them with no state.yaml", func() {
			putJSON()
			put("bindings.yaml", yamlBindings())

			s, rec := openRec(dir)

			Expect(rec).To(Equal(registry.Recovery{SetAside: true, StateReset: true}))
			Expect(s.Bindings()).To(HaveLen(2))
			Expect(s.Pending("s1")).To(BeEmpty())
			Expect(readFile(filepath.Join(dir, "state.json.migrated"))).To(Equal(golden("state.json")))
		})
	})

	It("moves JSON files written by an older build after a downgrade aside, and keeps the YAML state", func() {
		putJSON()
		open(dir)
		release()
		put("bindings.json", []byte(`{"version": 1, "bindings": [], "opt_outs": []}`))

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{SetAside: true}))
		expectGoldenState(s)
		Expect(string(readFile(filepath.Join(dir, "bindings.json.migrated.2")))).To(ContainSubstring(`"bindings": []`))
	})

	It("leaves JSON files beside the YAML ones where they are, and reports none moved, "+
		"until the directory can be synced", func() {
		putJSON()
		put("bindings.yaml", yamlBindings())
		put("state.yaml", yamlState())
		restore := registry.FailDirSync(errors.New("sync failed"))

		s, rec := openRec(dir)
		restore()

		Expect(rec).To(Equal(registry.Recovery{}))
		expectGoldenState(s)
		Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "bindings.yaml", "state.yaml", "lock"))
		_, rec = openRec(dir)
		Expect(rec).To(Equal(registry.Recovery{SetAside: true}))
		Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock",
			"bindings.json.migrated", "state.json.migrated"))
	})

	It("leaves the JSON files where they are when the YAML ones do not load", func() {
		putJSON()
		put("bindings.yaml", []byte("{not yaml"))

		_, _, err := registry.Open(dir)

		Expect(err).To(MatchError(registry.ErrUnloadable))
		Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "bindings.yaml", "lock"))
	})

	Context("when a write fails", func() {
		It("leaves the JSON files as they were, writes no YAML bindings, and says so", func() {
			putJSON()
			DeferCleanup(registry.FailWrite("state.yaml", errors.New("disk full")))

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError("converting the state files from JSON to YAML, which left the JSON files as they were: " +
				"writing state.yaml: disk full"))
			Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "lock"))
			Expect(readFile(filepath.Join(dir, "bindings.json"))).To(Equal(golden("bindings.json")))
		})

		It("removes the state.yaml it wrote when bindings.yaml, the commit point, cannot be written", func() {
			putJSON()
			restore := registry.FailWrite("bindings.yaml", errors.New("disk full"))

			_, _, err := registry.Open(dir)
			restore()

			Expect(err).To(MatchError("converting the state files from JSON to YAML, which left the JSON files as they were: " +
				"writing bindings.yaml: disk full"))
			Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "lock"))
			s, rec := openRec(dir)
			Expect(rec).To(Equal(registry.Recovery{Migrated: true}), "the next open converts")
			expectGoldenState(s)
		})

		It("leaves the JSON files in place and fails the start, saying the write was not synced, "+
			"when bindings.yaml is in place but the directory cannot be synced", func() {
			putJSON()
			restore := registry.FailDirSync(errors.New("sync failed"))

			_, _, err := registry.Open(dir)
			restore()

			Expect(err).To(MatchError(registry.ErrNotDurable))
			Expect(err).To(MatchError("converting the state files from JSON to YAML, which left the JSON files as they were: " +
				"writing bindings.yaml: written but not synced: sync failed"))
			Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "bindings.yaml", "state.yaml", "lock"))
			s, rec := openRec(dir)
			Expect(rec).To(Equal(registry.Recovery{SetAside: true}), "the next open keeps the YAML")
			expectGoldenState(s)
			Expect(names(dir)).To(ConsistOf("bindings.yaml", "state.yaml", "lock",
				"bindings.json.migrated", "state.json.migrated"))
		})

		It("in a directory that cannot be written, leaves the JSON files as they were", func() {
			skipAsRoot()
			putJSON()
			put("lock", nil)
			Expect(os.Chmod(dir, 0o500)).To(Succeed())
			DeferCleanup(os.Chmod, dir, os.FileMode(0o700))

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(os.ErrPermission))
			Expect(err).To(MatchError(HavePrefix("converting the state files from JSON to YAML, which left the JSON files " +
				"as they were: writing state.yaml: ")))
			Expect(names(dir)).To(ConsistOf("bindings.json", "state.json", "lock"))
			Expect(readFile(filepath.Join(dir, "state.json"))).To(Equal(golden("state.json")))
		})
	})
})
