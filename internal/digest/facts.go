package digest

import (
	"slices"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The caps on names in fact lines: each name's length, and how many one
// line lists before counting the rest.
const (
	maxLabel  = 50
	maxLabels = 10
	maxCheck  = 40
	maxChecks = 5
	shortOID  = 7
)

// authorKind is how a fact's author is shown.
type authorKind int

const (
	noAuthor        authorKind = iota // the fact names no author
	selfAuthor                        // "you"
	namedAuthor                       // by login
	eligibleUnnamed                   // a wake-login whose login reduces to nothing
	botAuthor                         // a bot the developer did not list: counted
	describedAuthor                   // anyone else, described by standing: counted
)

// counted reports whether authors of kind k are counted together on one
// line rather than named.
func (k authorKind) counted() bool {
	return k == botAuthor || k == describedAuthor
}

// The core's words for counted authors whom no declared standing describes.
var (
	bots          = nouns{"a bot", "bots"}
	otherAccounts = nouns{"another account", "other accounts"}
)

type author struct {
	kind authorKind
	name string // namedAuthor only
	// described is a counted author's words: one account, and the plural
	// that follows a count of several. Counted authors group by them.
	described nouns
	// standing is a described author's standing word, if any.
	standing string
	// key tells counted authors apart; it is never printed.
	key string
}

func (a author) phrase() string {
	switch a.kind {
	case selfAuthor:
		return "you"
	case namedAuthor:
		return a.name
	case eligibleUnnamed:
		return "an eligible account"
	case noAuthor:
		return ""
	}
	if a.standing != "" {
		return a.described.one + " (" + a.standing + ")"
	}
	return a.described.one
}

// classify decides how a is shown on thread t, whose host's declaration is
// d. Whether the login is shown is authors.Named's answer, asked once; the
// lists only choose how a shown login reads. Everyone else is described in
// d's words for the item's standing, never by whether a can wake.
func classify(authors Authors, d *forge.Declaration, a forge.Actor, t forge.ThreadRef) author {
	if a.Login == "" && !a.IsViewer {
		return author{}
	}
	key := strings.ToLower(a.Login)
	standing, declared := d.StandingOf(a.Standing)
	listedBot := authors.ListedBot(t.Host, a.Login)
	switch {
	case authors.IsViewer(a, t.Host):
		return author{kind: selfAuthor}
	case authors.Named(a, t.Host, t.Repo):
		wakeLogin := authors.WakeLogin(t.Host, a.Login)
		bot := !wakeLogin && (a.IsBot || listedBot)
		login, ok := reduce(a.Login, d.MaxLogin)
		switch {
		case ok && bot:
			return author{kind: namedAuthor, name: "@" + login + " (bot)"}
		case ok:
			return author{kind: namedAuthor, name: withStanding("@"+login, standing.Word)}
		case bot:
			return author{kind: botAuthor, described: bots, key: key}
		case wakeLogin:
			return author{kind: eligibleUnnamed}
		}
	case a.IsBot || listedBot:
		return author{kind: botAuthor, described: bots, key: key}
	}
	described := author{kind: describedAuthor, described: otherAccounts, key: key}
	switch {
	case declared && standing.Word != "":
		described.standing = standing.Word
		if standing.Description != (forge.Nouns{}) {
			described.described = nouns{standing.Description.One, standing.Description.Many}
		}
	case a.CanPushKnown && a.CanPush && d.Access != nil:
		described.described = nouns{d.Access.Description.One, d.Access.Description.Many}
	case declared && standing.Description != (forge.Nouns{}):
		described.described = nouns{standing.Description.One, standing.Description.Many}
	}
	return described
}

func withStanding(name, standing string) string {
	if standing == "" {
		return name
	}
	return name + " (" + standing + ")"
}

// renderer renders one thread's facts. Each fact's author is classified
// once, when the renderer is made.
type renderer struct {
	entry *Entry
	// words are the thread's host's words.
	words      *wording
	authors    []author // one per fact
	checkNames bool
	// told marks the facts another line already tells: a new review by an
	// author whose review-state line is in the block.
	told []bool
}

func newRenderer(e *Entry, authors Authors, words *wording) *renderer {
	r := &renderer{
		entry:      e,
		words:      words,
		authors:    make([]author, len(e.Facts)),
		checkNames: e.Trusted && e.Binding.TreatedAsOwn(),
		told:       make([]bool, len(e.Facts)),
	}
	reviewed := map[string]bool{}
	for i := range e.Facts {
		f := &e.Facts[i]
		r.authors[i] = classify(authors, &words.decl, f.Actor, e.Binding.Thread)
		if f.Kind == differ.ReviewStateChanged && f.Actor.Login != "" {
			reviewed[strings.ToLower(f.Actor.Login)] = true
		}
	}
	for i := range e.Facts {
		f := &e.Facts[i]
		r.told[i] = f.Kind == differ.ItemsAdded && f.ItemKind == forge.Review && reviewed[strings.ToLower(f.Actor.Login)]
	}
	return r
}

// thread renders the thread's block: a blank line, the header, and one
// line per fact, or no fact line for a thread the session is no longer
// bound to.
func (r *renderer) thread() string {
	var b strings.Builder
	b.WriteString("\n")
	b.WriteString(r.header())
	if r.entry.Unbound {
		return b.String()
	}
	for i := range r.entry.Facts {
		if r.told[i] {
			continue
		}
		if line, ok := r.fact(i); ok {
			b.WriteString("- " + line + "\n")
		}
	}
	return b.String()
}

// shortened renders the thread's block with its level statements whole,
// failing checks counted, and one count per other kind of fact, in order
// of first appearance; it names nothing. A thread the session is no longer
// bound to has no shorter block.
func (r *renderer) shortened() string {
	if r.entry.Unbound {
		return r.thread()
	}
	unnamed := *r
	unnamed.checkNames = false
	var kinds []differ.FactKind
	var levels []string
	totals := map[differ.FactKind]int64{}
	for i := range r.entry.Facts {
		f := &r.entry.Facts[i]
		if r.told[i] {
			continue
		}
		if f.Kind == differ.LevelStated {
			levels = append(levels, unnamed.level(f))
			continue
		}
		kind := f.Kind
		if _, ok := shortNouns[kind]; !ok {
			kind = 0
		}
		if _, ok := totals[kind]; !ok {
			kinds = append(kinds, kind)
		}
		switch kind {
		case differ.ItemsAdded, differ.ItemsEdited, differ.ItemsDeleted, differ.ActivityUnexamined:
			totals[kind] += nonNegative(f.Count)
		case differ.LabelsAdded, differ.LabelsRemoved:
			totals[kind] += int64(len(f.Names))
		default:
			totals[kind]++
		}
	}
	var b strings.Builder
	b.WriteString("\n")
	b.WriteString(r.header())
	for _, l := range levels {
		b.WriteString("- " + l + "\n")
	}
	for _, kind := range kinds {
		ns, ok := shortNouns[kind]
		if !ok {
			ns = nouns{"unrecognized change", "unrecognized changes"}
		}
		b.WriteString("- " + ns.count(totals[kind]) + ".\n")
	}
	b.WriteString("- The report on this thread was shortened to fit.\n")
	return b.String()
}

var shortNouns = map[differ.FactKind]nouns{
	differ.StateChanged:          {"state change", "state changes"},
	differ.DraftChanged:          {"draft change", "draft changes"},
	differ.ReviewDecisionChanged: {"review decision change", "review decision changes"},
	differ.ReviewStateChanged:    {"review state change", "review state changes"},
	differ.ItemsAdded:            {"new item", "new items"},
	differ.ItemsEdited:           {"edited item", "edited items"},
	differ.ItemsDeleted:          {"deleted item", "deleted items"},
	differ.LabelsAdded:           {"label added", "labels added"},
	differ.LabelsRemoved:         {"label removed", "labels removed"},
	differ.HeadChanged:           {"head change", "head changes"},
	differ.CIFailing:             {"CI failure report", "CI failure reports"},
	differ.CIPassed:              {"CI pass report", "CI pass reports"},
	differ.ThreadUnreadable:      {"failed read", "failed reads"},
	differ.ActivityUnexamined:    {"unexamined item", "unexamined items"},
	differ.BindingChanged:        {"binding change", "binding changes"},
}

// fact renders the i-th fact. Items by counted authors are counted
// together per kind of fact, kind of item and kind of author, on the line
// of the first of them; ok is false for the rest.
func (r *renderer) fact(i int) (string, bool) {
	f := &r.entry.Facts[i]
	switch f.Kind {
	case differ.LevelStated:
		return r.level(f), true
	case differ.StateChanged:
		st, ok := r.words.decl.StateOf(f.Value)
		if !ok {
			return "State is now " + forge.Unknown + ".", true
		}
		return st.Change + r.by(i) + ".", true
	case differ.DraftChanged:
		verb, ok := map[string]string{
			differ.ValueDraft: "Marked as draft",
			differ.ValueReady: "Marked ready for review",
		}[f.Value]
		if !ok {
			verb = "Draft status changed"
		}
		return verb + r.by(i) + ".", true
	case differ.ReviewDecisionChanged:
		return "Review decision is now " + r.decision(f.Value) + ".", true
	case differ.ReviewStateChanged:
		return r.review(i), true
	case differ.ItemsAdded, differ.ItemsEdited:
		return r.items(i)
	case differ.ItemsDeleted:
		return r.noun(f.ItemKind).count(nonNegative(f.Count)) + " deleted.", true
	case differ.LabelsAdded, differ.LabelsRemoved:
		return r.labels(i), true
	case differ.HeadChanged:
		to := ""
		if oid, ok := shortCommit(f.HeadOID); ok {
			to = " to " + oid
		}
		if f.Value == differ.ValueForcePushed {
			return "Head force-pushed" + to + r.by(i) + ".", true
		}
		return "Head changed" + to + r.by(i) + ".", true
	case differ.CIFailing:
		s := ciOnHead(f.HeadOID) + r.failing(f.Names, f.Count)
		if f.Value == differ.ValueIncomplete {
			s += " Not every check on this head was read."
		}
		return s, true
	case differ.CIPassed:
		return ciOnHead(f.HeadOID) + r.passed(f), true
	case differ.ThreadUnreadable:
		return "The thread could not be read.", true
	case differ.ActivityUnexamined:
		if n := nonNegative(f.Count); n != 1 {
			return strconv.FormatInt(n, 10) + " more items arrived than were examined.", true
		}
		return "1 more item arrived than was examined.", true
	case differ.BindingChanged:
		return "This session's binding to the thread changed.", true
	}
	return "An unrecognized change.", true
}

func (r *renderer) level(f *differ.Fact) string {
	var b strings.Builder
	d := &r.words.decl
	level := forge.Unknown
	if st, ok := d.StateOf(f.Value); ok {
		level = st.Level
	}
	b.WriteString("Current level: " + level)
	if f.Draft {
		b.WriteString(", draft")
	}
	b.WriteString(".")
	if d.KindOf(r.entry.Binding.Kind).Reviews && d.Decisions != nil {
		b.WriteString(" Review decision: " + r.decision(f.ReviewDecision) + ".")
	}
	if f.HeadOID != "" {
		b.WriteString(" " + ciOnHead(f.HeadOID))
		switch f.CI {
		case differ.CIStateFailing:
			b.WriteString(r.failing(f.Names, f.Count))
		case differ.CIStateGreen:
			b.WriteString("PASSED." + r.awaiting(f.Count))
		case differ.CIStatePending:
			b.WriteString("PENDING.")
		case differ.CIStateNoChecks:
			b.WriteString("no checks have reported on this head.")
		default:
			b.WriteString("not read yet.")
		}
	}
	return b.String()
}

func (r *renderer) review(i int) string {
	f := &r.entry.Facts[i]
	verdict := r.words.decl.VerdictOf(f.Value)
	s := verdict.Lead
	if who := r.authors[i].phrase(); who != "" {
		s += " by " + who
	}
	if verdict.Word != "" {
		s += ": " + verdict.Word
	}
	if n := nonNegative(f.Count); n > 0 {
		s += ", with " + count(n, "inline comment", "inline comments")
	}
	return s + "."
}

// items renders the i-th fact, an addition or an edit of items.
func (r *renderer) items(i int) (string, bool) {
	f := &r.entry.Facts[i]
	a := r.authors[i]
	n := nonNegative(f.Count)
	who := a.phrase()
	if a.kind.counted() {
		first, total, accounts := r.counted(i)
		if !first {
			return "", false
		}
		n = total
		if accounts > 1 {
			who = strconv.Itoa(accounts) + " " + a.described.many
		}
	}
	ns := r.noun(f.ItemKind)
	what := ns.many
	if n == 1 {
		what = ns.one
	}
	num := strconv.FormatInt(n, 10)
	s, sep := num+" "+what+" edited", " by "
	if f.Kind == differ.ItemsAdded {
		s, sep = num+" new "+what, " from "
	}
	if who != "" {
		s += sep + who
	}
	return s + ".", true
}

// counted reports whether the i-th fact is the first of its group (the
// item facts with its kind, item kind, kind of author and the words that
// describe the author), the group's item total, and its number of distinct
// authors.
func (r *renderer) counted(i int) (first bool, total int64, accounts int) {
	f := &r.entry.Facts[i]
	var keys []string
	first = true
	for j := range r.entry.Facts {
		g := &r.entry.Facts[j]
		if r.told[j] || g.Kind != f.Kind || g.ItemKind != f.ItemKind || r.authors[j].kind != r.authors[i].kind ||
			r.authors[j].described != r.authors[i].described {
			continue
		}
		if j < i {
			first = false
		}
		total += nonNegative(g.Count)
		if !slices.Contains(keys, r.authors[j].key) {
			keys = append(keys, r.authors[j].key)
		}
	}
	return first, total, len(keys)
}

func (r *renderer) labels(i int) string {
	f := &r.entry.Facts[i]
	verb := " added"
	if f.Kind == differ.LabelsRemoved {
		verb = " removed"
	}
	if !r.entry.Trusted || len(f.Names) == 0 {
		return count(int64(len(f.Names)), "label", "labels") + verb + r.by(i) + "."
	}
	what := "Labels"
	if len(f.Names) == 1 {
		what = "Label"
	}
	return what + verb + r.by(i) + ": " + nameList(f.Names, maxLabel, maxLabels) + "."
}

// failing renders a failing CI state. No names means the provider's rollup
// fails while no check read does.
func (r *renderer) failing(names []string, inProgress int) string {
	s := "FAILED."
	switch {
	case len(names) == 0:
		s += " The failing checks could not be identified."
	case r.checkNames:
		s += " Failing so far: " + nameList(names, maxCheck, maxChecks) + "."
	default:
		s += " " + count(int64(len(names)), "check", "checks") + " failing so far."
	}
	if n := nonNegative(inProgress); n > 0 {
		s += " " + strconv.FormatInt(n, 10) + " in progress."
	}
	return s
}

func (r *renderer) passed(f *differ.Fact) string {
	s := "PASSED." + r.awaiting(f.Count)
	if f.Value != differ.ValueFewerChecks {
		return s
	}
	s += " Fewer checks ran than on the previous head; "
	if r.checkNames && len(f.Names) > 0 {
		return s + "not run: " + nameList(f.Names, maxCheck, maxChecks) + "."
	}
	return s + count(int64(len(f.Names)), "check", "checks") + " did not run."
}

// by returns " by <author>", or nothing when the i-th fact names no
// author.
func (r *renderer) by(i int) string {
	if who := r.authors[i].phrase(); who != "" {
		return " by " + who
	}
	return ""
}

// awaiting counts n awaiting checks in the provider's words for them.
func (r *renderer) awaiting(n int) string {
	ci := r.words.decl.CI
	if m := nonNegative(n); m > 0 && ci != nil {
		return " " + count(m, ci.Awaiting.One, ci.Awaiting.Many) + "."
	}
	return ""
}

func ciOnHead(oid string) string {
	if short, ok := shortCommit(oid); ok {
		return "CI on head " + short + ": "
	}
	return "CI on the head: "
}

// shortCommit returns the first characters of oid when oid is a
// hexadecimal commit id long enough to shorten.
func shortCommit(oid string) (string, bool) {
	if len(oid) < shortOID {
		return "", false
	}
	for _, c := range oid {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return "", false
		}
	}
	return oid[:shortOID], true
}

// nameList quotes up to shown reduced names, each cut to limit, and counts
// the rest.
func nameList(names []string, limit, shown int) string {
	listed := names[:min(len(names), shown)]
	quoted := make([]string, len(listed))
	for i, n := range listed {
		quoted[i] = `"` + Reduce(n, limit) + `"`
	}
	s := strings.Join(quoted, ", ")
	if rest := len(names) - len(listed); rest > 0 {
		s += ", and " + strconv.Itoa(rest) + " more"
	}
	return s
}

// decision returns the word for review decision v: the declaration's word
// for none, v itself when declared, and UNKNOWN otherwise.
func (r *renderer) decision(v string) string {
	ds := r.words.decl.Decisions
	switch {
	case ds == nil:
		return forge.Unknown
	case v == "":
		return ds.None
	case slices.Contains(ds.Values, v):
		return v
	}
	return forge.Unknown
}

type nouns struct{ one, many string }

func (ns nouns) count(n int64) string {
	return count(n, ns.one, ns.many)
}

// noun returns the declaration's nouns for items of kind k, or the core's
// for a kind it does not declare.
func (r *renderer) noun(k forge.ItemKind) nouns {
	if it, ok := r.words.decl.ItemOf(k); ok {
		return nouns{it.Noun.One, it.Noun.Many}
	}
	return nouns{"item", "items"}
}

// count returns n and the noun's singular or plural form.
func count(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.FormatInt(n, 10) + " " + many
}

func nonNegative(n int) int64 {
	return int64(max(n, 0))
}
