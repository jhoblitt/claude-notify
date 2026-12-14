package github

import (
	"math"
	"regexp"
	"strings"
)

// maxLogin is the longest GitHub login, without a "[bot]" suffix.
const maxLogin = 39

// loginPattern is a GitHub login: letters, digits and single hyphens, not
// at either end; an app's bot account adds "[bot]".
var loginPattern = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9])*(?:\[bot\])?$`)

// ValidLogin reports whether login has the shape of a GitHub login.
func ValidLogin(login string) bool {
	return loginPattern.MatchString(login) && len(strings.TrimSuffix(login, "[bot]")) <= maxLogin
}

// repoNamePattern is a GitHub repository's name.
var repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// ValidOwner reports whether owner can be a GitHub user or organization.
func ValidOwner(owner string) bool {
	return ValidLogin(owner) && !strings.HasSuffix(owner, "[bot]")
}

// ValidRepoName reports whether name can be a GitHub repository's name.
func ValidRepoName(name string) bool {
	return repoNamePattern.MatchString(name) && name != "." && name != ".."
}

// ValidRef reports whether repo is owner/name and number a thread number,
// as GitHub could name them.
func ValidRef(repo string, number int) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && ValidOwner(owner) && ValidRepoName(name) && number > 0 && number <= math.MaxInt32
}
