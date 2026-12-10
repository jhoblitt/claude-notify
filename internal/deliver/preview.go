package deliver

import (
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/registry"
)

// previewToken stands in for a digest's token while a preview is rendered.
// It has a real token's length, so the size cap chooses the threads it
// would choose for a real digest; a body-only digest never prints it.
var previewToken = strings.Repeat("x", len(rand.Text()))

// Preview is the text of what waits for a session and of what it has in
// flight, rendered by compose's own rendering and digest.Build with the
// same bindings, trust and naming answers as a digest, but body only: the
// threads' blocks and the line saying more is waiting, without the frame
// lines that carry a token or the lines every digest carries.
type Preview struct {
	// Waiting is the digest the session's waiting facts would make now, as
	// the next prompt hook would compose it; empty when they would make
	// none.
	Waiting string
	// Omitted counts the waiting facts Waiting does not carry: those held
	// back behind a digest in flight, and those the size cap leaves for a
	// later digest.
	Omitted int
	// InFlight is each open digest: the facts it carries, rendered as they
	// stand now.
	InFlight []InFlightPreview
}

// InFlightPreview is one open digest: how it went, since when, and its
// facts as text.
type InFlightPreview struct {
	Via   string
	Since time.Time
	Text  string
}

// preview returns s's preview. It changes nothing: the waiting facts are
// settled on a copy of the queue, nothing is saved, no token is drawn, and
// neither the clock, the budget, the listing nor the sender is consulted.
// d.mu must be held.
func (d *Deliverer) preview(id string, s *sessionState, bindings []registry.Binding) Preview {
	var out Preview
	c := composition{preview: true}
	for _, od := range s.digests {
		gs := s.groupsOf(id, bindings, func(e *queued) bool { return e.in == od })
		if dg, _ := d.render(id, gs, bindings, c, previewToken); len(dg.Included) > 0 {
			out.InFlight = append(out.InFlight, InFlightPreview{Via: od.kind.String(), Since: od.at, Text: dg.Text})
		}
	}
	waiting := &sessionState{queue: slices.Clone(s.queue)}
	waiting.tidy(id, bindings)
	dg, gs := d.render(id, waiting.groups(id, bindings), bindings, c, previewToken)
	if len(dg.Included) > 0 {
		out.Waiting = dg.Text
	}
	out.Omitted = waiting.countWaiting()
	for _, g := range gs {
		if slices.Contains(dg.Included, g.key) {
			out.Omitted -= len(g.idx)
		}
	}
	return out
}

func (s *sessionState) countWaiting() int {
	n := 0
	for i := range s.queue {
		if s.queue[i].waiting() {
			n++
		}
	}
	return n
}
