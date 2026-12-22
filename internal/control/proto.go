// Package control is the daemon's control socket: the hook command and the
// human's commands each send one request as a JSON line over a Unix socket
// and read one response line back.
package control

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
)

// Operations a Request may name.
const (
	OpHook   = "hook"
	OpBind   = "bind"
	OpWatch  = "watch"
	OpUnbind = "unbind"
	OpMute   = "mute"
	OpUnmute = "unmute"
	OpAssign = "assign"
	// OpAssignFrom is an assign that names the session whose binding moves.
	// An older daemon refuses it as an op it does not know, rather than
	// moving whichever binding OpAssign would move there.
	OpAssignFrom = "assign_from"
	OpStatus     = "status"
	// OpNominate names threads a tool's output named, for the daemon to
	// judge whether the account just created each and this session's tool
	// output named it first.
	OpNominate = "nominate"
)

var ops = []string{OpHook, OpBind, OpWatch, OpUnbind, OpMute, OpUnmute, OpAssign, OpAssignFrom, OpStatus, OpNominate}

// Outcomes the server answers with itself, without consulting the Handler.
const (
	OutcomeMalformed        = "malformed_request"
	OutcomeTooLarge         = "request_too_large"
	OutcomeUnknownOp        = "unknown_op"
	OutcomeResponseTooLarge = "response_too_large"
	OutcomeInternal         = "internal_error"
)

// MaxMessageSize bounds one request or response line, newline excluded.
const MaxMessageSize = 64 << 10

// ErrTooLarge reports a request or response line over MaxMessageSize.
var ErrTooLarge = errors.New("control message over size limit")

// Request is one call to the daemon. Session names the calling session,
// when there is one; Body is the operation's own payload.
type Request struct {
	Op      string          `json:"op"`
	Session string          `json:"session,omitzero"`
	Body    json.RawMessage `json:"body,omitzero"`
}

// Response is the daemon's answer to one Request. Outcome is a word from a
// closed vocabulary; Body is the operation's own payload.
type Response struct {
	OK      bool            `json:"ok"`
	Outcome string          `json:"outcome,omitzero"`
	Body    json.RawMessage `json:"body,omitzero"`
}

// SocketPath returns the control socket's path under runtimeDir, which is
// $XDG_RUNTIME_DIR outside of tests.
func SocketPath(runtimeDir string) string {
	return filepath.Join(runtimeDir, "claude-notify", "control.sock")
}

func knownOp(op string) bool {
	return slices.Contains(ops, op)
}

// encodeLine renders v as one JSON line.
func encodeLine(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxMessageSize {
		return nil, ErrTooLarge
	}
	return append(b, '\n'), nil
}

// readLine reads one newline-terminated line of at most MaxMessageSize
// bytes from r, without reading further than the limit.
func readLine(r io.Reader) ([]byte, error) {
	br := bufio.NewReader(io.LimitReader(r, MaxMessageSize+1))
	line, err := br.ReadBytes('\n')
	switch {
	case err == nil:
		return line[:len(line)-1], nil
	case errors.Is(err, io.EOF) && len(line) > MaxMessageSize:
		return nil, ErrTooLarge
	case errors.Is(err, io.EOF):
		return nil, fmt.Errorf("line ended without a newline: %w", io.ErrUnexpectedEOF)
	default:
		return nil, err
	}
}
