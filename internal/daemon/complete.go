package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// completion is what completing a thread named by its identifier alone
// found: the path it completed, and the repository ids of the bound threads
// in that thread's private fork, one of which a read of the thread must
// name as its private fork. The zero completion is a request's that named
// its path.
type completion struct {
	repo  string
	forks []string
}

// complete fills in the path of a thread body names by its identifier
// alone, from nothing but the bindings: those, of any session and either
// role, on the body's host, the legacy host when it names none, whose path
// the host's provider reads as that thread's private fork. With none it is
// refused as no_repository, and with such bindings under the forks of more
// than one path, compared without case, as ambiguous_repository; a body
// with no path and no identifier, or a number beside it, and one on a host
// whose provider knows no private fork, as bad_body; one on a host not in
// the table, as wrong_host. It reads nothing, and a refusal names nothing
// it found. A body naming its path is returned as it is.
func (d *Daemon) complete(ctx context.Context, body ThreadBody) (ThreadBody, completion, string) {
	if body.Repo != "" {
		return body, completion{}, ""
	}
	if body.Ident == "" || body.Number != 0 {
		return body, completion{}, OutcomeBadBody
	}
	h := d.legacy()
	if body.Host != "" {
		h = d.host(body.Host)
	}
	if h == nil {
		return body, completion{}, OutcomeWrongHost
	}
	if !h.forking() {
		return body, completion{}, OutcomeBadBody
	}
	var c completion
	for _, b := range d.deps.Store.Bindings() {
		if !strings.EqualFold(b.Thread.Host, h.Name) {
			continue
		}
		subject, ok := h.forkSubject(ctx, b.Thread.Repo)
		if !ok || subject.Space != body.Space || subject.Ident != body.Ident {
			continue
		}
		switch {
		case c.repo == "":
			c.repo = subject.Repo
		case !strings.EqualFold(c.repo, subject.Repo):
			return body, completion{}, OutcomeAmbiguousRepository
		}
		c.forks = append(c.forks, b.RepoID)
	}
	if c.repo == "" {
		return body, completion{}, OutcomeNoRepository
	}
	body.Repo = c.repo
	return body, c, ""
}

// resolveCompleted is resolve, and for a name c completed, the proof that
// the name is right: the thread read names, as its private fork, the
// repository of a bound thread the completion found there. A thread its
// host does not show under that name, and one that names no such fork, are
// refused as no_repository, the word complete answers a missing fork with.
func (d *Daemon) resolveCompleted(ctx context.Context, body ThreadBody, c completion) (
	det forge.Detection, outcome string,
) {
	det, outcome = d.resolve(ctx, body)
	switch {
	case c.repo == "":
		return det, outcome
	case outcome == OutcomeNotFound:
		return forge.Detection{}, OutcomeNoRepository
	case outcome != "":
		return forge.Detection{}, outcome
	case det.ForkRepoID == "" || !slices.Contains(c.forks, det.ForkRepoID):
		d.log.DebugContext(ctx, "thread named by its identifier alone does not name the bound thread's repository "+
			"as its private fork", slog.String("thread", d.threadName(det.Ref)))
		return forge.Detection{}, OutcomeNoRepository
	}
	return det, ""
}

// carried adds to resp, a success answering a request whose name c
// completed, the path c completed; any other response is returned as it
// is.
func (c completion) carried(resp control.Response) control.Response {
	if !resp.OK || c.repo == "" {
		return resp
	}
	var res BindResult
	if len(resp.Body) > 0 && json.Unmarshal(resp.Body, &res) != nil {
		return resp
	}
	res.Repo = c.repo
	return reply(resp.Outcome, res)
}
