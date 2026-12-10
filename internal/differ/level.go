package differ

import (
	"slices"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Level returns the LevelStated fact for thread t from the stored record
// d. It states what a baseline of the read that produced d states, except
// that a record keeps no count of checks in progress or awaiting
// approval, so those counts are zero. CI is FAILING with no names when the
// failing checks could not be named. CI is GREEN only while d holds the
// head green; NO_CHECKS when the head was read and no check was ever seen
// on it; where d cannot tell, it is PENDING, never GREEN; and it is
// UNKNOWN only when d holds no CI read of the head.
func Level(t forge.ThreadRef, d Delivered) Fact {
	f := Fact{
		Kind:           LevelStated,
		Thread:         t,
		Value:          d.State,
		Draft:          d.Draft,
		ReviewDecision: d.ReviewDecision,
		HeadOID:        d.HeadOID,
	}
	switch {
	case d.HeadOID == "":
	case len(d.FailingChecks) > 0:
		f.CI, f.Names = CIStateFailing, slices.Clone(d.FailingChecks)
	case d.FailingRollup != "":
		f.CI = CIStateFailing
	case !d.GreenSince.IsZero():
		f.CI = CIStateGreen
	case len(d.HeadChecks) > 0:
		f.CI = CIStatePending
	case !d.SettledSince.IsZero():
		f.CI = CIStateNoChecks
	default:
		f.CI = CIStateUnknown
	}
	return f
}
