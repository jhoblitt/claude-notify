package forge

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Nouns are the words for one thing and for several.
type Nouns struct{ One, Many string }

// Space is a space of a provider: the subjects of one path that share a
// numbering, written with Sigil before the number; or, when Named, that
// are each named by an identifier (ThreadRef.Ident), written with Sigil
// before it.
type Space struct {
	Name  string
	Sigil string // "#", "!" or "~"
	Named bool
}

// Kind is what a provider declares of one kind of thread.
type Kind struct {
	Kind  ThreadKind
	Space string // the space its numbers are in
	Noun  string
	// LinkPath is what a link puts between the subject's path and its
	// number: <web base>/<path>/<LinkPath>/<N>.
	LinkPath string
	// Head is set when the kind has a head commit and CI on it.
	Head bool
	// Reviews is set when the kind can carry reviews and a decision.
	Reviews bool
	// Change is set when automatic binding binds the kind.
	Change bool
	// States are the values of the declaration's states the kind takes;
	// empty for every one.
	States []string
	// DecidedAsOwn is set when every subscriber binding of the kind is
	// decided as the account's own thread, whoever opened it.
	DecidedAsOwn bool
	// Bases are the header words of each basis a subscriber binding of the
	// kind may record, other than a derived subject's.
	Bases []BasisWords
}

// BasisWords is a digest header's words for a subscriber binding that
// records Basis: the kind's noun, "; " and Part.
type BasisWords struct{ Basis, Part string }

// State is one value of a subject's state, with the words the digest
// prints for it.
type State struct {
	Value  string
	Level  string // the word for the current level
	Change string // the word for a change into it
	// Event is the timeline event whose actor made the change, if any.
	Event EventKind
	Open  bool
}

// Standing is one value of an author's standing on a subject's path.
type Standing struct {
	Value string
	// Word follows a named author's login; empty for none.
	Word string
	// Description counts unnamed authors of this standing; with both nouns
	// empty they read as another account.
	Description Nouns
	// Named is set when an author of this standing may be shown by login.
	Named bool
	// Wakes is set when an author of this standing can wake a session
	// whatever the configured wake list holds.
	Wakes bool
}

// Access says what push access does on a provider that reports it: an
// author reported able to push wakes as WakesAs would, for Remember after
// the report, and is described by Description when their standing has no
// words.
type Access struct {
	WakesAs     string
	Remember    time.Duration
	Description Nouns
}

// Verdict is one value of a review's state, printed as Lead followed by
// Word.
type Verdict struct {
	Value, Lead, Word string
	// Unsubmitted is set for a review its author has not submitted yet.
	Unsubmitted bool
	// Imposed is set for a verdict someone other than the reviewer set.
	Imposed bool
}

// Decisions are the values of a subject's overall review decision, and the
// word for having none.
type Decisions struct {
	Values []string
	None   string
}

// CI declares how a provider's checks and rollups classify, and its one
// phrase; the rest of the summary the digest prints is the core's.
type CI struct {
	Rollups, FailingRollups, Statuses, Conclusions []string
	Passing, Failing, AwaitingConclusions          []string // conclusions
	RunningStatuses, AwaitingStatuses              []string // statuses of a check with no conclusion
	// NeutralRollups are the rollups under which a head is neither green
	// nor failing, whatever its checks say.
	NeutralRollups []string
	// Awaiting is the phrase that follows the number of awaiting checks in
	// a passing summary; required when either awaiting set is not empty.
	Awaiting Nouns
}

// CheckClass is where one check stands. The zero value is unknown.
type CheckClass int

// The classes of check.
const (
	CheckPassed CheckClass = iota + 1
	CheckFailed
	CheckAwaiting
	CheckOther // completed, neither passing nor failing
	CheckRunning
	CheckQueued
)

// Classify places ch: by its conclusion when it has one, else by its
// status, a status in neither declared set counting as queued.
func (c *CI) Classify(ch Check) CheckClass {
	switch {
	case slices.Contains(c.Passing, ch.Conclusion):
		return CheckPassed
	case slices.Contains(c.Failing, ch.Conclusion):
		return CheckFailed
	case slices.Contains(c.AwaitingConclusions, ch.Conclusion):
		return CheckAwaiting
	case ch.Conclusion != "":
		return CheckOther
	case slices.Contains(c.RunningStatuses, ch.Status):
		return CheckRunning
	case slices.Contains(c.AwaitingStatuses, ch.Status):
		return CheckAwaiting
	}
	return CheckQueued
}

// Running reports whether ch has started and not finished.
func (c *CI) Running(ch Check) bool {
	return c.Classify(ch) == CheckRunning
}

// FailingRollup reports whether the provider counts a head with rollup v
// as failing.
func (c *CI) FailingRollup(v string) bool {
	return slices.Contains(c.FailingRollups, v)
}

// NeutralRollup reports whether the provider counts a head with rollup v
// as neither green nor failing.
func (c *CI) NeutralRollup(v string) bool {
	return slices.Contains(c.NeutralRollups, v)
}

// ItemWords are the words for one kind of item.
type ItemWords struct {
	Kind ItemKind
	Noun Nouns
	// LateSubmitted is set for a kind whose items can be submitted after
	// they were created.
	LateSubmitted bool
}

// Phrase is a digest header's words for a derived subject: Before, a space,
// the sigil and the original's number, then ", " and After when After is
// not empty.
type Phrase struct{ Before, After string }

// DerivedWords declares a provider's derived subjects and their words.
type DerivedWords struct {
	// Opened, Committed and Assigned are the header phrases for each basis
	// a derived subject is recorded on; an unknown basis takes Assigned.
	Opened, Committed, Assigned Phrase
	// Status is the word before "<sigil><N>" in status's flag, whatever
	// the basis.
	Status string
	// Unread is the warn line when a round's searches left paths unread.
	Unread string
	// Requests and PerRequest are the provider's bound per round, shared
	// by the search across the host and the searches of paths.
	Requests, PerRequest int
}

// CommitReports declares that a provider reports the account's commits on
// a subject.
type CommitReports struct {
	// Batch is the most subjects one CommitsBy call names.
	Batch int
}

// MemberLookup declares that a provider may report an actor with no
// standing, and answers Client.Member for one.
type MemberLookup struct {
	// None is the standing of an actor whose lookup was made and failed.
	None string
}

// Withdrawal declares that a reviewer's verdict is withdrawn by its
// absence: a review of a verdict in Of missing from a complete read of a
// subject's reviews is reported as one of verdict As.
type Withdrawal struct {
	Of []string
	As string
}

// Declaration is a provider's closed vocabularies and the fixed words the
// program prints for them. Only a declaration that passes Validate is
// registered, so every word printed from one is safe to print.
type Declaration struct {
	Name, Title string
	Spaces      []Space
	Kinds       []Kind
	// OtherKind is the words for a kind the declaration does not name; it
	// has no space of its own.
	OtherKind Kind
	States    []State
	Standings []Standing
	// DefaultWake are the standings whose authors wake a session unless
	// configured otherwise.
	DefaultWake []string
	// Access is nil for a provider that reports no push access.
	Access   *Access
	Verdicts []Verdict
	// OtherVerdict is the words for a verdict outside Verdicts.
	OtherVerdict Verdict
	// Decisions is nil for a provider with no overall review decision.
	Decisions *Decisions
	// CI is nil for a provider with no checks.
	CI    *CI
	Items []ItemWords
	// MaxLogin and MaxPath cap a login and a path where they are printed.
	MaxLogin, MaxPath int
	// Derived is nil for a provider that reports no derived subjects.
	Derived *DerivedWords
	// Commits is nil for a provider that reports no commits.
	Commits *CommitReports
	// Unmetered is set for a provider that reports no request budget: its
	// hosts are paced instead of judged against a budget floor.
	Unmetered bool
	// Reread is how long a subject's content may go unread while nothing
	// shows it changed; 0 for no limit.
	Reread time.Duration
	// Lookup is nil for a provider that reports every actor's standing.
	Lookup *MemberLookup
	// Withdrawal is nil for a provider whose verdicts are withdrawn only by
	// a later review.
	Withdrawal *Withdrawal
}

// Unconfigured is the declaration of a host the program does not know: no
// kind, state, standing, verdict, decision, check, item, derived subject or
// commit report is declared, so every lookup answers unknown. It is never
// registered.
func Unconfigured() Declaration {
	return Declaration{
		OtherKind:    Kind{Noun: "thread"},
		OtherVerdict: Verdict{Lead: "Review", Word: Unknown},
		MaxLogin:     39,
		MaxPath:      140,
	}
}

// KindOf returns the kind k, or OtherKind when k is not declared.
func (d *Declaration) KindOf(k ThreadKind) Kind {
	for _, kind := range d.Kinds {
		if kind.Kind == k {
			return kind
		}
	}
	return d.OtherKind
}

// LinkPathOf returns the link path of k when it is declared. Otherwise it
// returns the link path of the only declared kind in space, and OtherKind's
// when the space holds none or several.
func (d *Declaration) LinkPathOf(k ThreadKind, space string) string {
	var only *Kind
	count := 0
	for i := range d.Kinds {
		if d.Kinds[i].Kind == k {
			return d.Kinds[i].LinkPath
		}
		if d.Kinds[i].Space == space {
			only = &d.Kinds[i]
			count++
		}
	}
	if count == 1 {
		return only.LinkPath
	}
	return d.OtherKind.LinkPath
}

// ValidBasis reports whether w is a basis a binding may record: 1 to 32
// lowercase letters and "_".
func ValidBasis(w string) bool { return basisPattern.MatchString(w) }

// BasisPart returns the header words k gives a subscriber binding that
// records basis, and whether k lists it.
func (k Kind) BasisPart(basis string) (string, bool) {
	w, ok := find(k.Bases, func(b BasisWords) bool { return b.Basis == basis })
	return w.Part, ok
}

// SpaceOf returns the space named name.
func (d *Declaration) SpaceOf(name string) (Space, bool) {
	return find(d.Spaces, func(s Space) bool { return s.Name == name })
}

// WellFormed reports whether t names a subject the way its space does: the
// space is declared, and t carries a number in 1..math.MaxInt32 and no
// identifier in a numbered space, an identifier ValidIdent accepts and no
// number in a named one.
func (d *Declaration) WellFormed(t ThreadRef) bool {
	sp, ok := d.SpaceOf(t.Space)
	switch {
	case !ok:
		return false
	case sp.Named:
		return t.Number == 0 && ValidIdent(t.Ident)
	}
	return t.Ident == "" && t.Number >= 1 && t.Number <= math.MaxInt32
}

// Tail writes the part of t's name that follows its path: SigilOf its
// space, then t.Subject().
func (d *Declaration) Tail(t ThreadRef) string {
	return d.SigilOf(t.Space) + t.Subject()
}

// SigilOf returns the sigil of the space named space, or "#" when d does
// not declare it.
func (d *Declaration) SigilOf(space string) string {
	if sp, ok := d.SpaceOf(space); ok {
		return sp.Sigil
	}
	return "#"
}

// StateOf returns the state whose value is v.
func (d *Declaration) StateOf(v string) (State, bool) {
	return find(d.States, func(s State) bool { return s.Value == v })
}

// StandingOf returns the standing whose value is v.
func (d *Declaration) StandingOf(v string) (Standing, bool) {
	return find(d.Standings, func(s Standing) bool { return s.Value == v })
}

// VerdictOf returns the verdict whose value is v, or OtherVerdict.
func (d *Declaration) VerdictOf(v string) Verdict {
	if verdict, ok := find(d.Verdicts, func(x Verdict) bool { return x.Value == v }); ok {
		return verdict
	}
	return d.OtherVerdict
}

// ItemOf returns the words for items of kind k.
func (d *Declaration) ItemOf(k ItemKind) (ItemWords, bool) {
	return find(d.Items, func(i ItemWords) bool { return i.Kind == k })
}

func find[T any](s []T, match func(T) bool) (T, bool) {
	if i := slices.IndexFunc(s, match); i >= 0 {
		return s[i], true
	}
	var zero T
	return zero, false
}

var (
	namePattern     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	wordPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ,.()'_-]{0,63}$`)
	sentencePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ,.;:()'_-]{0,199}$`)
	valuePattern    = regexp.MustCompile(`^[A-Za-z0-9_]{1,40}$`)
	linkPathPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	basisPattern    = regexp.MustCompile(`^[a-z_]{1,32}$`)
	sigils          = []string{"#", "!", "~"}
)

// Validate reports every way d breaks the rules a registered declaration
// keeps. Its errors name the provider, the field and its index, and never
// quote the value refused.
func (d *Declaration) Validate() error {
	v := &validator{prefix: "declaration"}
	if namePattern.MatchString(d.Name) {
		v.prefix = fmt.Sprintf("declaration %q", d.Name)
	} else {
		v.fail("Name", "not a valid name")
	}
	v.word("Title", d.Title)
	d.validateSpaces(v)
	d.validateKinds(v)
	d.validateStandings(v)
	d.validateVerdicts(v)
	v.values("States", "Value", len(d.States), func(i int) string { return d.States[i].Value }, false)
	for i, s := range d.States {
		v.word(fmt.Sprintf("States[%d].Level", i), s.Level)
		v.word(fmt.Sprintf("States[%d].Change", i), s.Change)
	}
	if d.Decisions != nil {
		v.values("Decisions.Values", "", len(d.Decisions.Values), func(i int) string { return d.Decisions.Values[i] }, false)
		v.word("Decisions.None", d.Decisions.None)
	}
	if d.CI != nil {
		d.CI.validate(v)
	}
	v.unique("Items", len(d.Items), func(i int) any { return d.Items[i].Kind }, "Kind")
	for i, it := range d.Items {
		v.nouns(fmt.Sprintf("Items[%d].Noun", i), it.Noun, false)
	}
	if d.MaxLogin < 1 || d.MaxLogin > 255 {
		v.fail("MaxLogin", "not in 1..255")
	}
	if d.MaxPath < 2 || d.MaxPath > 1024 {
		v.fail("MaxPath", "not in 2..1024")
	}
	d.validateDerived(v)
	if d.Commits != nil {
		if d.Commits.Batch < 1 || d.Commits.Batch > 100 {
			v.fail("Commits.Batch", "not in 1..100")
		}
		if !d.declaresChange() {
			v.fail("Commits", "no kind forge.Change marked Change")
		}
	}
	if d.Reread != 0 && (d.Reread < time.Minute || d.Reread > 24*time.Hour) {
		v.fail("Reread", "not 0 or in 1m..24h")
	}
	if d.Lookup != nil {
		if _, ok := d.StandingOf(d.Lookup.None); !ok {
			v.fail("Lookup.None", "names no declared standing")
		}
	}
	d.validateWithdrawal(v)
	return errors.Join(v.errs...)
}

func (d *Declaration) validateWithdrawal(v *validator) {
	w := d.Withdrawal
	if w == nil {
		return
	}
	declared := func(value string) bool {
		return slices.ContainsFunc(d.Verdicts, func(x Verdict) bool { return x.Value == value })
	}
	if len(w.Of) == 0 {
		v.fail("Withdrawal.Of", "empty")
	}
	for i, of := range w.Of {
		switch {
		case !declared(of):
			v.fail(fmt.Sprintf("Withdrawal.Of[%d]", i), "names no declared verdict")
		case slices.Contains(w.Of[:i], of):
			v.fail(fmt.Sprintf("Withdrawal.Of[%d]", i), "duplicate")
		}
	}
	switch {
	case !declared(w.As):
		v.fail("Withdrawal.As", "names no declared verdict")
	case slices.Contains(w.Of, w.As):
		v.fail("Withdrawal.As", "among the verdicts withdrawn")
	case d.VerdictOf(w.As).Unsubmitted:
		v.fail("Withdrawal.As", "an unsubmitted verdict")
	}
	if !d.OtherKind.Reviews && !slices.ContainsFunc(d.Kinds, func(k Kind) bool { return k.Reviews }) {
		v.fail("Withdrawal", "no kind has reviews")
	}
}

func (d *Declaration) validateSpaces(v *validator) {
	v.unique("Spaces", len(d.Spaces), func(i int) any { return d.Spaces[i].Name }, "Name")
	// A named and a numbered space may share a sigil: the provider tells an
	// identifier from a number when it reads a reference.
	type sigil struct {
		sigil string
		named bool
	}
	v.unique("Spaces", len(d.Spaces), func(i int) any { return sigil{d.Spaces[i].Sigil, d.Spaces[i].Named} }, "Sigil")
	for i, s := range d.Spaces {
		if s.Name != "" {
			v.value(fmt.Sprintf("Spaces[%d].Name", i), s.Name)
		}
		if !slices.Contains(sigils, s.Sigil) {
			v.fail(fmt.Sprintf("Spaces[%d].Sigil", i), "not #, ! or ~")
		}
	}
}

func (d *Declaration) validateKinds(v *validator) {
	v.unique("Kinds", len(d.Kinds), func(i int) any { return d.Kinds[i].Kind }, "Kind")
	for i, k := range d.Kinds {
		field := fmt.Sprintf("Kinds[%d]", i)
		if k.Kind != Change && k.Kind != Issue && k.Kind != Advisory {
			v.fail(field+".Kind", "not a known kind")
		}
		// Creation binding, the committed rule and backports number the
		// subjects they bind.
		if sp, ok := d.SpaceOf(k.Space); !ok {
			v.fail(field+".Space", "names no declared space")
		} else if sp.Named && k.Change {
			v.fail(field+".Space", "a named space holds no change")
		}
		if k.Change && k.Kind != Change {
			v.fail(field+".Change", "only forge.Change may be marked Change")
		}
		d.validateKind(v, field, k)
		for j, b := range k.Bases {
			sub := fmt.Sprintf("%s.Bases[%d]", field, j)
			if !ValidBasis(b.Basis) {
				v.fail(sub+".Basis", "not a valid basis")
			} else if slices.ContainsFunc(k.Bases[:j], func(o BasisWords) bool { return o.Basis == b.Basis }) {
				v.fail(sub+".Basis", "duplicate")
			}
			v.word(sub+".Part", b.Part)
		}
		for j, s := range k.States {
			if _, ok := d.StateOf(s); !ok {
				v.fail(fmt.Sprintf("%s.States[%d]", field, j), "names no declared state")
			} else if slices.Contains(k.States[:j], s) {
				v.fail(fmt.Sprintf("%s.States[%d]", field, j), "duplicate")
			}
		}
	}
	o := d.OtherKind
	if o.Kind != 0 {
		v.fail("OtherKind.Kind", "the other kind has no kind")
	}
	if o.Space != "" {
		v.fail("OtherKind.Space", "the other kind has no space")
	}
	if o.Change {
		v.fail("OtherKind.Change", "the other kind is never a change")
	}
	if len(o.States) > 0 {
		v.fail("OtherKind.States", "the other kind has no states")
	}
	if len(o.Bases) > 0 {
		v.fail("OtherKind.Bases", "the other kind has no bases")
	}
	d.validateKind(v, "OtherKind", o)
}

func (d *Declaration) validateKind(v *validator, field string, k Kind) {
	v.word(field+".Noun", k.Noun)
	if !validLinkPath(k.LinkPath) {
		v.fail(field+".LinkPath", "not a valid link path")
	}
	if k.Head && d.CI == nil {
		v.fail(field+".Head", "a head needs CI")
	}
	if k.Reviews && len(d.Verdicts) == 0 {
		v.fail(field+".Reviews", "reviews need a verdict")
	}
}

// validLinkPath reports whether p matches the link path pattern with no
// segment . or .., which would resolve a link away from its subject.
func validLinkPath(p string) bool {
	return linkPathPattern.MatchString(p) &&
		!slices.ContainsFunc(strings.Split(p, "/"), func(seg string) bool { return seg == "." || seg == ".." })
}

func (d *Declaration) validateStandings(v *validator) {
	v.values("Standings", "Value", len(d.Standings), func(i int) string { return d.Standings[i].Value }, false)
	for i, s := range d.Standings {
		field := fmt.Sprintf("Standings[%d]", i)
		// A wake list matches a standing by upper case, so two that differ
		// only in case could not be told apart there.
		if foldsOntoEarlier(d.Standings[:i], s.Value) {
			v.fail(field+".Value", "duplicate without regard to case")
		}
		if strings.EqualFold(s.Value, "ANY") || strings.EqualFold(s.Value, "BOT") {
			v.fail(field+".Value", "reserved")
		}
		if s.Word != "" {
			v.word(field+".Word", s.Word)
		}
		v.nouns(field+".Description", s.Description, true)
	}
	for i, w := range d.DefaultWake {
		if _, ok := d.StandingOf(w); !ok {
			v.fail(fmt.Sprintf("DefaultWake[%d]", i), "names no declared standing")
		}
	}
	if a := d.Access; a != nil {
		if _, ok := d.StandingOf(a.WakesAs); !ok {
			v.fail("Access.WakesAs", "names no declared standing")
		}
		if a.Remember <= 0 {
			v.fail("Access.Remember", "not greater than 0")
		}
		v.nouns("Access.Description", a.Description, false)
	}
}

// foldsOntoEarlier reports whether value equals one of earlier without
// regard to case but none exactly; an exact repeat is reported as a
// duplicate. Values are ASCII, where folding and upper case agree.
func foldsOntoEarlier(earlier []Standing, value string) bool {
	folds := false
	for _, e := range earlier {
		if e.Value == value {
			return false
		}
		folds = folds || strings.EqualFold(e.Value, value)
	}
	return folds
}

func (d *Declaration) validateVerdicts(v *validator) {
	v.values("Verdicts", "Value", len(d.Verdicts), func(i int) string { return d.Verdicts[i].Value }, false)
	for i, vd := range d.Verdicts {
		validateVerdictWords(v, fmt.Sprintf("Verdicts[%d]", i), vd)
	}
	validateVerdictWords(v, "OtherVerdict", d.OtherVerdict)
}

func validateVerdictWords(v *validator, field string, vd Verdict) {
	v.word(field+".Lead", vd.Lead)
	if vd.Word != "" {
		v.word(field+".Word", vd.Word)
	}
}

func (c *CI) validate(v *validator) {
	v.values("CI.Rollups", "", len(c.Rollups), func(i int) string { return c.Rollups[i] }, true)
	v.values("CI.Statuses", "", len(c.Statuses), func(i int) string { return c.Statuses[i] }, false)
	v.values("CI.Conclusions", "", len(c.Conclusions), func(i int) string { return c.Conclusions[i] }, true)
	for _, sub := range []struct {
		field     string
		set, from []string
	}{
		{"CI.FailingRollups", c.FailingRollups, c.Rollups},
		{"CI.Passing", c.Passing, c.Conclusions},
		{"CI.Failing", c.Failing, c.Conclusions},
		{"CI.AwaitingConclusions", c.AwaitingConclusions, c.Conclusions},
		{"CI.RunningStatuses", c.RunningStatuses, c.Statuses},
		{"CI.AwaitingStatuses", c.AwaitingStatuses, c.Statuses},
		{"CI.NeutralRollups", c.NeutralRollups, c.Rollups},
	} {
		for i, s := range sub.set {
			field := fmt.Sprintf("%s[%d]", sub.field, i)
			switch {
			case !valuePattern.MatchString(s) || s == Unknown:
				v.fail(field, "not a valid value")
			case !slices.Contains(sub.from, s):
				v.fail(field, "not among the values it refines")
			}
		}
	}
	for i, s := range c.NeutralRollups {
		if c.FailingRollup(s) {
			v.fail(fmt.Sprintf("CI.NeutralRollups[%d]", i), "also a failing rollup")
		}
	}
	if (len(c.AwaitingStatuses) > 0 || len(c.AwaitingConclusions) > 0) && c.Awaiting == (Nouns{}) {
		v.fail("CI.Awaiting", "missing, with an awaiting status or conclusion declared")
	} else {
		v.nouns("CI.Awaiting", c.Awaiting, true)
	}
}

func (d *Declaration) validateDerived(v *validator) {
	dw := d.Derived
	if dw == nil {
		return
	}
	for _, p := range []struct {
		field  string
		phrase Phrase
	}{{"Derived.Opened", dw.Opened}, {"Derived.Committed", dw.Committed}, {"Derived.Assigned", dw.Assigned}} {
		v.word(p.field+".Before", p.phrase.Before)
		if p.phrase.After != "" {
			v.word(p.field+".After", p.phrase.After)
		}
	}
	v.word("Derived.Status", dw.Status)
	if !sentencePattern.MatchString(dw.Unread) {
		v.fail("Derived.Unread", "not a valid sentence")
	}
	if dw.Requests < 1 || dw.Requests > 1000 {
		v.fail("Derived.Requests", "not in 1..1000")
	}
	if dw.PerRequest < 1 || dw.PerRequest > 1000 {
		v.fail("Derived.PerRequest", "not in 1..1000")
	}
	if !d.declaresChange() {
		v.fail("Derived", "no kind forge.Change marked Change")
	}
}

// declaresChange reports whether d declares forge.Change marked Change, the
// only kind the registry records a basis or commits on.
func (d *Declaration) declaresChange() bool {
	return slices.ContainsFunc(d.Kinds, Kind.isChange)
}

// HoldsChange reports whether d declares, in the space named space, a kind
// automatic binding binds: forge.Change, marked Change. Only a reference in
// such a space can name a thread the account created and a session may be
// bound to at its creation.
func (d *Declaration) HoldsChange(space string) bool {
	return slices.ContainsFunc(d.Kinds, func(k Kind) bool { return k.Space == space && k.isChange() })
}

func (k Kind) isChange() bool { return k.Kind == Change && k.Change }

// validator collects a declaration's errors, each prefixed with the
// provider and the field.
type validator struct {
	prefix string
	errs   []error
}

func (v *validator) fail(field, reason string) {
	v.errs = append(v.errs, fmt.Errorf("%s: %s: %s", v.prefix, field, reason))
}

func (v *validator) word(field, w string) {
	if !wordPattern.MatchString(w) {
		v.fail(field, "not a valid word")
	}
}

func (v *validator) value(field, s string) {
	if !valuePattern.MatchString(s) || s == Unknown {
		v.fail(field, "not a valid value")
	}
}

// nouns checks a pair of nouns; with optional, both may be empty.
func (v *validator) nouns(field string, n Nouns, optional bool) {
	switch {
	case optional && n == Nouns{}:
	case optional && (n.One == "" || n.Many == ""):
		v.fail(field, "has one noun of two")
	default:
		v.word(field+".One", n.One)
		v.word(field+".Many", n.Many)
	}
}

// values checks n values, each valid and unique, at(i) being the one
// element(field, i, sub) names; with emptyOK, the empty value is admitted.
func (v *validator) values(field, sub string, n int, at func(int) string, emptyOK bool) {
	for i := range n {
		if s := at(i); s != "" || !emptyOK {
			v.value(element(field, i, sub), s)
		}
	}
	v.unique(field, n, func(i int) any { return at(i) }, sub)
}

// unique reports each index whose key an earlier index has.
func (v *validator) unique(field string, n int, key func(int) any, sub string) {
	seen := map[any]bool{}
	for i := range n {
		k := key(i)
		if seen[k] {
			v.fail(element(field, i, sub), "duplicate")
		}
		seen[k] = true
	}
}

// element names field's i-th element, or the field sub of it.
func element(field string, i int, sub string) string {
	if sub == "" {
		return fmt.Sprintf("%s[%d]", field, i)
	}
	return fmt.Sprintf("%s[%d].%s", field, i, sub)
}
