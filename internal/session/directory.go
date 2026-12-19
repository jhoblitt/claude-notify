// Package session is what the daemon knows about live Claude Code sessions:
// the directory of sessions registered through their hooks, with the file
// that keeps it across a restart of the daemon; the live listing from
// `claude agents --json`; and the writer that puts one message on a
// session's inbox socket.
package session

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SessionStart sources a registration arrives with (spec C10).
const (
	SourceStartup = "startup"
	SourceResume  = "resume"
	SourceClear   = "clear"
	SourceCompact = "compact"
)

// ErrSocketName reports a socket path whose file name is not <pid>.sock.
var ErrSocketName = errors.New("socket file name is not <pid>.sock")

// Registration is one session as its hooks registered it. Token
// authenticates frames written to the session's socket. It is held in
// memory and, by a Directory from OpenDirectory, in that directory's file
// and the temporary file each write of it is renamed from, and nowhere
// else: it is left out of JSON and of every String and log form.
type Registration struct {
	ID           string
	Socket       string
	Token        string `json:"-"`
	Cwd          string
	Mode         string
	PID          int
	RegisteredAt time.Time
}

// String renders r without its token.
func (r Registration) String() string {
	return fmt.Sprintf("session{id=%s pid=%d socket=%s cwd=%s mode=%s registered=%s token=%s}",
		r.ID, r.PID, r.Socket, r.Cwd, r.Mode, r.RegisteredAt.Format(time.RFC3339), r.tokenState())
}

// GoString renders r for %#v without its token.
func (r Registration) GoString() string {
	return r.String()
}

// LogValue renders r for slog without its token.
func (r Registration) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", r.ID),
		slog.Int("pid", r.PID),
		slog.String("socket", r.Socket),
		slog.String("cwd", r.Cwd),
		slog.String("mode", r.Mode),
		slog.Time("registered_at", r.RegisteredAt),
		slog.String("token", r.tokenState()),
	)
}

func (r Registration) tokenState() string {
	if r.Token == "" {
		return "none"
	}
	return "set"
}

// Directory holds the registered sessions by id. It is safe for concurrent
// use. One from NewDirectory never writes anything to disk; one from
// OpenDirectory keeps its registrations in its file.
type Directory struct {
	mu   sync.Mutex
	byID map[string]Registration
	// restored are the registrations read from the file that no listing has
	// confirmed; Get and a clear's search never see them.
	restored map[string]Registration
	// file is nil for a directory kept in memory only.
	file *registrationsFile
	// gone is what Gone returns, set by each write of the file.
	gone int
}

// NewDirectory returns an empty Directory kept in memory only.
func NewDirectory() *Directory {
	return &Directory{byID: map[string]Registration{}, restored: map[string]Registration{}}
}

// Register records r under its id, replacing any earlier registration of
// that id, so a resumed session keeps its id and gets its new socket. When
// source is SourceClear and r's pid is registered under another id, that
// registration (the most recent one, should a reused pid have left several)
// is dropped and its id returned, so the caller can move its bindings to
// r.ID; otherwise movedFrom is empty. A registration with no pid (0) never
// moves anything: an unknown pid matches no process. A registration of r's
// id restored from the file and not yet confirmed is replaced too.
func (d *Directory) Register(r Registration, source string) (movedFrom string) {
	defer d.save()
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.restored, r.ID)
	if source == SourceClear && r.PID != 0 {
		var latest time.Time
		for id, old := range d.byID {
			if id != r.ID && old.PID == r.PID && (movedFrom == "" || old.RegisteredAt.After(latest)) {
				movedFrom, latest = id, old.RegisteredAt
			}
		}
		if movedFrom != "" {
			delete(d.byID, movedFrom)
		}
	}
	d.byID[r.ID] = r
	return movedFrom
}

// Get returns the registration recorded under id.
func (d *Directory) Get(id string) (Registration, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, ok := d.byID[id]
	return r, ok
}

// String renders the directory without any token.
func (d *Directory) String() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("session.Directory{sessions=%d}", len(d.byID))
}

// GoString renders the directory for %#v without any token.
func (d *Directory) GoString() string {
	return d.String()
}

// LogValue renders the directory for slog without any token.
func (d *Directory) LogValue() slog.Value {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slog.GroupValue(slog.Int("sessions", len(d.byID)))
}

// PIDFromSocket returns the pid in an inbox socket path of the form
// .../cc-socks/<pid>.sock.
func PIDFromSocket(path string) (int, error) {
	stem, ok := strings.CutSuffix(filepath.Base(path), ".sock")
	if !ok || stem == "" || stem[0] < '0' || stem[0] > '9' {
		return 0, fmt.Errorf("reading pid from %s: %w", path, ErrSocketName)
	}
	pid, err := strconv.Atoi(stem)
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("reading pid from %s: %w", path, ErrSocketName)
	}
	return pid, nil
}
