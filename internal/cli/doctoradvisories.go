package cli

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// advisoryAccess ends the warning for bound advisories the daemon could not
// read, after a reason an access failure gives.
const advisoryAccess = "; GitHub documents that reading them takes a classic token with repo, which can also " +
	"write, or repository_advisories:read, or a fine-grained token with read access to them, and an account that " +
	"administers the repository, is its security manager or collaborates on the advisory"

// accessReasons are the forge.Failure strings a read the token or the account
// may not make fails with.
var accessReasons = []string{
	forge.Failure{Reason: forge.ReasonNotFound}.String(),
	forge.Failure{Reason: forge.ReasonStatus, Status: http.StatusUnauthorized}.String(),
	forge.Failure{Reason: forge.ReasonStatus, Status: http.StatusForbidden}.String(),
	forge.Failure{Reason: forge.ReasonStatus, Status: http.StatusNotFound}.String(),
}

// The token scopes line's details for github.com's token while advisories
// are bound there: after the write scopes of a token that reads them, and
// for a token that does not.
const (
	advisoryWriteScopes = "; claude-notify only reads, but has been tried only with a classic token with repo: " +
		"GitHub documents reading unpublished security advisories with repository_advisories:read or with a " +
		"fine-grained token's read access to them, neither of which writes, and that a caller without write " +
		"access to an unpublished advisory is shown none of its comments"
	advisoryNoScope = "cannot read unpublished security advisories: GitHub documents that a classic token needs " +
		"repo, which can also write, or repository_advisories:read"
)

// advisoryScopes is the token scopes line's detail for github.com's token,
// with writes its reduced write scopes and reads whether it reads
// advisories, while advisories are bound there: a token that can write is
// told so whether or not it reads them.
func advisoryScopes(writes []string, reads bool) (result, detail string) {
	canWrite := "can write (" + strings.Join(writes, ", ") + ")"
	switch {
	case !reads && len(writes) > 0:
		return checkWarn, canWrite + ", though claude-notify only reads, and " + advisoryNoScope
	case !reads:
		return checkWarn, advisoryNoScope
	case len(writes) > 0:
		return checkWarn, canWrite + advisoryWriteScopes
	}
	return checkOK, "read-only"
}

// readsAdvisories reports whether scopes, a classic token's as the boundary
// reduced them (a colon becomes a dash), hold repo or a scope GitHub names
// for repository security advisories.
func readsAdvisories(scopes []string) bool {
	return slices.ContainsFunc(scopes, func(s string) bool {
		return s == "repo" || strings.HasPrefix(s, "repository_advisories-")
	})
}

// boundAdvisories returns the daemon's count of the advisories bound on
// github.com, from hosts, its status; ok is false when none is bound.
func boundAdvisories(hosts []daemon.HostStatus) (k daemon.KindStatus, ok bool) {
	for i := range hosts {
		if !isLegacy(hosts[i].Host) {
			continue
		}
		for _, k := range hosts[i].Kinds {
			if k.Kind == int(forge.Advisory) && k.Bound > 0 {
				return k, true
			}
		}
	}
	return daemon.KindStatus{}, false
}

// checkAdvisories words k, the count of the advisories bound on github.com:
// all read, or a warning for those that could not be read and one for those
// read short, in that order. A count below zero counts as none.
func checkAdvisories(k daemon.KindStatus) []check {
	const name = "advisories"
	if k.Unread <= 0 && k.Partial <= 0 {
		return []check{{name, checkOK, fmt.Sprintf("%d bound, all read", k.Bound)}}
	}
	var out []check
	if k.Unread > 0 {
		detail := fmt.Sprintf("%d of %d bound advisories could not be read (%s)", k.Unread, k.Bound, failureWord(k.Reason))
		if slices.Contains(accessReasons, k.Reason) {
			detail += advisoryAccess
		}
		out = append(out, check{name, checkWarn, detail})
	}
	if k.Partial > 0 {
		out = append(out, check{name, checkWarn, fmt.Sprintf("%d of %d bound advisories show fewer comments than "+
			"they count; the token may not see unpublished comments", k.Partial, k.Bound)})
	}
	return out
}

// failureArgument is what may follow a reason word in a forge.Failure's
// string: a status code, or a GraphQL type.
var failureArgument = map[forge.Reason]*regexp.Regexp{
	forge.ReasonStatus:  regexp.MustCompile(`^\d{1,3}$`),
	forge.ReasonGraphQL: regexp.MustCompile(`^([A-Z_]{1,64}|` + forge.UnclassifiedType + `)$`),
}

// failureWord is s, a reason the daemon answered, as it is when it reads as
// a forge.Failure's string, and otherwise reduced as a name.
func failureWord(s string) string {
	word, arg, hasArg := strings.Cut(s, " ")
	reason := forge.Reason(word)
	switch {
	case !slices.Contains(forge.Reasons(), reason):
	case !hasArg && reason != forge.ReasonStatus:
		return s
	case hasArg && failureArgument[reason] != nil && failureArgument[reason].MatchString(arg):
		return s
	}
	return reduced(s)
}
