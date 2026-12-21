package registry

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// events.yaml holds what the hosts' clients remember of their bound threads
// (forge.Memory), apart from state.yaml and outside its rules: it is a
// cache, which a restart may lose at the cost of reads. So it has its own
// write, which no flush makes, and a file that does not load is removed
// rather than refused; no release that does not know it reads it.
const (
	eventsFile    = "events.yaml"
	eventsVersion = 1
	eventsHeader  = "claude-notify: the state, labels and events the daemon last read of each bound thread, " +
		"kept so that a restart need not read the events again. A cache: do not edit it; " +
		"deleting it is safe and costs only reads."
	// maxEventsBytes bounds what is read of the file, a longer one not
	// used: about three times the file of 1,000 merge requests each with
	// as many events and labels as GitLab's client keeps (19 MB).
	maxEventsBytes = 64 << 20
)

// The most one entry holds, as GitLab's client fills one: the newest 100
// events of each of its two kinds, the 1,000 labels it reads (10 pages of
// 100), and texts of at most 255 characters, GitLab's limit on a username
// and on a label's title, and the most any declaration's MaxLogin allows.
// An entry beyond them is no client's, and is neither written nor used.
const (
	maxRememberedEvents = 200
	maxRememberedLabels = 1000
	maxRememberedText   = 255
)

// EventsFile is what Open did with an events.yaml it did not use.
type EventsFile int

const (
	// EventsRemoved is a file that did not load, and was removed.
	EventsRemoved EventsFile = iota + 1
	// EventsLeft is a file that is not a regular file of the user's own,
	// or could not be read or removed, and was left where it is.
	EventsLeft
)

// eventWords are the event kinds as the file writes them.
var eventWords = map[forge.EventKind]string{
	forge.Labeled: "labeled", forge.Unlabeled: "unlabeled", forge.Closed: "closed", forge.Merged: "merged",
	forge.Reopened: "reopened", forge.ReadyForReview: "ready_for_review", forge.ConvertedToDraft: "converted_to_draft",
	forge.ForcePushed: "force_pushed", forge.Committed: "committed",
}

type storedEvents struct {
	Version int                `json:"version"`
	Threads []storedRemembered `json:"threads,omitzero"`
}

type storedRemembered struct {
	Host      string        `json:"host"`
	NodeID    string        `json:"node_id"`
	UpdatedAt time.Time     `json:"updated_at,omitzero"`
	State     string        `json:"state,omitzero"`
	Labels    []string      `json:"labels,omitzero"`
	Events    []storedEvent `json:"events,omitzero"`
}

type storedEvent struct {
	Kind  string `json:"kind"`
	Login string `json:"login,omitzero"`
	Name  string `json:"name,omitzero"`
	After string `json:"after,omitzero"`
}

// WriteEventMemory writes events.yaml whole from byHost, each host's
// entries by its name, leaving out an entry the file could not hold or no
// client could have made (fits). It is the cache's own write: Flush and
// Close never make it. A write that took effect but was not synced counts
// as made, since a crash that loses it costs only reads. Its error names
// only the files and directory this package chose.
func (s *Store) WriteEventMemory(byHost map[string][]forge.Remembered) error {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.mu.Lock()
	closed := s.lock == nil
	s.mu.Unlock()
	if closed {
		return errors.New("writing the event memory: the store is closed")
	}
	raw, err := encodeYAML(eventsHeader, storeEvents(byHost))
	if err != nil {
		return fmt.Errorf("encoding the event memory: %w", err)
	}
	if err := s.inRoot(func(root *os.Root) error { return writeAtomic(root, eventsFile, raw) }); err != nil &&
		!errors.Is(err, ErrNotDurable) {
		return fmt.Errorf("writing %s: %w", eventsFile, err)
	}
	return nil
}

// TakeEventMemory returns, once, what Open read of events.yaml: by host in
// lower case, the entries of nodes still bound. The store keeps no copy.
func (s *Store) TakeEventMemory() map[string][]forge.Remembered {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.events
	s.events = nil
	return out
}

// Dir is the directory the store holds.
func (s *Store) Dir() string { return s.dir }

// fits reports whether events.yaml can hold e and a client could have made
// it: a node id, a time the file can write, at most the events and labels
// an entry holds, each event of a kind the file has a word for, and no text
// longer than maxRememberedText.
func fits(e *forge.Remembered) bool {
	if e.NodeID == "" || encodable(normalTime(e.UpdatedAt)) != nil ||
		len(e.Events) > maxRememberedEvents || len(e.Labels) > maxRememberedLabels {
		return false
	}
	texts := append([]string{e.NodeID, e.State}, e.Labels...)
	for _, ev := range e.Events {
		if _, ok := eventWords[ev.Kind]; !ok {
			return false
		}
		texts = append(texts, ev.Actor.Login, ev.Name, ev.After)
	}
	return !slices.ContainsFunc(texts, func(t string) bool { return utf8.RuneCountInString(t) > maxRememberedText })
}

// storeEvents is byHost as the file holds it: hosts in lower case, each
// event its kind, its actor's login, its name and its after, and only the
// entries that fit.
func storeEvents(byHost map[string][]forge.Remembered) storedEvents {
	doc := storedEvents{Version: eventsVersion}
	for host, entries := range byHost {
		for i := range entries {
			e := &entries[i]
			if !fits(e) {
				continue
			}
			st := storedRemembered{
				Host: strings.ToLower(host), NodeID: e.NodeID, UpdatedAt: normalTime(e.UpdatedAt), State: e.State,
			}
			if len(e.Labels) > 0 {
				st.Labels = e.Labels
			}
			for _, ev := range e.Events {
				st.Events = append(st.Events, storedEvent{Kind: eventWords[ev.Kind], Login: ev.Actor.Login, Name: ev.Name, After: ev.After})
			}
			doc.Threads = append(doc.Threads, st)
		}
	}
	slices.SortFunc(doc.Threads, func(a, b storedRemembered) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.NodeID, b.NodeID))
	})
	return doc
}

// loadEvents reads events.yaml into s: the entries of nodes still bound that
// fit. A file that does not load is not used and is removed; one that is
// not a regular file of the user's own, or that cannot be read or removed,
// is not used and is left where it is. rec says which.
func (s *Store) loadEvents(root *os.Root, rec *Recovery) {
	raw, err := readEvents(root)
	var doc storedEvents
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case errors.Is(err, errTooLarge):
	case err != nil:
		rec.Events = EventsLeft
		return
	default:
		doc, err = decodeEvents(raw)
	}
	if err != nil {
		rec.Events = EventsRemoved
		if rmErr := root.Remove(eventsFile); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			rec.Events = EventsLeft
		}
		return
	}
	bound := map[memoryKey]bool{}
	for i := range s.bindings.Bindings {
		bound[nodeOf(&s.bindings.Bindings[i])] = true
	}
	for _, st := range doc.Threads {
		if !bound[memoryKey{st.Host, st.NodeID}] {
			continue
		}
		e := forge.Remembered{NodeID: st.NodeID, UpdatedAt: normalTime(st.UpdatedAt), State: st.State, Labels: st.Labels}
		for _, ev := range st.Events {
			kind, _ := eventKind(ev.Kind)
			e.Events = append(e.Events, forge.Event{Kind: kind, Actor: forge.Actor{Login: ev.Login}, Name: ev.Name, After: ev.After})
		}
		if fits(&e) {
			s.events = setIn(s.events, st.Host, append(s.events[st.Host], e))
		}
	}
}

var (
	errNotUsable = errors.New("not a regular file of the user's own")
	errTooLarge  = errors.New("larger than the read cap")
)

// readEvents reads events.yaml, when it is a regular file of the user's own
// of at most maxEventsBytes; a symlink is not followed. A longer one is
// errTooLarge.
func readEvents(root *os.Root) ([]byte, error) {
	fi, err := root.Lstat(eventsFile)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !ownedByUser(fi) {
		return nil, errNotUsable
	}
	// O_NONBLOCK keeps a FIFO put in its place since the Lstat from holding
	// the open, and SameFile refuses whatever is there now.
	f, err := root.OpenFile(eventsFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read only
	opened, err := f.Stat()
	if err != nil || !os.SameFile(fi, opened) {
		return nil, errNotUsable
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEventsBytes+1))
	switch {
	case err != nil:
		return nil, err
	case len(raw) > maxEventsBytes:
		return nil, errTooLarge
	}
	return raw, nil
}

func ownedByUser(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// decodeEvents reads raw strictly: version eventsVersion, the stored types'
// keys each at most once, every entry with a host and a node id, given
// once, and every event of a known kind.
func decodeEvents(raw []byte) (storedEvents, error) {
	top, err := parseYAML(eventsFile, raw, eventsVersion)
	if err != nil {
		return storedEvents{}, err
	}
	var doc storedEvents
	if err := fromNode(top, reflect.ValueOf(&doc).Elem(), currentKeys); err != nil {
		return storedEvents{}, err
	}
	if doc.Version != eventsVersion {
		return storedEvents{}, &loadError{reason: "format version missing or unknown"}
	}
	seen := map[memoryKey]bool{}
	for _, st := range doc.Threads {
		k := memoryKey{st.Host, st.NodeID}
		if st.Host == "" || st.NodeID == "" || seen[k] {
			return storedEvents{}, &loadError{reason: "an entry with no host or node id, or given twice"}
		}
		seen[k] = true
		for _, ev := range st.Events {
			if _, ok := eventKind(ev.Kind); !ok {
				return storedEvents{}, &loadError{reason: "an event of an unknown kind"}
			}
		}
	}
	return doc, nil
}

func eventKind(word string) (forge.EventKind, bool) {
	for k, w := range eventWords {
		if w == word {
			return k, true
		}
	}
	return 0, false
}
