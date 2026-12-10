package policy

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The entries a wake-associations list may hold besides GitHub's author
// associations.
const (
	// AnyAccount allows every account that is not a bot and not the
	// developer's own, whatever its association.
	AnyAccount = "ANY"
	// AnyBot allows accounts GitHub types as bots and the bot-logins.
	AnyBot = "BOT"
)

// ErrInvalidAssociation reports a wake-associations entry outside the
// vocabulary.
var ErrInvalidAssociation = errors.New("invalid wake association")

// DefaultWakeAssociations returns the starting list: a repository's
// owner, its members and its collaborators.
func DefaultWakeAssociations() []string {
	return []string{"OWNER", "MEMBER", "COLLABORATOR"}
}

// ParseWakeAssociations returns entries in upper case without duplicates,
// in their first order, or an error naming every entry that is not one of
// forge.Associations, AnyAccount or AnyBot. Entries match without regard
// to case. An empty list is valid.
func ParseWakeAssociations(entries []string) ([]string, error) {
	out := make([]string, 0, len(entries))
	var errs []error
	for _, e := range entries {
		u := strings.ToUpper(e)
		if u != AnyAccount && u != AnyBot && !slices.Contains(forge.Associations, u) {
			errs = append(errs, fmt.Errorf("%w: %q is not one of %s, %s or %s",
				ErrInvalidAssociation, e, strings.Join(forge.Associations, ", "), AnyAccount, AnyBot))
			continue
		}
		if !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}
