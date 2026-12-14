package forge

import (
	"fmt"
	"regexp"
)

// MaxScopes is the most scopes, and the most write scopes, an account keeps.
const MaxScopes = 64

var (
	accountPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._\[\]-]{0,254}$`)
	idPattern       = regexp.MustCompile(`^[A-Za-z0-9_=:/.+-]{1,255}$`)
	commitPattern   = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
	hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// ValidAccount reports whether login can be an account's login on some
// forge: a letter, digit or underscore, then up to 254 of those, '.', '-',
// '[' and ']'.
func ValidAccount(login string) bool {
	return accountPattern.MatchString(login)
}

// ValidID reports whether id can be a provider's id for a subject or a
// repository: 1 to 255 letters, digits and "_=:/.+-", which GitHub's node
// ids and ids such as gid://gitlab/MergeRequest/1 are.
func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

// ValidCommit reports whether oid is no commit, or a commit id of 7 to 64
// hexadecimal digits.
func ValidCommit(oid string) bool {
	return oid == "" || commitPattern.MatchString(oid)
}

// ValidHostName reports whether h can be a host's name: letters, digits,
// dots and hyphens, neither starting nor ending with a dot or a hyphen, at
// most 253 in all.
func ValidHostName(h string) bool {
	return hostNamePattern.MatchString(h)
}

// CheckAccount returns a with at most MaxScopes scopes and write scopes, or
// an error matching ErrMalformed when ValidAccount refuses its login, the
// empty one included. The error does not quote the login.
func CheckAccount(a Account) (Account, error) {
	if !ValidAccount(a.Login) {
		return Account{}, fmt.Errorf("%w: not an account login", ErrMalformed)
	}
	a.Scopes = a.Scopes[:min(len(a.Scopes), MaxScopes)]
	a.WriteScopes = a.WriteScopes[:min(len(a.WriteScopes), MaxScopes)]
	return a, nil
}
