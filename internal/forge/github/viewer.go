package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Viewer is the account the token belongs to.
type Viewer struct {
	// Login is a valid GitHub login, otherwise as GitHub sent it.
	Login string
	// Scopes are the token's OAuth scopes, as GitHub sent them.
	// ScopesKnown is false when GitHub reported none, as it does for a
	// fine-grained token.
	Scopes      []string
	ScopesKnown bool
}

// Viewer reads the token's account and scopes with a GET of /user. A
// login that is not a GitHub login is forge.ErrMalformed.
func (c *Client) Viewer(ctx context.Context) (Viewer, error) {
	var user struct {
		Login string `json:"login"`
	}
	header, err := c.getRESTHeader(ctx, "/user", nil, &user)
	if err != nil {
		return Viewer{}, fmt.Errorf("reading the GitHub account: %w", err)
	}
	if !forge.ValidLogin(user.Login) {
		return Viewer{}, fmt.Errorf("reading the GitHub account: %w: not a GitHub login", forge.ErrMalformed)
	}
	v := Viewer{Login: user.Login}
	if values, ok := header["X-Oauth-Scopes"]; ok {
		v.ScopesKnown = true
		for _, line := range values {
			for s := range strings.SplitSeq(line, ",") {
				if s = strings.TrimSpace(s); s != "" {
					v.Scopes = append(v.Scopes, s)
				}
			}
		}
	}
	return v, nil
}
