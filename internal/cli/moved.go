package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// errNoHost reports a configuration that has no host read.
var errNoHost = errors.New("no host is configured")

// smallestBlock is the hosts block that has github.com read.
const smallestBlock = "hosts:\n  github.com:\n    provider: github"

// noHost is errNoHost for the configuration v read, showing smallestBlock
// and the file to add it to: the config file v read, else the default one.
func noHost(v *viper.Viper) error {
	name := v.ConfigFileUsed()
	if name == "" {
		name = cmp.Or(defaultConfigFile(), filepath.Join("$XDG_CONFIG_HOME", appDir, "config.yaml"))
	}
	if !isYAML(name) {
		return fmt.Errorf("%w, and only a YAML configuration file (.yaml or .yml) may hold hosts; "+
			"move the configuration in %s to a YAML file and add to it:\n%s", errNoHost, name, smallestBlock)
	}
	return fmt.Errorf("%w; add to %s:\n%s", errNoHost, name, smallestBlock)
}

// isYAML reports whether name is a YAML file by its extension, as viper
// reads it.
func isYAML(name string) bool {
	ext := filepath.Ext(name)
	return ext == ".yaml" || ext == ".yml"
}

// movedKey is a top-level key that moved under hosts.github.com: its old
// name, its key there, and check, which returns a value of it as the new
// key writes it, or false when the value is not valid.
type movedKey struct {
	old, key string
	check    func([]string) ([]string, bool)
}

var movedKeys = []movedKey{
	{"wake-associations", "wake", func(l []string) ([]string, bool) {
		wake, err := policy.ParseWakeList(github.Declaration(), l)
		return wake, err == nil
	}},
	{"trusted-repos", "trusted", each(validGitHubTrusted)},
	{"wake-logins", "wake-logins", each(github.ValidLogin)},
	{"bot-logins", "bot-logins", each(github.ValidLogin)},
}

// each is a check that keeps a list whose every entry is valid.
func each(valid func(string) bool) func([]string) ([]string, bool) {
	return func(l []string) ([]string, bool) {
		for _, e := range l {
			if !valid(e) {
				return nil, false
			}
		}
		return l, true
	}
}

// variable is the environment variable that set the key.
func (m movedKey) variable() string {
	return "CLAUDE_NOTIFY_" + strings.ToUpper(strings.ReplaceAll(m.old, "-", "_"))
}

// isMovedKey reports whether k is a key that moved under hosts.github.com.
func isMovedKey(k string) bool {
	return slices.ContainsFunc(movedKeys, func(m movedKey) bool { return m.old == k })
}

// maxMovedEntries caps the entries of one list movedKeysError prints.
const maxMovedEntries = 200

// gitHubEntry is github.com's complete entry in the block movedKeysError
// prints; a nil value is left out.
type gitHubEntry struct {
	Provider   string    `yaml:"provider"`
	Enabled    *bool     `yaml:"enabled,omitempty"`
	Wake       *[]string `yaml:"wake,omitempty,flow"`
	Trusted    *[]string `yaml:"trusted,omitempty,flow"`
	WakeLogins *[]string `yaml:"wake-logins,omitempty,flow"`
	BotLogins  *[]string `yaml:"bot-logins,omitempty,flow"`
}

func (g *gitHubEntry) field(key string) **[]string {
	switch key {
	case "wake":
		return &g.Wake
	case "trusted":
		return &g.Trusted
	case "wake-logins":
		return &g.WakeLogins
	}
	return &g.BotLogins
}

// movedValue is a moved key the file holds: its value as the new key
// writes it, when it has one that passes the key's check.
type movedValue struct {
	value      []string
	set, valid bool
}

// The second line of movedKeysError for a YAML file with no github.com
// entry under hosts, and for one with such an entry.
const (
	putEntry = "; remove them, and put this entry under the file's hosts: key, indented as the file's other hosts " +
		"are, written as a block, one host a line (add hosts: if the file has none, and write hosts as a block " +
		"first if it is written another way):"
	replaceEntry = "; remove them, and replace the file's " + legacyHost + " entry under hosts: with this one, at " +
		"the indentation of the entry it replaces, written as a block, one key a line (write hosts as a block " +
		"first if it is written another way):"
)

// movedKeysError is one error for every moved key the config file at name
// holds, nil for none: where each moved, and github.com's complete entry as
// it must end up, to put under hosts or, when the file has an entry for
// github.com, to replace it with. That entry carries provider: github, the
// file's entry's enabled when it is true or false, and for each moved key
// the entry's own value when it is valid, else the old key's when that is.
// Only a value that passes its key's own check is printed; a value left
// out, or dropped for the entry's, is named on a line of its own, and a list
// is cut to maxMovedEntries, and says so. A key left null has no value. A
// file that is not YAML is told to move to one, with the whole block, or,
// when it holds hosts, with the entry to put there or, when they hold a
// github.com entry, to replace it with, built from it as from a YAML file's.
// An anchor on a part of
// a YAML file the steps remove that an alias elsewhere uses is named on a
// line of its own, since removing it would leave that alias undefined.
func movedKeysError(file *viper.Viper, name string) error {
	keys := file.AllKeys()
	found := map[string]movedValue{}
	var moved []string
	for _, m := range movedKeys {
		if !slices.Contains(keys, m.old) {
			continue
		}
		moved = append(moved, m.old+" is now hosts."+legacyHost+"."+m.key)
		v := movedValue{set: file.Get(m.old) != nil}
		if v.set {
			v.value, v.valid = m.check(file.GetStringSlice(m.old))
		}
		found[m.old] = v
	}
	if len(moved) == 0 {
		return nil
	}
	at, err := movedLayoutOf(file, name)
	if err != nil {
		return err
	}
	entry := gitHubEntry{Provider: github.Declaration().Name, Enabled: at.enabled}
	notes := make([]string, 0, len(at.anchors))
	for _, a := range at.anchors {
		notes = append(notes, "&"+a+" is on a part of the file these steps remove, and *"+a+
			" uses it elsewhere: first write its value in place of each *"+a)
	}
	for _, m := range movedKeys {
		place := "hosts." + legacyHost + "." + m.key
		old, fromOld := found[m.old]
		var (
			value []string
			from  string
		)
		if own, ok := at.values[m.key]; ok {
			if v, valid := m.check(list(own)); valid {
				value, from = v, "the "+legacyHost+" entry's "+m.key
			} else {
				notes = append(notes, "the "+legacyHost+" entry's "+m.key+
					" holds a value that is not valid, so the entry leaves it out")
			}
		}
		switch {
		case !fromOld || !old.set:
		case from != "":
			notes = append(notes, m.old+" is dropped, as the "+legacyHost+" entry already sets "+m.key+
				", whose value the entry keeps")
		case !old.valid:
			notes = append(notes, m.old+" holds a value that is not valid, so the entry leaves it out: set "+
				place+" yourself")
		default:
			value, from = old.value, m.old
		}
		if from == "" {
			continue
		}
		if len(value) > maxMovedEntries {
			value = value[:maxMovedEntries]
			notes = append(notes, fmt.Sprintf("%s has more than %d entries, so the entry holds its first %d: "+
				"add the rest to %s yourself", from, maxMovedEntries, maxMovedEntries, place))
		}
		*entry.field(m.key) = &value
	}
	how, indent, printed := putEntry, 2, any(map[string]gitHubEntry{legacyHost: entry})
	switch {
	case !at.yaml && file.InConfig("hosts"):
		how = ", and only a YAML configuration file (.yaml or .yml) may hold hosts; move the configuration in " +
			name + " to a YAML file, without them, writing hosts as a block, one host a line, and put this entry " +
			"under its hosts: key:"
		if at.entry {
			how = ", and only a YAML configuration file (.yaml or .yml) may hold hosts; move the configuration in " +
				name + " to a YAML file, without them, writing hosts as a block, one host a line, and replace the " +
				legacyHost + " entry under its hosts: key with this one:"
		}
	case !at.yaml:
		how = ", and only a YAML configuration file (.yaml or .yml) may hold hosts; move the configuration in " +
			name + " to a YAML file, without them, and add to it:"
		indent, printed = 0, map[string]map[string]gitHubEntry{"hosts": {legacyHost: entry}}
	case at.entry:
		how = replaceEntry
	}
	block, err := yamlLines(printed, indent)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("in %s, %s; %s is read only when the hosts block names it\nthese keys moved under hosts.%s%s",
		name, strings.Join(moved, ", "), legacyHost, legacyHost, how)
	lines := append([]string{text}, block...)
	return fmt.Errorf("%w: %s", errInvalidConfig, strings.Join(append(lines, notes...), "\n"))
}

// movedVariables fails on each variable of a moved key that is set, to
// anything: ignored, it would silently change who can wake a session. No
// value of one is printed.
func movedVariables() error {
	var errs []error
	for _, m := range movedKeys {
		if _, set := os.LookupEnv(m.variable()); set {
			errs = append(errs, fmt.Errorf("%w: %s is no longer read; set hosts.%s.%s in the configuration file",
				errInvalidConfig, m.variable(), legacyHost, m.key))
		}
	}
	return errors.Join(errs...)
}
