package registry_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// The frozen types below are the stored formats of earlier releases, copied
// from their internal/registry/format.go: v0.3.0 (52c06a4), v0.4.0 (95cbe6b),
// which adds backport_of, and v0.5.0 and v0.6.0 (faa6284), which add
// committed and backport_basis. state.json is the same in all of them.

type frozenThread struct {
	Host   string `json:"host"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type frozenBindingV030 struct {
	Thread   frozenThread `json:"thread"`
	NodeID   string       `json:"node_id"`
	RepoID   string       `json:"repo_id"`
	Kind     int          `json:"kind"`
	Own      bool         `json:"own"`
	Session  string       `json:"session"`
	Role     string       `json:"role"`
	Explicit bool         `json:"explicit"`
	Muted    bool         `json:"muted"`
}

type frozenBindingV040 struct {
	Thread     frozenThread `json:"thread"`
	NodeID     string       `json:"node_id"`
	RepoID     string       `json:"repo_id"`
	Kind       int          `json:"kind"`
	Own        bool         `json:"own"`
	Session    string       `json:"session"`
	Role       string       `json:"role"`
	Explicit   bool         `json:"explicit"`
	Muted      bool         `json:"muted"`
	BackportOf int          `json:"backport_of,omitzero"`
}

type frozenBindingV060 struct {
	Thread        frozenThread `json:"thread"`
	NodeID        string       `json:"node_id"`
	RepoID        string       `json:"repo_id"`
	Kind          int          `json:"kind"`
	Own           bool         `json:"own"`
	Session       string       `json:"session"`
	Role          string       `json:"role"`
	Explicit      bool         `json:"explicit"`
	Muted         bool         `json:"muted"`
	BackportOf    int          `json:"backport_of,omitzero"`
	Committed     bool         `json:"committed,omitzero"`
	BackportBasis string       `json:"backport_basis,omitzero"`
}

type frozenBindings[B any] struct {
	Version  int            `json:"version"`
	Bindings []B            `json:"bindings"`
	OptOuts  []frozenThread `json:"opt_outs"`
}

type frozenState struct {
	Version   int                     `json:"version"`
	Delivered []frozenDeliveredRecord `json:"delivered"`
	Pending   map[string][]frozenFact `json:"pending"`
}

type frozenDeliveredRecord struct {
	Session   string          `json:"session"`
	Thread    frozenThread    `json:"thread"`
	Delivered frozenDelivered `json:"delivered"`
}

type frozenDelivered struct {
	State          string               `json:"state"`
	ReviewDecision string               `json:"review_decision"`
	HeadOID        string               `json:"head_oid"`
	Draft          bool                 `json:"draft"`
	SeenItems      map[string]time.Time `json:"seen_items"`
	Totals         map[int]int          `json:"totals"`
	Labels         []string             `json:"labels"`
	FailingChecks  []string             `json:"failing_checks"`
	FailingRollup  string               `json:"failing_rollup"`
	GreenReported  bool                 `json:"green_reported"`
	ReviewStates   map[string]string    `json:"review_states"`
	Unreadable     bool                 `json:"unreadable"`
	LabelsUnknown  bool                 `json:"labels_unknown"`
	NewestItemAt   time.Time            `json:"newest_item_at"`
	GreenSince     time.Time            `json:"green_since"`
	SettledSince   time.Time            `json:"settled_since"`
	HeadChecks     []string             `json:"head_checks"`
	PrevHeadChecks []string             `json:"prev_head_checks"`
}

type frozenActor struct {
	Login        string `json:"login"`
	IsViewer     bool   `json:"is_viewer"`
	IsBot        bool   `json:"is_bot"`
	Association  string `json:"association"`
	CanPush      bool   `json:"can_push"`
	CanPushKnown bool   `json:"can_push_known"`
}

type frozenFact struct {
	Kind           int          `json:"kind"`
	Thread         frozenThread `json:"thread"`
	Actor          frozenActor  `json:"actor"`
	Count          int          `json:"count"`
	Names          []string     `json:"names"`
	Value          string       `json:"value"`
	HeadOID        string       `json:"head_oid"`
	ItemKind       int          `json:"item_kind"`
	Draft          bool         `json:"draft"`
	ReviewDecision string       `json:"review_decision"`
	CI             string       `json:"ci"`
	Wake           bool         `json:"wake"`
}

// errFrozenNewerFormat and errFrozenCorrupt are copies of the errors the
// version check of every release from v0.3.0 to v0.6.0 returns.
var (
	errFrozenNewerFormat = errors.New("file written by a newer version")
	errFrozenCorrupt     = errors.New("corrupt")
)

// frozenCheckVersion is the version check every release from v0.3.0 to
// v0.6.0 shares, with its formatVersion of 1.
func frozenCheckVersion(v int) error {
	const formatVersion = 1
	switch {
	case v > formatVersion:
		return fmt.Errorf("format version %d, this build reads %d: %w", v, formatVersion, errFrozenNewerFormat)
	case v < 1:
		return fmt.Errorf("format version %d: %w", v, errFrozenCorrupt)
	}
	return nil
}

// decodeAs decodes raw into a T, refusing any key T does not have, checks
// the version as every earlier release does, and returns the value with its
// encoding as that release writes it.
func decodeAs[T any](raw []byte, version func(T) int) (T, []byte) {
	GinkgoHelper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	Expect(dec.Decode(&v)).To(Succeed())
	Expect(frozenCheckVersion(version(v))).To(Succeed())
	again, err := json.MarshalIndent(v, "", "  ")
	Expect(err).NotTo(HaveOccurred())
	return v, again
}

func bindingsVersion[B any](b frozenBindings[B]) int { return b.Version }

func stateVersion(s frozenState) int { return s.Version }

// fileVersion returns the version a state file at path holds.
func fileVersion(path string) int {
	GinkgoHelper()
	var v struct {
		Version int `json:"version"`
	}
	Expect(json.Unmarshal(readFile(path), &v)).To(Succeed())
	return v.Version
}

// toyRef is thread 5 in space on a path of the toy's host three segments
// deep.
func toyRef(space string) forge.ThreadRef {
	return forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: space, Number: 5}
}

func toyBinding(session, space string, role registry.Role) registry.Binding {
	return registry.Binding{
		Thread: toyRef(space), NodeID: "N_" + space, RepoID: "R_harbor", Kind: forge.Change,
		Own: true, Session: session, Role: role, Explicit: true,
	}
}

// v060Bindings are the bindings testdata/v060/bindings.json holds, as
// v0.6.0 wrote them: an owner binding the account opened, a backport of it,
// a pull request bound as committed to, a backport of that one, and a
// backport assigned to the account.
func v060Bindings() []registry.Binding {
	b := func(n int, mutate func(*registry.Binding)) registry.Binding {
		out := registry.Binding{
			Thread: ref(n), NodeID: fmt.Sprintf("PR_%d", n), RepoID: "R_repo", Kind: forge.Change,
			Session: "s1", Role: registry.Owner,
		}
		mutate(&out)
		return out
	}
	return []registry.Binding{
		b(1, func(b *registry.Binding) { b.Own, b.Explicit = true, true }),
		b(2, func(b *registry.Binding) { b.BackportOf = 1 }),
		b(4, func(b *registry.Binding) { b.Committed = true }),
		b(3, func(b *registry.Binding) { b.BackportOf, b.BackportBasis = 4, registry.BasisCommitted }),
		b(5, func(b *registry.Binding) {
			b.Session, b.BackportOf, b.BackportBasis = "s2", 9, registry.BasisAssigned
		}),
	}
}

var _ = Describe("compatibility of the state directory", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	// writeGolden writes what the pinned-format spec writes.
	writeGolden := func(s *registry.Store) {
		GinkgoHelper()
		owner := binding("s1", 1, registry.Owner)
		owner.Explicit = true
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bind(owner)).To(Succeed())
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Owner))).To(Succeed())
		Expect(s.Unbind("s1", ref(2))).To(Succeed())
		Expect(s.SetDelivered("s1", ref(1), fullDelivered())).To(Succeed())
		Expect(s.SetPending("s1", facts())).To(Succeed())
	}

	It("a v0.3.0 state directory loads unchanged", func() {
		Expect(os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "v030")))).To(Succeed())

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{}))
		owner := binding("s1", 1, registry.Owner)
		owner.Explicit = true
		watcher := binding("s2", 1, registry.Watcher)
		watcher.Own, watcher.Muted = false, true
		Expect(s.Bindings()).To(Equal([]registry.Binding{owner, watcher}))
		Expect(s.OptedOut(ref(2))).To(BeTrue(), "thread %s", ref(2))
		got, ok := s.Delivered("s1", ref(1))
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(fullDelivered()))
		Expect(s.Pending("s1")).To(Equal(facts()))
	})

	It("a v0.6.0 state directory loads unchanged", func() {
		Expect(os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "v060")))).To(Succeed())
		path := filepath.Join(dir, "bindings.json")
		raw := readFile(path)

		s, rec := openRec(dir)

		Expect(rec.BindingsRestored).To(BeFalse())
		Expect(s.Bindings()).To(Equal(v060Bindings()))
		Expect(readFile(path)).To(Equal(raw), "opening does not rewrite bindings.json")
	})

	It("a GitHub-only directory written now decodes as v0.6.0's types, as v0.4.0's and as v0.3.0's, "+
		"and holds no space key", func() {
		writeGolden(open(dir))

		for _, name := range []string{"bindings.json", "state.json"} {
			raw := readFile(filepath.Join(dir, name))
			Expect(raw).To(Equal(readFile(filepath.Join("testdata", name+".golden"))), "file %s", name)
			Expect(fileVersion(filepath.Join(dir, name))).To(Equal(1), "file %s", name)
			Expect(string(raw)).NotTo(ContainSubstring(`"space"`), "file %s", name)
		}
		raw := readFile(filepath.Join(dir, "bindings.json"))
		_, v060 := decodeAs(raw, bindingsVersion[frozenBindingV060])
		_, v040 := decodeAs(raw, bindingsVersion[frozenBindingV040])
		_, v030 := decodeAs(raw, bindingsVersion[frozenBindingV030])
		Expect(string(v060)).To(Equal(string(raw)), "v0.6.0")
		Expect(string(v040)).To(Equal(string(raw)), "v0.4.0")
		Expect(string(v030)).To(Equal(string(raw)), "v0.3.0")
		raw = readFile(filepath.Join(dir, "state.json"))
		_, state := decodeAs(raw, stateVersion)
		Expect(string(state)).To(Equal(string(raw)), "state.json")
	})

	It("a GitHub-only directory that also holds a backport on each basis and a pull request bound as committed to "+
		"decodes under v0.6.0's types with every record, under v0.4.0's with backport_of only, "+
		"and under v0.3.0's with none", func() {
		s := open(dir)
		for _, b := range v060Bindings() {
			Expect(s.Bind(b)).To(Succeed())
		}
		raw := readFile(filepath.Join(dir, "bindings.json"))
		Expect(raw).To(Equal(readFile(filepath.Join("testdata", "v060", "bindings.json"))),
			"byte for byte what v0.6.0 writes")
		Expect(string(raw)).NotTo(ContainSubstring(`"space"`))

		_, v060 := decodeAs(raw, bindingsVersion[frozenBindingV060])
		Expect(string(v060)).To(Equal(string(raw)), "v0.6.0 reads every record")

		var v040 frozenBindings[frozenBindingV040]
		Expect(json.Unmarshal(raw, &v040)).To(Succeed())
		Expect(frozenCheckVersion(v040.Version)).To(Succeed())
		var backportOf []int
		for _, b := range v040.Bindings {
			backportOf = append(backportOf, b.BackportOf)
		}
		Expect(backportOf).To(Equal([]int{0, 1, 0, 4, 9}), "v0.4.0 reads backport_of")
		again, err := json.Marshal(v040)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(again)).NotTo(Or(ContainSubstring(`"committed"`), ContainSubstring(`"backport_basis"`)),
			"v0.4.0 knows neither committed nor backport_basis")

		var v030 frozenBindings[frozenBindingV030]
		Expect(json.Unmarshal(raw, &v030)).To(Succeed())
		Expect(frozenCheckVersion(v030.Version)).To(Succeed())
		Expect(v030.Bindings).To(HaveLen(5))
		again, err = json.Marshal(v030)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(again)).NotTo(Or(ContainSubstring(`"backport_of"`), ContainSubstring(`"committed"`),
			ContainSubstring(`"backport_basis"`)), "v0.3.0 knows none of the records")
	})

	Describe("a directory holding a thread in a non-empty space is written as version 2, "+
		"which the version check every release so far shares refuses", func() {
		It("for bindings.json", func() {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
			Expect(s.Bind(toyBinding("s1", "issue", registry.Watcher))).To(Succeed())

			Expect(fileVersion(filepath.Join(dir, "bindings.json"))).To(Equal(2))
			Expect(fileVersion(filepath.Join(dir, "state.json"))).To(Equal(1), "state.json holds no spaced thread")
			raw := readFile(filepath.Join(dir, "bindings.json"))
			Expect(string(raw)).To(ContainSubstring(`"space": "issue"`))
			var old frozenBindings[frozenBindingV060]
			Expect(json.Unmarshal(raw, &old)).To(Succeed())
			Expect(frozenCheckVersion(old.Version)).To(MatchError(errFrozenNewerFormat))
		})

		It("for state.json", func() {
			s := open(dir)
			Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
			Expect(s.SetPending("s1", []differ.Fact{{Kind: differ.StateChanged, Thread: toyRef("issue"), Value: "done"}})).
				To(Succeed())

			Expect(fileVersion(filepath.Join(dir, "state.json"))).To(Equal(2))
			Expect(fileVersion(filepath.Join(dir, "bindings.json"))).To(Equal(1), "bindings.json holds no spaced thread")
			var old frozenState
			Expect(json.Unmarshal(readFile(filepath.Join(dir, "state.json")), &old)).To(Succeed())
			Expect(frozenCheckVersion(old.Version)).To(MatchError(errFrozenNewerFormat))
		})
	})

	It("this build opens version 1 and version 2 files", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
		spaced := toyBinding("s1", "change", registry.Owner)
		Expect(s.Bind(spaced)).To(Succeed())
		f := differ.Fact{Kind: differ.StateChanged, Thread: toyRef("change"), Value: "done"}
		Expect(s.SetPending("s1", []differ.Fact{f})).To(Succeed())
		Expect(fileVersion(filepath.Join(dir, "bindings.json"))).To(Equal(2))
		Expect(fileVersion(filepath.Join(dir, "state.json"))).To(Equal(2))

		r, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{}))
		Expect(r.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Owner), spaced}))
		Expect(r.Pending("s1")).To(Equal([]differ.Fact{f}))
	})
})

var _ = Describe("the format version of each file", func() {
	var (
		dir      string
		bindings string
		state    string
	)

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
		bindings, state = filepath.Join(dir, "bindings.json"), filepath.Join(dir, "state.json")
	})

	It("opens a GitHub-only file marked version 2", func() {
		s := open(dir)
		first := binding("s1", 1, registry.Owner)
		Expect(s.Bind(first)).To(Succeed())
		for _, path := range []string{bindings, state} {
			raw := bytes.Replace(readFile(path), []byte(`"version": 1`), []byte(`"version": 2`), 1)
			Expect(os.WriteFile(path, raw, 0o600)).To(Succeed())
		}

		r, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{}))
		Expect(r.Bindings()).To(Equal([]registry.Binding{first}))
	})

	It("unbinding the last spaced watcher binding writes bindings.json as version 1 again", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
		Expect(s.Bind(toyBinding("s1", "issue", registry.Watcher))).To(Succeed())
		Expect(s.Bind(toyBinding("s2", "issue", registry.Watcher))).To(Succeed())

		Expect(s.Unbind("s1", toyRef("issue"))).To(Succeed())
		Expect(fileVersion(bindings)).To(Equal(2), "one spaced watcher is left")

		Expect(s.Unbind("s2", toyRef("issue"))).To(Succeed())
		Expect(fileVersion(bindings)).To(Equal(1))
		Expect(readFile(bindings)).NotTo(ContainSubstring(`"space"`))
	})

	It("unbinding a spaced owner keeps bindings.json at version 2 because of its opt-out, "+
		"until an explicit owner bind clears it", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
		owner := toyBinding("s1", "change", registry.Owner)
		Expect(s.Bind(owner)).To(Succeed())

		Expect(s.Unbind("s1", owner.Thread)).To(Succeed())

		Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Owner)}))
		Expect(fileVersion(bindings)).To(Equal(2), "the opt-out holds the space")
		var stored struct {
			OptOuts []json.RawMessage `json:"opt_outs"`
		}
		Expect(json.Unmarshal(readFile(bindings), &stored)).To(Succeed())
		Expect(stored.OptOuts).To(HaveLen(1))

		watcher := toyBinding("s2", "change", registry.Watcher)
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.Unbind("s2", watcher.Thread)).To(Succeed())
		Expect(s.OptedOut(owner.Thread)).To(BeTrue(), "a watcher's bind and unbind leave the opt-out")
		Expect(fileVersion(bindings)).To(Equal(2))

		Expect(s.Bind(owner)).To(Succeed())
		Expect(s.OptedOut(owner.Thread)).To(BeFalse(), "the explicit owner bind cleared it")
		Expect(json.Unmarshal(readFile(bindings), &stored)).To(Succeed())
		Expect(stored.OptOuts).To(BeEmpty())
		Expect(fileVersion(bindings)).To(Equal(2), "now the owner binding holds the space")
	})

	It("state.json returns to version 1 once the last spaced pending fact is delivered", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Owner))).To(Succeed())
		spaced := differ.Fact{Kind: differ.StateChanged, Thread: toyRef("issue"), Value: "done"}
		Expect(s.SetPending("s1", []differ.Fact{spaced, facts()[0]})).To(Succeed())
		Expect(s.SetPending("s2", []differ.Fact{spaced})).To(Succeed())
		Expect(fileVersion(state)).To(Equal(2))

		Expect(s.SetPending("s1", facts()[:1])).To(Succeed())
		Expect(fileVersion(state)).To(Equal(2), "s2 still waits for a spaced fact")

		Expect(s.SetPending("s2", nil)).To(Succeed())
		Expect(fileVersion(state)).To(Equal(1))
		Expect(readFile(state)).NotTo(ContainSubstring(`"space"`))
	})

	It("judges state.json by its delivered records too", func() {
		s := open(dir)
		watcher := toyBinding("s1", "issue", registry.Watcher)
		Expect(s.Bind(watcher)).To(Succeed())
		Expect(s.SetDelivered("s1", watcher.Thread, fullDelivered())).To(Succeed())
		Expect(fileVersion(state)).To(Equal(2))

		Expect(s.Unbind("s1", watcher.Thread)).To(Succeed())

		Expect(fileVersion(state)).To(Equal(1))
		Expect(fileVersion(bindings)).To(Equal(1))
	})
})

var _ = Describe("two threads differing only in space", func() {
	It("are two bindings, two records and two opt-outs", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "state")
		s := open(dir)
		issue, change := toyBinding("s1", "issue", registry.Owner), toyBinding("s1", "change", registry.Owner)
		Expect(s.Bind(issue)).To(Succeed())
		Expect(s.Bind(change)).To(Succeed(), "one owner each")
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
		Expect(r.OptedOut(issue.Thread)).To(BeTrue(), "the issue is opted out")
		Expect(r.OptedOut(change.Thread)).To(BeFalse(), "the change is not")
		Expect(r.Unbind("s1", change.Thread)).To(Succeed())

		o := open(dir)
		Expect(o.Bindings()).To(BeEmpty())
		Expect(o.OptedOut(issue.Thread)).To(BeTrue(), "issue after reopen")
		Expect(o.OptedOut(change.Thread)).To(BeTrue(), "change after reopen")
		Expect(o.OptedOut(toyRef(""))).To(BeFalse(), "no space")
	})
})
