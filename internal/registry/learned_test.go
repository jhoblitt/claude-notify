package registry_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var t9 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// nodeBinding is binding with a node id of its own, PR_n.
func nodeBinding(session string, n int, role registry.Role) registry.Binding {
	b := binding(session, n, role)
	b.NodeID = fmt.Sprintf("PR_%d", n)
	return b
}

// memoryOf is a read memory of thread n, with every field set.
func memoryOf(n int) registry.ThreadMemory {
	return registry.ThreadMemory{
		Host: "github.com", NodeID: fmt.Sprintf("PR_%d", n),
		ContentRead: true, UpdatedAt: t9, Fingerprint: "fp", ContentAt: t9.Add(time.Minute),
		Seen: true, SeenHead: "abc123", SeenRollup: "SUCCESS", ChangedAt: t9.Add(2 * time.Minute),
		CIRead: true, CIHead: "abc123", CIRollup: "SUCCESS", CIAt: t9.Add(3 * time.Minute),
		RunningSince: t9.Add(4 * time.Minute),
	}
}

func policyMemory() registry.PolicyMemory {
	return registry.PolicyMemory{
		Wakes: registry.Wakes{
			Sessions: map[string][]registry.Wake{"s1": {{At: t9}, {At: t9.Add(time.Minute), Exempt: true}}},
			Threads:  map[registry.WakeKey][]time.Time{wakeKey(1, "s1"): {t9, t9.Add(time.Minute)}},
			Exempt:   map[registry.WakeKey]time.Time{wakeKey(2, "s1"): t9.Add(2 * time.Minute)},
		},
		Pushes: map[registry.Push]time.Time{{Host: "github.com", Path: "octo/repo", Login: "alice"}: t9},
	}
}

// wakeKey names session's wakes on thread n.
func wakeKey(n int, session string) registry.WakeKey {
	return registry.WakeKey{Thread: ref(n), Session: session}
}

func holds() map[string]time.Time {
	return map[string]time.Time{"gitlab.example": t9.Add(time.Hour)}
}

// inFlight is a digest of each kind the deliverer keeps, over facts().
func inFlight() []registry.OpenDigest {
	return []registry.OpenDigest{
		{Token: "TOKENA", Via: "socket", State: "delivered", At: t9, Facts: []int{0}},
		{
			Token: "TOKENB", Via: "session-start", State: "acknowledged", At: t9.Add(time.Minute), TurnBegun: true,
			Facts: []int{1},
		},
	}
}

var _ = Describe("what the daemon learned, in state.yaml", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	stateFile := func() string {
		GinkgoHelper()
		return string(readFile(filepath.Join(dir, "state.yaml")))
	}

	// seeded opens dir as the pinned version 3 files.
	seeded := func() *registry.Store {
		GinkgoHelper()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		for _, name := range []string{"bindings", "state"} {
			Expect(os.WriteFile(filepath.Join(dir, name+".yaml"), readFile(filepath.Join("testdata", name+".v3.yaml")), 0o600)).
				To(Succeed())
		}
		return open(dir)
	}

	Describe("the format version", func() {
		It("reads a version 3 state.yaml as it was, and writes version 5 at the next write", func() {
			s := seeded()

			Expect(deliveredOf(s, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(s.Pending("s1")).To(Equal(facts()))
			Expect(s.ReadMemory()).To(BeEmpty())
			Expect(stateFile()).To(ContainSubstring("\nversion: 3\n"), "opening writes nothing")

			Expect(s.SetPending("s2", facts()[:1])).To(Succeed())
			Expect(s.Flush()).To(Succeed())
			Expect(stateFile()).To(ContainSubstring("\nversion: 5\n"))
			Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).To(ContainSubstring("\nversion: 3\n"),
				"bindings.yaml stays at version 3 until a binding changes")
		})

		It("writes every section as pinned", func() {
			s := seeded()
			m := memoryOf(1)
			m.NodeID = "PR_node"
			s.SetReadMemory([]registry.ThreadMemory{m})
			s.SetPolicyMemory(policyMemory())
			s.SetHolds(holds())
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())

			Expect(s.Close()).To(Succeed())

			Expect(stateFile()).To(Equal(string(readFile(filepath.Join("testdata", "state.yaml.golden")))))
			Expect(open(dir).PolicyMemory()).To(Equal(policyMemory()), "and loads it back")
		})

		It("refuses a state.yaml above version 5, and a bindings.yaml above 4, as newer, "+
			"with version as the first key of each file it writes", func() {
			s := seeded()
			Expect(s.Bind(binding("s3", 3, registry.Subscriber))).To(Succeed())
			Expect(s.SetPending("s2", facts()[:1])).To(Succeed())
			release()
			state := filepath.Join(dir, "state.yaml")
			bindings := filepath.Join(dir, "bindings.yaml")
			for _, path := range []string{state, bindings} {
				// An earlier release reads the version before any other key.
				_, body, _ := strings.Cut(string(readFile(path)), "\n\n")
				Expect(body).To(MatchRegexp(`^version: \d+\n`), "file %s", path)
			}
			body := string(readFile(state))
			Expect(os.WriteFile(state, []byte(strings.Replace(body, "version: 5", "version: 6", 1)), 0o600)).To(Succeed())

			_, _, err := registry.Open(dir)
			Expect(err).To(MatchError(registry.ErrNewerFormat))
			Expect(err).To(MatchError(ContainSubstring(
				"reading state.yaml: format version 6, this build reads 5: file written by a newer version")))

			Expect(os.WriteFile(state, []byte(body), 0o600)).To(Succeed())
			raw := string(readFile(bindings))
			Expect(os.WriteFile(bindings, []byte(strings.Replace(raw, "version: 4", "version: 5", 1)), 0o600)).
				To(Succeed())
			_, _, err = registry.Open(dir)
			Expect(err).To(MatchError(registry.ErrNewerFormat))
			Expect(err).To(MatchError(ContainSubstring(
				"reading bindings.yaml: format version 5, this build reads 4: file written by a newer version")))
		})

		It("loads a version 5 file whose new sections were deleted by hand, with nothing learned", func() {
			s := seeded()
			m := memoryOf(1)
			m.NodeID = "PR_node"
			s.SetReadMemory([]registry.ThreadMemory{m})
			s.SetPolicyMemory(policyMemory())
			s.SetHolds(holds())
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			release()
			body := stateFile()
			for _, section := range []string{"threads:", "wakes:", "pushes:", "holds:", "digests:"} {
				i := strings.Index(body, "\n"+section+"\n")
				Expect(i).To(BeNumerically(">=", 0), "section %s", section)
				end := i + 1 + len(section) + 1
				for end < len(body) && (body[end] == ' ' || body[end] == '-') {
					end += strings.IndexByte(body[end:], '\n') + 1
				}
				body = body[:i+1] + body[end:]
			}
			body = strings.ReplaceAll(body, "      in: TOKENA\n", "")
			body = strings.ReplaceAll(body, "      in: TOKENB\n", "")
			Expect(body).NotTo(ContainSubstring("TOKEN"))
			Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), []byte(body), 0o600)).To(Succeed())

			r := open(dir)

			Expect(r.ReadMemory()).To(BeEmpty())
			Expect(r.PolicyMemory()).To(Equal(registry.PolicyMemory{}))
			Expect(r.Holds()).To(BeEmpty())
			Expect(r.TakeInFlight("s1")).To(BeEmpty())
			Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(r.Pending("s1")).To(Equal(facts()))
		})
	})

	Describe("the read memory", func() {
		var s *registry.Store

		BeforeEach(func() {
			s = open(dir)
			for n := 1; n <= 3; n++ {
				Expect(s.Bind(nodeBinding("s1", n, registry.Subscriber))).To(Succeed())
				Expect(s.SetDelivered("s1", ref(n), fullDelivered())).To(Succeed())
			}
			Expect(s.Bind(nodeBinding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.SetDelivered("s2", ref(1), differ.Delivered{State: "OPEN"})).To(Succeed())
		})

		It("comes back as it was, for each thread still bound", func() {
			s.SetReadMemory([]registry.ThreadMemory{memoryOf(1), memoryOf(2), memoryOf(3)})
			Expect(s.Close()).To(Succeed())

			Expect(open(dir).ReadMemory()).To(ConsistOf(memoryOf(1), memoryOf(2), memoryOf(3)))
		})

		It("drops at open the memory of a thread no binding holds", func() {
			gone := memoryOf(9)
			s.SetReadMemory([]registry.ThreadMemory{memoryOf(1), gone})
			Expect(s.Close()).To(Succeed())

			Expect(open(dir).ReadMemory()).To(ConsistOf(memoryOf(1)))
		})

		DescribeTable("drops at open the memory of a thread whose record or memory a person changed, and keeps the rest",
			func(edit func(body string) string) {
				s.SetReadMemory([]registry.ThreadMemory{memoryOf(1), memoryOf(2)})
				Expect(s.Close()).To(Succeed())
				body := stateFile()
				edited := edit(body)
				Expect(edited).NotTo(Equal(body))
				Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), []byte(edited), 0o600)).To(Succeed())

				Expect(open(dir).ReadMemory()).To(ConsistOf(memoryOf(2)))
			},
			Entry("a seen item removed from a record of its", func(body string) string {
				return strings.Replace(body, "        IC_1: 2026-12-09T10:00:00Z\n", "", 1)
			}),
			Entry("a record of its removed", func(body string) string {
				before, rest, _ := strings.Cut(body, "  - session: s2\n")
				_, after, _ := strings.Cut(rest, "pending:")
				return before + "pending:" + after
			}),
			Entry("its content time moved", func(body string) string {
				return strings.Replace(body, "updated_at: 2026-12-09T10:00:00Z", "updated_at: 2026-12-09T11:00:00Z", 1)
			}),
		)

		It("makes a write due when it learns something, and not when it only forgets or a read's time moves", func() {
			Expect(s.Flush()).To(Succeed())
			writes, restore := registry.CountWrites("state.yaml")
			DeferCleanup(restore)
			n := s.Changes()

			s.SetReadMemory([]registry.ThreadMemory{memoryOf(1), memoryOf(2)})
			Expect(s.Changes()).NotTo(Equal(n), "a new entry")
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1))

			n = s.Changes()
			later := memoryOf(1)
			later.ContentAt, later.CIAt = t9.Add(time.Hour), t9.Add(time.Hour)
			s.SetReadMemory([]registry.ThreadMemory{later})
			Expect(s.Changes()).To(Equal(n), "a read's time moved and an entry forgotten")
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1))

			moved := later
			moved.SeenHead, moved.ChangedAt = "def456", t9.Add(time.Hour)
			s.SetReadMemory([]registry.ThreadMemory{moved})
			Expect(s.Changes()).NotTo(Equal(n), "a head seen to change")
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(2))

			n = s.Changes()
			moved.CIAt = t9.Add(2 * time.Hour)
			s.SetReadMemory([]registry.ThreadMemory{moved})
			Expect(s.Changes()).To(Equal(n))
			Expect(s.Close()).To(Succeed())
			Expect(writes()).To(Equal(3), "Close writes what only moved")
			Expect(open(dir).ReadMemory()).To(ConsistOf(moved))
		})

		It("leaves out an entry the file could not hold, keeping the rest", func() {
			far := memoryOf(2)
			far.UpdatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			s.SetReadMemory([]registry.ThreadMemory{memoryOf(1), far})
			Expect(s.ReadMemory()).To(ConsistOf(memoryOf(1)))
			Expect(s.Close()).To(Succeed())
			Expect(open(dir).ReadMemory()).To(ConsistOf(memoryOf(1)))
		})
	})

	Describe("the wakes, the push memory and the holds", func() {
		var s *registry.Store

		BeforeEach(func() {
			s = open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
		})

		It("come back as they were", func() {
			s.SetPolicyMemory(policyMemory())
			s.SetHolds(holds())
			Expect(s.Close()).To(Succeed())

			r := open(dir)
			Expect(r.PolicyMemory()).To(Equal(policyMemory()))
			Expect(r.Holds()).To(Equal(holds()))
		})

		It("keep no session's wakes under an id that is not a session id, when set or when read", func() {
			const notAnID = "not a session id!"
			m := policyMemory()
			m.Wakes.Sessions[notAnID] = []registry.Wake{{At: t9}}

			s.SetPolicyMemory(m)

			Expect(s.PolicyMemory()).To(Equal(policyMemory()), "dropped when set")
			Expect(s.Close()).To(Succeed())
			Expect(stateFile()).NotTo(ContainSubstring(notAnID))

			planted := strings.Replace(stateFile(), "\n  sessions:\n    s1:\n", "\n  sessions:\n    '"+notAnID+"':\n", 1)
			Expect(planted).To(ContainSubstring(notAnID))
			Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), []byte(planted), 0o600)).To(Succeed())
			r := open(dir)
			want := policyMemory()
			want.Wakes.Sessions = nil
			Expect(r.PolicyMemory()).To(Equal(want), "dropped when read")
		})

		It("write each session's wakes on a thread as its own entry, by thread and session, and give each back", func() {
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.Bind(binding("s2", 3, registry.Watcher))).To(Succeed())
			written := registry.PolicyMemory{Wakes: registry.Wakes{
				Threads: map[registry.WakeKey][]time.Time{
					wakeKey(1, "s1"): {t9, t9.Add(2 * time.Minute)},
					wakeKey(1, "s2"): {t9.Add(time.Minute)},
					wakeKey(3, "s2"): {t9},
					wakeKey(4, "s1"): {t9},
				},
				Exempt: map[registry.WakeKey]time.Time{
					wakeKey(1, "s1"): t9.Add(3 * time.Minute),
					wakeKey(1, "s2"): t9.Add(4 * time.Minute),
					wakeKey(3, "s2"): t9,
				},
			}}
			s.SetPolicyMemory(written)
			Expect(s.Close()).To(Succeed())

			Expect(stateFile()).To(ContainSubstring("\nversion: 5\n"))
			Expect(stateFile()).To(ContainSubstring(`
wakes:
  threads:
    - thread:
        host: github.com
        repo: octo/repo
        number: 1
      session: s1
      at:
        - 2026-12-09T10:00:00Z
        - 2026-12-09T10:02:00Z
    - thread:
        host: github.com
        repo: octo/repo
        number: 1
      session: s2
      at:
        - 2026-12-09T10:01:00Z
    - thread:
        host: github.com
        repo: octo/repo
        number: 3
      session: s2
      at:
        - 2026-12-09T10:00:00Z
    - thread:
        host: github.com
        repo: octo/repo
        number: 4
      session: s1
      at:
        - 2026-12-09T10:00:00Z
  exempt:
    - thread:
        host: github.com
        repo: octo/repo
        number: 1
      session: s1
      at: 2026-12-09T10:03:00Z
    - thread:
        host: github.com
        repo: octo/repo
        number: 1
      session: s2
      at: 2026-12-09T10:04:00Z
    - thread:
        host: github.com
        repo: octo/repo
        number: 3
      session: s2
      at: 2026-12-09T10:00:00Z
`))

			Expect(open(dir).PolicyMemory()).To(Equal(written), "each session's, whatever its binding: "+
				"the daemon drops at start what no subscriber binding holds")
		})

		It("read a version 4 file's exemption as the subscriber's, and drop the wakes of a thread only watched", func() {
			Expect(s.Close()).To(Succeed())
			fresh := filepath.Join(GinkgoT().TempDir(), "fresh")
			f := open(fresh)
			Expect(f.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())
			Expect(f.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(f.Close()).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), readFile(filepath.Join(fresh, "bindings.yaml")), 0o600)).
				To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "state.yaml"),
				readFile(filepath.Join("testdata", "state.v4.yaml.golden")), 0o600)).To(Succeed())

			got := open(dir).PolicyMemory()

			Expect(got.Wakes.Exempt).To(Equal(map[registry.WakeKey]time.Time{wakeKey(2, "s1"): t9.Add(2 * time.Minute)}))
			Expect(got.Wakes.Threads).To(BeEmpty(), "thread 1 is bound only by a watcher")
		})

		It("read a version 4 file's thread wakes and exemption as those of each session subscribed to the thread", func() {
			Expect(s.Close()).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "state.yaml"),
				readFile(filepath.Join("testdata", "state.v4.yaml.golden")), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), []byte(goldenBindings()), 0o600)).To(Succeed())

			r := open(dir)

			got := r.PolicyMemory()
			Expect(got.Wakes.Threads).To(Equal(map[registry.WakeKey][]time.Time{wakeKey(1, "s1"): {t9, t9.Add(time.Minute)}}))
			Expect(got.Wakes.Exempt).To(BeEmpty(), "thread 2 has no subscriber binding")
			Expect(got.Wakes.Sessions).To(Equal(policyMemory().Wakes.Sessions))
			Expect(got.Pushes).To(Equal(policyMemory().Pushes))
			Expect(deliveredOf(r, "s1", ref(1))).To(Equal(fullDelivered()))
			Expect(r.Pending("s1")).To(Equal(facts()), "pending facts, those in flight included, are kept")
			Expect(r.TakeInFlight("s1")).To(Equal(inFlight()))
			Expect(r.ReadMemory()).To(HaveLen(1), "the read memory's check still matches")
			Expect(r.Holds()).To(Equal(holds()))

			Expect(r.Close()).To(Succeed())
			Expect(stateFile()).To(ContainSubstring("\nversion: 5\n"))
			Expect(stateFile()).To(ContainSubstring("        number: 1\n      session: s1\n      at:\n"))
		})

		DescribeTable("refuse a key the file's version did not have, and drop a wake whose session is not a session id",
			func(golden, from, to, want string) {
				Expect(s.Close()).To(Succeed())
				body := string(readFile(filepath.Join("testdata", golden)))
				next := strings.Replace(body, from, to, 1)
				Expect(next).NotTo(Equal(body))
				Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), []byte(next), 0o600)).To(Succeed())

				r, _, err := registry.Open(dir)

				if want != "" {
					Expect(err).To(MatchError(ContainSubstring(" does not load: " + want + "; ")))
					return
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(r.PolicyMemory().Wakes.Threads).To(BeEmpty())
				Expect(r.Close()).To(Succeed())
			},
			Entry("a version 4 file with a session on a thread's wakes", "state.v4.yaml.golden",
				"        number: 1\n      at:\n", "        number: 1\n      session: s1\n      at:\n", "line 115: unknown key"),
			Entry("a version 4 file with a thread's identifier", "state.v4.yaml.golden",
				"        number: 1\n      at:\n", "        ident: n-1\n      at:\n", "line 114: unknown key"),
			Entry("a version 5 file with a wake whose session is not a session id", "state.yaml.golden",
				"      session: s1\n      at:\n        - 2026", "      session: x y\n      at:\n        - 2026", ""),
		)

		It("keep no thread's wakes under a session that is not a session id", func() {
			m := policyMemory()
			m.Wakes.Threads[registry.WakeKey{Thread: ref(1), Session: "x y"}] = []time.Time{t9.Add(5 * time.Minute)}
			m.Wakes.Exempt[registry.WakeKey{Thread: ref(1), Session: "x y"}] = t9.Add(5 * time.Minute)

			s.SetPolicyMemory(m)

			Expect(s.PolicyMemory()).To(Equal(policyMemory()))
		})

		It("make a write due when one is learned or a push forgotten or seen again a day later, "+
			"and not when a wake is forgotten or a push seen again sooner", func() {
			Expect(s.Flush()).To(Succeed())
			writes, restore := registry.CountWrites("state.yaml")
			DeferCleanup(restore)

			s.SetPolicyMemory(policyMemory())
			s.SetHolds(holds())
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1))

			pruned := policyMemory()
			pruned.Wakes.Sessions["s1"] = pruned.Wakes.Sessions["s1"][1:]
			delete(pruned.Wakes.Exempt, wakeKey(2, "s1"))
			for k := range pruned.Pushes {
				pruned.Pushes[k] = t9.Add(time.Hour)
			}
			s.SetPolicyMemory(pruned)
			s.SetHolds(nil)
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(1))

			for _, change := range []func(*registry.PolicyMemory){
				func(m *registry.PolicyMemory) {
					m.Wakes.Sessions["s2"] = []registry.Wake{{At: t9.Add(time.Hour)}}
				},
				func(m *registry.PolicyMemory) {
					m.Wakes.Threads[wakeKey(1, "s1")] = append(m.Wakes.Threads[wakeKey(1, "s1")], t9.Add(time.Hour))
				},
				func(m *registry.PolicyMemory) {
					m.Wakes.Exempt = map[registry.WakeKey]time.Time{wakeKey(1, "s1"): t9.Add(time.Hour)}
				},
				func(m *registry.PolicyMemory) {
					m.Pushes[registry.Push{Host: "github.com", Path: "octo/repo", Login: "bob"}] = t9
				},
				// Revoked, or aged out: a crash must not bring back a
				// revoked access.
				func(m *registry.PolicyMemory) {
					delete(m.Pushes, registry.Push{Host: "github.com", Path: "octo/repo", Login: "bob"})
				},
				// A day on: after a crash the older time could age the
				// entry out early.
				func(m *registry.PolicyMemory) {
					for k := range m.Pushes {
						m.Pushes[k] = m.Pushes[k].Add(25 * time.Hour)
					}
				},
			} {
				next := s.PolicyMemory()
				change(&next)
				before := writes()
				s.SetPolicyMemory(next)
				Expect(s.Flush()).To(Succeed())
				Expect(writes()).To(Equal(before + 1))
			}
			s.SetHolds(map[string]time.Time{"gitlab.example": t9.Add(2 * time.Hour)})
			Expect(s.Flush()).To(Succeed())
			Expect(writes()).To(Equal(8), "a hold learned")
		})

		It("write a push seen again every few hours once it is a day newer than the file's, and no oftener", func() {
			push := registry.Push{Host: "github.com", Path: "octo/repo", Login: "alice"}
			s.SetPolicyMemory(registry.PolicyMemory{Pushes: map[registry.Push]time.Time{push: t9}})
			Expect(s.Flush()).To(Succeed())
			writes, restore := registry.CountWrites("state.yaml")
			DeferCleanup(restore)

			var written []int
			for k := 1; k <= 18; k++ {
				before := writes()
				s.SetPolicyMemory(registry.PolicyMemory{Pushes: map[registry.Push]time.Time{
					push: t9.Add(time.Duration(4*k) * time.Hour),
				}})
				Expect(s.Flush()).To(Succeed())
				if writes() > before {
					written = append(written, 4*k)
				}
			}

			Expect(written).To(Equal([]int{28, 56}), "hours after the first write at which the sighting was written")
		})
	})

	Describe("the digests in flight", func() {
		var s *registry.Store

		BeforeEach(func() {
			s = open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
		})

		It("come back once, at the next open, which writes the file without them", func() {
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			Expect(s.Close()).To(Succeed())
			Expect(stateFile()).To(ContainSubstring("in: TOKENA"))

			r := open(dir)
			Expect(stateFile()).NotTo(ContainSubstring("TOKEN"), "the open wrote the file without them")
			Expect(r.Pending("s1")).To(Equal(facts()))
			Expect(r.TakeInFlight("s1")).To(Equal(inFlight()))
			Expect(r.TakeInFlight("s1")).To(BeEmpty(), "taken once")

			Expect(open(dir).TakeInFlight("s1")).To(BeEmpty(), "and at no later open")
		})

		It("are not restored when the open cannot write the file without them, which the next flush does", func() {
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			Expect(s.Close()).To(Succeed())
			failing := registry.FailWrite("state.yaml", errors.New("disk full"))

			r := open(dir)
			failing()

			Expect(r.TakeInFlight("s1")).To(BeEmpty())
			Expect(r.Pending("s1")).To(Equal(facts()))
			Expect(stateFile()).To(ContainSubstring("TOKEN"))
			Expect(r.Flush()).To(Succeed())
			Expect(stateFile()).NotTo(ContainSubstring("TOKEN"))
		})

		It("are dropped by a change to the session's facts or a move of the session, before they are written", func() {
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.Close()).To(Succeed())
			Expect(open(dir).TakeInFlight("s1")).To(BeEmpty())

			s = open(dir)
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			Expect(s.MoveSession("s1", "s3")).To(Succeed())
			Expect(s.Close()).To(Succeed())
			r := open(dir)
			Expect(r.TakeInFlight("s1")).To(BeEmpty())
			Expect(r.TakeInFlight("s3")).To(BeEmpty())
			Expect(r.Pending("s3")).To(Equal(facts()))
		})

		It("are not restored for a session with no binding", func() {
			Expect(s.SetPending("s9", facts())).To(Succeed())
			Expect(s.SetInFlight("s9", facts(), inFlight())).To(Succeed())
			Expect(s.Close()).To(Succeed())

			r := open(dir)
			Expect(r.TakeInFlight("s9")).To(BeEmpty())
			Expect(r.Pending("s9")).To(Equal(facts()))
		})

		DescribeTable("are refused when they do not fit the facts, leaving the store as it was",
			func(open []registry.OpenDigest) {
				n := s.Changes()
				Expect(s.SetInFlight("s1", facts(), open)).To(MatchError(registry.ErrInvalid))
				Expect(s.Changes()).To(Equal(n))
			},
			Entry("a position past the facts", []registry.OpenDigest{{Token: "T", Facts: []int{2}}}),
			Entry("a negative position", []registry.OpenDigest{{Token: "T", Facts: []int{-1}}}),
			Entry("a fact in two digests", []registry.OpenDigest{{Token: "T", Facts: []int{0}}, {Token: "U", Facts: []int{0}}}),
			Entry("a token given twice", []registry.OpenDigest{{Token: "T", Facts: []int{0}}, {Token: "T", Facts: []int{1}}}),
			Entry("an empty token", []registry.OpenDigest{{Facts: []int{0}}}),
			Entry("a digest with no facts", []registry.OpenDigest{{Token: "T"}}),
		)

		It("keep a fact whose digest a person deleted waiting, and drop a digest whose facts a person deleted", func() {
			Expect(s.SetInFlight("s1", facts(), inFlight())).To(Succeed())
			Expect(s.Close()).To(Succeed())
			body := stateFile()
			body = strings.Replace(body, "      in: TOKENB\n", "", 1)
			i := strings.Index(body, "    - token: TOKENA\n")
			j := strings.Index(body, "    - token: TOKENB\n")
			Expect(i).To(BeNumerically(">=", 0))
			Expect(j).To(BeNumerically(">", i))
			body = body[:i] + body[j:]
			Expect(os.WriteFile(filepath.Join(dir, "state.yaml"), []byte(body), 0o600)).To(Succeed())

			r := open(dir)
			Expect(r.TakeInFlight("s1")).To(BeEmpty())
			Expect(r.Pending("s1")).To(Equal(facts()))
		})
	})

	It("gives back generated learned state as it was, the read memory beside a generated record", func() {
		g := newStringGen()
		for i := range 100 {
			sub := filepath.Join(dir, strconv.Itoa(i))
			b := registry.Binding{
				Thread: forge.ThreadRef{Host: g.nonEmpty(), Repo: g.nonEmpty(), Space: g.next()},
				NodeID: g.nonEmpty(), RepoID: g.nonEmpty(), Kind: forge.Change, Session: "s-" + strconv.Itoa(i), Role: registry.Subscriber,
			}
			wellFormed(&b.Thread, g)
			mem := generated[registry.ThreadMemory](g)
			mem.Host, mem.NodeID = strings.ToLower(b.Thread.Host), b.NodeID
			pm := registry.PolicyMemory{
				Wakes: registry.Wakes{
					// A session's id, since the store keeps no wakes under another key.
					Sessions: map[string][]registry.Wake{b.Session: {generated[registry.Wake](g)}},
					Threads:  map[registry.WakeKey][]time.Time{{Thread: b.Thread, Session: b.Session}: generated[[]time.Time](g)},
					Exempt:   map[registry.WakeKey]time.Time{{Thread: b.Thread, Session: b.Session}: generated[time.Time](g)},
				},
				Pushes: map[registry.Push]time.Time{generated[registry.Push](g): generated[time.Time](g)},
			}
			if k := (registry.WakeKey{Thread: b.Thread, Session: b.Session}); len(pm.Wakes.Threads[k]) == 0 {
				pm.Wakes.Threads[k] = []time.Time{generated[time.Time](g)}
			}
			hs := map[string]time.Time{g.next(): generated[time.Time](g)}
			facts := []differ.Fact{generated[differ.Fact](g), generated[differ.Fact](g)}
			for j := range facts {
				facts[j].Actor.BotUnknown = false
				wellFormed(&facts[j].Thread, g)
			}
			dg := []registry.OpenDigest{{
				Token: g.nonEmpty(), Via: g.next(), State: g.next(), At: generated[time.Time](g),
				TurnBegun: g.r.IntN(2) == 0, Facts: []int{1},
			}}

			// The record beside the memory, which its check covers.
			rec := generated[differ.Delivered](g)

			s := open(sub)
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.SetDelivered(b.Session, b.Thread, rec)).To(Succeed(), "state %d", i)
			s.SetReadMemory([]registry.ThreadMemory{mem})
			s.SetPolicyMemory(pm)
			s.SetHolds(hs)
			Expect(s.SetInFlight(b.Session, facts, dg)).To(Succeed(), "state %d", i)

			r := open(sub)
			Expect(deliveredOf(r, b.Session, b.Thread)).To(Equal(rec), "state %d", i)
			Expect(r.ReadMemory()).To(Equal([]registry.ThreadMemory{mem}), "state %d", i)
			Expect(r.PolicyMemory()).To(Equal(pm), "state %d", i)
			Expect(r.Holds()).To(Equal(hs), "state %d", i)
			Expect(r.Pending(b.Session)).To(Equal(facts), "state %d", i)
			Expect(r.TakeInFlight(b.Session)).To(Equal(dg), "state %d", i)
		}
	})
})
