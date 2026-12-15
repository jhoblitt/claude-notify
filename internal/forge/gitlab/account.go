package gitlab

import (
	"context"
	"fmt"
	"slices"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// readScopes are the token scopes that grant only reading.
var readScopes = []string{"read_api", "read_user", "read_repository", "read_registry"}

// Account reads the token's account with a GET of /v4/user, and its scopes
// with a GET of /v4/personal_access_tokens/self. A login that is not an
// account's is forge.ErrMalformed. Any answer but the token's scopes, such
// as the 404 a token other than a personal access token may get, leaves
// ScopesKnown false; a scopes read that got no answer fails the account
// read.
func (c *Client) Account(ctx context.Context) (forge.Account, error) {
	var user struct {
		Username string `json:"username"`
	}
	if _, err := c.get(ctx, "/v4/user", nil, &user); err != nil {
		return forge.Account{}, fmt.Errorf("reading the GitLab account: %w", err)
	}
	if !forge.ValidAccount(user.Username) {
		return forge.Account{}, fmt.Errorf("reading the GitLab account: %w: not an account login", forge.ErrMalformed)
	}
	a := forge.Account{Login: user.Username}
	var token struct {
		Scopes *[]string `json:"scopes"`
	}
	_, err := c.get(ctx, "/v4/personal_access_tokens/self", nil, &token)
	if err != nil && !answered(err) {
		return forge.Account{}, fmt.Errorf("reading the GitLab token's scopes: %w", err)
	}
	if known := err == nil && token.Scopes != nil; !known {
		return a, nil
	}
	a.Scopes, a.ScopesKnown = *token.Scopes, true
	for _, s := range a.Scopes {
		if !slices.Contains(readScopes, s) {
			a.WriteScopes = append(a.WriteScopes, s)
		}
	}
	return a, nil
}
