package registry_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

func ref(n int) forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: n}
}

func binding(session string, n int, role registry.Role) registry.Binding {
	return registry.Binding{
		Thread:  ref(n),
		NodeID:  "PR_node",
		RepoID:  "R_repo",
		Kind:    forge.Change,
		Own:     true,
		Session: session,
		Role:    role,
	}
}

func fullDelivered() differ.Delivered {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	return differ.Delivered{
		State:          "OPEN",
		ReviewDecision: "APPROVED",
		HeadOID:        "abc123",
		Draft:          true,
		SeenItems:      map[string]time.Time{"IC_1": at, "IC_2": {}},
		Totals:         map[forge.ItemKind]int{forge.Comment: 2, forge.Review: 1},
		Labels:         []string{"bug", "ci"},
		FailingChecks:  []string{"lint"},
		GreenReported:  true,
		ReviewStates:   map[string]string{"alice": "APPROVED"},
		Unreadable:     true,
		LabelsUnknown:  true,
		NewestItemAt:   at,
		GreenSince:     at.Add(time.Minute),
		SettledSince:   at.Add(2 * time.Minute),
		HeadChecks:     []string{"lint", "test"},
		PrevHeadChecks: []string{"test"},
	}
}

func facts() []differ.Fact {
	return []differ.Fact{
		{
			Kind:     differ.ItemsAdded,
			Thread:   ref(1),
			Actor:    forge.Actor{Login: "alice", Standing: "MEMBER", CanPush: true, CanPushKnown: true},
			Count:    2,
			ItemKind: forge.Comment,
			Wake:     true,
		},
		{
			Kind:           differ.LevelStated,
			Thread:         ref(1),
			Value:          "OPEN",
			HeadOID:        "abc123",
			Names:          []string{"lint"},
			Draft:          true,
			ReviewDecision: "REVIEW_REQUIRED",
			CI:             differ.CIStateFailing,
		},
	}
}

func open(dir string) *registry.Store {
	GinkgoHelper()
	s, _ := openRec(dir)
	return s
}

// opened are the stores the running spec has opened and not released. One
// store at a time holds a directory, so each open releases the ones before
// it, which stay readable in memory.
var opened []*registry.Store

func openRec(dir string) (*registry.Store, registry.Recovery) {
	GinkgoHelper()
	release()
	s, rec, err := registry.Open(dir)
	Expect(err).NotTo(HaveOccurred())
	opened = append(opened, s)
	return s, rec
}

// release closes every store the running spec has opened.
func release() {
	GinkgoHelper()
	for _, s := range opened {
		Expect(s.Close()).To(Succeed())
	}
	opened = nil
}

var _ = AfterEach(release)

func skipAsRoot() {
	if os.Geteuid() == 0 {
		Skip("root ignores directory permissions")
	}
}

// fill sets every field reachable from v to a distinct non-zero value, so
// a field the on-disk format misses fails the round trip.
func fill(v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("v%d", *n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int:
		v.SetInt(int64(*n))
	case reflect.Uint8:
		v.SetUint(uint64(*n % 256))
	case reflect.Slice:
		sl := reflect.MakeSlice(v.Type(), 1, 1)
		fill(sl.Index(0), n)
		v.Set(sl)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, n)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, n)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 1, 1, 0, 0, *n, 0, time.UTC)))
			return
		}
		for _, field := range v.Fields() {
			fill(field, n)
		}
	default:
		Fail("fill: unhandled kind " + v.Kind().String())
	}
}

func filled[T any](n *int) T {
	var t T
	fill(reflect.ValueOf(&t).Elem(), n)
	return t
}

func corrupt(path string) {
	GinkgoHelper()
	Expect(os.WriteFile(path, []byte("{not json"), 0o600)).To(Succeed())
}

func readFile(path string) []byte {
	GinkgoHelper()
	raw, err := os.ReadFile(path) //nolint:gosec // test fixture path under a temp dir
	Expect(err).NotTo(HaveOccurred())
	return raw
}

var _ = Describe("Store", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	It("opens an empty store in a directory that does not exist yet", func() {
		s := open(dir)
		Expect(s.Bindings()).To(BeEmpty())
		Expect(s.OptedOut("s1", ref(1))).To(BeFalse())
		Expect(s.Pending("s1")).To(BeEmpty())
		Expect(dir).To(BeADirectory())
	})

	It("refuses a directory another store holds, naming it, until that store is closed", func() {
		s := open(dir)

		_, _, err := registry.Open(dir)

		Expect(err).To(MatchError(registry.ErrInUse))
		Expect(err.Error()).To(ContainSubstring(dir))
		Expect(s.Close()).To(Succeed())
		Expect(s.Close()).To(Succeed(), "closing twice")
		r, _, err := registry.Open(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Close()).To(Succeed())
	})

	It("reports no recovery on a first run or an ordinary reopen", func() {
		s, rec := openRec(dir)
		Expect(rec).To(Equal(registry.Recovery{}), "first run")
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())

		_, rec = openRec(dir)
		Expect(rec).To(Equal(registry.Recovery{}), "reopen")
	})

	It("loads every fact of a state file written without wake as a hold fact", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		path := filepath.Join(dir, "state.yaml")
		raw := readFile(path)
		stripped := bytes.ReplaceAll(raw, []byte("\n      wake: true"), nil)
		stripped = bytes.ReplaceAll(stripped, []byte("\n      wake: false"), nil)
		Expect(stripped).NotTo(ContainSubstring("wake"))
		Expect(os.WriteFile(path, stripped, 0o600)).To(Succeed())

		got := open(dir).Pending("s1")

		Expect(got).To(HaveLen(len(facts())))
		for i := range got {
			Expect(got[i].Wake).To(BeFalse(), "fact %d", i)
		}
	})

	It("round-trips every field of a binding, a delivered record and a fact", func() {
		n := 0
		b := filled[registry.Binding](&n)
		b.Role, b.Kind, b.Own, b.Basis = registry.Subscriber, forge.Change, false, registry.BasisAssigned
		b.Origin = registry.OriginFork
		d := filled[differ.Delivered](&n)
		f := filled[differ.Fact](&n)
		f.Actor.BotUnknown = false // held in memory only, as the next spec shows
		// A thread holds one of a number and an identifier: the binding's
		// its identifier, the fact's its number.
		b.Thread.Number, f.Thread.Ident = 0, ""
		s := open(dir)
		Expect(s.Bind(b)).To(Succeed())
		Expect(s.SetDelivered(b.Session, b.Thread, d)).To(Succeed())
		Expect(s.SetPending(b.Session, []differ.Fact{f})).To(Succeed())

		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{b}))
		got, ok := r.Delivered(b.Session, b.Thread)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(d))
		Expect(r.Pending(b.Session)).To(Equal([]differ.Fact{f}))
	})

	DescribeTable("refuses to write a time it could not read back, leaving the state and the file as they were",
		func(year int) {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			before := readFile(filepath.Join(dir, "state.yaml"))
			d := fullDelivered()
			d.SeenItems["IC_9"] = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)

			err := s.SetDelivered("s1", ref(1), d)

			Expect(err).To(MatchError(fmt.Sprintf("encoding state: a time in the year %d has no RFC 3339 form", year)))
			Expect(deliveredOf(s, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(readFile(filepath.Join(dir, "state.yaml"))).To(Equal(before))
		},
		Entry("after 9999", 10000),
		Entry("before 0", -1),
	)

	It("writes and reads back a time in the first and the last year RFC 3339 can hold", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		d := fullDelivered()
		d.GreenSince = time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
		d.SettledSince = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)

		Expect(s.SetDelivered("s1", ref(1), d)).To(Succeed())

		Expect(deliveredOf(open(dir), "s1", ref(1))).To(Equal(d))
	})

	It("stores a fact whose actor's bot-ness is unknown as one whose is known, keeping its decided wake", func() {
		known := filepath.Join(GinkgoT().TempDir(), "known")
		k := open(known)
		Expect(k.SetPending("s1", facts())).To(Succeed())
		Expect(k.Flush()).To(Succeed())
		want := readFile(filepath.Join(known, "state.yaml"))
		marked := facts()
		for i := range marked {
			marked[i].Actor.BotUnknown = true
		}

		s := open(dir)
		Expect(s.SetPending("s1", marked)).To(Succeed())
		Expect(s.Flush()).To(Succeed())

		Expect(readFile(filepath.Join(dir, "state.yaml"))).To(Equal(want))
		Expect(open(dir).Pending("s1")).To(Equal(facts()))
	})

	It("writes both files in the pinned format", func() {
		s := open(dir)
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Origin = registry.OriginCommand
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own = false
		watcher.Muted = true
		Expect(s.Bind(subscriber)).To(Succeed())
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", ref(2))).To(Succeed())
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())
		Expect(s.Flush()).To(Succeed())

		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).
			To(Equal(pinnedYAML("bindings.yaml")+"    session: s1\n"), "the opt-out of the session that unsubscribed")
		Expect(string(readFile(filepath.Join(dir, "state.yaml")))).To(Equal(pinnedYAML("state.yaml")))
	})

	It("removes temporary files a failed write left behind", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		for _, name := range []string{
			"bindings.yaml.tmp-x", "bindings.yaml.bak.tmp-y", "state.yaml.tmp-z",
			"bindings.json.tmp-x", "bindings.json.bak.tmp-y", "state.json.tmp-z",
		} {
			Expect(os.WriteFile(filepath.Join(dir, name), nil, 0o600)).To(Succeed())
		}
		Expect(os.WriteFile(filepath.Join(dir, "unrelated.tmp-1"), nil, 0o600)).To(Succeed())

		open(dir)
		entries, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		Expect(names).To(ConsistOf("lock", "state.yaml", "unrelated.tmp-1"))
	})

	DescribeTable("refuses a file written by a newer version, leaving it as it was",
		func(name, from, to, want string) {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
			path := filepath.Join(dir, name)
			raw := bytes.Replace(readFile(path), []byte(from), []byte(to), 1)
			Expect(raw).NotTo(Equal(readFile(path)))
			Expect(os.WriteFile(path, raw, 0o600)).To(Succeed())

			release()
			_, _, err := registry.Open(dir)
			Expect(err).To(MatchError(registry.ErrNewerFormat))
			Expect(err).To(MatchError(want))
			_, _, err = registry.Open(dir)
			Expect(err).To(MatchError(registry.ErrNewerFormat), "a failed open releases the directory")
			Expect(readFile(path)).To(Equal(raw))
		},
		Entry("bindings.yaml", "bindings.yaml", "version: 4", "version: 5",
			"reading bindings: reading bindings.yaml: format version 5, this build reads 4: file written by a newer version"),
		Entry("state.yaml", "state.yaml", "version: 5", "version: 6",
			"reading state: reading state.yaml: format version 6, this build reads 5: file written by a newer version"),
	)

	It("refuses a file written by a newer version as such even when it holds keys this build does not know", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		path := filepath.Join(dir, "bindings.yaml")
		Expect(os.WriteFile(path, []byte("version: 5\nbindings: []\nopt_outs: []\nlater: {a: 1}\n"), 0o600)).To(Succeed())

		_, _, err := registry.Open(dir)

		Expect(err).To(MatchError(registry.ErrNewerFormat))
		Expect(err).NotTo(MatchError(registry.ErrUnloadable))
	})

	It("fails to open, rather than use the backup, when bindings.yaml cannot be read", func() {
		skipAsRoot()
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		path := filepath.Join(dir, "bindings.yaml")
		Expect(os.Chmod(path, 0o000)).To(Succeed())
		DeferCleanup(os.Chmod, path, os.FileMode(0o600))

		release()
		_, _, err := registry.Open(dir)
		Expect(err).To(MatchError(os.ErrPermission))
	})

	It("round-trips bindings, opt-outs, delivered state and pending facts through a reopen", func() {
		s := open(dir)
		subscriber := binding("s1", 1, registry.Subscriber)
		subscriber.Origin = registry.OriginCommand
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Muted = true
		watcher.Own = false
		Expect(s.Bind(subscriber)).To(Succeed())
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(s.Unbind("s1", ref(2))).To(Succeed())
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())

		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{subscriber, watcher}))
		Expect(r.OptedOut("s1", ref(2))).To(BeTrue(), "thread %s", ref(2))
		Expect(r.OptedOut("s1", ref(1))).To(BeFalse(), "thread %s", ref(1))
		got, ok := r.Delivered("s1", ref(1))
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(fullDelivered()))
		Expect(r.Pending("s1")).To(Equal(facts()))
	})

	It("leaves only the two files, the backup and the lock behind, readable by the owner alone", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())

		entries, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
			info, err := e.Info()
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)), "file %s", e.Name())
		}
		Expect(names).To(ConsistOf("bindings.yaml", "bindings.yaml.bak", "lock", "state.yaml"))
	})

	It("keeps the previous bindings file as the backup", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		first := readFile(filepath.Join(dir, "bindings.yaml"))
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		Expect(readFile(filepath.Join(dir, "bindings.yaml.bak"))).To(Equal(first))
	})

	Context("when state.yaml does not load", func() {
		It("fails to open, naming the file, its line and what to do, and leaves the file as it was", func() {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			path := filepath.Join(dir, "state.yaml")
			corrupt(path)

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(registry.ErrUnloadable))
			Expect(err).To(MatchError(path + " does not load: line 1: not valid YAML; fix that line, or delete the file, " +
				"after which every bound thread is read afresh and nothing already pending is delivered"))
			Expect(string(readFile(path))).To(Equal("{not json"))
		})
	})

	Context("when state.yaml is missing", func() {
		It("opens with the bindings intact and no delivered state", func() {
			s := open(dir)
			b := binding("s1", 1, registry.Subscriber)
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			Expect(os.Remove(filepath.Join(dir, "state.yaml"))).To(Succeed())

			r, rec := openRec(dir)
			Expect(rec).To(Equal(registry.Recovery{StateReset: true}))
			Expect(r.Bindings()).To(Equal([]registry.Binding{b}))
			_, ok := r.Delivered("s1", ref(1))
			Expect(ok).To(BeFalse())
		})
	})

	Context("when bindings.yaml is missing", func() {
		var first registry.Binding

		BeforeEach(func() {
			first = binding("s1", 1, registry.Subscriber)
			s := open(dir)
			Expect(s.Bind(first)).To(Succeed())
			Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
			Expect(os.Remove(filepath.Join(dir, "bindings.yaml"))).To(Succeed())
		})

		It("restores the bindings from the backup and reports it", func() {
			r, rec := openRec(dir)
			Expect(rec).To(Equal(registry.Recovery{BindingsRestored: true}))
			Expect(r.Bindings()).To(Equal([]registry.Binding{first}))
		})

		It("keeps a good backup after the restore when the next write lands", func() {
			r := open(dir)
			Expect(r.Bind(binding("s3", 3, registry.Subscriber))).To(Succeed())
			Expect(os.Remove(filepath.Join(dir, "bindings.yaml"))).To(Succeed())

			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{first}))
		})

		It("fails to open when the backup does not load, naming the backup and leaving it as it was", func() {
			bak := filepath.Join(dir, "bindings.yaml.bak")
			corrupt(bak)

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(registry.ErrUnloadable))
			Expect(err).To(MatchError(bak + " does not load: line 1: not valid YAML; fix that line"))
			Expect(string(readFile(bak))).To(Equal("{not json"))
			Expect(filepath.Join(dir, "bindings.yaml")).NotTo(BeAnExistingFile())
		})
	})

	Context("when bindings.yaml does not load", func() {
		var path string

		BeforeEach(func() {
			path = filepath.Join(dir, "bindings.yaml")
		})

		It("fails to open rather than use the backup, naming the file, its line and both remedies, "+
			"and leaves the file and the backup as they were", func() {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
			bak := readFile(filepath.Join(dir, "bindings.yaml.bak"))
			corrupt(path)

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(registry.ErrUnloadable))
			Expect(err).To(MatchError(path + " does not load: line 1: not valid YAML; " +
				"fix that line, or copy bindings.yaml.bak over the file"))
			Expect(string(readFile(path))).To(Equal("{not json"))
			Expect(readFile(filepath.Join(dir, "bindings.yaml.bak"))).To(Equal(bak))
		})

		It("fails to open with no backup to name when there is none", func() {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			corrupt(path)

			release()
			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: line 1: not valid YAML; fix that line"))
		})
	})

	It("drops a delivered record whose binding is gone when it opens", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.Flush()).To(Succeed())
		stale := readFile(filepath.Join(dir, "state.yaml"))
		Expect(s.Unbind("s1", ref(1))).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), stale, 0o600)).To(Succeed())

		r := open(dir)
		again := binding("s1", 1, registry.Subscriber)
		again.Origin = registry.OriginCommand
		Expect(r.Bind(again)).To(Succeed())
		_, ok := r.Delivered("s1", ref(1))
		Expect(ok).To(BeFalse(), "a new binding must start without a delivered record")
	})

	Context("when a write fails", func() {
		var s *registry.Store

		BeforeEach(func() {
			skipAsRoot()
			s = open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			Expect(os.Chmod(dir, 0o500)).To(Succeed())
			DeferCleanup(os.Chmod, dir, os.FileMode(0o700))
		})

		It("leaves the bindings unchanged", func() {
			Expect(s.Bind(binding("s2", 2, registry.Subscriber))).NotTo(Succeed())
			Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Subscriber)}))
		})

		It("keeps the delivered state set, unsaved until a flush can write it", func() {
			Expect(s.SetDelivered("s1", ref(1), differ.Delivered{State: "MERGED"})).To(Succeed())
			Expect(s.Flush()).NotTo(Succeed())
			Expect(deliveredOf(s, "s1", ref(1))).To(Equal(differ.Delivered{State: "MERGED"}))

			Expect(os.Chmod(dir, 0o700)).To(Succeed())
			Expect(deliveredOf(open(dir), "s1", ref(1))).To(Equal(differ.Delivered{State: "MERGED"}))
		})

		It("keeps the pending facts set, unsaved until a flush can write them", func() {
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.Flush()).NotTo(Succeed())
			Expect(s.Pending("s1")).To(Equal(facts()))

			Expect(os.Chmod(dir, 0o700)).To(Succeed())
			Expect(open(dir).Pending("s1")).To(Equal(facts()))
		})
	})

	It("does not warn about the backup when the bindings write after it is synced", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		DeferCleanup(registry.FailNextDirSync(os.ErrInvalid))

		Expect(s.Bind(binding("s2", 2, registry.Subscriber))).To(Succeed())
		Expect(readFile(filepath.Join(dir, "bindings.yaml.bak"))).To(ContainSubstring("session: s1"))
	})

	Context("when the directory cannot be synced after a write", func() {
		var s *registry.Store

		BeforeEach(func() {
			s = open(dir)
			DeferCleanup(registry.FailDirSync(os.ErrInvalid))
		})

		It("keeps a binding that reached the file and says it may not be durable", func() {
			b := binding("s1", 1, registry.Subscriber)
			Expect(s.Bind(b)).To(MatchError(registry.ErrNotDurable))
			Expect(s.Bindings()).To(Equal([]registry.Binding{b}))
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{b}), "after reopen")
		})

		It("keeps pending facts that reached the file and says they may not be durable", func() {
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.Flush()).To(MatchError(registry.ErrNotDurable))
			Expect(s.Pending("s1")).To(Equal(facts()))
			Expect(open(dir).Pending("s1")).To(Equal(facts()), "after reopen")
		})
	})

	It("is safe for use from several goroutines", func() {
		s := open(dir)
		Expect(s.Bind(binding("owner", 1, registry.Subscriber))).To(Succeed())

		const n = 16
		var wg sync.WaitGroup
		for i := range n {
			session := "w" + string(rune('a'+i))
			wg.Go(func() {
				defer GinkgoRecover()
				Expect(s.Bind(binding(session, 1, registry.Watcher))).To(Succeed())
				Expect(s.SetDelivered(session, ref(1), fullDelivered())).To(Succeed())
				Expect(s.SetPending(session, facts())).To(Succeed())
				_ = s.Bindings()
				_ = s.OptedOut(session, ref(1))
			})
		}
		wg.Wait()

		r := open(dir)
		Expect(r.Bindings()).To(HaveLen(n + 1))
		for i := range n {
			session := "w" + string(rune('a'+i))
			Expect(r.Pending(session)).To(Equal(facts()), "session %s", session)
		}
	})
})
