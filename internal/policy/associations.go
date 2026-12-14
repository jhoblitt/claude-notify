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
// every entry that is not one of decl's standings, AnyAccount or AnyBot.
// Entries match without regard to case. An empty list is valid.
func ParseWakeList(decl forge.Declaration, entries []string) ([]string, error) {
	standings := make([]string, len(decl.Standings))
	for i, s := range decl.Standings {
		standings[i] = s.Value
	}
	declared := strings.Join(standings, ", ")
	vocabulary := slices.Concat(standings, []string{AnyAccount, AnyBot})
	out := make([]string, 0, len(entries))
	var errs []error
	for _, e := range entries {
		i := slices.IndexFunc(vocabulary, func(v string) bool { return strings.EqualFold(v, e) })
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
