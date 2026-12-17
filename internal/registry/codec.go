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

// current is the format the store reads and writes.
var current = &jsonFormat

// jsonFormat is the files as JSON. A file that does not decode, has no
// version or breaks the bindings' invariants is an error wrapping
// errCorrupt.
var jsonFormat = format{
	bindings: "bindings.json",
	backup:   "bindings.json.bak",
	state:    "state.json",

	encodeBindings: func(doc bindingsDoc) ([]byte, error) {
		return json.MarshalIndent(encodeBindings(doc), "", "  ")
	},
	decodeBindings: decodeBindingsJSON,
	encodeState: func(st storedState) ([]byte, error) {
		return json.MarshalIndent(st, "", "  ")
	},
	decodeState: decodeStateJSON,
}

func decodeBindingsJSON(name string, raw []byte) (bindingsDoc, error) {
	var stored storedBindings
	if err := json.Unmarshal(raw, &stored); err != nil {
		return bindingsDoc{}, fmt.Errorf("decoding %s: %w: %w", name, errCorrupt, err)
	}
	if err := checkVersion(stored.Version); err != nil {
		return bindingsDoc{}, fmt.Errorf("reading %s: %w", name, err)
	}
	doc := stored.doc()
	if err := doc.validate(); err != nil {
		return bindingsDoc{}, fmt.Errorf("checking %s: %w: %w", name, errCorrupt, err)
	}
	return doc, nil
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
