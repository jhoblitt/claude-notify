package boundary

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// PanicMsg is the message of the line Recover logs.
const PanicMsg = "a provider's call panicked; it failed"

// Recover stops a panic in a call into a provider when that call defers it
// directly, err pointing at the call's error result: it sets *err to an
// error wrapping forge.ErrPanicked that names method, and logs it as
// LogPanic does. Without a panic it does nothing.
//
//nolint:gocritic // err points at the deferring call's named result, which only a pointer can set
func Recover(ctx context.Context, log *slog.Logger, host, method string, err *error) {
	if recover() == nil {
		return
	}
	LogPanic(ctx, log, host, method)
	*err = fmt.Errorf("%w: %s", forge.ErrPanicked, method)
}

// LogPanic logs PanicMsg at error level with host, method and the stack of
// the panicking goroutine, for a function deferred by a call into a provider
// that has just stopped that call's panic itself. The panic's value is not
// logged, since a provider could build it from a forge's text; the stack
// holds only the program's frames, each argument as machine words, and the
// goroutine's pprof labels, which Go prints by default and the program sets
// none of, so a label set with forge text would reach this log line.
func LogPanic(ctx context.Context, log *slog.Logger, host, method string) {
	log.ErrorContext(ctx, PanicMsg,
		slog.String("host", host), slog.String("method", method), slog.String("stack", string(debug.Stack())))
}
