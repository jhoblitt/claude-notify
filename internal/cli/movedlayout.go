package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"
)

// movedLayout is what movedKeysError needs to know of the config file:
// whether it is YAML, and whether its hosts value holds a github.com entry,
// with that entry's enabled, when it is true or false, and those of its
// keys that moved there set to something other than null; and anchors, the
// anchors on a moved key or on the github.com entry that an alias outside
// them uses, in the order of those aliases.
type movedLayout struct {
	yaml, entry bool
	enabled     *bool
	values      map[string]*yaml.Node
	anchors     []string
}

// movedLayoutOf reads the layout of the config file at name, which file
// read. Of a file of another format it reads only the github.com entry its
// hosts holds, as file read it.
func movedLayoutOf(file *viper.Viper, name string) (movedLayout, error) {
	if !isYAML(name) {
		at := movedLayout{values: map[string]*yaml.Node{}}
		hosts, _ := file.Get("hosts").(map[string]any) //nolint:errcheck // hosts of another shape hold no entry
		for k, e := range hosts {
			var n yaml.Node
			if isLegacy(k) && n.Encode(e) == nil {
				at.entry = true
				at.readEntry(&n)
			}
		}
		return at, nil
	}
	at := movedLayout{yaml: true, values: map[string]*yaml.Node{}}
	raw, err := os.ReadFile(name) //nolint:gosec // the config file the user named, which viper has read already
	if err != nil {
		return at, fmt.Errorf("reading config %s: %w", name, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return at, fmt.Errorf("reading config %s: %w", name, err)
	}
	var removed []*yaml.Node
	if len(doc.Content) > 0 {
		if top := resolve(doc.Content[0]); top.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(top.Content); i += 2 {
				if isMovedKey(strings.ToLower(text(resolve(top.Content[i])))) {
					removed = append(removed, top.Content[i], top.Content[i+1])
				}
			}
		}
	}
	if block := hostsNode(&doc); block != nil && block.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(block.Content); i += 2 {
			if isLegacy(text(resolve(block.Content[i]))) {
				at.entry = true
				at.readEntry(resolve(block.Content[i+1]))
				removed = append(removed, block.Content[i], block.Content[i+1])
				break
			}
		}
	}
	at.anchors = anchorsUsedOutside(&doc, removed)
	return at, nil
}

// anchorsUsedOutside returns the names of the anchors within the trees at
// parts that an alias in doc outside them uses, each once, in the order of
// those aliases.
func anchorsUsedOutside(doc *yaml.Node, parts []*yaml.Node) []string {
	inside := map[*yaml.Node]bool{}
	var mark func(*yaml.Node)
	mark = func(n *yaml.Node) {
		inside[n] = true
		for _, c := range n.Content {
			mark(c)
		}
	}
	for _, p := range parts {
		mark(p)
	}
	var out []string
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if inside[n] {
			return
		}
		if n.Kind == yaml.AliasNode && n.Alias != nil && inside[n.Alias] && !slices.Contains(out, n.Value) {
			out = append(out, n.Value)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// readEntry reads e, github.com's entry.
func (at *movedLayout) readEntry(e *yaml.Node) {
	if e.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(e.Content); i += 2 {
		key, v := text(resolve(e.Content[i])), resolve(e.Content[i+1])
		switch {
		case isNull(v):
		case key == "enabled":
			if b, err := strconv.ParseBool(text(v)); err == nil {
				at.enabled = &b
			}
		case slices.ContainsFunc(movedKeys, func(m movedKey) bool { return m.key == key }):
			at.values[key] = v
		}
	}
}

// yamlLines is v in YAML, two spaces a level, each line indented by indent
// spaces.
func yamlLines(v any, indent int) ([]string, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(v), enc.Close()); err != nil {
		return nil, fmt.Errorf("writing the hosts block: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	for i := range lines {
		lines[i] = strings.Repeat(" ", indent) + lines[i]
	}
	return lines, nil
}
