// Package registry persists which sessions each thread is bound to, what
// each session was last told about each thread, and the facts waiting to be
// told. It keeps two state files in one directory, YAML a person can read
// and, while no store holds the directory, edit: bindings.yaml holds the
// bindings and opt-outs and is kept with a backup of its previous version;
// state.yaml holds delivered state and pending facts, which can be rebuilt,
// so a missing state.yaml opens as empty. A state file that is present and
// does not load is never replaced or emptied: Open fails, naming it. Beside
// them it keeps events.yaml, a cache with rules of its own (events.go). A
// directory an earlier release left in JSON is converted at Open. One
// process at a time holds the directory, through a lock on its lock file.
package registry

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

const lockFile = "lock"

// Errors a caller can match with errors.Is.
var (
	ErrInvalid      = errors.New("invalid argument")
	ErrOwned        = errors.New("thread already has an owner")
	ErrNotOwner     = errors.New("session is not the thread's owner")
	ErrNotBound     = errors.New("session is not bound to the thread")
	ErrSessionInUse = errors.New("session already has records")
	ErrOptedOut     = errors.New("thread has an opt-out")
	ErrNewerFormat  = errors.New("file written by a newer version")
	// ErrUnloadable marks a bindings.yaml or state.yaml that is present and
	// does not load.
	ErrUnloadable = errors.New("does not load")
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
// method says otherwise. Delivered state and pending facts are set in
// memory and written to state.yaml by Flush and Close, and by the bindings
// changes that write the state with them.
type Store struct {
	dir  string
	lock *os.File // holds the directory; nil once closed

	// writeMu orders the writes of state.yaml, so that a flush cannot put
	// an older state in place after a newer one. It is taken before mu.
	writeMu sync.Mutex

	mu       sync.Mutex
	bindings bindingsDoc
	// savedBindings is bindings.yaml as last read or written, the content
	// the next write keeps as the backup. It is never re-read from disk, so
	// a bindings.yaml changed since cannot replace a good backup.
	savedBindings []byte
	// The records and facts in delivered and pending are replaced, never
	// changed in place, so a flush can encode them after releasing mu.
	delivered map[deliveredKey]differ.Delivered
	pending   map[string][]differ.Fact
	// gen counts the changes to delivered and pending, and to what the
	// daemon learned that the next flush writes, and savedGen is the change
	// state.yaml holds; they differ while a change is unsaved.
	gen, savedGen uint64

	// What the daemon learned (learned.go). The maps are replaced, never
	// changed in place, except inflight and restored, which only Open,
	// SetInFlight and the changes that drop them touch.
	memory map[memoryKey]ThreadMemory
	policy PolicyMemory
	holds  map[string]time.Time
	// inflight are the digests in flight to write; restored those Open
	// read, until TakeInFlight.
	inflight, restored map[string][]OpenDigest
	// lazy counts the changes to what the daemon learned that wait for the
	// next write, and savedLazy the one state.yaml holds.
	lazy, savedLazy uint64
	// savedPushes are the policy's pushes as state.yaml holds them.
	savedPushes map[Push]time.Time

	// events are what Open read of events.yaml, until TakeEventMemory;
	// eventsMu orders the writes of that file (events.go).
	events   map[string][]forge.Remembered
	eventsMu sync.Mutex
}

// Recovery is what Open had to repair or convert. A first run, with no
// files yet, is not a recovery.
type Recovery struct {
	// BindingsRestored is set when the bindings file was missing, or a JSON
	// one corrupt, and the bindings were read from its backup.
	BindingsRestored bool
	// StateReset is set when the state file was missing although bindings
	// had been saved, or a JSON one corrupt, so delivered state and pending
	// facts start empty and every binding must be baselined.
	StateReset bool
	// Migrated is set when the directory held the JSON files of an earlier
	// release, which were converted to YAML and moved aside.
	Migrated bool
	// SetAside is set when JSON files beside the YAML ones were moved aside
	// unread.
	SetAside bool
	// Events says what Open did with an events.yaml it did not use; zero
	// when it was used or there was none.
	Events EventsFile
	// DroppedBindings counts the bindings left out because their session's
	// id is not a session id (session.ValidID), which an earlier release
	// took as given; no session can ever hold such a binding.
	DroppedBindings int
}

// Open opens the registry in dir, creating the directory if it does not
// exist and removing temporary files a failed write left behind. It takes
// an exclusive lock on the directory's lock file, held until Close, and
// fails with ErrInUse while another store, in this process or another,
// holds it. A bindings.yaml that is missing is restored from its backup. A
// state file that is present and does not load fails Open with an error
// wrapping ErrUnloadable, and one written by a newer version with
// ErrNewerFormat; nothing is written then. A file of an earlier version is
// read by that version's rules and keys, and written at the current version
// at its next write. Delivered records left without a
// binding are dropped. An events.yaml that does not load fails nothing: it
// is not used, it is removed or left as Recovery.Events says, and Open goes
// on.
//
// A directory holding the JSON files of an earlier release and no YAML
// bindings is converted: the JSON files are read as that release read them,
// written as YAML, and moved aside with the suffix .migrated, numbered when
// that name is taken. JSON files beside YAML bindings are moved aside
// unread.
func Open(dir string) (*Store, Recovery, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, Recovery{}, fmt.Errorf("creating registry directory: %w", err)
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, Recovery{}, err
	}
	s := &Store{dir: dir, lock: lock}
	s.newLearned()
	rec, err := s.load()
	if err != nil {
		return nil, Recovery{}, errors.Join(err, s.Close())
	}
	return s, rec, nil
}

// Close flushes the store, as Flush does, writing too the changes to what
// the daemon learned that wait for a write, and releases the directory for
// another store to open, even when the flush fails. The store must not be
// written after it is closed. Closing a closed store does nothing.
func (s *Store) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	flushErr := s.flush(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	if err != nil {
		return errors.Join(flushErr, fmt.Errorf("releasing registry directory %s: %w", s.dir, err))
	}
	return flushErr
}

// Flush writes state.yaml when delivered state or pending facts have
// changed since it was last written, and does nothing otherwise or once the
// store is closed. The store's lock is held only while the state is copied,
// not while it is written, and a change made meanwhile is left for the next
// flush. A write that fails leaves the changes unsaved, for the next flush
// to write; one whose error wraps ErrNotDurable has taken effect. It never
// writes events.yaml, which has its own write, WriteEventMemory.
func (s *Store) Flush() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.flush(false)
}

// Changes counts the changes made to delivered state and pending facts,
// and to what the daemon learned that the next flush writes, whether or not
// they are saved: equal counts read at two moments mean nothing changed
// between them.
func (s *Store) Changes() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

// flush is Flush with s.writeMu held; with all set, changes waiting for
// the next write are written too.
func (s *Store) flush(all bool) error {
	s.mu.Lock()
	if s.lock == nil || s.gen == s.savedGen && (!all || s.lazy == s.savedLazy) {
		s.mu.Unlock()
		return nil
	}
	doc, u := s.snapshotState(s.delivered, s.pending)
	gen, lazy, pushes := s.gen, s.lazy, s.policy.Pushes
	s.mu.Unlock()
	u.sign(&doc)
	written, err := s.writeState(doc)
	if written {
		s.mu.Lock()
		s.savedGen, s.savedLazy, s.savedPushes = gen, lazy, pushes
		s.mu.Unlock()
	}
	return err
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
	if err := lockPatiently(f); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("registry directory %s: %w", dir, ErrInUse), closeErr)
		}
		return nil, errors.Join(fmt.Errorf("locking registry directory %s: %w", dir, err), closeErr)
	}
	return f, nil
}

// How long, and how often, lockPatiently tries a lock someone holds.
const (
	lockPatience = 100 * time.Millisecond
	lockRetry    = 5 * time.Millisecond
)

// lockPatiently takes the exclusive lock on f without blocking, trying again
// for lockPatience while it is held, so the instant InUse holds its shared
// lock cannot refuse a store; a store holding it stays as long as it runs.
func lockPatiently(f *os.File) error {
	deadline := time.Now().Add(lockPatience)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(lockRetry)
	}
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
		for _, base := range []string{
			yamlFormat.bindings, yamlFormat.backup, yamlFormat.state, jsonFormat.bindings, jsonFormat.backup, jsonFormat.state,
			eventsFile,
		} {
			if strings.HasPrefix(name, base+tempInfix) {
				if err := root.Remove(name); err != nil {
					return fmt.Errorf("removing temporary file: %w", err)
				}
			}
		}
	}
	return nil
}

// saveBindings writes doc, keeping the previous version as the backup. It
// reports whether doc reached bindings.yaml; if so, doc is now the store's
// bindings, even when an error is also returned.
func (s *Store) saveBindings(doc bindingsDoc) (bool, error) {
	raw, err := yamlFormat.encodeBindings(doc)
	if err != nil {
		return false, fmt.Errorf("encoding bindings: %w", err)
	}
	written := false
	err = s.inRoot(func(root *os.Root) error {
		var errs []error
		if s.savedBindings != nil {
			if werr := writeAtomic(root, yamlFormat.backup, s.savedBindings); werr != nil {
				if !errors.Is(werr, ErrNotDurable) {
					return fmt.Errorf("writing bindings backup: %w", werr)
				}
				errs = append(errs, fmt.Errorf("writing bindings backup: %w", werr))
			}
		}
		werr := writeAtomic(root, yamlFormat.bindings, raw)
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

// saveState writes delivered and pending, which hold every change the
// store has not saved. It reports whether they reached state.yaml; if so,
// they are now the store's state and nothing is unsaved, even when an
// error is also returned. Once Open has returned, s.writeMu and s.mu must
// be held.
func (s *Store) saveState(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) (bool, error) {
	written, err := s.writeState(s.encodeState(delivered, pending))
	if written {
		s.delivered, s.pending = delivered, pending
		s.gen++
		s.savedGen, s.savedLazy, s.savedPushes = s.gen, s.lazy, s.policy.Pushes
	}
	return written, err
}

// writeState writes doc to state.yaml and reports whether it reached the
// file, even when an error is also returned.
func (s *Store) writeState(doc storedState) (bool, error) {
	raw, err := yamlFormat.encodeState(doc)
	if err != nil {
		return false, fmt.Errorf("encoding state: %w", err)
	}
	written := false
	err = s.inRoot(func(root *os.Root) error {
		werr := writeAtomic(root, yamlFormat.state, raw)
		written = werr == nil || errors.Is(werr, ErrNotDurable)
		if werr != nil {
			return fmt.Errorf("writing state: %w", werr)
		}
		return nil
	})
	return written, err
}

// followBindings makes delivered and pending the store's state after a
// bindings change has been written, and saves them. The state is kept even
// when the save fails, unsaved for the next flush: the bindings it follows
// are already on disk, and Open drops a delivered record left without a
// binding.
func (s *Store) followBindings(delivered map[deliveredKey]differ.Delivered, pending map[string][]differ.Fact) error {
	written, err := s.saveState(delivered, pending)
	if !written {
		s.delivered, s.pending = delivered, pending
		s.gen++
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
	if err = rename(root, tmp, name); err != nil {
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

// rename puts a written temporary file in place. Tests replace it to
// simulate a write that fails.
var rename = func(root *os.Root, from, to string) error { return root.Rename(from, to) }

// syncDir makes a rename in root durable. Tests replace it to simulate a
// failed directory sync.
var syncDir = func(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
