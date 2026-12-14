package github

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// defaultAPI is github.com's API root.
const defaultAPI = "https://api.github.com"

// maxRef caps a reference's length before it is parsed.
const maxRef = 512

var numberPattern = regexp.MustCompile(`^[1-9]\d{0,9}$`)

// Provider is GitHub as a forge.Provider.
type Provider struct{}

var (
	_ forge.Provider = (*Provider)(nil)
	_ forge.Client   = (*Client)(nil)
)

// New returns the GitHub provider.
func New() *Provider { return &Provider{} }

// Declaration returns GitHub's declaration.
func (*Provider) Declaration() forge.Declaration { return Declaration() }

// Recognize reads a pull request or issue URL under one of hosts' web
// bases, with or without anything after the number, or OWNER/REPO#N, which
// names github.com and is read only when github.com is among hosts. A URL
// is judged on its path as written, so an escaped character is refused
// rather than decoded into a different reference.
func (*Provider) Recognize(s string, hosts []forge.Host) (forge.ThreadRef, bool) {
	if len(s) > maxRef {
		return forge.ThreadRef{}, false
	}
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		u, err := url.Parse(s)
		if err != nil || u.User != nil {
			return forge.ThreadRef{}, false
		}
		for _, h := range hosts {
			if ref, ok := recognizeURL(u, h); ok {
				return ref, true
			}
		}
		return forge.ThreadRef{}, false
	}
	for _, h := range hosts {
		if strings.EqualFold(h.Name, DefaultHost) {
			return recognizeShort(s, h.Name)
		}
	}
	return forge.ThreadRef{}, false
}

// recognizeURL reads u as a thread on h: its scheme and host are the web
// base's, its path starts with the base's path prefix, and what follows is
// OWNER/REPO/pull/N or OWNER/REPO/issues/N.
func recognizeURL(u *url.URL, h forge.Host) (forge.ThreadRef, bool) {
	base, err := url.Parse(h.Web)
	if err != nil || h.Web == "" || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return forge.ThreadRef{}, false
	}
	rest, ok := strings.CutPrefix(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/")+"/")
	if !ok {
		return forge.ThreadRef{}, false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 4 || (parts[2] != "pull" && parts[2] != "issues") {
		return forge.ThreadRef{}, false
	}
	return threadRef(h.Name, parts[0], parts[1], parts[3])
}

// recognizeShort reads s as OWNER/REPO#N on host.
func recognizeShort(s, host string) (forge.ThreadRef, bool) {
	name, number, ok := strings.Cut(s, "#")
	if !ok {
		return forge.ThreadRef{}, false
	}
	owner, repo, ok := strings.Cut(name, "/")
	if !ok {
		return forge.ThreadRef{}, false
	}
	return threadRef(host, owner, repo, number)
}

func threadRef(host, owner, repo, number string) (forge.ThreadRef, bool) {
	if !forge.ValidOwner(owner) || !forge.ValidRepoName(repo) || !numberPattern.MatchString(number) {
		return forge.ThreadRef{}, false
	}
	n, err := strconv.Atoi(number)
	if err != nil || n > math.MaxInt32 {
		return forge.ThreadRef{}, false
	}
	return forge.ThreadRef{Host: host, Repo: owner + "/" + repo, Number: n}, true
}

// ValidRef reports whether t names a pull request or issue as GitHub could:
// OWNER/REPO, a thread number, and the empty space.
func (*Provider) ValidRef(t forge.ThreadRef) bool {
	return forge.ValidRef(t.Repo, t.Number) && t.Space == ""
}

// DerivedGroups splits paths into the requests of one backport search.
func (*Provider) DerivedGroups(paths []string) [][]string {
	return forge.BackportGroups(paths)
}

// TokenSource returns h.Token, or, when that is nil, the token from the
// environment or from gh, run through h.Run.
func (*Provider) TokenSource(h forge.HostConfig) forge.TokenSource {
	if h.Token != nil {
		return h.Token
	}
	return GHTokenSource(h.Run)
}

// Client returns a client for h. Only github.com has a default API root;
// another host without one is forge.ErrUnsupportedHost.
func (p *Provider) Client(h forge.HostConfig) (forge.Client, error) {
	api := h.API
	if api == "" {
		if !strings.EqualFold(h.Name, DefaultHost) {
			return nil, forge.ErrUnsupportedHost
		}
		api = defaultAPI
	}
	return NewClient(h.HTTP, api, p.TokenSource(h)), nil
}
