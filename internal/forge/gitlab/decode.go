package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// errLeftOut reports an answer that left out, or answered null for, a value
// the read selected. encoding/json leaves such a field at its zero value,
// which would read as an empty list, a last page, false or no membership,
// so every read decodes through decode, which refuses it naming the field
// by the program's own type and key, never by anything the server sent.
var errLeftOut = fmt.Errorf("%w: a value left out or null", forge.ErrMalformed)

// nullable is every value GitLab may answer as null on a healthy answer, by
// the Go type that decodes it and its JSON key, with what null means. Any
// other value a read selects, missing or null, fails the read as
// malformed. A value on this list must still be present: GitLab answers
// every selected key.
var nullable = map[string]string{
	// The merge request has no pipeline, or none yet for a newer head
	// (findings, item 7).
	"snapshotNode.headPipeline": "no pipeline: no rollup",
	"checksNode.headPipeline":   "no pipeline: no checks have reported on this head",
	// A branch pipeline, which runs the head itself (findings, item 7).
	"pipelineNode.mergeRequestEventType": "a branch pipeline: it ran the head",
	// A merge request whose source has no commit to diff.
	"snapshotNode.diffHeadSha": "no head",
	"checksNode.diffHeadSha":   "no head: no checks",
	// GitLab shows a deleted author as its ghost user; whoever it is, it is
	// not the account, so the merge request or issue stays readable.
	"snapshotNode.author": "not the viewer's",
	"issueNode.author":    "not the viewer's",
	// A note's position is null for a comment (findings, item 4), and its
	// editor for a note never edited; its lastEditedAt is then its creation
	// time, never null (seen on 16.11).
	"noteNode.position":     "a comment, not a diff note",
	"noteNode.lastEditedBy": "never edited",
	// Null for an author with no membership (findings, item 1).
	"noteNode.maxAccessLevelOfAuthor": "no membership: NONE",
	// A REST event's user, and a label event's label once the label is
	// deleted.
	"restStateEvent.user":  "an event with no actor",
	"restLabelEvent.user":  "an event with no actor",
	"restLabelEvent.label": "a deleted label's event, dropped",
	// A member in the search whose user is gone names nobody, so it is not
	// the login asked for: it is passed over.
	"memberNode.user": "names nobody: passed over",
	// GitLab answers no cursor for an empty list (findings, item 9: dave's
	// search); with a next page it is malformed, judged where it is read.
	"nextPage.endCursor": "no cursor: valid only on a last page",
	// A query made with no accepted token: the read fails as unauthorized
	// (findings, item 14).
	"resolveAnswer.currentUser":      "no user: the read fails as unauthorized",
	"issueResolveAnswer.currentUser": "no user: the read fails as unauthorized",
	"contentAnswer.currentUser":      "no user: the read fails as unauthorized",
	"viewerAnswer.currentUser":       "no user: the read fails as unauthorized",
	// What GitLab does not show (findings, items 9, 10 and I8).
	"resolveAnswer.project":       "no project shown: not found",
	"issueResolveAnswer.project":  "no project shown: not found",
	"resolveProject.mergeRequest": "no merge request shown: not found",
	"memberAnswer.project":        "no project shown: not found",
	"memberAnswer.user":           "no such user: not found",
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

// errUnwalkable reports a type decode cannot check completely: the
// program's fault, never the server's, so a new answer type of that kind
// fails its first read in the specs instead of escaping the rule.
var errUnwalkable = errors.New("an answer type the decoder cannot check")

// walkable caches checkType's judgement of each type decode was given.
var walkable sync.Map // reflect.Type → its error, or true

// decode decodes raw into v, a pointer, refusing with errLeftOut a value
// v's type names that raw leaves out or answers as null, unless nullable
// lists it, and with forge.ErrMalformed an object holding a key twice or a
// selected key in another case, which the check and encoding/json would
// read differently. A null answer is refused unless v points to a pointer,
// which the caller then judges. json.RawMessage values are checked when
// they are decoded in turn.
func decode(raw []byte, v any) error {
	t := reflect.TypeOf(v)
	if t == nil || t.Kind() != reflect.Pointer {
		return fmt.Errorf("%w: decoding into %v", errUnwalkable, t)
	}
	if err := checkType(t.Elem()); err != nil {
		return err
	}
	if err := uniqueKeys(raw); err != nil {
		return err
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
	}
	if tree == nil && t.Elem().Kind() != reflect.Pointer {
		return fmt.Errorf("%w: the whole answer", errLeftOut)
	}
	if err := required(tree, t.Elem()); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
	}
	return nil
}

// checkType returns errUnwalkable unless required can check every value of
// t: its kinds are pointers, structs, slices, strings, booleans and numbers,
// or types that decode themselves; and every exported struct field has a
// json tag, or is an embedded struct whose fields are checked as its
// parent's.
func checkType(t reflect.Type) error {
	if cached, ok := walkable.Load(t); ok {
		if err, isErr := cached.(error); isErr {
			return err
		}
		return nil
	}
	err := checkTypeUncached(t, map[reflect.Type]bool{})
	if err != nil {
		walkable.Store(t, err)
	} else {
		walkable.Store(t, true)
	}
	return err
}

func checkTypeUncached(t reflect.Type, seen map[reflect.Type]bool) error {
	if seen[t] || reflect.PointerTo(t).Implements(unmarshaler) {
		return nil
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice:
		return checkTypeUncached(t.Elem(), seen)
	case reflect.Struct:
		for f := range t.Fields() {
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			switch {
			case tag == "-":
				continue
			case f.Anonymous && f.Type.Kind() == reflect.Pointer:
				return fmt.Errorf("%w: %s embeds a pointer", errUnwalkable, t.Name())
			case f.Anonymous && tag == "":
			case !f.IsExported():
				continue
			case tag == "":
				return fmt.Errorf("%w: %s.%s has no json tag", errUnwalkable, t.Name(), f.Name)
			}
			if err := checkTypeUncached(f.Type, seen); err != nil {
				return err
			}
		}
		return nil
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return nil
	}
	return fmt.Errorf("%w: a %s", errUnwalkable, t.Kind())
}

// keyFrame is an object or a list uniqueKeys is inside: an object's keys
// so far, and whether a key comes next.
type keyFrame struct {
	keys      map[string]bool // nil for a list
	expectKey bool
}

// errKeyTwice reports an object holding a key twice: decoded, one of the
// two would silently win.
var errKeyTwice = fmt.Errorf("%w: a key answered twice", forge.ErrMalformed)

// uniqueKeys returns errKeyTwice for an object of raw that holds a key
// twice, and forge.ErrMalformed for raw that is not JSON.
func uniqueKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var stack []*keyFrame
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
		}
		if n := len(stack); n > 0 && stack[n-1].keys != nil && stack[n-1].expectKey {
			if key, ok := tok.(string); ok {
				if stack[n-1].keys[key] {
					return errKeyTwice
				}
				stack[n-1].keys[key], stack[n-1].expectKey = true, false
				continue
			}
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &keyFrame{keys: map[string]bool{}, expectKey: true})
		case json.Delim('['):
			stack = append(stack, &keyFrame{})
		case json.Delim(']'), json.Delim('}'):
			stack = stack[:len(stack)-1]
			valueEnded(stack)
		default:
			valueEnded(stack)
		}
	}
}

// valueEnded notes that a value ended: in an object, a key comes next.
func valueEnded(stack []*keyFrame) {
	if n := len(stack); n > 0 && stack[n-1].keys != nil {
		stack[n-1].expectKey = true
	}
}

// required checks node, a decoded JSON value, against t: an object holds
// every field of a struct and a list element is never null. A null where
// t is a pointer is the caller's to judge.
func required(node any, t reflect.Type) error {
	if node == nil {
		return nil
	}
	if reflect.PointerTo(t).Implements(unmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		return required(node, t.Elem())
	case reflect.Struct:
		object, ok := node.(map[string]any)
		if !ok {
			return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
		}
		if err := sameCase(object, jsonKeys(t)); err != nil {
			return err
		}
		return fields(object, t)
	case reflect.Slice:
		list, ok := node.([]any)
		if !ok {
			return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
		}
		for _, element := range list {
			if element == nil {
				return errLeftOut
			}
			if err := required(element, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

// jsonKeys are the keys struct type t decodes, an embedded struct's
// included.
func jsonKeys(t reflect.Type) []string {
	var keys []string
	for f := range t.Fields() {
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && key == "" && f.Type.Kind() == reflect.Struct:
			keys = append(keys, jsonKeys(f.Type)...)
		case key != "" && key != "-":
			keys = append(keys, key)
		}
	}
	return keys
}

// sameCase returns forge.ErrMalformed when object holds a key that is not
// one of keys but equals one under case folding: encoding/json would decode
// it into that field, which the presence check judged by the exact key.
func sameCase(object map[string]any, keys []string) error {
	for k := range object {
		if slices.Contains(keys, k) {
			continue
		}
		for _, selected := range keys {
			if strings.EqualFold(k, selected) {
				return fmt.Errorf("%w: a selected key in another case", forge.ErrMalformed)
			}
		}
	}
	return nil
}

// fields checks object against struct type t, field by field; an embedded
// struct's fields are object's own.
func fields(object map[string]any, t reflect.Type) error {
	for f := range t.Fields() {
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && key == "" && f.Type.Kind() == reflect.Struct {
			if err := fields(object, f.Type); err != nil {
				return err
			}
			continue
		}
		if key == "" || key == "-" {
			continue
		}
		name := t.Name() + "." + key
		value, present := object[key]
		switch {
		case !present:
			return fmt.Errorf("%w: %s", errLeftOut, name)
		case value == nil:
			if _, ok := nullable[name]; !ok || t.Name() == "" {
				return fmt.Errorf("%w: %s", errLeftOut, name)
			}
		default:
			if err := required(value, f.Type); err != nil {
				return err
			}
		}
	}
	return nil
}

// envelope returns forge.ErrMalformed for a GraphQL answer that holds any
// key twice, or its data or errors in another case: encoding/json would let
// one of two errors lists, or of two data, silently win.
func envelope(raw []byte) error {
	// Not JSON at all is left to the decoding that follows, which says so.
	if err := uniqueKeys(raw); errors.Is(err, errKeyTwice) {
		return err
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) == nil {
		object := make(map[string]any, len(top))
		for k := range top {
			object[k] = nil
		}
		return sameCase(object, []string{"data", "errors"})
	}
	// Not an object: the decoding that follows refuses it.
	return nil
}

// queryStrict sends document as query does and decodes its data through
// decode into v.
func (c *Client) queryStrict(ctx context.Context, document string, variables map[string]any, v any) error {
	var raw json.RawMessage
	if err := c.query(ctx, document, variables, &raw); err != nil {
		return err
	}
	return decode(raw, v)
}

// isNull reports whether raw is no value or null.
func isNull(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
