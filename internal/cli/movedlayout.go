package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// movedLayout is what movedKeysError needs to know of the config file:
// whether it is YAML, and whether its hosts value holds a github.com entry,
// with that entry's enabled, when it is true or false, and those of its
// keys that moved there set to something other than null.
type movedLayout struct {
	yaml, entry bool
	enabled     *bool
	values      map[string]*yaml.Node
}

// movedLayoutOf reads the layout of the config file at name.
func movedLayoutOf(name string) (movedLayout, error) {
	if !isYAML(name) {
		return movedLayout{}, nil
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
	block := hostsNode(&doc)
	if block == nil || block.Kind != yaml.MappingNode {
		return at, nil
	}
	for i := 0; i+1 < len(block.Content); i += 2 {
		if isLegacy(text(resolve(block.Content[i]))) {
			at.entry = true
			at.readEntry(resolve(block.Content[i+1]))
			return at, nil
		}
	}
	return at, nil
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
