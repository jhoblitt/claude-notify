package registry

import (
	"encoding/json"
	"fmt"
)

// A format is one encoding of the registry's files: their names, and how
// the stored types become a file's bytes and back. A decode checks the
// file's version and, for bindings, their invariants.
type format struct {
	bindings, backup, state string

	encodeBindings func(bindingsDoc) ([]byte, error)
	decodeBindings func(name string, raw []byte) (bindingsDoc, error)
	encodeState    func(storedState) ([]byte, error)
	decodeState    func(name string, raw []byte) (storedState, error)
}

// jsonFormat is the files releases before YAML wrote. It is only read, to
// convert a state directory to YAML, so it has no encoders. A file that
// does not decode, has no version or breaks the bindings' invariants is an
// error wrapping errCorrupt.
var jsonFormat = format{
	bindings: "bindings.json",
	backup:   "bindings.json.bak",
	state:    "state.json",

	decodeBindings: decodeBindingsJSON,
	decodeState:    decodeStateJSON,
}

func decodeBindingsJSON(name string, raw []byte) (bindingsDoc, error) {
	var stored storedBindings
	if err := json.Unmarshal(raw, &stored); err != nil {
		return bindingsDoc{}, fmt.Errorf("decoding %s: %w: %w", name, errCorrupt, err)
	}
	if err := checkVersion(stored.Version); err != nil {
		return bindingsDoc{}, fmt.Errorf("reading %s: %w", name, err)
	}
	doc := stored.doc(legacyKeys)
	if i, reason := doc.validate(legacyKeys); i >= 0 {
		return bindingsDoc{}, fmt.Errorf("checking %s: %w: binding %d: %s", name, errCorrupt, i+1, reason)
	}
	if i, reason := doc.validateOptOuts(); i >= 0 {
		return bindingsDoc{}, fmt.Errorf("checking %s: %w: opt-out %d: %s", name, errCorrupt, i+1, reason)
	}
	return doc.withoutForeign(), nil
}

func decodeStateJSON(_ string, raw []byte) (storedState, error) {
	var stored storedState
	if err := json.Unmarshal(raw, &stored); err != nil {
		return storedState{}, fmt.Errorf("decoding state: %w: %w", errCorrupt, err)
	}
	if err := checkVersion(stored.Version); err != nil {
		return storedState{}, fmt.Errorf("reading state: %w", err)
	}
	return stored, nil
}
