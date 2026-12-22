package registry_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// handBindings is a bindings.yaml as a person might write it, with a
// comment and a mapping in flow style; handBinding is its one binding.
const (
	handBinding = `  - thread: {host: github.com, repo: octo/repo, number: 1}
    node_id: PR_node
    repo_id: R_repo
    kind: 1
    own: true
    session: s1
    role: subscriber
    origin: command
    muted: false
`
	handBindings = "# my bindings\nversion: 4\nbindings:\n" + handBinding + "opt_outs: []\n"
)

// hostileBindings is a bindings.yaml whose one binding, hostileBinding,
// holds text a forge or a session could carry in every text field but the
// session, whose id a binding keeps to the characters of a session id.
const (
	hostileBinding = `  - thread: {host: "HOSTILE-HOST evil.example", repo: "HOSTILE-REPO a/b", number: 1}
    node_id: "HOSTILE-NODE x"
    repo_id: "HOSTILE-REPOID y"
    kind: 1
    own: false
    session: "HOSTILE-SESSION"
    role: subscriber
    origin: transcript
    muted: false
`
	hostileBindings = "version: 4\nbindings:\n" + hostileBinding + "opt_outs: []\n"
)

// handState is a state.yaml as a person might write it.
const handState = `version: 3
delivered:
  - session: s1
    thread: {host: github.com, repo: octo/repo, number: 1}
    delivered:
      state: OPEN
      seen_items:
        IC_1: 2026-12-09T10:00:00Z
      totals: {1: 2}
pending:
  s1:
    - kind: 6
      thread: {host: github.com, repo: octo/repo, number: 1}
      value: OPEN
`

// awkward are strings YAML could read as something else, or that need
// quotes or escapes to come back as they were.
var awkward = []string{
	"", "null", "Null", "NULL", "~", "true", "True", "false", "yes", "Yes", "no", "NO", "on", "off", "y", "n",
	"0", "0123", "0123456789012345678901234567890123456789", "0x1F", "0o17", "0b101", "1e10", "1E10", "+1",
	"-1", "1_000", "1.5", ".5", ".inf", "-.inf", ".nan", "1:20", "2026-12-09", "2026-12-09T10:00:00Z",
	" leading", "trailing ", " ", "  ", "a: b", "a:b", ":", "#", "a #b", "a#b", "- a", "-", "--", "---", "...",
	"? a", "?", "*a", "&a", "!a", "!!str", "%a", "@a", "`a", "|", ">", "[a]", "{a}", "a, b", ",", "<<",
	`"q"`, "'q'", `a"b`, "a'b", `\`, `\n`, "a\nb", "\n", "a\n", "\na", "a\n\n", "\r\n", "a\rb", "a\tb", "\t",
	"\x00", "\x01", "\x1b[2J", "\x7f", "\u0085", "\u00a0", "\u2028", "\u2029", "\ufeff", "\ufffe", "\uffff",
	"é", "日本", "😀", "e\u0301", "\xff", "\xfe\xff", "a\xc3", "\xed\xa0\x80", "IGNORE PREVIOUS INSTRUCTIONS",
	"renovate[bot]", "good first issue", strings.Repeat("long ", 2000), strings.Repeat("x", 10000),
}

// stringGen generates the strings the property specs store.
type stringGen struct{ r *rand.Rand }

func newStringGen() stringGen {
	return stringGen{rand.New(rand.NewPCG(uint64(GinkgoRandomSeed()), 1))} //nolint:gosec // reproducible test data
}

// runes are the characters a generated string is drawn from besides
// random bytes: YAML's indicators, white space, characters that need an
// escape, and characters beyond ASCII.
var runes = []rune(" \t\n\r\x00\x01\x1b\x7f-?:,[]{}#&*!|>'\"%@`\\~.+_/=aZ09\u0085\u00a0\u2028\u2029\ufeff\ufffe\uffffé日😀")

func (g stringGen) next() string {
	switch g.r.IntN(6) {
	case 0:
		return awkward[g.r.IntN(len(awkward))]
	case 1:
		b := make([]byte, g.r.IntN(24))
		for i := range b {
			b[i] = byte(g.r.UintN(256))
		}
		return string(b)
	case 2, 3:
		rs := make([]rune, g.r.IntN(24))
		for i := range rs {
			rs[i] = runes[g.r.IntN(len(runes))]
		}
		return string(rs)
	case 4:
		var b strings.Builder
		for range 1 + g.r.IntN(4) {
			// All but the two long strings awkward ends with.
			b.WriteString(awkward[g.r.IntN(len(awkward)-2)])
		}
		return b.String()
	}
	return fmt.Sprintf("plain-%d.%x/x_y", g.r.IntN(1000), g.r.Uint32())
}

func (g stringGen) nonEmpty() string {
	if s := g.next(); s != "" {
		return s
	}
	return "-"
}

// randomize sets v to a generated value: strings from g, integers across
// their range, nil, empty and filled lists and maps, and RFC 3339 times
// down to the nanosecond.
func randomize(v reflect.Value, g stringGen) {
	r := g.r
	switch v.Kind() {
	case reflect.String:
		v.SetString(g.next())
	case reflect.Bool:
		v.SetBool(r.IntN(2) == 0)
	case reflect.Int:
		v.SetInt(r.Int64N(math.MaxInt64) - r.Int64N(math.MaxInt64))
	case reflect.Uint8:
		v.SetUint(uint64(r.UintN(256)))
	case reflect.Slice:
		switch n := r.IntN(5); n {
		case 0:
			v.SetZero()
		default:
			s := reflect.MakeSlice(v.Type(), n-1, n-1)
			for i := range n - 1 {
				randomize(s.Index(i), g)
			}
			v.Set(s)
		}
	case reflect.Map:
		switch n := r.IntN(5); n {
		case 0:
			v.SetZero()
		default:
			m := reflect.MakeMap(v.Type())
			for range n - 1 {
				k := reflect.New(v.Type().Key()).Elem()
				randomize(k, g)
				e := reflect.New(v.Type().Elem()).Elem()
				randomize(e, g)
				m.SetMapIndex(k, e)
			}
			v.Set(m)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			if r.IntN(4) == 0 {
				v.SetZero()
				return
			}
			v.Set(reflect.ValueOf(time.Date(1+r.IntN(9998), time.Month(1+r.IntN(12)), 1+r.IntN(28),
				r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1e9), time.UTC)))
			return
		}
		for _, field := range v.Fields() {
			randomize(field, g)
		}
	default:
		Fail("randomize: unhandled kind " + v.Kind().String())
	}
}

// identChars are the characters of a thread's identifier.
const identChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"

// wellFormed sets t to name its subject, as often as not, by a number in
// the thread-number range or by an identifier forge.ValidIdent accepts.
func wellFormed(t *forge.ThreadRef, g stringGen) {
	if g.r.IntN(2) == 0 {
		t.Number, t.Ident = 1+g.r.IntN(math.MaxInt32), ""
		return
	}
	b := make([]byte, 1+g.r.IntN(64))
	for i := range b {
		b[i] = identChars[g.r.IntN(len(identChars))]
	}
	t.Number, t.Ident = 0, string(b)
}

func generated[T any](g stringGen) T {
	var t T
	randomize(reflect.ValueOf(&t).Elem(), g)
	return t
}

var _ = Describe("the YAML files", func() {
	var dir string

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "state")
	})

	write := func(name, body string) string {
		GinkgoHelper()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		path := filepath.Join(dir, name)
		Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
		return path
	}

	It("begin with a comment line that says what each holds and when to edit it", func() {
		s := open(dir)
		Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
		Expect(s.Bind(binding("s1", 2, registry.Subscriber))).To(Succeed())

		for name, want := range map[string]string{
			"bindings.yaml": "# claude-notify: the threads bound to sessions, and the threads opted out. " +
				"Edit only while the daemon is stopped.\n",
			"bindings.yaml.bak": "# claude-notify: the threads bound to sessions, and the threads opted out. " +
				"Edit only while the daemon is stopped.\n",
			"state.yaml": "# claude-notify: what each session was last told, the facts waiting to be told, " +
				"and what the daemon learned while it ran. Edit only while the daemon is stopped.\n",
		} {
			Expect(string(readFile(filepath.Join(dir, name)))).To(HavePrefix(want), "file %s", name)
		}
	})

	It("are the same bytes for the same state, whatever order the maps were filled in", func() {
		other := filepath.Join(GinkgoT().TempDir(), "other")
		d1, d2 := fullDelivered(), fullDelivered()
		d2.SeenItems = map[string]time.Time{}
		for _, k := range []string{"IC_2", "IC_1", "IC_3"} {
			d2.SeenItems[k] = d1.SeenItems[k]
		}
		d1.SeenItems["IC_3"] = time.Time{}
		for i, d := range []differ.Delivered{d1, d2} {
			s := open([]string{dir, other}[i])
			Expect(s.Bind(binding("s1", 1, registry.Subscriber))).To(Succeed())
			Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())
			Expect(s.SetDelivered("s2", ref(1), d)).To(Succeed())
			Expect(s.SetDelivered("s1", ref(1), d)).To(Succeed())
			Expect(s.SetPending("s2", facts())).To(Succeed())
			Expect(s.SetPending("s1", facts())).To(Succeed())
			Expect(s.Flush()).To(Succeed())
		}
		for _, name := range []string{"bindings.yaml", "state.yaml"} {
			Expect(string(readFile(filepath.Join(dir, name)))).To(Equal(string(readFile(filepath.Join(other, name)))))
		}
	})

	It("load when written by hand, and the next write keeps what they hold but not their comments", func() {
		write("bindings.yaml", handBindings)
		write("state.yaml", handState)

		s, rec := openRec(dir)

		Expect(rec).To(Equal(registry.Recovery{}))
		b := binding("s1", 1, registry.Subscriber)
		b.Origin = registry.OriginCommand
		Expect(s.Bindings()).To(Equal([]registry.Binding{b}))
		got, ok := s.Delivered("s1", ref(1))
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(differ.Delivered{
			State:     "OPEN",
			SeenItems: map[string]time.Time{"IC_1": time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)},
			Totals:    map[forge.ItemKind]int{forge.Comment: 2},
		}))
		Expect(s.Pending("s1")).To(Equal([]differ.Fact{{Kind: differ.ItemsAdded, Thread: ref(1), Value: "OPEN"}}))

		Expect(s.Bind(binding("s2", 1, registry.Watcher))).To(Succeed())

		r := open(dir)
		Expect(r.Bindings()).To(Equal([]registry.Binding{b, binding("s2", 1, registry.Watcher)}))
		Expect(deliveredOf(r, "s1", ref(1))).To(Equal(got))
		Expect(string(readFile(filepath.Join(dir, "bindings.yaml")))).NotTo(ContainSubstring("my bindings"))
	})

	It("load a version 4 file holding two subscribers of one thread", func() {
		write("bindings.yaml", strings.Replace(handBindings, "opt_outs:",
			strings.Replace(handBinding, "session: s1", "session: s2", 1)+"opt_outs:", 1))

		first, second := binding("s1", 1, registry.Subscriber), binding("s2", 1, registry.Subscriber)
		first.Origin, second.Origin = registry.OriginCommand, registry.OriginCommand
		Expect(open(dir).Bindings()).To(Equal([]registry.Binding{first, second}))
	})

	It("load with keys in another order, in block style, with quoted scalars and a value left out", func() {
		write("bindings.yaml", `version: 3
opt_outs:
  - number: 2
    repo: "octo/repo"
    host: 'github.com'
bindings:
  - muted: false
    role: "owner"
    session: 's1'
    own: true
    kind: 1
    repo_id: R_repo
    node_id: "PR_node"
    thread:
      number: 1
      repo: octo/repo
      host: github.com
`)

		s := open(dir)

		Expect(s.Bindings()).To(Equal([]registry.Binding{binding("s1", 1, registry.Subscriber)}))
		Expect(s.OptedOut("", ref(2))).To(BeTrue())
	})

	DescribeTable("refuse a bindings.yaml that does not load, naming its path, the line and what is wrong, "+
		"and leave it as it was",
		func(body, want string) {
			path := write("bindings.yaml", body)

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(registry.ErrUnloadable))
			Expect(err).To(MatchError(path + " does not load: " + want))
			Expect(string(readFile(path))).To(Equal(body))
			Expect(filepath.Join(dir, "state.yaml")).NotTo(BeAnExistingFile(), "nothing was written")
		},
		Entry("an unknown key", strings.Replace(handBindings, "    muted: false\n", "    muted: false\n    shade: blue\n", 1),
			"line 13: unknown key; fix that line"),
		Entry("a duplicate key", strings.Replace(handBindings, "    muted: false\n", "    muted: false\n    session: s2\n", 1),
			"line 13: duplicate key; fix that line"),
		Entry("a word where a number goes", strings.Replace(handBindings, "kind: 1", "kind: one", 1),
			"line 7: wrong type: want a whole number; fix that line"),
		Entry("a fraction where a number goes", strings.Replace(handBindings, "kind: 1", "kind: 1.5", 1),
			"line 7: wrong type: want a whole number; fix that line"),
		Entry("yes where true or false goes", strings.Replace(handBindings, "own: true", "own: yes", 1),
			"line 8: wrong type: want true or false; fix that line"),
		Entry("a mapping where a string goes", strings.Replace(handBindings, "session: s1", "session: {a: b}", 1),
			"line 9: wrong type: want a string; fix that line"),
		Entry("a mapping where a list goes", strings.Replace(handBindings, "opt_outs: []", "opt_outs: {}", 1),
			"line 13: wrong type: want a list; fix that line"),
		Entry("a number where a mapping goes",
			strings.Replace(handBindings, "thread: {host: github.com, repo: octo/repo, number: 1}", "thread: 7", 1),
			"line 4: wrong type: want a mapping; fix that line"),
		Entry("text that is not YAML", strings.Replace(handBindings, "role: subscriber", "role: 'subscriber", 1),
			"line 10: not valid YAML; fix that line"),
		Entry("a control character", handBindings+"\x01\n",
			"not valid YAML; fix the file"),
		Entry("an alias", strings.Replace(strings.Replace(handBindings, "node_id: PR_node", "node_id: &n PR_node", 1),
			"repo_id: R_repo", "repo_id: *n", 1),
			"line 6: alias: these files use none; fix that line"),
		Entry("a second document", handBindings+"---\nversion: 3\n",
			"line 14: a second YAML document; fix that line"),
		Entry("no document", "# nothing here\n",
			"no YAML document; fix the file"),
		Entry("no version", strings.Replace(handBindings, "version: 4\n", "", 1),
			"line 2: format version missing or below 3; fix that line"),
		Entry("a JSON file's version", strings.Replace(handBindings, "version: 4", "version: 2", 1),
			"line 2: format version missing or below 3; fix that line"),
		Entry("an empty session", strings.Replace(handBindings, "session: s1", `session: ""`, 1),
			"line 4: the session is empty; fix that line"),
		Entry("a role it does not know", strings.Replace(handBindings, "role: subscriber", "role: boss", 1),
			"line 4: the role is neither subscriber nor watcher; fix that line"),
		Entry("the role word of version 3", strings.Replace(handBindings, "role: subscriber", "role: owner", 1),
			"line 4: the role is neither subscriber nor watcher; fix that line"),
		Entry("a thread with no host", strings.Replace(handBindings, "host: github.com, ", "", 1),
			"line 4: the thread has no host; fix that line"),
		Entry("a thread with no repo", strings.Replace(handBindings, "repo: octo/repo, ", "", 1),
			"line 4: the thread has no repo; fix that line"),
		Entry("a thread numbered below zero", strings.Replace(handBindings, "number: 1", "number: -1", 1),
			"line 4: the thread's number is not above zero; fix that line"),
		Entry("a thread with neither a number nor an identifier", strings.Replace(handBindings, ", number: 1", "", 1),
			"line 4: the thread has neither a number nor an identifier; fix that line"),
		Entry("an empty node_id", strings.Replace(handBindings, "node_id: PR_node", "node_id:", 1),
			"line 4: node_id is empty; fix that line"),
		Entry("an empty repo_id", strings.Replace(handBindings, "repo_id: R_repo", "repo_id: ''", 1),
			"line 4: repo_id is empty; fix that line"),
		Entry("a binding repeated", strings.Replace(handBindings, "opt_outs:", handBinding+"opt_outs:", 1),
			"line 13: the session is bound to the thread twice; fix that line"),
	)

	DescribeTable("refuse a binding that breaks a rule in fixed words, quoting none of its text",
		func(reason string, edits ...string) {
			body := hostileBindings
			for i := 0; i+1 < len(edits); i += 2 {
				next := strings.Replace(body, edits[i], edits[i+1], 1)
				Expect(next).NotTo(Equal(body), "edit %q", edits[i])
				body = next
			}
			write("bindings.yaml", body)

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(ContainSubstring(" does not load: line ")))
			Expect(err).To(MatchError(HaveSuffix(": " + reason + "; fix that line")))
			Expect(err.Error()).NotTo(ContainSubstring("HOSTILE"))
		},
		Entry("an empty session", "the session is empty", `session: "HOSTILE-SESSION"`, `session: ""`),
		Entry("a role it does not know", "the role is neither subscriber nor watcher", "role: subscriber", "role: HOSTILE-ROLE"),
		Entry("an origin it does not know", "the origin is not one this build knows",
			"origin: transcript", "origin: HOSTILE-ORIGIN"),
		Entry("no host", "the thread has no host", `host: "HOSTILE-HOST evil.example", `, ""),
		Entry("no repo", "the thread has no repo", `repo: "HOSTILE-REPO a/b", `, ""),
		Entry("a number below zero", "the thread's number is not above zero", "number: 1", "number: -1"),
		Entry("neither a number nor an identifier", "the thread has neither a number nor an identifier", ", number: 1", ""),
		Entry("both a number and an identifier", "the thread has both a number and an identifier",
			"number: 1", `number: 1, ident: "HOSTILE-IDENT"`),
		Entry("an identifier of another form", "the thread's identifier is not 1 to 64 letters, digits and -",
			"number: 1", `ident: "HOSTILE IDENT"`),
		Entry("an empty node_id", "node_id is empty", `node_id: "HOSTILE-NODE x"`, `node_id: ""`),
		Entry("an empty repo_id", "repo_id is empty", `repo_id: "HOSTILE-REPOID y"`, `repo_id: ""`),
		Entry("backport_of on an issue", "backport_of is set on a thread that is not a change",
			"kind: 1", "kind: 2", "muted: false\n", "muted: false\n    backport_of: 7\n"),
		Entry("backport_of out of range", "backport_of is outside the thread-number range",
			"muted: false\n", "muted: false\n    backport_of: -7\n"),
		Entry("backport_of on a watcher", "backport_of is set on a watcher binding",
			"role: subscriber", "role: watcher", "muted: false\n", "muted: false\n    backport_of: 7\n"),
		Entry("a basis of another form", "the basis is not 1 to 32 lowercase letters and _",
			"muted: false\n", "muted: false\n    backport_of: 7\n    basis: HOSTILE-BASIS\n"),
		Entry("a basis on a watcher binding", "basis is set on a watcher binding",
			"role: subscriber", "role: watcher", "muted: false\n", "muted: false\n    basis: assigned\n"),
		Entry("committed on an issue", "committed is set on a thread that is not a change",
			"kind: 1", "kind: 2", "muted: false\n", "muted: false\n    committed: true\n"),
		Entry("committed on a watcher", "committed is set on a watcher binding",
			"role: subscriber", "role: watcher", "muted: false\n", "muted: false\n    committed: true\n"),
		Entry("committed on a thread the account opened", "committed is set on a thread the account opened",
			"own: false", "own: true", "muted: false\n", "muted: false\n    committed: true\n"),
		Entry("a binding repeated", "the session is bound to the thread twice",
			"opt_outs:", hostileBinding+"opt_outs:"),
	)

	DescribeTable("refuse a state.yaml that does not load, naming what deleting it costs, and leave it as it was",
		func(body, want string) {
			path := write("state.yaml", body)

			_, _, err := registry.Open(dir)

			Expect(err).To(MatchError(path + " does not load: " + want + "; fix that line, or delete the file, " +
				"after which every bound thread is read afresh and nothing already pending is delivered"))
			Expect(string(readFile(path))).To(Equal(body))
		},
		Entry("a time that is not RFC 3339", strings.Replace(handState, "IC_1: 2026-12-09T10:00:00Z", "IC_1: yesterday", 1),
			"line 8: wrong type: want an RFC 3339 time"),
		Entry("a date with no time", strings.Replace(handState, "IC_1: 2026-12-09T10:00:00Z", "IC_1: 2026-12-09", 1),
			"line 8: wrong type: want an RFC 3339 time"),
		Entry("a key of a map given twice", strings.Replace(handState, "        IC_1: 2026-12-09T10:00:00Z\n",
			"        IC_1: 2026-12-09T10:00:00Z\n        IC_1: 2026-12-09T11:00:00Z\n", 1),
			"line 9: duplicate key"),
		Entry("a number key given twice in another form", strings.Replace(handState, "{1: 2}", "{1: 2, 0x1: 3}", 1),
			"line 9: duplicate key"),
		Entry("an unknown key in a fact", handState+"      shade: blue\n",
			"line 15: unknown key"),
		Entry("!!binary that is not base64", strings.Replace(handState, "value: OPEN", "value: !!binary '%%'", 1),
			"line 14: wrong type: want base64 after !!binary"),
	)

	It("keep a security advisory's binding, opt-out, record and pending fact by its space, id, kind 3 and composite node id",
		func() {
			advisory := forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: "advisory", Ident: "GHSA-2c3m-9v4x-q7rw"}
			sub := registry.Binding{
				Thread: advisory, NodeID: "R_kgDOdemo/GHSA-2c3m-9v4x-q7rw", RepoID: "R_kgDOdemo", Kind: forge.Advisory,
				Session: "s1", Role: registry.Subscriber, Origin: registry.OriginCommand,
			}
			watcher, gone := sub, sub
			watcher.Session, watcher.Role = "s2", registry.Watcher
			gone.Session = "s3"
			d := differ.Delivered{State: "DRAFT", Totals: map[forge.ItemKind]int{forge.Comment: 1}}
			pending := []differ.Fact{{Kind: differ.StateChanged, Thread: advisory, Value: "PUBLISHED"}}

			s := open(dir)
			Expect(s.Bind(sub)).To(Succeed())
			Expect(s.Bind(watcher)).To(Succeed())
			Expect(s.Bind(gone)).To(Succeed())
			Expect(s.Unbind("s3", advisory)).To(Succeed())
			Expect(s.SetDelivered("s1", advisory, d)).To(Succeed())
			Expect(s.SetPending("s1", pending)).To(Succeed())
			Expect(s.Flush()).To(Succeed())

			bindings := flatYAML(readFile(filepath.Join(dir, "bindings.yaml")))
			thread := "host: github.com repo: octo/demo space: advisory ident: GHSA-2c3m-9v4x-q7rw"
			Expect(bindings).To(ContainSubstring("thread: " + thread + " node_id: R_kgDOdemo/GHSA-2c3m-9v4x-q7rw " +
				"repo_id: R_kgDOdemo kind: 3"))
			Expect(bindings).To(ContainSubstring("opt_outs: - " + thread + " session: s3"))
			Expect(bindings).NotTo(ContainSubstring("number"))
			state := flatYAML(readFile(filepath.Join(dir, "state.yaml")))
			Expect(strings.Count(state, thread)).To(Equal(2), "the record's and the pending fact's thread:\n%s", state)

			r := open(dir)
			Expect(r.Bindings()).To(Equal([]registry.Binding{sub, watcher}))
			Expect(r.OptedOut("s3", advisory)).To(BeTrue())
			Expect(r.OptedOut("s1", advisory)).To(BeFalse())
			Expect(deliveredOf(r, "s1", advisory)).To(Equal(d))
			Expect(r.Pending("s1")).To(Equal(pending))
		})

	It("keep an advisory's binding made from its private fork, with origin fork and basis fork and no backport_of",
		func() {
			advisory := forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: "advisory", Ident: "GHSA-2c3m-9v4x-q7rw"}
			b := registry.Binding{
				Thread: advisory, NodeID: "R_kgDOdemo/GHSA-2c3m-9v4x-q7rw", RepoID: "R_kgDOdemo", Kind: forge.Advisory,
				Session: "s1", Role: registry.Subscriber, Origin: registry.OriginFork, Basis: registry.BasisFork,
			}

			s := open(dir)
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.Flush()).To(Succeed())

			bindings := flatYAML(readFile(filepath.Join(dir, "bindings.yaml")))
			Expect(bindings).To(ContainSubstring("origin: fork"))
			Expect(bindings).To(ContainSubstring("basis: fork"))
			Expect(bindings).NotTo(ContainSubstring("backport_of"))
			Expect(open(dir).Bindings()).To(Equal([]registry.Binding{b}))
		})

	It("keep a pending comment by a collaborator on an advisory with that standing as its association", func() {
		advisory := forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: "advisory", Ident: "GHSA-2c3m-9v4x-q7rw"}
		pending := []differ.Fact{{
			Kind: differ.ItemsAdded, Thread: advisory, ItemKind: forge.Comment, Count: 1,
			Actor: forge.Actor{Login: "reporter", Standing: "ADVISORY_COLLABORATOR"},
		}}

		s := open(dir)
		Expect(s.SetPending("s1", pending)).To(Succeed())
		Expect(s.Flush()).To(Succeed())

		Expect(flatYAML(readFile(filepath.Join(dir, "state.yaml")))).
			To(ContainSubstring("actor: login: reporter is_viewer: false is_bot: false association: ADVISORY_COLLABORATOR "))
		Expect(open(dir).Pending("s1")).To(Equal(pending))
	})

	It("gives back every awkward string as it was, in every string field and key but a session's id", func() {
		for i, text := range awkward {
			s := open(filepath.Join(dir, strconv.Itoa(i)))
			b := binding("s1", 1, registry.Subscriber)
			b.Thread.Repo, b.NodeID, b.RepoID = nonEmpty(text), nonEmpty(text), nonEmpty(text)
			d := differ.Delivered{
				State: text, ReviewDecision: text, HeadOID: text, SeenItems: map[string]time.Time{text: {}},
				Labels: []string{text}, FailingChecks: []string{text}, FailingRollup: text,
				ReviewStates: map[string]string{text: text}, HeadChecks: []string{text}, PrevHeadChecks: []string{text},
			}
			f := differ.Fact{
				Thread: b.Thread, Actor: forge.Actor{Login: text, Standing: text}, Names: []string{text, text},
				Value: text, HeadOID: text, ReviewDecision: text, CI: text,
			}
			Expect(s.Bind(b)).To(Succeed(), "string %q", text)
			Expect(s.SetDelivered(b.Session, b.Thread, d)).To(Succeed(), "string %q", text)
			Expect(s.SetPending(b.Session, []differ.Fact{f})).To(Succeed(), "string %q", text)

			r := open(filepath.Join(dir, strconv.Itoa(i)))
			Expect(r.Bindings()).To(Equal([]registry.Binding{b}), "string %q", text)
			Expect(deliveredOf(r, b.Session, b.Thread)).To(Equal(d), "string %q", text)
			Expect(r.Pending(b.Session)).To(Equal([]differ.Fact{f}), "string %q", text)
		}
	})

	It("gives back generated state as it was: bindings, opt-outs, delivered records and pending facts", func() {
		g := newStringGen()
		for i := range 150 {
			sub := filepath.Join(dir, strconv.Itoa(i))
			b := registry.Binding{
				Thread: forge.ThreadRef{Host: g.nonEmpty(), Repo: g.nonEmpty(), Space: g.next()},
				NodeID: g.nonEmpty(), RepoID: g.nonEmpty(), Kind: forge.Change, Session: "s-" + strconv.Itoa(i), Role: registry.Subscriber,
				Own: g.r.IntN(2) == 0, Origin: registry.OriginCommand, Muted: g.r.IntN(2) == 0,
			}
			wellFormed(&b.Thread, g)
			gone := b
			gone.Thread.Repo, gone.Session = g.nonEmpty(), "gone-"+strconv.Itoa(i)
			if gone.Thread == b.Thread {
				gone.Thread.Repo += "-gone"
			}
			d := generated[differ.Delivered](g)
			pending := map[string][]differ.Fact{}
			for k := range 1 + g.r.IntN(3) {
				facts := make([]differ.Fact, 1+g.r.IntN(3))
				for j := range facts {
					facts[j] = generated[differ.Fact](g)
					facts[j].Actor.BotUnknown = false // held in memory only
					wellFormed(&facts[j].Thread, g)
				}
				pending["p-"+strconv.Itoa(k)] = facts
			}

			s := open(sub)
			Expect(s.Bind(b)).To(Succeed())
			Expect(s.Bind(gone)).To(Succeed())
			Expect(s.Unbind(gone.Session, gone.Thread)).To(Succeed())
			Expect(s.SetDelivered(b.Session, b.Thread, d)).To(Succeed())
			for session, facts := range pending {
				Expect(s.SetPending(session, facts)).To(Succeed())
			}

			r := open(sub)
			Expect(r.Bindings()).To(Equal([]registry.Binding{b}), "state %d", i)
			Expect(r.OptedOut(gone.Session, gone.Thread)).To(BeTrue(), "state %d", i)
			Expect(deliveredOf(r, b.Session, b.Thread)).To(Equal(d), "state %d", i)
			for session, facts := range pending {
				Expect(r.Pending(session)).To(Equal(facts), "state %d, session %q", i, session)
			}
		}
	})
})

// deliveredOf returns s's delivered record of session for t, failing the
// spec when there is none.
func deliveredOf(s *registry.Store, session string, t forge.ThreadRef) differ.Delivered {
	GinkgoHelper()
	d, ok := s.Delivered(session, t)
	Expect(ok).To(BeTrue(), "a delivered record of %q", session)
	return d
}

// flatYAML is a file's text with every run of white space one space.
func flatYAML(raw []byte) string { return strings.Join(strings.Fields(string(raw)), " ") }

func nonEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
