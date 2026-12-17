package gitlab

import (
	"context"
	"fmt"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// memberRelations are every way a user can be a project's member on GitLab
// 16.11, a group the project is shared with included.
const memberRelations = `[DIRECT, INHERITED, DESCENDANTS, INVITED_GROUPS, SHARED_INTO_ANCESTORS]`

// memberQuery reads the first page of a project's members whose names
// match a login, and whether that login is a bot; memberPageQuery a later
// page of the members.
const (
	memberQuery = `query($path: ID!, $login: String!) {
  user(username: $login) { bot }
  project(fullPath: $path) { projectMembers(search: $login, relations: ` + memberRelations + `, first: 100) {
    pageInfo { hasNextPage endCursor } nodes { accessLevel { integerValue } user { username } } } }
}`
	memberPageQuery = `query($path: ID!, $login: String!, $after: String!) {
  project(fullPath: $path) { projectMembers(search: $login, relations: ` + memberRelations + `, first: 100, after: $after) {
    pageInfo { hasNextPage endCursor } nodes { accessLevel { integerValue } user { username } } } }
}`
)

// maxMemberPages is the most pages of a member search a lookup reads: three
// pages of 100 hold every member whose name holds any login but a common
// substring.
const maxMemberPages = 3

// standingOf maps an access level to the declared standing; any other
// level, minimal access included, is no membership.
func standingOf(level int) string {
	switch level {
	case 50:
		return "OWNER"
	case 40:
		return "MAINTAINER"
	case 30:
		return "DEVELOPER"
	case 20:
		return "REPORTER"
	case 15:
		return "PLANNER"
	case 10:
		return "GUEST"
	}
	return "NONE"
}

type accessLevel struct {
	IntegerValue int `json:"integerValue"`
}

type memberNodeUser struct {
	Username string `json:"username"`
}

// memberNode is one member the search found; its user may be null.
type memberNode struct {
	AccessLevel *accessLevel    `json:"accessLevel"`
	User        *memberNodeUser `json:"user"`
}

type memberConnection struct {
	PageInfo *nextPage     `json:"pageInfo"`
	Nodes    []*memberNode `json:"nodes"`
}

type memberProject struct {
	ProjectMembers *memberConnection `json:"projectMembers"`
}

type memberUser struct {
	Bot bool `json:"bot"`
}

// memberAnswer is the first page's answer; its user and project may be
// null.
type memberAnswer struct {
	User    *memberUser    `json:"user"`
	Project *memberProject `json:"project"`
}

// memberPageAnswer is a later page's answer.
type memberPageAnswer struct {
	Project *memberProject `json:"project"`
}

// highest returns the highest access level among p's members named login
// without regard to case, at least best. A member whose user is null names
// nobody, so it is not login.
func (p *memberProject) highest(login string, best int) int {
	for _, n := range p.ProjectMembers.Nodes {
		if n.User != nil && strings.EqualFold(n.User.Username, login) {
			best = max(best, n.AccessLevel.IntegerValue)
		}
	}
	return best
}

// Member looks up login's standing on the project at path, the highest
// access level of a member whose username is login without regard to case
// (the search also matches parts of other names), and whether login is a
// bot. A user that does not exist, or a project GitLab does not show, is
// forge.ErrNotFound; a search with more than maxMemberPages pages, and a
// malformed answer, fail.
func (c *Client) Member(ctx context.Context, path, login string) (forge.Membership, error) {
	if !forge.ValidPath(path) || !forge.ValidAccount(login) {
		return forge.Membership{}, fmt.Errorf("looking up a member: %w", forge.ErrNotFound)
	}
	var first memberAnswer
	vars := map[string]any{"path": path, "login": login}
	if err := c.queryStrict(ctx, memberQuery, vars, &first); err != nil {
		return forge.Membership{}, fmt.Errorf("looking up a member: %w", err)
	}
	switch {
	case first.User == nil:
		return forge.Membership{}, fmt.Errorf("looking up a member: the user: %w", forge.ErrNotFound)
	case first.Project == nil:
		return forge.Membership{}, fmt.Errorf("looking up a member: the project: %w", forge.ErrNotFound)
	}
	project := first.Project
	best := 0
	for page := 1; ; page++ {
		best = project.highest(login, best)
		cursor, more, err := project.ProjectMembers.PageInfo.next()
		switch {
		case err != nil:
			return forge.Membership{}, fmt.Errorf("looking up a member: %w", err)
		case !more:
			return forge.Membership{Standing: standingOf(best), Bot: first.User.Bot}, nil
		case page == maxMemberPages:
			return forge.Membership{}, fmt.Errorf("looking up a member: a search of more than %d pages", maxMemberPages)
		}
		var next memberPageAnswer
		vars := map[string]any{"path": path, "login": login, "after": cursor}
		if err := c.queryStrict(ctx, memberPageQuery, vars, &next); err != nil {
			return forge.Membership{}, fmt.Errorf("looking up a member: %w", err)
		}
		project = next.Project
	}
}
