package daemon

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
)

// panicMsg is the line boundary.Recover logs, which recoverCheck repeats at
// debug level.
const panicMsg = boundary.PanicMsg

// validRef reports whether h's provider finds t a reference it could give;
// a check that panics finds it not valid, and is logged by recoverCheck.
func (h *hostState) validRef(ctx context.Context, t forge.ThreadRef) (ok bool) {
	defer h.recoverCheck(ctx, "ValidRef", &h.validRefTold)
	return h.Provider.ValidRef(t)
}

// forking reports whether h's provider knows a subject's private fork.
func (h *hostState) forking() bool {
	_, ok := h.Provider.(forge.Forking)
	return ok
}

// forkSubject returns the subject on h whose private fork h's provider
// reads path as; none when the provider knows no private fork, and none,
// logged by recoverCheck, when its reading panics.
func (h *hostState) forkSubject(ctx context.Context, path string) (subject forge.ThreadRef, ok bool) {
	f, forking := h.Provider.(forge.Forking)
	if !forking {
		return forge.ThreadRef{}, false
	}
	defer h.recoverCheck(ctx, "ForkSubject", &h.forkTold)
	return f.ForkSubject(h.Name, path)
}

// derivedGroups returns h's provider's grouping of paths for its search
// for derived subjects; a grouping that panics is none, and is logged by
// recoverCheck.
func (h *hostState) derivedGroups(ctx context.Context, paths []string) (groups [][]string) {
	defer h.recoverCheck(ctx, "DerivedGroups", &h.groupsTold)
	return h.Provider.DerivedGroups(paths)
}

// recoverCheck stops a panic in method, a check of h's provider's own that
// defers it directly. The first panic since told was last cleared is logged
// as boundary.Recover logs one, and sets told; each later one is logged at
// debug level, without the stack, so a provider that panics at every call
// cannot fill the log with stacks.
func (h *hostState) recoverCheck(ctx context.Context, method string, told *atomic.Bool) {
	if recover() == nil {
		return
	}
	if told.Swap(true) {
		h.log.DebugContext(ctx, panicMsg, slog.String("host", h.Name), slog.String("method", method))
		return
	}
	boundary.LogPanic(ctx, h.log, h.Name, method)
}

// newSweep lets the next panic of each of h's provider's checks be logged
// at error level again.
func (h *hostState) newSweep() {
	h.validRefTold.Store(false)
	h.groupsTold.Store(false)
	h.forkTold.Store(false)
}
