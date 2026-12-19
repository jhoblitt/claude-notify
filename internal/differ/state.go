package differ

import (
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Delivered is what one session was last told about one thread, plus the
// CI bookkeeping the differ carries between cycles.
type Delivered struct {
	State, ReviewDecision, HeadOID string
	Draft                          bool
	SeenItems                      map[string]time.Time // item id -> edit time
	Totals                         map[forge.ItemKind]int
	Labels                         []string
	FailingChecks                  []string
	// FailingRollup is the failing rollup state of HeadOID under which a
	// failure that no check read named was last reported; empty when none
	// was, or a named failing set has been reported since.
	FailingRollup string
	GreenReported bool
	ReviewStates  map[string]string // login -> latest review state
	Unreadable    bool
	// LabelsUnknown is set when the last read's label set was truncated;
	// the next complete set replaces Labels without reporting changes.
	LabelsUnknown bool

	// NewestItemAt is the latest creation time of any item seen. An unseen
	// item created later is new. One created in the same instant, and an
	// older one of a kind that can be submitted late, are new while the
	// growth in their kind's total that the later items do not explain
	// lasts, shared between them, ties first; where the read gives no total
	// for its kind, every one created in the same instant is new and no
	// older one is. Any other older item is one entering the read's window.
	NewestItemAt time.Time
	// GreenSince is when HeadOID was first seen green: a check passed and
	// nothing failed, is running or is queued. Zero while it is not green.
	GreenSince time.Time
	// SettledSince is when HeadOID was first seen with nothing failing,
	// running or queued, passed or not. Zero while it is not settled.
	SettledSince time.Time
	// HeadChecks are the check names seen on HeadOID so far.
	HeadChecks []string
	// PrevHeadChecks are the check names seen on the head before HeadOID.
	PrevHeadChecks []string
}

// Clone returns a deep copy of d: no map or slice is shared with it.
func (d Delivered) Clone() Delivered {
	d.SeenItems = maps.Clone(d.SeenItems)
	d.Totals = maps.Clone(d.Totals)
	d.Labels = slices.Clone(d.Labels)
	d.FailingChecks = slices.Clone(d.FailingChecks)
	d.ReviewStates = maps.Clone(d.ReviewStates)
	d.HeadChecks = slices.Clone(d.HeadChecks)
	d.PrevHeadChecks = slices.Clone(d.PrevHeadChecks)
	return d
}
