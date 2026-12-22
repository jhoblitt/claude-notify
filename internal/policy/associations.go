package policy

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The entries a wake list may hold besides a provider's standings.
const (
	// AnyAccount allows every account that is not a bot and not the
	// developer's own, whatever its standing.
	AnyAccount = "ANY"
	// AnyBot allows accounts the provider types as bots and the bot-logins.
	AnyBot = "BOT"
)

// ErrInvalidAssociation reports a wake list entry outside the vocabulary.
var ErrInvalidAssociation = errors.New("invalid wake association")

// ParseWakeList returns entries in the spelling decl declares, AnyAccount
// and AnyBot, without duplicates, in their first order, or an error naming
// every entry that is not one of decl's standings, AnyAccount or AnyBot. A
// standing decl marks Wakes is no entry: its authors wake whatever the list
// holds. An entry matches a value whose upper case is its own. An empty
// list is valid.
func ParseWakeList(decl forge.Declaration, entries []string) ([]string, error) {
	standings := make([]string, 0, len(decl.Standings))
	for _, s := range decl.Standings {
		if !s.Wakes {
			standings = append(standings, s.Value)
		}
	}
	declared := strings.Join(standings, ", ")
	vocabulary := slices.Concat(standings, []string{AnyAccount, AnyBot})
	// Upper case, not case folding, is v0.6.0's match; the two differ for a
	// few letters, such as the dotless i.
	upper := make([]string, len(vocabulary))
	for i, v := range vocabulary {
		upper[i] = strings.ToUpper(v)
	}
	out := make([]string, 0, len(entries))
	var errs []error
	for _, e := range entries {
		i := slices.Index(upper, strings.ToUpper(e))
		if i < 0 {
			errs = append(errs, fmt.Errorf("%w: %q is not one of %s, %s or %s",
				ErrInvalidAssociation, e, declared, AnyAccount, AnyBot))
			continue
		}
		if !slices.Contains(out, vocabulary[i]) {
			out = append(out, vocabulary[i])
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}
