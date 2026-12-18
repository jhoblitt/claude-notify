package registry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jhoblitt/claude-notify/internal/differ"
)

// load reads the directory's files into s. A directory an earlier release
// left in JSON is converted to YAML first; JSON files beside YAML ones are
// moved aside unread once the YAML files have loaded. Either way a binding
// under an id that is not a session id is left out and counted.
func (s *Store) load() (Recovery, error) {
	var (
		rec                  Recovery
		writeState, inFlight bool
	)
	err := s.inRoot(func(root *os.Root) error {
		if err := removeTemps(root); err != nil {
			return err
		}
		inYAML, err := anyExists(root, yamlFormat.bindings, yamlFormat.backup)
		if err != nil {
			return err
		}
		inJSON, err := anyExists(root, jsonFormat.bindings, jsonFormat.backup, jsonFormat.state)
		if err != nil {
			return err
		}
		if inJSON && !inYAML {
			return s.migrate(root, &rec)
		}
		existed, err := s.loadBindings(root, &rec)
		if err != nil {
			return err
		}
		if writeState, inFlight, err = s.loadState(root, existed, &rec); err != nil {
			return err
		}
		s.loadEvents(root, &rec)
		if inJSON {
			moved, err := setAside(root)
			rec.SetAside = moved
			return ignoreNotDurable(err)
		}
		return nil
	})
	if err != nil {
		return Recovery{}, err
	}
	rec.DroppedBindings = s.bindings.dropped
	switch {
	case writeState:
		// Once bindings are saved, a missing state file means it was lost.
		if written, err := s.saveState(s.delivered, s.pending); !written {
			return Recovery{}, err
		}
	case inFlight:
		// The digests in flight a stop wrote come back once: a later start
		// that read them again could complete a digest given back since.
		// Unless the file is durably written without them they wait, and a
		// write that did not happen is left for the next flush.
		written, err := s.saveState(s.delivered, s.pending)
		if !written || errors.Is(err, ErrNotDurable) {
			clear(s.restored)
		}
		if !written {
			s.gen++
		}
	}
	return rec, nil
}

func anyExists(root *os.Root, names ...string) (bool, error) {
	for _, name := range names {
		_, err := root.Lstat(name)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("reading registry directory: %w", err)
		}
	}
	return false, nil
}

// loadBindings reads bindings.yaml, or its backup when it is missing, and
// reports whether either existed. A person may have edited the file, so
// one that is present and does not load fails Open rather than being
// replaced from the backup.
func (s *Store) loadBindings(root *os.Root, rec *Recovery) (bool, error) {
	raw, doc, err := readBindings(root, &yamlFormat, yamlFormat.bindings)
	if err == nil {
		s.bindings, s.savedBindings = doc, raw
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		remedy := ""
		if hasBackup, berr := anyExists(root, yamlFormat.backup); berr == nil && hasBackup {
			remedy = ", or copy " + yamlFormat.backup + " over the file"
		}
		return false, s.refusal(yamlFormat.bindings, "reading bindings", remedy, err)
	}
	raw, doc, err = readBindings(root, &yamlFormat, yamlFormat.backup)
	switch {
	case err == nil:
		s.bindings, s.savedBindings = doc, raw
		rec.BindingsRestored = true
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, s.refusal(yamlFormat.backup, "reading bindings", "", err)
}

func readBindings(root *os.Root, f *format, name string) ([]byte, bindingsDoc, error) {
	raw, err := root.ReadFile(name)
	if err != nil {
		return nil, bindingsDoc{}, err
	}
	doc, err := f.decodeBindings(name, raw)
	if err != nil {
		return nil, bindingsDoc{}, err
	}
	return raw, doc, nil
}

// loadState reads state.yaml, starting empty when it is missing, and
// reports whether an empty state.yaml must be written, and whether the file
// held digests in flight, which it must then be written without. A file
// that is present and does not load fails Open rather than opening as
// empty.
func (s *Store) loadState(root *os.Root, bindingsExisted bool, rec *Recovery) (empty, inFlight bool, err error) {
	s.delivered = map[deliveredKey]differ.Delivered{}
	s.pending = map[string][]differ.Fact{}
	raw, err := root.ReadFile(yamlFormat.state)
	if errors.Is(err, fs.ErrNotExist) {
		rec.StateReset = bindingsExisted
		return true, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("reading state: %w", err)
	}
	stored, err := yamlFormat.decodeState(yamlFormat.state, raw)
	if err != nil {
		return false, false, s.refusal(yamlFormat.state, "reading state",
			", or delete the file, after which every bound thread is read afresh and nothing already pending is delivered",
			err)
	}
	return false, s.useState(stored), nil
}

// refusal is the error for name when err stops it from loading. For a file
// that does not load it names the file's path, what is wrong and where, and
// what to do: fix it, or what remedy says; any other error is wrapped in
// op.
func (s *Store) refusal(name, op, remedy string, err error) error {
	le, ok := errors.AsType[*loadError](err)
	if !ok {
		return fmt.Errorf("%s: %w", op, err)
	}
	fix := "fix the file"
	if le.line > 0 {
		fix = "fix that line"
	}
	return fmt.Errorf("%s %w: %w; %s%s", filepath.Join(s.dir, name), ErrUnloadable, le, fix, remedy)
}

// useState makes stored the store's delivered state, pending facts and
// what the daemon learned, dropping each delivered record left without a
// binding, and reports whether stored held digests in flight.
func (s *Store) useState(stored storedState) bool {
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
	return s.useLearned(&stored)
}
