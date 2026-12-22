package github

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// AdvisorySpace is the space of a repository's security advisories, each
// named by its GHSA id.
const AdvisorySpace = "advisory"

// AdvisoryCollaborator is the standing of a comment's author whom the
// advisory names as its creator or as a collaborating user.
const AdvisoryCollaborator = "ADVISORY_COLLABORATOR"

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

// advisoryComment is what the client decodes of a comment on an advisory.
// It has a field for nothing else the comment holds, so its body never
// becomes a value.
type advisoryComment struct {
	ID                int64     `json:"id"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
	AuthorAssociation string    `json:"author_association"`
	User              *restUser `json:"user"`
}

// advisoryPage is one page of an advisory's comments as its last 200 gave
// it, and that answer's ETag.
type advisoryPage struct {
	etag     string
	comments []advisoryComment
}

// advisoryRead is what the last whole read of an advisory decoded: the
// advisory and the ETag of its last 200, each page of its comments the
// advisory's count spans, unless it counts more than one sweep reads, and
// the viewer's login. It is never changed once kept, so Content may read it
// unlocked.
type advisoryRead struct {
	etag     string
	advisory advisory
	pages    []advisoryPage
	tooMany  bool
	viewer   string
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
// then the advisory itself with one REST GET under that name, whose answer
// sets the REST budget and, rate-limited, holds advisory reads and is
// forge.ErrDeferred. While advisory reads are held it makes no request and
// is forge.ErrDeferred; the floor does not apply.
func (c *Client) resolveAdvisory(ctx context.Context, ref forge.ThreadRef) (forge.Detection, error) {
	if !validAdvisoryRef(ref) {
		return forge.Detection{}, fmt.Errorf("resolving %s: not an advisory's name", ref)
	}
	if c.held() {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w: %w", ref, forge.ErrDeferred, errHeld)
	}
	repo, host, viewer, err := c.advisoryRepository(ctx, ref.Repo)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	owner, name, _ := splitRepo(repo.NameWithOwner)
	var a advisory
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/security-advisories/" + ref.Ident
	ans, err := c.getRESTConditional(ctx, path, nil, "", &a)
	if c.noteAnswer(ans.Status, ans.Header) {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w: %w: %w", ref, forge.ErrDeferred, errHeld, err)
	}
	if err != nil {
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
	if host, err = repo.host(); err != nil {
		return advisoryRepository{}, "", "", err
	}
	return repo, host, out.Viewer.Login, nil
}

// host returns the host r's url names, refusing as forge.ErrMalformed a
// repository with no node id, a node id holding "/", or a name or url
// GitHub could not give.
func (r advisoryRepository) host() (string, error) {
	u, urlErr := url.Parse(r.URL)
	o, n, named := splitRepo(r.NameWithOwner)
	if urlErr != nil || u.Host == "" || r.ID == "" || strings.Contains(r.ID, "/") ||
		!named || !ValidOwner(o) || !ValidRepoName(n) {
		return "", fmt.Errorf("%w: repository", forge.ErrMalformed)
	}
	return u.Host, nil
}

// advisorySite is where a detection query found an advisory: its
// repository, as named now, on the host the repository's url gives, read
// by viewer.
type advisorySite struct {
	repo   advisoryRepository
	host   string
	viewer string
}

// decodeSite decodes the repository node raw a detection query gave for the
// repository id repoID, read by viewer. A null node is forge.ErrNotFound;
// one of another id or of no viewer is forge.ErrMalformed.
func decodeSite(raw json.RawMessage, repoID, viewer string) (advisorySite, error) {
	if isNull(raw) {
		return advisorySite{}, fmt.Errorf("repository %w", forge.ErrNotFound)
	}
	var repo advisoryRepository
	if json.Unmarshal(raw, &repo) != nil {
		return advisorySite{}, fmt.Errorf("%w: repository", forge.ErrMalformed)
	}
	host, err := repo.host()
	switch {
	case err != nil:
		return advisorySite{}, err
	case repo.ID != repoID:
		return advisorySite{}, fmt.Errorf("%w: repository id is not the one requested", forge.ErrMalformed)
	case viewer == "":
		return advisorySite{}, fmt.Errorf("%w: no viewer", forge.ErrMalformed)
	}
	return advisorySite{repo: repo, host: host, viewer: viewer}, nil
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

// maxAdvisoryRequests is the most advisory requests, an advisory's GET and
// the GETs of its comments' pages, one Detect call makes.
const maxAdvisoryRequests = 100

// commentsPerPage is the most comments GitHub serves on a page.
const commentsPerPage = 100

// errTooManyComments fails an advisory whose comments span more pages than
// one Detect call reads beside its GET.
var errTooManyComments = errors.New("more comments than one sweep reads")

// errNotStarted abandons a read whose advisory shows more pages than the
// requests left.
var errNotStarted = errors.New("advisory read not started")

// commentPages is how many pages count comments span, at least one.
func commentPages(count int) int { return max(1, (count+commentsPerPage-1)/commentsPerPage) }

// cost is how many requests reading the advisory takes by r, its last read:
// its GET and each page its count spans, its GET alone when that is more
// than one call reads, and two when it was never read.
func (r *advisoryRead) cost() int {
	switch {
	case r == nil:
		return 2
	case r.tooMany:
		return 1
	}
	return 1 + len(r.pages)
}

// readAdvisories completes the detection in out of each advisory sites
// holds, with at most maxAdvisoryRequests requests. It takes them least
// recently read first, by when each one's last read ended, kept or failed,
// those never read first and ties in the order of out, and reads one only
// when its cost fits the requests left, reporting any other with the error
// its last finished read failed with, else as its last whole read found it,
// with no error, or with forge.ErrDeferred when it has none. Every
// advisory is deferred (deferral), with no request, while the REST budget
// is below the client's floor as the call starts, and each one reached
// while advisory reads are held. When ctx ends, or an answer is
// rate-limited, the read in flight and every one not yet made are deferred
// and keep their place, so the next call reads them first; a deferral
// leaves an advisory's memory and last failure as they were. It then keeps
// each read that completed and forgets every advisory nodeIDs does not
// name.
func (c *Client) readAdvisories(ctx context.Context, nodeIDs []string, out []forge.Detection, sites map[string]advisorySite) {
	c.mu.Lock()
	last := make(map[string]*advisoryRead, len(sites))
	ended := make(map[string]uint64, len(sites))
	failed := make(map[string]error, len(sites))
	for id := range sites {
		last[id], ended[id], failed[id] = c.advisories[id], c.ended[id], c.failed[id]
	}
	c.mu.Unlock()
	// unread reports the advisory at out[i] that this call does not read: by
	// the error its last read failed with, else as its last whole read found
	// it.
	unread := func(i int, id, ghsa string, site advisorySite) {
		if err := failed[id]; err != nil {
			out[i] = forge.Detection{NodeID: id, Err: err}
			return
		}
		out[i] = last[id].report(id, ghsa, site)
	}
	var order []int
	for i := range out {
		if _, ok := sites[out[i].NodeID]; ok {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(ended[out[a].NodeID], ended[out[b].NodeID])
	})

	left := maxAdvisoryRequests
	fresh := map[string]*advisoryRead{}
	var finished []string
	var stop error
	if c.belowFloor() {
		stop = errBelowFloor
	}
	for _, i := range order {
		id := out[i].NodeID
		_, ghsa, _ := SplitAdvisoryID(id)
		site, prev := sites[id], last[id]
		if stop == nil && c.held() {
			stop = errHeld
		}
		if stop != nil {
			out[i] = deferral(id, stop)
			continue
		}
		if prev.cost() > left {
			unread(i, id, ghsa, site)
			continue
		}
		read, spent, err := c.readAdvisory(ctx, ghsa, site, prev, left)
		left -= spent
		switch {
		case err != nil && ctx.Err() != nil:
			stop = ctx.Err()
			out[i] = deferral(id, stop)
			continue
		case errors.Is(err, errHeld):
			stop = errHeld
			out[i] = deferral(id, err)
			continue
		case errors.Is(err, errNotStarted):
			unread(i, id, ghsa, site)
			continue
		case err != nil:
			out[i] = forge.Detection{NodeID: id, Err: fmt.Errorf("reading advisory %s: %w", id, err)}
			failed[id] = out[i].Err
		default:
			fresh[id] = read
			out[i] = read.detection(id, ghsa, site)
			failed[id] = nil
		}
		finished = append(finished, id)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range finished {
		c.reads++
		ended[id] = c.reads
	}
	kept := map[string]*advisoryRead{}
	keptEnded := map[string]uint64{}
	keptFailed := map[string]error{}
	for _, id := range nodeIDs {
		if r := cmp.Or(fresh[id], c.advisories[id]); r != nil {
			kept[id] = r
		}
		if n := cmp.Or(ended[id], c.ended[id]); n != 0 {
			keptEnded[id] = n
		}
		err, ok := failed[id]
		if !ok {
			err = c.failed[id]
		}
		if err != nil {
			keptFailed[id] = err
		}
	}
	c.advisories, c.ended, c.failed = kept, keptEnded, keptFailed
}

// deferral is the detection of the advisory id whose read this call did not
// make or finish, for cause: deferred, so the daemon puts it off rather
// than telling it unreadable, and carrying cause, for the debug line.
func deferral(id string, cause error) forge.Detection {
	return forge.Detection{NodeID: id, Err: fmt.Errorf("reading advisory %s: %w: %w", id, forge.ErrDeferred, cause)}
}

// report is the detection of an advisory this call did not read: as r, its
// last read, found it, or forge.ErrDeferred when it was never read.
func (r *advisoryRead) report(id, ghsa string, site advisorySite) forge.Detection {
	if r == nil {
		return forge.Detection{NodeID: id, Err: fmt.Errorf("reading advisory %s: %w", id, forge.ErrDeferred)}
	}
	return r.detection(id, ghsa, site)
}

// readAdvisory reads the advisory ghsa at site with at most left requests,
// each conditional on what prev, its last read, holds: its GET and, unless
// it counts more comments than one call reads, each page its count spans,
// keeping what a 304 left unchanged from prev. It returns the read and how
// many requests it made; errHeld, with the answer's error, when an answer
// was rate-limited; and errNotStarted, discarding the advisory's answer,
// when that answer shows more pages than the requests left.
func (c *Client) readAdvisory(ctx context.Context, ghsa string, site advisorySite, prev *advisoryRead, left int) (*advisoryRead, int, error) {
	owner, name, _ := splitRepo(site.repo.NameWithOwner)
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/security-advisories/" + ghsa
	read := &advisoryRead{viewer: site.viewer}
	var etag string
	if prev != nil {
		etag = prev.etag
	}
	ans, err := c.getRESTConditional(ctx, path, nil, etag, &read.advisory)
	if c.noteAnswer(ans.Status, ans.Header) {
		return nil, 1, fmt.Errorf("%w: %w", errHeld, err)
	}
	if err != nil {
		return nil, 1, err
	}
	read.etag = ans.ETag
	if ans.Status == http.StatusNotModified {
		read.etag, read.advisory = prev.etag, prev.advisory
	}
	if _, err = read.advisory.detection(ghsa, site.viewer); err != nil {
		return nil, 1, err
	}
	pages := commentPages(read.advisory.Comments)
	switch {
	case pages >= maxAdvisoryRequests:
		read.tooMany = true
		return read, 1, nil
	case pages >= left:
		return nil, 1, errNotStarted
	}
	read.pages = make([]advisoryPage, pages)
	for p := range pages {
		var was *advisoryPage
		if prev != nil && p < len(prev.pages) {
			was = &prev.pages[p]
		}
		if read.pages[p], err = c.readCommentPage(ctx, path, p+1, was); err != nil {
			return nil, 2 + p, err
		}
	}
	return read, 1 + pages, nil
}

// readCommentPage reads page page of the comments of the advisory at path,
// conditional on was, the page as it was last read, which a 304 keeps. A
// comment without an id above zero or a creation time is
// forge.ErrMalformed; a rate-limited answer is errHeld.
func (c *Client) readCommentPage(ctx context.Context, path string, page int, was *advisoryPage) (advisoryPage, error) {
	var etag string
	if was != nil {
		etag = was.etag
	}
	var got advisoryPage
	query := url.Values{"per_page": {strconv.Itoa(commentsPerPage)}, "page": {strconv.Itoa(page)}}
	ans, err := c.getRESTConditional(ctx, path+"/comments", query, etag, &got.comments)
	if c.noteAnswer(ans.Status, ans.Header) {
		return advisoryPage{}, fmt.Errorf("%w: %w", errHeld, err)
	}
	if err != nil {
		return advisoryPage{}, err
	}
	if ans.Status == http.StatusNotModified {
		return *was, nil
	}
	for _, cm := range got.comments {
		switch {
		case cm.ID <= 0:
			return advisoryPage{}, fmt.Errorf("%w: comment without an id", forge.ErrMalformed)
		case cm.CreatedAt.IsZero():
			return advisoryPage{}, fmt.Errorf("%w: comment without a creation time", forge.ErrMalformed)
		}
	}
	got.etag = ans.ETag
	return got, nil
}

// comments returns the comments r read, in the list's order.
func (r *advisoryRead) comments() []advisoryComment {
	var out []advisoryComment
	for _, p := range r.pages {
		out = append(out, p.comments...)
	}
	return out
}

// detection is the Detection of the advisory ghsa, node id id, as r read
// it, named as site names its repository now.
func (r *advisoryRead) detection(id, ghsa string, site advisorySite) forge.Detection {
	if r.tooMany {
		return forge.Detection{NodeID: id, Err: fmt.Errorf("reading advisory %s: %w", id, errTooManyComments)}
	}
	d, err := r.advisory.detection(ghsa, r.viewer)
	if err != nil {
		return forge.Detection{NodeID: id, Err: fmt.Errorf("reading advisory %s: %w", id, err)}
	}
	d.Ref = forge.ThreadRef{Host: site.host, Repo: site.repo.NameWithOwner, Space: AdvisorySpace, Ident: ghsa}
	d.NodeID, d.RepoID = id, site.repo.ID
	comments := r.comments()
	d.Fingerprint, d.Partial = fingerprint(comments), len(comments) < r.advisory.Comments
	return d
}

// fingerprintTime is RFC 3339 in UTC to the nanosecond, every digit
// written.
const fingerprintTime = "2006-01-02T15:04:05.000000000Z07:00"

// fingerprint is the lower-case hex SHA-256 of comments, each as its id and
// update time on a line, in order, and then their count. It is built from
// decoded values alone, so a read after a restart gives the same one.
func fingerprint(comments []advisoryComment) string {
	h := sha256.New()
	for _, cm := range comments {
		fmt.Fprintf(h, "%d %s\n", cm.ID, cm.UpdatedAt.UTC().Format(fingerprintTime))
	}
	fmt.Fprintf(h, "count %d\n", len(comments))
	return hex.EncodeToString(h.Sum(nil))
}

// advisoryContent answers Content of the advisory d names, with no
// request, from what Detect last read of it: its last window comments,
// oldest first, each author's standing judged against the advisory as last
// read, so a page a 304 kept follows a change in its collaborators, and how
// many were read. An advisory Detect holds no whole read of is
// forge.ErrDeferred.
func (c *Client) advisoryContent(d forge.Detection, window int) (forge.Content, error) {
	c.mu.Lock()
	r := c.advisories[d.NodeID]
	c.mu.Unlock()
	if r == nil || r.tooMany {
		return forge.Content{}, fmt.Errorf("reading content of %s: %w", d.Ref, forge.ErrDeferred)
	}
	comments := r.comments()
	shown := comments[max(0, len(comments)-window):]
	out := forge.Content{
		Items:    make([]forge.Item, 0, len(shown)),
		Totals:   map[forge.ItemKind]int{forge.Comment: len(comments)},
		Overflow: len(comments) > window,
	}
	for _, cm := range shown {
		out.Items = append(out.Items, cm.item(r.viewer, &r.advisory))
	}
	slices.SortStableFunc(out.Items, func(a, b forge.Item) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// item is cm, a comment on a, as a comment item: its author's standing
// AdvisoryCollaborator when a names them as its creator or a collaborating
// user, else their association; edited when updated after it was created.
func (cm advisoryComment) item(viewer string, a *advisory) forge.Item {
	it := forge.Item{ID: strconv.FormatInt(cm.ID, 10), Kind: forge.Comment, CreatedAt: cm.CreatedAt}
	it.Actor.Standing = known(cm.AuthorAssociation, Associations)
	if cm.User != nil {
		it.Actor.Login, it.Actor.IsViewer, it.Actor.IsBot = cm.User.Login, strings.EqualFold(cm.User.Login, viewer), cm.User.Type == "Bot"
		if a.collaborates(cm.User.Login) {
			it.Actor.Standing = AdvisoryCollaborator
		}
	}
	if cm.UpdatedAt.After(cm.CreatedAt) {
		it.EditedAt = cm.UpdatedAt
	}
	return it
}

// collaborates reports whether login, compared without regard to case, is
// a's creator's or one of its collaborating users'.
func (a *advisory) collaborates(login string) bool {
	if login == "" {
		return false
	}
	if a.Author != nil && strings.EqualFold(a.Author.Login, login) {
		return true
	}
	return slices.ContainsFunc(a.CollaboratingUsers, func(u advisoryUser) bool { return strings.EqualFold(u.Login, login) })
}
