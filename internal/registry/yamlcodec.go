package registry

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// The first line of bindings.yaml and of state.yaml.
const (
	bindingsHeader = "claude-notify: the threads bound to sessions, and the threads opted out. " +
		"Edit only while the daemon is stopped."
	stateHeader = "claude-notify: what each session was last told, the facts waiting to be told, " +
		"and what the daemon learned while it ran. Edit only while the daemon is stopped."
)

// yamlFormat is the files as YAML, written with bindings at bindingsVersion
// and the state at stateVersion, and read strictly, each at its version: a
// file that does not load is an error wrapping a *loadError.
var yamlFormat = format{
	bindings: "bindings.yaml",
	backup:   "bindings.yaml.bak",
	state:    "state.yaml",

	encodeBindings: func(doc bindingsDoc) ([]byte, error) {
		st := encodeBindings(doc)
		st.Version = bindingsVersion
		return encodeYAML(bindingsHeader, st)
	},
	decodeBindings: decodeBindingsYAML,
	encodeState: func(st storedState) ([]byte, error) {
		st.Version = stateVersion
		return encodeYAML(stateHeader, st)
	},
	decodeState: decodeStateYAML,
}

// loadError is a YAML file that does not load: the line the parser or a
// check names, zero when there is none, and what is wrong, in fixed words.
// It never holds text from the file.
type loadError struct {
	line   int
	reason string
}

func (e *loadError) Error() string {
	if e.line == 0 {
		return e.reason
	}
	return fmt.Sprintf("line %d: %s", e.line, e.reason)
}

func decodeBindingsYAML(name string, raw []byte) (bindingsDoc, error) {
	top, err := parseYAML(name, raw, bindingsVersion)
	if err != nil {
		return bindingsDoc{}, err
	}
	v, err := fileVersion(top)
	if err != nil {
		return bindingsDoc{}, err
	}
	keys := bindingsKeys(v)
	var stored storedBindings
	if err := fromNode(top, reflect.ValueOf(&stored).Elem(), keys); err != nil {
		return bindingsDoc{}, err
	}
	if err := checkYAMLVersion(stored.Version, top); err != nil {
		return bindingsDoc{}, err
	}
	doc := stored.doc(keys)
	if i, reason := doc.validate(keys); i >= 0 {
		return bindingsDoc{}, &loadError{line: itemLine(top, "bindings", i), reason: reason}
	}
	if i, reason := doc.validateOptOuts(); i >= 0 {
		return bindingsDoc{}, &loadError{line: itemLine(top, "opt_outs", i), reason: reason}
	}
	return doc.withoutForeign(), nil
}

func decodeStateYAML(name string, raw []byte) (storedState, error) {
	top, err := parseYAML(name, raw, stateVersion)
	if err != nil {
		return storedState{}, err
	}
	v, err := fileVersion(top)
	if err != nil {
		return storedState{}, err
	}
	var stored storedState
	if err := fromNode(top, reflect.ValueOf(&stored).Elem(), stateKeys(v)); err != nil {
		return storedState{}, err
	}
	if err := checkYAMLVersion(stored.Version, top); err != nil {
		return storedState{}, err
	}
	return stored, nil
}

// checkYAMLVersion refuses a file with no version or a version below
// yamlVersion as one that does not load.
func checkYAMLVersion(v int, top *yaml.Node) error {
	if v < yamlVersion {
		return &loadError{line: valueLine(top, "version"), reason: fmt.Sprintf("format version missing or below %d", yamlVersion)}
	}
	return nil
}

// checkNewer refuses a file written by newer code, one whose version is
// above newest, as checkVersion does. It looks at the version alone, before
// anything else is checked, since such a file may hold keys this build does
// not know.
func checkNewer(name string, top *yaml.Node, newest int) error {
	if v, ok := wholeNumber(lookup(top, "version")); ok && v > newest {
		return fmt.Errorf("reading %s: format version %d, this build reads %d: %w", name, v, newest, ErrNewerFormat)
	}
	return nil
}

// fileVersion returns the version top holds, which decides the keys the
// rest of the file may hold, before any other key is judged. It refuses a
// top level that is neither a mapping nor empty, and a version that is no
// whole number, as the read would, and a version that is missing, empty or
// below yamlVersion as checkYAMLVersion does.
func fileVersion(top *yaml.Node) (int, error) {
	if top.Kind != yaml.MappingNode && (top.Kind != yaml.ScalarNode || top.ShortTag() != "!!null") {
		return 0, wrongType(top, "a mapping")
	}
	n := lookup(top, "version")
	v, ok := wholeNumber(n)
	switch {
	case n == nil || ok || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null":
		return v, checkYAMLVersion(v, top)
	case n.Kind == yaml.AliasNode:
		return 0, &loadError{line: n.Line, reason: "alias: these files use none"}
	}
	return 0, wrongType(n, "a whole number")
}

// wholeNumber returns the integer n holds, and false when n is no integer.
func wholeNumber(n *yaml.Node) (int, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" {
		return 0, false
	}
	var v int
	err := n.Decode(&v)
	return v, err == nil
}

// syntaxLine matches the line yaml.v3 names in a syntax error.
var syntaxLine = regexp.MustCompile(`^yaml: line (\d+):`)

// parseYAML parses raw, the file name, as exactly one YAML document of a
// version no newer than newest, and returns its root.
func parseYAML(name string, raw []byte, newest int) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &loadError{reason: "no YAML document"}
		}
		return nil, syntaxError(err)
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, syntaxError(err)
	default:
		return nil, &loadError{line: next.Line, reason: "a second YAML document"}
	}
	if len(doc.Content) == 0 {
		return nil, &loadError{reason: "no YAML document"}
	}
	if err := checkNewer(name, doc.Content[0], newest); err != nil {
		return nil, err
	}
	return doc.Content[0], nil
}

func syntaxError(err error) *loadError {
	le := &loadError{reason: "not valid YAML"}
	if m := syntaxLine.FindStringSubmatch(err.Error()); m != nil {
		if line, err := strconv.Atoi(m[1]); err == nil {
			le.line = line
		}
	}
	return le
}

// valueLine returns the line of key's value in the mapping top, or of top
// when it has no such key.
func valueLine(top *yaml.Node, key string) int {
	if v := lookup(top, key); v != nil {
		return v.Line
	}
	return top.Line
}

// itemLine returns the line of the i-th item of the list under key in the
// mapping top, or of top when there is no such item.
func itemLine(top *yaml.Node, key string, i int) int {
	if v := lookup(top, key); v != nil && v.Kind == yaml.SequenceNode && i < len(v.Content) {
		return v.Content[i].Line
	}
	return top.Line
}

func lookup(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// encodeYAML writes v as one YAML document under the comment line header.
func encodeYAML(header string, v any) ([]byte, error) {
	root, err := toNode(reflect.ValueOf(v))
	if err != nil {
		return nil, err
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, HeadComment: header, Content: []*yaml.Node{root}}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var timeType = reflect.TypeFor[time.Time]()

// A field is one stored field: its key, which is its json name, whether it
// is left out when zero, and the one key set it belongs to, zero when it
// belongs to every set.
type field struct {
	key      string
	index    int
	omitzero bool
	only     keySet
}

// in reports whether f is a key of the files of keys.
func (f field) in(keys keySet) bool { return f.only == 0 || f.only == keys }

// keySetWords are the values of a stored field's keys tag.
var keySetWords = map[string]keySet{"legacy": legacyKeys, "current": currentKeys}

func fieldsOf(t reflect.Type) []field {
	out := make([]field, 0, t.NumField())
	for i := range t.NumField() {
		tag := t.Field(i).Tag
		key, opts, _ := strings.Cut(tag.Get("json"), ",")
		out = append(out, field{key: key, index: i, omitzero: opts == "omitzero", only: keySetWords[tag.Get("keys")]})
	}
	return out
}

// toNode turns a value of the stored types into a node, with the keys of
// currentKeys. A nil slice or map is a null and an empty one an empty list
// or mapping, so reading it back gives the value it was.
func toNode(v reflect.Value) (*yaml.Node, error) {
	if t, ok := reflect.TypeAssert[time.Time](v); ok {
		// The read takes RFC 3339 only, so a file is never written with a
		// time the next Open would refuse.
		if y := t.Year(); y < 0 || y > 9999 {
			return nil, fmt.Errorf("a time in the year %d has no RFC 3339 form", y)
		}
		return scalarNode("!!timestamp", t.Format(time.RFC3339Nano)), nil
	}
	switch v.Kind() {
	case reflect.Struct:
		n := &yaml.Node{Kind: yaml.MappingNode}
		for _, f := range fieldsOf(v.Type()) {
			fv := v.Field(f.index)
			if !f.in(currentKeys) || f.omitzero && fv.IsZero() {
				continue
			}
			c, err := toNode(fv)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, scalarNode("!!str", f.key), c)
		}
		return n, nil
	case reflect.Slice:
		if v.IsNil() {
			return scalarNode("!!null", "null"), nil
		}
		n := &yaml.Node{Kind: yaml.SequenceNode}
		for i := range v.Len() {
			c, err := toNode(v.Index(i))
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, c)
		}
		return n, nil
	case reflect.Map:
		if v.IsNil() {
			return scalarNode("!!null", "null"), nil
		}
		keys := v.MapKeys()
		slices.SortFunc(keys, compareKeys)
		n := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range keys {
			kn, err := toNode(k)
			if err != nil {
				return nil, err
			}
			vn, err := toNode(v.MapIndex(k))
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, kn, vn)
		}
		return n, nil
	case reflect.String:
		return stringNode(v.String()), nil
	case reflect.Int:
		return scalarNode("!!int", strconv.FormatInt(v.Int(), 10)), nil
	case reflect.Bool:
		return scalarNode("!!bool", strconv.FormatBool(v.Bool())), nil
	}
	return nil, fmt.Errorf("no YAML form for a %s", v.Type())
}

// compareKeys orders map keys, which are strings or integers.
func compareKeys(a, b reflect.Value) int {
	if a.Kind() == reflect.String {
		return strings.Compare(a.String(), b.String())
	}
	return cmp.Compare(a.Int(), b.Int())
}

func scalarNode(tag, value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}

// stringNode writes s plain when it is a word no YAML reader takes for
// anything but a string, base64 under !!binary when it is not UTF-8, and
// double-quoted otherwise, where an escape stands for each newline, tab and
// character that is not printable.
func stringNode(s string) *yaml.Node {
	if !utf8.ValidString(s) {
		return scalarNode("!!binary", base64.StdEncoding.EncodeToString([]byte(s)))
	}
	n := scalarNode("!!str", s)
	if !plainWord(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// yaml11Words are the words YAML 1.1 reads as booleans and YAML 1.2 as
// strings; they are quoted so that no reader of either takes them for one.
var yaml11Words = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true,
	"n": true, "N": true, "no": true, "No": true, "NO": true,
	"on": true, "On": true, "ON": true, "off": true, "Off": true, "OFF": true,
}

// plainWord reports whether s may be written without quotes. The encoder
// still quotes a word that reads as a number, a null, a boolean or a time.
func plainWord(s string) bool {
	if s == "" || yaml11Words[s] {
		return false
	}
	for i := range len(s) {
		c := s[i]
		alnum := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_'
		if !alnum && (i == 0 || c != '.' && c != '/' && c != '-') {
			return false
		}
	}
	return true
}

// fromNode reads n into v, which is a value of the stored types, refusing
// anything those types cannot hold and any key not of keys. A null reads as
// the zero value, as a JSON null did.
func fromNode(n *yaml.Node, v reflect.Value, keys keySet) error {
	if n.Kind == yaml.AliasNode {
		return &loadError{line: n.Line, reason: "alias: these files use none"}
	}
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		v.SetZero()
		return nil
	}
	if v.Type() == timeType {
		return timeFromNode(n, v)
	}
	switch v.Kind() {
	case reflect.Struct:
		return structFromNode(n, v, keys)
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return wrongType(n, "a list")
		}
		s := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, c := range n.Content {
			if err := fromNode(c, s.Index(i), keys); err != nil {
				return err
			}
		}
		v.Set(s)
		return nil
	case reflect.Map:
		return mapFromNode(n, v, keys)
	case reflect.String:
		return stringFromNode(n, v)
	case reflect.Int:
		var i int64
		if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || n.Decode(&i) != nil || v.OverflowInt(i) {
			return wrongType(n, "a whole number")
		}
		v.SetInt(i)
		return nil
	case reflect.Bool:
		var b bool
		if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" || n.Decode(&b) != nil {
			return wrongType(n, "true or false")
		}
		v.SetBool(b)
		return nil
	}
	return fmt.Errorf("no YAML form for a %s", v.Type())
}

func wrongType(n *yaml.Node, want string) *loadError {
	return &loadError{line: n.Line, reason: "wrong type: want " + want}
}

func timeFromNode(n *yaml.Node, v reflect.Value) error {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!timestamp" && n.ShortTag() != "!!str" {
		return wrongType(n, "an RFC 3339 time")
	}
	t, err := time.Parse(time.RFC3339, n.Value)
	if err != nil {
		return wrongType(n, "an RFC 3339 time")
	}
	v.Set(reflect.ValueOf(t))
	return nil
}

func stringFromNode(n *yaml.Node, v reflect.Value) error {
	if n.Kind != yaml.ScalarNode {
		return wrongType(n, "a string")
	}
	if n.ShortTag() != "!!binary" {
		v.SetString(n.Value)
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(n.Value), ""))
	if err != nil {
		return wrongType(n, "base64 after !!binary")
	}
	v.SetString(string(raw))
	return nil
}

func structFromNode(n *yaml.Node, v reflect.Value, keys keySet) error {
	if n.Kind != yaml.MappingNode {
		return wrongType(n, "a mapping")
	}
	byKey := map[string]int{}
	for _, f := range fieldsOf(v.Type()) {
		if f.in(keys) {
			byKey[f.key] = f.index
		}
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, c := n.Content[i], n.Content[i+1]
		idx, ok := byKey[k.Value]
		if k.Kind != yaml.ScalarNode || !ok {
			return &loadError{line: k.Line, reason: "unknown key"}
		}
		if seen[k.Value] {
			return &loadError{line: k.Line, reason: "duplicate key"}
		}
		seen[k.Value] = true
		if err := fromNode(c, v.Field(idx), keys); err != nil {
			return err
		}
	}
	return nil
}

func mapFromNode(n *yaml.Node, v reflect.Value, keys keySet) error {
	if n.Kind != yaml.MappingNode {
		return wrongType(n, "a mapping")
	}
	m := reflect.MakeMapWithSize(v.Type(), len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, c := n.Content[i], n.Content[i+1]
		key := reflect.New(v.Type().Key()).Elem()
		if err := fromNode(k, key, keys); err != nil {
			return err
		}
		if m.MapIndex(key).IsValid() {
			return &loadError{line: k.Line, reason: "duplicate key"}
		}
		elem := reflect.New(v.Type().Elem()).Elem()
		if err := fromNode(c, elem, keys); err != nil {
			return err
		}
		m.SetMapIndex(key, elem)
	}
	v.Set(m)
	return nil
}
