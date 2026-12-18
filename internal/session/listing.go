package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
)

//go:generate go tool counterfeiter -generate

// Session statuses in the live listing (spec C11).
const (
	StatusIdle    = "idle"
	StatusBusy    = "busy"
	StatusWaiting = "waiting"
)

// ErrListing reports a live listing whose shape is not the verified one.
var ErrListing = errors.New("unrecognized live-session listing")

// CommandRunner runs a program and returns its standard output.
//
//counterfeiter:generate . CommandRunner
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// KindInteractive is the listing kind of a session with its own process and
// inbox socket; only such a session can be delivered to.
const KindInteractive = "interactive"

// Live is one live interactive session as `claude agents --json` reports
// it. WaitingFor is set only when Status is StatusWaiting. Name is the
// session's name as the listing spells it, free text this program did not
// write, which only status shows, reduced; empty when the listing gives
// none.
type Live struct {
	PID        int
	SessionID  string
	Status     string
	WaitingFor string
	Name       string
}

// ListLive runs `claude agents --json` through run and parses its output.
func ListLive(ctx context.Context, run CommandRunner) ([]Live, error) {
	out, err := run.Output(ctx, "claude", "agents", "--json")
	if err != nil {
		return nil, fmt.Errorf("running claude agents: %w", err)
	}
	return ParseListing(out)
}

// Why a live listing could not be read, as ListingFailure words it.
const (
	ListingNotRun       = "could_not_run"
	ListingExitStatus   = "exit_status"
	ListingNotParseable = "not_parseable"
)

// ListingReasons returns every word ListingFailure gives.
func ListingReasons() []string {
	return []string{ListingNotParseable, ListingExitStatus, ListingNotRun}
}

// ListingFailure words in a closed word why reading the live listing failed
// with err: ListingNotParseable for output ParseListing refused,
// ListingExitStatus for a command that ran and failed, else ListingNotRun.
// A log line gives the word, never err's text, which may carry what the
// command or its runner reported.
func ListingFailure(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, ErrListing):
		return ListingNotParseable
	case errors.As(err, &exit):
		return ListingExitStatus
	}
	return ListingNotRun
}

// ParseListing parses the output of `claude agents --json` into its
// interactive sessions. The listing is an array of objects, each with a
// string kind: interactive sessions carry a pid, a sessionId and a status,
// while background agents (kind "background" on 2.1.341) have no pid and no
// status. An entry of any kind but interactive is skipped unread, since it
// cannot be a delivery target. Otherwise the parse is strict: an entry with
// no string kind, or an interactive entry without a positive integer pid, a
// non-empty string sessionId and one of the three statuses, fails the whole
// listing, since a silent mis-parse would send a message to the wrong
// session. A name is only ever shown, so one that is absent or not a string
// is taken as no name and fails nothing. Fields it does not use are
// ignored. Its error wraps ErrListing and says in fixed words what was
// wrong, quoting nothing from data.
func ParseListing(data []byte) ([]Live, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return nil, fmt.Errorf("parsing live listing: %w: not a JSON array", ErrListing)
	}
	// Objects decode to maps, not structs, because encoding/json matches
	// struct fields case-insensitively and a renamed "PID" must not pass.
	var entries []map[string]json.RawMessage
	if json.Unmarshal(data, &entries) != nil {
		return nil, fmt.Errorf("parsing live listing: %w: not an array of objects", ErrListing)
	}
	live := make([]Live, 0, len(entries))
	for i, e := range entries {
		l, ok, err := liveEntry(e)
		if err != nil {
			return nil, fmt.Errorf("parsing live listing entry %d: %w: %w", i, ErrListing, err)
		}
		if ok {
			live = append(live, l)
		}
	}
	return live, nil
}

// liveEntry parses one listing entry; ok is false for an entry of a kind
// other than interactive, which is skipped. Its error is in fixed words.
func liveEntry(e map[string]json.RawMessage) (Live, bool, error) {
	if e == nil {
		return Live{}, false, errors.New("entry is null")
	}
	var kind string
	if err := field(e, "kind", &kind); err != nil {
		return Live{}, false, err
	}
	if kind != KindInteractive {
		return Live{}, false, nil
	}
	var l Live
	if err := field(e, "pid", &l.PID); err != nil {
		return Live{}, false, err
	}
	if l.PID <= 0 {
		return Live{}, false, errors.New("pid not positive")
	}
	if err := field(e, "sessionId", &l.SessionID); err != nil {
		return Live{}, false, err
	}
	if l.SessionID == "" {
		return Live{}, false, errors.New("sessionId empty")
	}
	if err := field(e, "status", &l.Status); err != nil {
		return Live{}, false, err
	}
	switch l.Status {
	case StatusIdle, StatusBusy, StatusWaiting:
	default:
		return Live{}, false, errors.New("status not one of idle, busy and waiting")
	}
	if raw, ok := e["waitingFor"]; ok && !isNull(raw) {
		var waitingFor string
		if err := field(e, "waitingFor", &waitingFor); err != nil {
			return Live{}, false, err
		}
		if l.Status == StatusWaiting {
			l.WaitingFor = waitingFor
		}
	}
	var name string
	if json.Unmarshal(e["name"], &name) == nil {
		l.Name = name
	}
	return l, true, nil
}

// field decodes the required, non-null field name of e into v. Its error
// names the field, one of the caller's, and nothing the field held.
func field(e map[string]json.RawMessage, name string, v any) error {
	raw, ok := e[name]
	if !ok || isNull(raw) {
		return fmt.Errorf("%s missing", name)
	}
	if json.Unmarshal(raw, v) != nil {
		return fmt.Errorf("%s of the wrong type", name)
	}
	return nil
}

func isNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}
