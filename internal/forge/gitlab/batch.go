package gitlab

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

// The batch sizes, fixed from what the disposable GitLab 16.11 scored each
// query shape (testdata/findings.md, item 3): a user's limit is 250 and a
// batch is kept to at most 200. One alias reads at most perAlias merge
// requests of one project, the most measured; a project with more takes
// another alias.
const (
	perAlias        = 50
	snapshotAliases = 2 // scored 143
	checksAliases   = 3 // scored 195
)

// maxPages is the most pages of 100 a merge request's labels or approvers
// are read in.
const maxPages = 10

// nodeIDPattern is a node id this client makes: a project's id and a merge
// request's number, neither with a leading zero.
var nodeIDPattern = regexp.MustCompile(`^gid://gitlab/Project/([1-9]\d{0,17})/merge_requests/([1-9]\d{0,9})$`)

// nodeID returns the node id of merge request iid of project.
func nodeID(project int64, iid int) string {
	return projectGID(project) + "/merge_requests/" + strconv.Itoa(iid)
}

// projectGID returns a project's global id.
func projectGID(project int64) string {
	return "gid://gitlab/Project/" + strconv.FormatInt(project, 10)
}

// parseNodeID returns the project id and the number a node id this client
// made names.
func parseNodeID(id string) (project int64, iid int, ok bool) {
	m := nodeIDPattern.FindStringSubmatch(id)
	if m == nil {
		return 0, 0, false
	}
	project, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	n, err := strconv.ParseInt(m[2], 10, 32)
	if err != nil {
		return 0, 0, false
	}
	return project, int(n), true
}

// unit is what one alias of a batched query reads: up to perAlias merge
// requests of one project, by number, and the node id of each.
type unit struct {
	project int64
	iids    []string
	ids     []string
}

// group splits ids into units: the projects in the order each first
// appears, a project's numbers in the order its ids do, each id once.
// foreign are the ids this client did not make.
func group(ids []string) (units []unit, foreign []string) {
	var order []int64
	byProject := map[int64][]string{}
	seen := map[string]bool{}
	for _, id := range ids {
		project, _, ok := parseNodeID(id)
		switch {
		case !ok:
			foreign = append(foreign, id)
			continue
		case seen[id]:
			continue
		}
		seen[id] = true
		if _, ok := byProject[project]; !ok {
			order = append(order, project)
		}
		byProject[project] = append(byProject[project], id)
	}
	for _, project := range order {
		for chunk := range slices.Chunk(byProject[project], perAlias) {
			u := unit{project: project, ids: chunk}
			for _, id := range chunk {
				_, iid, _ := parseNodeID(id)
				u.iids = append(u.iids, strconv.Itoa(iid))
			}
			units = append(units, u)
		}
	}
	return units, foreign
}

// aliasedDocument returns a query of the fields top and one alias per unit,
// a0 to a<n-1>, each reading its project by id ($p<i>) and that project's
// merge requests by number ($i<i>) through the fragment named fragment,
// whose text the document ends with.
func aliasedDocument(n int, top, fragment, fragmentText string) string {
	var b strings.Builder
	b.WriteString("query(")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "$p%d: [ID!]!, $i%d: [String!]!", i, i)
	}
	b.WriteString(") {\n")
	if top != "" {
		b.WriteString("  " + top + "\n")
	}
	for i := range n {
		fmt.Fprintf(&b, "  a%d: projects(ids: $p%d) { nodes { id fullPath mergeRequests(iids: $i%d) { nodes { ...%s } } } }\n",
			i, i, i, fragment)
	}
	b.WriteString("}\n" + fragmentText)
	return b.String()
}

// aliasedVariables returns the variables of aliasedDocument for units.
func aliasedVariables(units []unit) map[string]any {
	vars := make(map[string]any, 2*len(units))
	for i, u := range units {
		vars["p"+strconv.Itoa(i)] = []string{projectGID(u.project)}
		vars["i"+strconv.Itoa(i)] = u.iids
	}
	return vars
}

// read is one Detect or Checks call's batches. Once a request of it was
// refused (refusal), it sends nothing more, and what is left carries that
// refusal.
type read struct {
	refused  error
	firstErr error
	anyOK    bool
}

// refusal reports whether err is a request the read must not follow with
// another: one the pace refused, one refused while the host is held back,
// or one whose context has ended.
func refusal(ctx context.Context, err error) bool {
	return errors.Is(err, pace.ErrNoSlot) || errors.Is(err, pace.ErrHeldBack) || ctx.Err() != nil
}

// stopped returns the refusal the read stopped at, if any, first noting an
// ended context as one.
func (r *read) stopped(ctx context.Context) error {
	if r.refused == nil && ctx.Err() != nil {
		r.refused = fmt.Errorf("the read's context ended: %w", ctx.Err())
	}
	return r.refused
}

// note records a request's error: the first one, and a refusal.
func (r *read) note(ctx context.Context, err error) {
	if r.firstErr == nil {
		r.firstErr = err
	}
	if r.refused == nil && refusal(ctx, err) {
		r.refused = err
	}
}

// batch sends units through send, or, once the read stopped, fails them
// with the refusal unsent. An answer that reported a GraphQL error is sent
// again once as two halves, since a complexity error is told apart only by
// its message, which is never read; a half that fails again, and a batch of
// one unit, fail.
func (r *read) batch(ctx context.Context, units []unit, send func([]unit) error, fail func([]unit, error)) {
	if err := r.stopped(ctx); err != nil {
		r.settle(ctx, units, err, fail)
		return
	}
	err := send(units)
	if errors.Is(err, errGraphQL) && len(units) > 1 {
		half := (len(units) + 1) / 2
		for _, part := range [][]unit{units[:half], units[half:]} {
			if stop := r.stopped(ctx); stop != nil {
				r.settle(ctx, part, stop, fail)
				continue
			}
			r.settle(ctx, part, send(part), fail)
		}
		return
	}
	r.settle(ctx, units, err, fail)
}

// settle records how units' batch ended, failing them with err when it is
// not nil.
func (r *read) settle(ctx context.Context, units []unit, err error, fail func([]unit, error)) {
	if err == nil {
		r.anyOK = true
		return
	}
	r.note(ctx, err)
	fail(units, err)
}

// batchFailed is the error of a merge request whose batch failed with err.
func batchFailed(err error) error {
	return fmt.Errorf("%w: %w", forge.ErrBatchFailed, err)
}
