package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RegistrationsFile is the name of the file a daemon keeps its sessions'
// registrations in, in its runtime directory beside its control socket.
const RegistrationsFile = "sessions.json"

// registrationsVersion is the only version of the file this build reads.
const registrationsVersion = 1

// maxRegistrationsSize bounds the file read at open.
const maxRegistrationsSize = 4 << 20

// Why a registrations file did not load, as the warning words it, and
// reasonMissing, for no file at all.
const (
	reasonMissing    = "missing"
	reasonDirectory  = "directory"
	reasonNotRegular = "not_regular"
	reasonMode       = "mode"
	reasonOwner      = "owner"
	reasonRead       = "read"
	reasonVersion    = "version"
	reasonParse      = "parse"
)

// errNotPrivate reports a directory that is not the user's own with no
// access for anyone else.
var errNotPrivate = errors.New("not a directory of the user's own that no one else may enter")

// registrationsFile is where a Directory keeps its registrations, and what
// it last wrote there.
type registrationsFile struct {
	path string
	log  *slog.Logger
	// mu orders writes; save takes it before reading the directory, so the
	// last write is always of the latest registrations.
	mu sync.Mutex
	// last is what the file holds, as far as the directory knows.
	last []Registration
}

// fileBody is the file's JSON. Its entries carry the token: it is built
// only to be encoded and decoded, and its entries render without it.
type fileBody struct {
	Version  int         `json:"version"`
	Sessions []fileEntry `json:"sessions"`
}

type fileEntry struct {
	ID           string    `json:"id"`
	Socket       string    `json:"socket"`
	Token        string    `json:"token"`
	Cwd          string    `json:"cwd"`
	Mode         string    `json:"mode"`
	PID          int       `json:"pid"`
	RegisteredAt time.Time `json:"registered_at"`
}

func (e fileEntry) registration() Registration { return Registration(e) }

// String renders e without its token.
func (e fileEntry) String() string { return e.registration().String() }

// GoString renders e for %#v without its token.
func (e fileEntry) GoString() string { return e.registration().String() }

// LogValue renders e for slog without its token.
func (e fileEntry) LogValue() slog.Value { return e.registration().LogValue() }

// OpenDirectory returns a Directory that keeps its registrations in the
// file at path, which only one process may use at a time. The registrations
// the file holds are restored unconfirmed: none is returned by Get, or
// moved by a clear, until Confirm confirms it. A file that is not a regular
// file of the user's own with mode 0600, in a directory of the user's own
// that no one else may enter, or that does not parse as this build's
// version, is removed, with one warning that quotes nothing from it, and
// nothing is restored. A restored registration whose socket is not there,
// as Confirm checks it, is dropped at once, from memory and from the file,
// since no listing could confirm it.
//
// The file is written again whenever the registrations it holds change,
// never otherwise. It holds only the registrations whose socket is there
// when it is written, as Confirm checks it: one whose socket is gone could
// never be confirmed, and a live session's socket is there, so the file
// grows with the sessions that are running, not with every session that
// ever registered. A nil log is slog.Default().
func OpenDirectory(path string, log *slog.Logger) *Directory {
	if log == nil {
		log = slog.Default()
	}
	d := NewDirectory()
	f := &registrationsFile{path: path, log: log}
	d.file = f
	removeTemporaries(path)
	regs, reason := readRegistrations(path)
	switch reason {
	case "":
		for _, r := range regs {
			if ownSocket(r.Socket, r.PID) {
				d.restored[r.ID] = r
			}
		}
		f.last = regs
		// Writes the file only if a registration was dropped.
		d.save()
	case reasonMissing:
	default:
		log.Warn("session registrations file did not load; removed",
			slog.String("file", path), slog.String("reason", reason))
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Warn("removing the session registrations file failed", slog.Any("error", err))
		}
	}
	return d
}

// readRegistrations reads the file at path, or says, in a word, why it did
// not load. It reads no byte of a file it does not trust, and nothing it
// read is in what it returns when it fails.
func readRegistrations(path string) (regs []Registration, reason string) {
	if privateDir(filepath.Dir(path)) != nil {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return nil, reasonMissing
		}
		return nil, reasonDirectory
	}
	// O_NOFOLLOW refuses a symlink at path, and O_NONBLOCK keeps a FIFO
	// planted there from holding the open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // the daemon's own file, its path from its runtime directory
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, reasonMissing
	case errors.Is(err, syscall.ELOOP):
		return nil, reasonNotRegular
	case err != nil:
		return nil, reasonRead
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // a read-only file; nothing to lose
	fi, err := f.Stat()
	switch {
	case err != nil:
		return nil, reasonRead
	case !fi.Mode().IsRegular():
		return nil, reasonNotRegular
	case fi.Mode().Perm() != 0o600:
		return nil, reasonMode
	case !ownedByUser(fi):
		return nil, reasonOwner
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRegistrationsSize+1))
	if err != nil || len(raw) > maxRegistrationsSize {
		return nil, reasonRead
	}
	return decodeRegistrations(raw)
}

// decodeRegistrations parses raw strictly: this build's version, no field
// it does not know, nothing after the object, and every entry with an id
// of its own, a socket and a positive pid; an entry whose id ValidID
// refuses is skipped.
func decodeRegistrations(raw []byte) (regs []Registration, reason string) {
	var version struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(raw, &version) != nil {
		return nil, reasonParse
	}
	if version.Version != registrationsVersion {
		return nil, reasonVersion
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var body fileBody
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, reasonParse
	}
	seen := map[string]bool{}
	regs = make([]Registration, 0, len(body.Sessions))
	for _, e := range body.Sessions {
		if e.ID == "" || e.Socket == "" || e.PID <= 0 || seen[e.ID] {
			return nil, reasonParse
		}
		seen[e.ID] = true
		// An earlier release kept any id; the session's next hook
		// registers it again, if its id is one.
		if !ValidID(e.ID) {
			continue
		}
		regs = append(regs, e.registration())
	}
	return regs, ""
}

// removeTemporaries removes what an interrupted write of the file at path
// left beside it.
func removeTemporaries(path string) {
	left, err := filepath.Glob(filepath.Join(filepath.Dir(path), temporaryPattern(path)))
	if err != nil {
		return
	}
	for _, p := range left {
		_ = os.Remove(p) //nolint:errcheck // what cannot be removed now is tried at the next start
	}
}

// temporaryPattern is the name pattern of the file a write of path goes
// through, for os.CreateTemp and filepath.Glob.
func temporaryPattern(path string) string { return "." + filepath.Base(path) + ".tmp-*" }

// writeRegistrations writes regs to the file at path: into a new file of
// mode 0600 in path's directory, which must be the user's own that no one
// else may enter, renamed over path, so path is never half written and a
// symlink at path is replaced, never followed.
func writeRegistrations(path string, regs []Registration) error {
	dir := filepath.Dir(path)
	if err := privateDir(dir); err != nil {
		return err
	}
	body := fileBody{Version: registrationsVersion, Sessions: make([]fileEntry, len(regs))}
	for i, r := range regs {
		body.Sessions[i] = fileEntry(r)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return errors.New("encoding the session registrations failed")
	}
	tmp, err := os.CreateTemp(dir, temporaryPattern(path))
	if err != nil {
		return fmt.Errorf("creating a file in %s: %w", dir, err)
	}
	err = fill(tmp, raw)
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name()) //nolint:errcheck // already failing; removed at the next start if not now
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return nil
}

// fill writes raw to f, of mode 0600, syncs it and closes it; f is closed
// whatever fails.
func fill(f *os.File, raw []byte) error {
	err := f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// privateDir checks that dir, not followed if it is a symlink, is a
// directory of the user's own that no one else may enter.
func privateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("checking %s: %w", dir, err)
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || !ownedByUser(fi) {
		return fmt.Errorf("checking %s: %w", dir, errNotPrivate)
	}
	return nil
}

func ownedByUser(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// Unconfirmed counts the registrations restored from the file that no
// listing has confirmed yet.
func (d *Directory) Unconfirmed() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.restored)
}

// Confirm settles every restored registration against live, a listing read
// after the directory was opened. One whose session live lists with its
// pid, and whose socket's name gives that pid and whose socket path, not
// followed if it is a symlink, is a socket of the user's own, and whose pid
// and socket no registration under another id holds, becomes a
// registration; every other one is dropped, from memory and from the file.
// It returns the ids it confirmed, sorted, and how many it dropped. Only a
// listing that was read may be given: one that could not be read confirms
// nothing and drops nothing.
//
// The checks hold only when they are made. A frame is written later to the
// socket's path, so this assumes, as the session's own messaging does, that
// no one but the user can replace what is at that path.
func (d *Directory) Confirm(live []Live) (confirmed []string, dropped int) {
	d.mu.Lock()
	for _, id := range slices.Sorted(maps.Keys(d.restored)) {
		r := d.restored[id]
		delete(d.restored, id)
		if listedWith(live, id, r.PID) && ownSocket(r.Socket, r.PID) && !d.heldByAnother(r) {
			d.byID[id] = r
			confirmed = append(confirmed, id)
		} else {
			dropped++
		}
	}
	d.mu.Unlock()
	if dropped > 0 {
		d.save()
	}
	return confirmed, dropped
}

// heldByAnother reports whether r's pid or socket belongs to a registration
// under another id: one a hook made since the listing was read, after a
// clear, say, which the listing cannot know of. d.mu must be held.
func (d *Directory) heldByAnother(r Registration) bool {
	for id, o := range d.byID {
		if id != r.ID && (o.PID == r.PID || o.Socket == r.Socket) {
			return true
		}
	}
	return false
}

// listedWith reports whether live lists session id with pid.
func listedWith(live []Live, id string, pid int) bool {
	return slices.ContainsFunc(live, func(l Live) bool { return l.SessionID == id && l.PID == pid })
}

// ownSocket reports whether path's name gives pid and path is a socket of
// the user's own.
func ownSocket(path string, pid int) bool {
	named, err := PIDFromSocket(path)
	if err != nil || named != pid {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().Type() == fs.ModeSocket && ownedByUser(fi)
}

// save writes the registrations to the directory's file when what the file
// would hold, their times left out, differs from what it holds, and counts
// for Gone the confirmed ones it leaves out that have a socket path. A
// failed write is logged and left for the next change: the file still holds
// what it held.
func (d *Directory) save() {
	f := d.file
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d.mu.Lock()
	all := d.all()
	confirmed := maps.Clone(d.byID)
	d.mu.Unlock()
	// Checked outside d.mu, so a lookup never waits on the file system.
	regs := make([]Registration, 0, len(all))
	gone := 0
	for _, r := range all {
		switch _, ok := confirmed[r.ID]; {
		case ownSocket(r.Socket, r.PID):
			regs = append(regs, r)
		case ok && r.Socket != "":
			gone++
		}
	}
	d.mu.Lock()
	d.gone = gone
	d.mu.Unlock()
	if slices.EqualFunc(regs, f.last, sameButTime) {
		return
	}
	if err := writeRegistrations(f.path, regs); err != nil {
		f.log.Warn("writing the session registrations failed; tried again at the next change", slog.Any("error", err))
		return
	}
	f.last = regs
}

// all is every registration, confirmed or not, by id. d.mu must be held.
func (d *Directory) all() []Registration {
	out := make([]Registration, 0, len(d.byID)+len(d.restored))
	for _, m := range []map[string]Registration{d.byID, d.restored} {
		out = slices.AppendSeq(out, maps.Values(m))
	}
	slices.SortFunc(out, func(a, b Registration) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func sameButTime(a, b Registration) bool {
	a.RegisteredAt, b.RegisteredAt = time.Time{}, time.Time{}
	return a == b
}
