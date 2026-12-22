package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// AdvisorySpace is the space of a repository's security advisories, each
// named by its GHSA id.
const AdvisorySpace = "advisory"

// ghsaPattern is a GHSA id in any case: GHSA and three groups of four
// characters of GitHub's alphabet.
var ghsaPattern = regexp.MustCompile(`^(?i)ghsa(-[23456789cfghjmpqrvwx]{4}){3}$`)

// ghsaLen is a GHSA id's length in bytes.
const ghsaLen = len("GHSA-xxxx-xxxx-xxxx")

// CanonicalGHSA reports whether s is a GHSA id, without regard to case, and
// returns it as GitHub writes it: "GHSA-" and the rest in lower case.
func CanonicalGHSA(s string) (string, bool) {
	// (?i) also folds non-ASCII runes such as U+017F into the pattern, so
	// the byte length keeps every match ASCII and the slice below exact.
	if len(s) != ghsaLen || !ghsaPattern.MatchString(s) {
		return "", false
	}
	return "GHSA-" + strings.ToLower(s[len("GHSA-"):]), true
}

// isCanonicalGHSA reports whether s is a GHSA id in canonical case.
func isCanonicalGHSA(s string) bool {
	c, ok := CanonicalGHSA(s)
	return ok && c == s
}

// advisoryID is an advisory's node id: its repository's node id and its
// GHSA id, joined by "/".
func advisoryID(repoID, ghsa string) string { return repoID + "/" + ghsa }

// SplitAdvisoryID splits an advisory's node id, its repository's node id
// and its canonical GHSA id joined by "/". ok is false for any other node
// id, a repository's node id holding "/" included.
func SplitAdvisoryID(id string) (repoID, ghsa string, ok bool) {
	i := strings.IndexByte(id, '/')
	if i <= 0 || !isCanonicalGHSA(id[i+1:]) {
		return "", "", false
	}
	return id[:i], id[i+1:], true
}

// advisoryRef reads owner, repo and id as an advisory on host, refusing the
// owner "orgs", under which GitHub keeps an organisation's pages.
func advisoryRef(host, owner, repo, id string) (forge.ThreadRef, bool) {
	ghsa, ok := CanonicalGHSA(id)
	if !ok || !ValidOwner(owner) || strings.EqualFold(owner, "orgs") || !ValidRepoName(repo) {
		return forge.ThreadRef{}, false
	}
	return forge.ThreadRef{Host: host, Repo: owner + "/" + repo, Space: AdvisorySpace, Ident: ghsa}, true
}

// validAdvisoryRef reports whether t names an advisory as GitHub could:
// on github.com, OWNER/REPO, no number, and a GHSA id in canonical case.
func validAdvisoryRef(t forge.ThreadRef) bool {
	owner, name, ok := strings.Cut(t.Repo, "/")
	return strings.EqualFold(t.Host, DefaultHost) && ok && ValidOwner(owner) && ValidRepoName(name) &&
		t.Number == 0 && isCanonicalGHSA(t.Ident)
}

// advisoryRepositoryFields selects what an advisory's detection needs of
// its repository.
const advisoryRepositoryFields = `{ id nameWithOwner url }`

// advisoryResolveQuery reads the viewer's login and the repository an
// advisory is named under.
const advisoryResolveQuery = `query($owner: String!, $name: String!) {
  viewer { login }
  repository(owner: $owner, name: $name) ` + advisoryRepositoryFields + `
}`

// advisoryRepository is a repository as advisoryRepositoryFields reads it.
type advisoryRepository struct {
	ID            string `json:"id"`
	NameWithOwner string `json:"nameWithOwner"`
	URL           string `json:"url"`
}

// advisoryUser is a user as an advisory names one: by login alone.
type advisoryUser struct {
	Login string `json:"login"`
}

// advisory is what the client decodes of a repository security advisory.
// It has a field for nothing else the advisory holds, so its summary,
// description and every other text never become a value.
type advisory struct {
	GHSAID             string         `json:"ghsa_id"`
	State              string         `json:"state"`
	UpdatedAt          time.Time      `json:"updated_at"`
	CreatedAt          time.Time      `json:"created_at"`
	Comments           int            `json:"comments"`
	Author             *advisoryUser  `json:"author"`
	CollaboratingUsers []advisoryUser `json:"collaborating_users"`
	PrivateFork        *struct {
		NodeID string `json:"node_id"`
	} `json:"private_fork"`
}

// advisoryStates maps the states GitHub's REST API gives an advisory to
// the declared ones.
var advisoryStates = map[string]string{
	"triage":    "TRIAGE",
	"draft":     "DRAFT",
	"published": "PUBLISHED",
	"closed":    "CLOSED",
	"withdrawn": "WITHDRAWN",
}

// resolveAdvisory reads the advisory ref names: its repository's node id,
// current name and host from one GraphQL query with the viewer's login, and
// then the advisory itself with one REST GET under that name.
func (c *Client) resolveAdvisory(ctx context.Context, ref forge.ThreadRef) (forge.Detection, error) {
	if !validAdvisoryRef(ref) {
		return forge.Detection{}, fmt.Errorf("resolving %s: not an advisory's name", ref)
	}
	repo, host, viewer, err := c.advisoryRepository(ctx, ref.Repo)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	owner, name, _ := splitRepo(repo.NameWithOwner)
	var a advisory
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/security-advisories/" + ref.Ident
	if _, err = c.getRESTHeader(ctx, path, nil, &a); err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	d, err := a.detection(ref.Ident, viewer)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	d.Ref = forge.ThreadRef{Host: host, Repo: repo.NameWithOwner, Space: AdvisorySpace, Ident: ref.Ident}
	d.NodeID, d.RepoID = advisoryID(repo.ID, ref.Ident), repo.ID
	return d, nil
}

// advisoryRepository reads the repository path names, with the host its
// url gives and the viewer's login. A repository GitHub does not show is
// forge.ErrNotFound; one with no node id, a node id holding "/", or a name
// GitHub could not give is forge.ErrMalformed.
func (c *Client) advisoryRepository(ctx context.Context, path string) (repo advisoryRepository, host, viewer string, err error) {
	owner, name, _ := splitRepo(path)
	data, gqlErrs, err := c.graphQL(ctx, advisoryResolveQuery, map[string]any{"owner": owner, "name": name})
	if err != nil {
		return advisoryRepository{}, "", "", err
	}
	if len(gqlErrs) > 0 {
		errs := make([]error, len(gqlErrs))
		for i, e := range gqlErrs {
			errs[i] = e.err()
		}
		return advisoryRepository{}, "", "", errors.Join(errs...)
	}
	var out struct {
		Viewer     advisoryUser        `json:"viewer"`
		Repository *advisoryRepository `json:"repository"`
	}
	if json.Unmarshal(data, &out) != nil {
		return advisoryRepository{}, "", "", fmt.Errorf("%w: undecodable response", forge.ErrMalformed)
	}
	if out.Repository == nil {
		return advisoryRepository{}, "", "", fmt.Errorf("repository %w", forge.ErrNotFound)
	}
	repo = *out.Repository
	u, urlErr := url.Parse(repo.URL)
	o, n, named := splitRepo(repo.NameWithOwner)
	if urlErr != nil || u.Host == "" || repo.ID == "" || strings.Contains(repo.ID, "/") ||
		!named || !ValidOwner(o) || !ValidRepoName(n) {
		return advisoryRepository{}, "", "", fmt.Errorf("%w: repository", forge.ErrMalformed)
	}
	return repo, u.Host, out.Viewer.Login, nil
}

// detection is the Detection a decoded advisory gives, its reference and
// identity aside, for the viewer; asked is the canonical id that was read.
// Its id must be asked's, its state one of GitHub's five, and both times
// present.
func (a *advisory) detection(asked, viewer string) (forge.Detection, error) {
	if got, ok := CanonicalGHSA(a.GHSAID); !ok || got != asked {
		return forge.Detection{}, fmt.Errorf("%w: advisory id is not the one requested", forge.ErrMalformed)
	}
	state, ok := advisoryStates[a.State]
	if !ok {
		return forge.Detection{}, fmt.Errorf("%w: advisory state", forge.ErrMalformed)
	}
	if a.CreatedAt.IsZero() || a.UpdatedAt.IsZero() {
		return forge.Detection{}, fmt.Errorf("%w: advisory times", forge.ErrMalformed)
	}
	d := forge.Detection{Kind: forge.Advisory, State: state, UpdatedAt: a.UpdatedAt, CreatedAt: a.CreatedAt}
	d.ViewerIsAuthor = a.Author != nil && a.Author.Login != "" && strings.EqualFold(a.Author.Login, viewer)
	if a.PrivateFork != nil {
		d.ForkRepoID = a.PrivateFork.NodeID
	}
	return d, nil
}
