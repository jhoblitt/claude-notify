package daemon

import (
	"context"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
)

// validRef reports whether h's provider finds t a reference it could give;
// a check that panics finds it not valid, and is logged as
// boundary.Recover logs a provider's call.
func (h *hostState) validRef(ctx context.Context, t forge.ThreadRef) (ok bool) {
	var err error
	defer boundary.Recover(ctx, h.log, h.Name, "ValidRef", &err)
	return h.Provider.ValidRef(t)
}

// derivedGroups returns h's provider's grouping of paths for its search
// for derived subjects; a grouping that panics is none, and is logged as
// boundary.Recover logs a provider's call.
func (h *hostState) derivedGroups(ctx context.Context, paths []string) (groups [][]string) {
	var err error
	defer boundary.Recover(ctx, h.log, h.Name, "DerivedGroups", &err)
	return h.Provider.DerivedGroups(paths)
}
