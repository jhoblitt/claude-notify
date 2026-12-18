package registry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"

	"github.com/jhoblitt/claude-notify/internal/differ"
)

// migratedSuffix ends the name a JSON file is moved to once it is converted
// or found beside the YAML files. No build reads a file of that name.
const migratedSuffix = ".migrated"

// migrate converts a directory an earlier release wrote in JSON to YAML.
// It reads the JSON files by the rules those releases kept, writes
// state.yaml and then bindings.yaml, which is the commit point, and moves
// the JSON files aside. Until bindings.yaml is in place the JSON files are
// all there is, so a crash or a failed write leaves them for the next Open
// to convert again; once it is, the YAML files hold the whole state and the
// JSON files are never read again.
func (s *Store) migrate(root *os.Root, rec *Recovery) error {
	if err := s.loadJSON(root, rec); err != nil {
		return err
	}
	state, err := yamlFormat.encodeState(s.encodeState(s.delivered, s.pending))
	if err != nil {
		return fmt.Errorf("encoding state: %w", err)
	}
	bindings, err := yamlFormat.encodeBindings(s.bindings)
	if err != nil {
		return fmt.Errorf("encoding bindings: %w", err)
	}
	if err := writeAtomic(root, yamlFormat.state, state); err != nil && !errors.Is(err, ErrNotDurable) {
		return conversionFailed(yamlFormat.state, err)
	}
	if err := writeAtomic(root, yamlFormat.bindings, bindings); err != nil {
		if errors.Is(err, ErrNotDurable) {
			// bindings.yaml is in place but a crash could still undo it, so
			// the JSON files stay; the next Open keeps the YAML and moves
			// them aside once the directory syncs.
			return conversionFailed(yamlFormat.bindings, err)
		}
		return errors.Join(conversionFailed(yamlFormat.bindings, err), root.Remove(yamlFormat.state))
	}
	s.savedBindings = bindings
	rec.Migrated = true
	_, asideErr := setAside(root)
	return ignoreNotDurable(asideErr)
}

// ignoreNotDurable drops an error that wraps ErrNotDurable.
func ignoreNotDurable(err error) error {
	if errors.Is(err, ErrNotDurable) {
		return nil
	}
	return err
}

func conversionFailed(name string, err error) error {
	return fmt.Errorf("converting the state files from JSON to YAML, which left the JSON files as they were: "+
		"writing %s: %w", name, err)
}

// loadJSON reads the JSON files into s as the releases that wrote them did:
// a bindings.json that is missing or corrupt is restored from its backup,
// and a corrupt state.json, or a missing one beside bindings, opens as
// empty and is reported.
func (s *Store) loadJSON(root *os.Root, rec *Recovery) error {
	existed, err := s.loadJSONBindings(root, rec)
	if err != nil {
		return err
	}
	s.delivered = map[deliveredKey]differ.Delivered{}
	s.pending = map[string][]differ.Fact{}
	raw, err := root.ReadFile(jsonFormat.state)
	if errors.Is(err, fs.ErrNotExist) {
		rec.StateReset = existed
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading state: %w", err)
	}
	stored, err := jsonFormat.decodeState(jsonFormat.state, raw)
	if errors.Is(err, errCorrupt) {
		rec.StateReset = true
		return nil
	}
	if err != nil {
		return err
	}
	s.useState(stored)
	return nil
}

// loadJSONBindings reads bindings.json, or its backup when it is missing
// or corrupt, and reports whether either existed.
func (s *Store) loadJSONBindings(root *os.Root, rec *Recovery) (bool, error) {
	_, doc, err := readBindings(root, &jsonFormat, jsonFormat.bindings)
	if err == nil {
		s.bindings = doc
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return false, fmt.Errorf("reading bindings: %w", err)
	}
	_, docBak, errBak := readBindings(root, &jsonFormat, jsonFormat.backup)
	if errBak == nil {
		s.bindings = docBak
		rec.BindingsRestored = true
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) && errors.Is(errBak, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("reading bindings: %w", errors.Join(err, errBak))
}

// setAside moves each JSON file present to its name with migratedSuffix
// added, or, when that name is taken, the first of .migrated.2,
// .migrated.3 and so on that is free, so no earlier copy is overwritten,
// and reports whether it moved any. It first syncs the directory, so the
// YAML files are durable before anything moves; when that sync fails it
// moves nothing, since a crash could then keep a move and lose the YAML
// bindings. A move a crash undoes only brings a JSON file back beside the
// YAML ones, which the next Open moves aside again. Either failed sync is
// an error wrapping ErrNotDurable.
func setAside(root *os.Root) (bool, error) {
	if err := syncDir(root); err != nil {
		return false, fmt.Errorf("moving the JSON files aside: %w: %w", ErrNotDurable, err)
	}
	moved := false
	for _, name := range []string{jsonFormat.bindings, jsonFormat.backup, jsonFormat.state} {
		present, err := anyExists(root, name)
		if err != nil {
			return moved, err
		}
		if !present {
			continue
		}
		to := name + migratedSuffix
		for n := 2; ; n++ {
			taken, err := anyExists(root, to)
			if err != nil {
				return moved, err
			}
			if !taken {
				break
			}
			to = name + migratedSuffix + "." + strconv.Itoa(n)
		}
		if err := root.Rename(name, to); err != nil {
			return moved, fmt.Errorf("moving %s aside: %w", name, err)
		}
		moved = true
	}
	if err := syncDir(root); err != nil {
		return moved, fmt.Errorf("moving the JSON files aside: %w: %w", ErrNotDurable, err)
	}
	return moved, nil
}
