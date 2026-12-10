// Package registry persists which sessions each thread is bound to, what
// each session was last told about each thread, and the facts waiting to be
// told. It keeps two files in one directory: bindings.json holds the
// bindings and opt-outs and is kept with a backup of its previous version;
// state.json holds delivered state and pending facts, which can be rebuilt,
// so a missing or corrupt state.json opens as empty. One process at a time
// holds the directory, through a lock on its lock file.
package registry

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"syscall"

	"github.com/jhoblitt/claude-notify/internal/differ"
)

const (
	bindingsFile = "bindings.json"
	backupFile   = "bindings.json.bak"
	stateFile    = "state.json"
	lockFile     = "lock"
)

// Errors a caller can match with errors.Is.
var (
	ErrInvalid      = errors.New("invalid argument")
	ErrOwned        = errors.New("thread already has an owner")
	ErrNotOwner     = errors.New("session is not the thread's owner")
	ErrNotBound     = errors.New("session is not bound to the thread")
	ErrSessionInUse = errors.New("session already has records")
	ErrOptedOut     = errors.New("thread has an opt-out")
	ErrNewerFormat  = errors.New("file written by a newer version")
	// ErrInUse reports a directory another open store holds.
	ErrInUse = errors.New("in use by another claude-notify daemon")
	// ErrNotDurable marks a write whose new content is in place and in use
	// but whose directory could not be synced, so a crash may still lose
	// it.
	ErrNotDurable = errors.New("written but not synced")
)

// Store is the registry held in one directory. It is safe for use from
// several goroutines. A write that fails leaves the store as it was, except
// one whose error wraps ErrNotDurable, which has taken effect, and where a
// method says otherwise.
type Store struct {
	dir  string
	lock *os.File // holds the directory; nil once closed

	mu       sync.Mutex
	bindings bindingsDoc
	// savedBindings is bindings.json as last read or written, the content
	// the next write keeps as the backup. It is never re-read from disk, so
	// a corrupt bindings.json cannot replace a good backup.
	savedBindings []byte
	delivered     map[deliveredKey]differ.Delivered
	pending       map[string][]differ.Fact
}

// Recovery is what Open had to repair. A first run, with no files yet, is
// not a recovery.
type Recovery struct {
	// BindingsRestored is set when bindings.json was missing or corrupt and
	// the bindings were read from its backup.
	BindingsRestored bool
	// StateReset is set when state.json was corrupt, or missing although
	// bindings had been saved, so delivered state and pending facts start
	// empty and every binding must be baselined.
	StateReset bool
}

// Open opens the registry in dir, creating the directory if it does not
// exist and removing temporary files a failed write left behind. It takes
// an exclusive lock on the directory's lock file, held until Close, and
// fails with ErrInUse while another store, in this process or another,
// holds it. A bindings.json that is missing or corrupt is restored from its
// backup; any other error reading it, or a file written by a newer
// version, fails Open. Delivered records left without a binding are
// dropped.
func Open(dir string) (*Store, Recovery, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, Recovery{}, fmt.Errorf("creating registry directory: %w", err)
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, Recovery{}, err
	}
	s := &Store{dir: dir, lock: lock}
	rec, err := s.load()
	if err != nil {
		return nil, Recovery{}, errors.Join(err, s.Close())
	}
	return s, rec, nil
}

// load reads the directory's files into s and repairs what it can.
func (s *Store) load() (Recovery, error) {
	var (
		rec        Recovery
		writeState bool
	)
	err := s.inRoot(func(root *os.Root) error {
		if err := removeTemps(root); err != nil {
			return err
		}
		existed, err := s.loadBindings(root, &rec)
		if err != nil {
			return err
		}
		writeState, err = s.loadState(root, existed, &rec)
		if errors.Is(err, errCorrupt) {
			rec.StateReset, writeState = true, true
			return nil
		}
		return err
	})
	if err != nil {
		return Recovery{}, err
	}
	if writeState {
		// Once bindings are saved, a missing state.json means it was lost.
		if written, err := s.saveState(s.delivered, s.pending); !written {
			return Recovery{}, err
		}
	}
	return rec, nil
}

// Close releases the directory for another store to open. The store must
// not be written after it is closed. Closing a closed store does nothing.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	if err != nil {
		return fmt.Errorf("releasing registry directory %s: %w", s.dir, err)
	}
	return nil
}

// lockDir takes the exclusive lock on dir's lock file. The lock lives as
// long as the returned file stays open, and the kernel drops it when the
// process dies, so a crashed daemon never blocks its successor.
func lockDir(dir string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening registry directory: %w", err)
	}
	f, err := root.OpenFile(lockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err = errors.Join(err, root.Close()); err != nil {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
		return nil, fmt.Errorf("opening registry lock in %s: %w", dir, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("registry directory %s: %w", dir, ErrInUse), closeErr)
		}
		return nil, errors.Join(fmt.Errorf("locking registry directory %s: %w", dir, err), closeErr)
	}
	return f, nil
}

// inRoot runs fn on the registry directory, so no file is reached outside it.
func (s *Store) inRoot(fn func(*os.Root) error) error {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return fmt.Errorf("opening registry directory: %w", err)
	}
	return errors.Join(fn(root), root.Close())
}

func removeTemps(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("listing registry directory: %w", err)
	}
	names, err := d.Readdirnames(-1)
	if err = errors.Join(err, d.Close()); err != nil {
		return fmt.Errorf("listing registry directory: %w", err)
	}
	for _, name := range names {
		for _, base := range []string{bindingsFile, backupFile, stateFile} {
			if strings.HasPrefix(name, base+tempInfix) {
				if err := root.Remove(name); err != nil {
					return fmt.Errorf("removing temporary file: %w", err)
				}
			}
		}
	}
	return nil
}

// loadBindings reads bindings.json, or its backup when it is missing or
// corrupt, and reports whether either existed.
func (s *Store) loadBindings(root *os.Root, rec *Recovery) (bool, error) {
	raw, doc, err := readBindings(root, bindingsFile)
	if err == nil {
		s.bindings, s.savedBindings = doc, raw
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return false, fmt.Errorf("reading bindings: %w", err)
	}
	rawBak, docBak, errBak := readBindings(root, backupFile)
	if errBak == nil {
		s.bindings, s.savedBindings = docBak, rawBak
		rec.BindingsRestored = true
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) && errors.Is(errBak, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("reading bindings: %w", errors.Join(err, errBak))
}

func readBindings(root *os.Root, name string) ([]byte, bindingsDoc, error) {
	raw, err := root.ReadFile(name)
	if err != nil {
		return nil, bindingsDoc{}, err
	}
	var stored storedBindings
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, bindingsDoc{}, fmt.Errorf("decoding %s: %w: %w", name, errCorrupt, err)
	}
	if err := checkVersion(stored.Version); err != nil {
		return nil, bindingsDoc{}, fmt.Errorf("reading %s: %w", name, err)
	}
	doc := stored.doc()
	if err := doc.validate(); err != nil {
		return nil, bindingsDoc{}, fmt.Errorf("checking %s: %w: %w", name, errCorrupt, err)
	}
	return raw, doc, nil
}

// loadState reads state.json, starting empty when it is missing, and
// reports whether an empty state.json must be written. A corrupt file is
// an error wrapping errCorrupt, which Open recovers from; any other error
// fails Open, so a file this build cannot read is never overwritten.
func (s *Store) loadState(root *os.Root, bindingsExisted bool, rec *Recovery) (bool, error) {
	s.delivered = map[deliveredKey]differ.Delivered{}
	s.pending = map[string][]differ.Fact{}
	raw, err := root.ReadFile(stateFile)
	if errors.Is(err, fs.ErrNotExist) {
		rec.StateReset = bindingsExisted
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading state: %w", err)
	}
	var stored storedState
	if err := json.Unmarshal(raw, &stored); err != nil {
		return false, fmt.Errorf("decoding state: %w: %w", errCorrupt, err)
	}
	if err := checkVersion(stored.Version); err != nil {
		return false, fmt.Errorf("reading state: %w", err)
	}
	for i := range stored.Delivered {
		r := &stored.Delivered[i]
		t := r.Thread.ref()
		if s.bindings.find(r.Session, t) >= 0 {
			s.delivered[deliveredKey{r.Session, t}] = r.Delivered.delivered()
		}
	}
	for session, facts := range stored.Pending {
		if len(facts) > 0 {
			s.pending[session] = loadFacts(facts)
		}
	}
	return false, nil
}

// saveBindings writes doc, keeping the previous version as the backup. It
// reports whether doc reached bindings.json; if so, doc is now the store's
// bindings, even when an error is also returned.
func (s *Store) saveBindings(doc bindingsDoc) (bool, error) {
	raw, err := json.MarshalIndent(encodeBindings(doc), "", "  ")
	if err != nil {
		return false, fmt.Errorf("encoding bindings: %w", err)
	}
	written := false
	err = s.inRoot(func(root *os.Root) error {
		var errs []error
		if s.savedBindings != nil {
			if werr := writeAtomic(root, backupFile, s.savedBindings); werr != nil {
				if !errors.Is(werr, ErrNotDurable) {
					return fmt.Errorf("writing bindings backup: %w", werr)
				}
				errs = append(errs, fmt.Errorf("writing bindings backup: %w", werr))
			}
		}
		werr := writeAtomic(root, bindingsFile, raw)
		written = werr == nil || errors.Is(werr, ErrNotDurable)
		if werr == nil {
			// The main write's directory sync made the backup durable too.
			return nil
		}
		return errors.Join(append(errs, fmt.Errorf("writing bindings: %w", werr))...)
	})
	if written {
		s.bindings, s.savedBindings = doc, raw
	}
	return written, err
}

// saveState writes delivered and pending. It reports whether they reached
// state.json; if so, they are now the store's state, even when an error is
// also returned.
func (s *Store) saveState(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) (bool, error) {
	raw, err := json.MarshalIndent(encodeState(delivered, pending), "", "  ")
	if err != nil {
		return false, fmt.Errorf("encoding state: %w", err)
	}
	written := false
	err = s.inRoot(func(root *os.Root) error {
		werr := writeAtomic(root, stateFile, raw)
		written = werr == nil || errors.Is(werr, ErrNotDurable)
		if werr != nil {
			return fmt.Errorf("writing state: %w", werr)
		}
		return nil
	})
	if written {
		s.delivered, s.pending = delivered, pending
	}
	return written, err
}

// followBindings makes delivered and pending the store's state after a
// bindings change has been written, and saves them. The state is kept even
// when the save fails: the bindings it follows are already on disk, the
// next state write catches up, and Open drops a delivered record left
// without a binding.
func (s *Store) followBindings(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) error {
	written, err := s.saveState(delivered, pending)
	if !written {
		s.delivered, s.pending = delivered, pending
		return fmt.Errorf("bindings saved: %w", err)
	}
	return err
}

const tempInfix = ".tmp-"

// writeAtomic replaces name with data through a temporary file in the same
// directory, so a reader sees the old content or the new, never a mix. An
// error wrapping ErrNotDurable means the new content is in place.
func writeAtomic(root *os.Root, name string, data []byte) error {
	tmp := name + tempInfix + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err = writeSynced(f, data); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	if err = root.Rename(tmp, name); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	if err = syncDir(root); err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return nil
}

func writeSynced(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// syncDir makes a rename in root durable. Tests replace it to simulate a
// failed directory sync.
var syncDir = func(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
