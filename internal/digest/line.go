package digest

import (
	"strconv"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Line renders the i-th of e's facts as the line a digest carrying e would
// print for it, without the leading "- ", in the words of the declaration
// of e's thread's host, with Build's rules for names and for the facts
// beside it: ok is false for a fact the digest prints no line of its own
// for, one another line tells or counts, and for an i e does not have.
func Line(e Entry, i int, authors Authors) (line string, ok bool) {
	if i < 0 || i >= len(e.Facts) {
		return "", false
	}
	words := wordingOf(authors, e.Binding.Thread.Host)
	r := newRenderer(&e, authors, &words)
	if r.told[i] {
		return "", false
	}
	return r.fact(i)
}

// Reference renders t as a digest's header names it: its path reduced under
// its host's cap, its space's sigil, '#' where none is declared, and its
// number, or '?' for a number that is not known.
func Reference(t forge.ThreadRef, authors Authors) string {
	d := wordingOf(authors, t.Host).decl
	sigil := "#"
	if sp, ok := d.SpaceOf(t.Space); ok {
		sigil = sp.Sigil
	}
	n := "?"
	if t.Number > 0 {
		n = strconv.Itoa(t.Number)
	}
	return reducePath(t.Repo, d.MaxPath) + sigil + n
}
