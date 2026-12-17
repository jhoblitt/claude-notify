package cli

import (
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// gitHubToken is why a token setting does not apply to github.com.
const gitHubToken = "its token comes from gh, or from " + github.TokenEnv

// gitHubAddress is why an address setting does not apply to github.com.
const gitHubAddress = "its address is fixed, and GitHub Enterprise is not supported"

// gitHubRefused are the host keys a github entry may not hold, each with
// why.
var gitHubRefused = map[string]string{
	"token-env":           gitHubToken,
	"token-file":          gitHubToken,
	"web":                 gitHubAddress,
	"api":                 gitHubAddress,
	"ca-file":             "it is reached with the system's certificates",
	"requests-per-minute": "its pace is GitHub's own budget",
}

// parseGitHubHost fills s, github.com's entry, from values, its keys with
// a value, as decl, GitHub's declaration, has them read, and returns why it
// cannot be used: a key that does not apply, a wake list entry decl does
// not declare, or a list entry GitHub could not name.
func parseGitHubHost(s *hostSettings, decl forge.Declaration, values map[string]*yaml.Node) (reasons []string) {
	for _, key := range hostKeys {
		if why, refused := gitHubRefused[key]; refused && values[key] != nil {
			reasons = append(reasons, fmt.Sprintf("%s does not apply to %s: %s", key, legacyHost, why))
		}
	}
	s.Web = legacyTableHost().Web
	for _, l := range []struct {
		key string
		dst *[]string
	}{{"wake-logins", &s.WakeLogins}, {"bot-logins", &s.BotLogins}} {
		if v, ok := values[l.key]; ok {
			*l.dst = list(v)
		}
		for _, login := range *l.dst {
			if !github.ValidLogin(login) {
				reasons = append(reasons, fmt.Sprintf("%s entry %q is not a GitHub login", l.key, login))
			}
		}
	}
	if v, ok := values["trusted"]; ok {
		s.Trusted = list(v)
	}
	for _, t := range s.Trusted {
		if !validGitHubTrusted(t) {
			reasons = append(reasons, fmt.Sprintf("trusted entry %q is not an owner or owner/name", t))
		}
	}
	s.Wake = slices.Clone(decl.DefaultWake)
	if v, ok := values["wake"]; ok {
		wake, err := policy.ParseWakeList(decl, list(v))
		if err != nil {
			reasons = append(reasons, "wake: "+err.Error())
		}
		s.Wake = wake
	}
	return reasons
}

// validGitHubTrusted reports whether r is a GitHub owner or owner/name.
func validGitHubTrusted(r string) bool {
	owner, name, hasName := strings.Cut(r, "/")
	return github.ValidOwner(owner) && (!hasName || github.ValidRepoName(name))
}
