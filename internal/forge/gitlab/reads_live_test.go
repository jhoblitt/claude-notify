//go:build gitlab

package gitlab_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gstruct"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// actor makes the writes a live spec needs as one of the instance's
// accounts, through the API with its own token; the provider's client
// never writes.
type actor struct {
	http  *http.Client
	api   string
	token string
	// sudo, when set, is the account root's token acts as.
	sudo string
}

func newActor(env map[string]string, who string) actor {
	GinkgoHelper()
	token, err := os.ReadFile(env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_"+who])
	Expect(err).NotTo(HaveOccurred())
	return actor{http: liveHTTP(env["CLAUDE_NOTIFY_GITLAB_CA"]), api: env["CLAUDE_NOTIFY_GITLAB_API"] + "/v4", token: strings.TrimSpace(string(token))}
}

// do sends method path with body as JSON and decodes the answer into out.
func (a actor) do(ctx context.Context, method, path string, body, out any) {
	GinkgoHelper()
	var r io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		Expect(err).NotTo(HaveOccurred())
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.api+path, r)
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	if a.sudo != "" {
		req.Header.Set("Sudo", a.sudo)
	}
	resp, err := a.http.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer func() { Expect(resp.Body.Close()).To(Succeed()) }()
	raw, err := io.ReadAll(resp.Body)
	Expect(err).NotTo(HaveOccurred())
	Expect(resp.StatusCode).To(BeNumerically("<", 300), "%s %s: %s", method, path, raw)
	if out != nil {
		Expect(json.Unmarshal(raw, out)).To(Succeed())
	}
}

type discussion struct {
	ID    string `json:"id"`
	Notes []struct {
		ID int64 `json:"id"`
	} `json:"notes"`
}

// commentGID returns the global id GitLab gives the comment numbered id.
func commentGID(ctx context.Context, c *gitlab.Client, project int64, iid int, id int64) string {
	GinkgoHelper()
	var raw struct {
		Projects struct {
			Nodes []struct {
				MergeRequests struct {
					Nodes []struct {
						Notes struct {
							Nodes []struct {
								ID string `json:"id"`
							} `json:"nodes"`
						} `json:"notes"`
					} `json:"nodes"`
				} `json:"mergeRequests"`
			} `json:"nodes"`
		} `json:"projects"`
	}
	Expect(c.QueryVars(ctx, `query($p: [ID!]!, $i: [String!]!) { projects(ids: $p) { nodes { mergeRequests(iids: $i) { nodes {
		notes(filter: ONLY_COMMENTS, first: 100) { nodes { id } } } } } } }`,
		map[string]any{"p": []string{fmt.Sprintf("gid://gitlab/Project/%d", project)}, "i": []string{strconv.Itoa(iid)}}, &raw)).To(Succeed())
	for _, n := range raw.Projects.Nodes[0].MergeRequests.Nodes[0].Notes.Nodes {
		if strings.HasSuffix(n.ID, "/"+strconv.FormatInt(id, 10)) {
			return n.ID
		}
	}
	Fail("no such comment")
	return ""
}

var _ = Describe("reading merge requests on the disposable GitLab", Ordered, Label("integration", "gitlab"), func() {
	var (
		env                     map[string]string
		c                       *gitlab.Client
		alice, bob              actor
		project                 int64
		iid                     int
		mrPath, sha, node, path string
		ref                     forge.ThreadRef
	)

	BeforeAll(func(ctx SpecContext) {
		env = liveEnv()
		client, err := gitlab.New().Client(forge.HostConfig{
			Name: "localhost", Web: env["CLAUDE_NOTIFY_GITLAB_WEB"], API: env["CLAUDE_NOTIFY_GITLAB_API"],
			HTTP: liveHTTP(env["CLAUDE_NOTIFY_GITLAB_CA"]), Token: tokenFile(env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY"]),
		})
		Expect(err).NotTo(HaveOccurred())
		c = as[*gitlab.Client](client)
		alice, bob = newActor(env, "ALICE"), newActor(env, "BOB")

		path = "grp/sub/app"
		var p struct {
			ID int64 `json:"id"`
		}
		alice.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(path), nil, &p)
		project = p.ID
		branch := fmt.Sprintf("live-%d", time.Now().UnixNano())
		alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/repository/commits", project), map[string]any{
			"branch": branch, "start_branch": "main", "commit_message": "a file for the live specs",
			"actions": []map[string]any{{"action": "create", "file_path": branch + ".txt", "content": "one\ntwo\n"}},
		}, nil)
		var mr struct {
			IID int    `json:"iid"`
			SHA string `json:"sha"`
		}
		alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/merge_requests", project), map[string]any{
			"source_branch": branch, "target_branch": "main", "title": "live specs",
		}, &mr)
		iid, sha = mr.IID, mr.SHA
		mrPath = fmt.Sprintf("/projects/%d/merge_requests/%d", project, iid)
		node = fmt.Sprintf("gid://gitlab/Project/%d/merge_requests/%d", project, iid)
		ref = forge.ThreadRef{Host: "localhost", Repo: path, Space: gitlab.Space, Number: iid}
	})

	contentOf := func(ctx SpecContext, d forge.Detection) forge.Content {
		GinkgoHelper()
		ct, err := c.Content(ctx, d, 50)
		Expect(err).NotTo(HaveOccurred())
		return ct
	}
	detect := func(ctx SpecContext) forge.Detection {
		GinkgoHelper()
		ds, _, err := c.Detect(ctx, []string{node})
		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).NotTo(HaveOccurred())
		return ds[0]
	}

	// System notes must not crowd a comment out of the window: GitLab
	// filters the notes before it takes the last n.
	It("reads the window of comments after the filter, not of all notes", func(ctx SpecContext) {
		branch := fmt.Sprintf("live-window-%d", time.Now().UnixNano())
		alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/repository/commits", project), map[string]any{
			"branch": branch, "start_branch": "main", "commit_message": "a file for the window spec",
			"actions": []map[string]any{{"action": "create", "file_path": branch + ".txt", "content": "one\n"}},
		}, nil)
		var other struct {
			IID int `json:"iid"`
		}
		alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/merge_requests", project), map[string]any{
			"source_branch": branch, "target_branch": "main", "title": "window",
		}, &other)
		otherPath := fmt.Sprintf("/projects/%d/merge_requests/%d", project, other.IID)
		var comment struct {
			ID int64 `json:"id"`
		}
		bob.do(ctx, http.MethodPost, otherPath+"/notes", map[string]any{"body": "the one comment"}, &comment)
		const window = 2
		for i := range window + 1 {
			title := "window"
			if i%2 == 0 {
				title = "Draft: window"
			}
			alice.do(ctx, http.MethodPut, otherPath, map[string]any{"title": title}, nil)
		}
		var raw struct {
			Projects struct {
				Nodes []struct {
					MergeRequests struct {
						Nodes []struct {
							Notes struct {
								Nodes []struct {
									System bool `json:"system"`
								} `json:"nodes"`
							} `json:"notes"`
						} `json:"nodes"`
					} `json:"mergeRequests"`
				} `json:"nodes"`
			} `json:"projects"`
		}
		Expect(c.QueryVars(ctx, `query($p: [ID!]!, $i: [String!]!, $n: Int!) { projects(ids: $p) { nodes {
			mergeRequests(iids: $i) { nodes { notes(last: $n) { nodes { system } } } } } } }`,
			map[string]any{
				"p": []string{fmt.Sprintf("gid://gitlab/Project/%d", project)}, "i": []string{strconv.Itoa(other.IID)}, "n": window,
			}, &raw)).To(Succeed())
		unfiltered := raw.Projects.Nodes[0].MergeRequests.Nodes[0].Notes.Nodes
		Expect(unfiltered).To(HaveLen(window))
		Expect(unfiltered).To(HaveEach(HaveField("System", BeTrue())), "the newest notes without the filter are all system notes")

		d, err := c.Resolve(ctx, forge.ThreadRef{Host: "localhost", Repo: path, Space: gitlab.Space, Number: other.IID})
		Expect(err).NotTo(HaveOccurred())
		ct, err := c.Content(ctx, d, window)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveExactElements(HaveField("ID", fmt.Sprintf("gid://gitlab/Note/%d", comment.ID))))
		Expect(ct.Overflow).To(BeFalse())
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 1, forge.InlineComment: 0}))
	})

	It("resolves alice's merge request", func(ctx SpecContext) {
		d, err := c.Resolve(ctx, ref)

		Expect(err).NotTo(HaveOccurred())
		Expect(d.Ref).To(Equal(ref))
		Expect(d.NodeID).To(Equal(node))
		Expect(d.RepoID).To(Equal(fmt.Sprintf("gid://gitlab/Project/%d", project)))
		Expect(d.Kind).To(Equal(forge.Change))
		Expect(d.State).To(Equal("opened"))
		Expect(d.HeadOID).To(Equal(sha))
		Expect(d.ViewerIsAuthor).To(BeFalse())
		Expect(d.Fingerprint).To(MatchRegexp(`^[0-9a-f]{64}$`))
	})

	// The head pipeline can appear between the two reads, so they are made
	// again until nothing moved between them.
	It("detects it, as Resolve does", func(ctx SpecContext) {
		Eventually(func(g Gomega) {
			r, err := c.Resolve(ctx, ref)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(r.CreatedAt).NotTo(BeZero())
			r.CreatedAt = time.Time{}
			ds, _, err := c.Detect(ctx, []string{node})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ds[0]).To(Equal(r))
		}).WithContext(ctx).WithTimeout(time.Minute).WithPolling(time.Second).Should(Succeed())
	})

	It("reads bob's comment and alice's diff note with their standings, keeping a comment's id when a reply threads it", func(ctx SpecContext) {
		var comment struct {
			ID int64 `json:"id"`
		}
		bob.do(ctx, http.MethodPost, mrPath+"/notes", map[string]any{"body": "bob's comment " + injected}, &comment)
		var refs struct {
			DiffRefs map[string]string `json:"diff_refs"`
		}
		alice.do(ctx, http.MethodGet, mrPath, nil, &refs)
		var files []struct {
			NewPath string `json:"new_path"`
		}
		alice.do(ctx, http.MethodGet, mrPath+"/diffs", nil, &files)
		Expect(files).To(HaveLen(1))
		alice.do(ctx, http.MethodPost, mrPath+"/discussions", map[string]any{
			"body": "alice's diff note",
			"position": map[string]any{
				"position_type": "text", "base_sha": refs.DiffRefs["base_sha"], "start_sha": refs.DiffRefs["start_sha"],
				"head_sha": refs.DiffRefs["head_sha"], "new_path": files[0].NewPath, "new_line": 1,
			},
		}, nil)

		ct := contentOf(ctx, detect(ctx))

		Expect(ct.Items).To(HaveLen(2))
		Expect(ct.Items[0]).To(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
			"Kind":  Equal(forge.Comment),
			"Actor": Equal(forge.Actor{Login: "bob", Standing: "MAINTAINER"}),
			"ID":    Equal(fmt.Sprintf("gid://gitlab/Note/%d", comment.ID)),
		}))
		Expect(ct.Items[1].Kind).To(Equal(forge.InlineComment))
		Expect(ct.Items[1].Actor).To(Equal(forge.Actor{Login: "alice", Standing: "DEVELOPER"}))
		Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 1, forge.InlineComment: 1}))

		before := commentGID(ctx, c, project, iid, comment.ID)
		var discussions []discussion
		alice.do(ctx, http.MethodGet, mrPath+"/discussions", nil, &discussions)
		i := slices.IndexFunc(discussions, func(d discussion) bool { return len(d.Notes) > 0 && d.Notes[0].ID == comment.ID })
		Expect(i).To(BeNumerically(">=", 0))
		alice.do(ctx, http.MethodPost, mrPath+"/discussions/"+discussions[i].ID+"/notes", map[string]any{"body": "a reply"}, nil)

		// The reply turns the comment's class, and so its global id.
		Expect(before).To(Equal(fmt.Sprintf("gid://gitlab/Note/%d", comment.ID)))
		Expect(commentGID(ctx, c, project, iid, comment.ID)).To(Equal(fmt.Sprintf("gid://gitlab/DiscussionNote/%d", comment.ID)))
		after := contentOf(ctx, detect(ctx))
		Expect(after.Items).To(ContainElement(HaveField("ID", fmt.Sprintf("gid://gitlab/Note/%d", comment.ID))))
		Expect(after.Items).To(HaveLen(3))
	})

	It("reads bob's approval as a Review item, and its withdrawal from a complete read", func(ctx SpecContext) {
		bob.do(ctx, http.MethodPost, mrPath+"/approve", map[string]any{}, nil)

		ct := contentOf(ctx, detect(ctx))

		Expect(ct.ReviewsComplete).To(BeTrue())
		Expect(ct.Items).To(ContainElement(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
			"Kind": Equal(forge.Review), "ReviewState": Equal("approved"), "Actor": Equal(forge.Actor{Login: "bob"}),
			"CreatedAt": BeZero(),
		})))

		bob.do(ctx, http.MethodPost, mrPath+"/unapprove", map[string]any{}, nil)
		ct = contentOf(ctx, detect(ctx))

		Expect(ct.ReviewsComplete).To(BeTrue())
		Expect(ct.Items).NotTo(ContainElement(HaveField("Kind", forge.Review)))
	})

	// A reporter cannot label a merge request on GitLab 16.11: carol's PUT
	// is refused and her /label quick action is ignored. bob labels it.
	It("reads bob's label and its event, the actor's bot-ness unknown", func(ctx SpecContext) {
		label := fmt.Sprintf("live-%d", iid)
		bob.do(ctx, http.MethodPut, mrPath, map[string]any{"add_labels": label}, nil)

		d := detect(ctx)
		ct := contentOf(ctx, d)

		Expect(d.Labels).To(ContainElement(label))
		Expect(ct.Events).To(ContainElement(forge.Event{
			Kind: forge.Labeled, Name: label, Actor: forge.Actor{Login: "bob", BotUnknown: true},
		}))
	})

	It("reads the failing pipeline's jobs, the allowed failure not among the failing", func(ctx SpecContext) {
		ci := gitlab.Declaration().CI
		var hc forge.HeadChecks
		Eventually(func(g Gomega) {
			d := detect(ctx)
			g.Expect(d.Rollup).To(Equal("FAILED"))
			res, err := c.Checks(ctx, []forge.Detection{d})
			g.Expect(err).NotTo(HaveOccurred())
			hc = res[node]
			g.Expect(hc.Err).NotTo(HaveOccurred())
			for _, ch := range hc.Checks {
				g.Expect(ci.Running(ch)).To(BeFalse())
			}
		}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

		Expect(hc.HeadOID).To(Equal(sha))
		Expect(hc.Incomplete).To(BeFalse())
		var failing []string
		names := map[string]forge.CheckClass{}
		for _, ch := range hc.Checks {
			names[ch.Name] = ci.Classify(ch)
			if ci.Classify(ch) == forge.CheckFailed {
				failing = append(failing, ch.Name)
			}
		}
		Expect(failing).To(Equal([]string{"failing"}))
		Expect(names).To(Equal(map[string]forge.CheckClass{
			"passing": forge.CheckPassed, "failing": forge.CheckFailed, "allowed-to-fail": forge.CheckPassed,
			"manual": forge.CheckPassed, "on-failure": forge.CheckPassed,
		}))
	})

	It("looks up each account's membership", func(ctx SpecContext) {
		var botUser struct {
			Username string `json:"username"`
		}
		newActor(env, "BOT").do(ctx, http.MethodGet, "/user", nil, &botUser)

		for login, want := range map[string]forge.Membership{
			"notify": {Standing: "DEVELOPER"}, "alice": {Standing: "DEVELOPER"}, "bob": {Standing: "MAINTAINER"},
			"carol": {Standing: "REPORTER"}, "dave": {Standing: "NONE"}, botUser.Username: {Standing: "MAINTAINER", Bot: true},
		} {
			m, err := c.Member(ctx, path, login)
			Expect(err).NotTo(HaveOccurred(), login)
			Expect(m).To(Equal(want), login)
		}
		_, err := c.Member(ctx, path, "nosuchuser")
		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	It("keeps every query shape at its full batch size within a complexity of 200", func(ctx SpecContext) {
		var own struct {
			ID int64 `json:"id"`
		}
		alice.do(ctx, http.MethodGet, "/projects/"+url.PathEscape("notify/own"), nil, &own)
		gids := []string{
			fmt.Sprintf("gid://gitlab/Project/%d", project), fmt.Sprintf("gid://gitlab/Project/%d", own.ID),
			fmt.Sprintf("gid://gitlab/Project/%d", project),
		}
		iids := make([]string, gitlab.PerAlias)
		for i := range iids {
			iids[i] = strconv.Itoa(i + 1)
		}
		aliased := func(n int) map[string]any {
			vars := map[string]any{}
			for i := range n {
				vars["p"+strconv.Itoa(i)] = []string{gids[i]}
				vars["i"+strconv.Itoa(i)] = iids
			}
			return vars
		}
		one := map[string]any{"p": []string{gids[0]}, "i": []string{strconv.Itoa(iid)}}
		// The page queries need cursors GitLab made: a made-up approvers
		// cursor is answered with a 500.
		bob.do(ctx, http.MethodPost, mrPath+"/approve", map[string]any{}, nil)
		DeferCleanup(func(ctx SpecContext) { bob.do(ctx, http.MethodPost, mrPath+"/unapprove", map[string]any{}, nil) })
		var cursors struct {
			Projects struct {
				Nodes []struct {
					MergeRequests struct {
						Nodes []struct {
							Labels, ApprovedBy struct {
								PageInfo struct {
									EndCursor string `json:"endCursor"`
								} `json:"pageInfo"`
							}
						} `json:"nodes"`
					} `json:"mergeRequests"`
				} `json:"nodes"`
			} `json:"projects"`
		}
		Expect(c.QueryVars(ctx, `query($p: [ID!]!, $i: [String!]!) {
  projects(ids: $p) { nodes { mergeRequests(iids: $i) { nodes {
    labels(first: 1) { pageInfo { endCursor } } approvedBy(first: 1) { pageInfo { endCursor } } } } } }
}`, map[string]any{"p": one["p"], "i": one["i"]}, &cursors)).To(Succeed())
		var members struct {
			Project struct {
				ProjectMembers struct {
					PageInfo struct {
						EndCursor string `json:"endCursor"`
					} `json:"pageInfo"`
				} `json:"projectMembers"`
			} `json:"project"`
		}
		Expect(c.QueryVars(ctx, gitlab.MemberQuery, map[string]any{"path": path, "login": "a"}, &members)).To(Succeed())
		Expect(members.Project.ProjectMembers.PageInfo.EndCursor).NotTo(BeEmpty())
		mr := cursors.Projects.Nodes[0].MergeRequests.Nodes[0]
		Expect(mr.Labels.PageInfo.EndCursor).NotTo(BeEmpty())
		Expect(mr.ApprovedBy.PageInfo.EndCursor).NotTo(BeEmpty())
		withCursor := func(cursor string) map[string]any {
			return map[string]any{"p": one["p"], "i": one["i"], "after": cursor}
		}
		for name, q := range map[string]struct {
			doc  string
			vars map[string]any
		}{
			"snapshot":    {gitlab.SnapshotQuery(gitlab.SnapshotAliases), aliased(gitlab.SnapshotAliases)},
			"checks":      {gitlab.ChecksQuery(gitlab.ChecksAliases), aliased(gitlab.ChecksAliases)},
			"resolve":     {gitlab.ResolveQuery, map[string]any{"path": path, "iid": strconv.Itoa(iid)}},
			"content":     {gitlab.ContentQuery, map[string]any{"p": one["p"], "i": one["i"], "n": forge.MaxWindow}},
			"labels":      {gitlab.LabelsPageQuery, withCursor(mr.Labels.PageInfo.EndCursor)},
			"approvers":   {gitlab.ApproversPageQuery, withCursor(mr.ApprovedBy.PageInfo.EndCursor)},
			"member":      {gitlab.MemberQuery, map[string]any{"path": path, "login": "alice"}},
			"member page": {gitlab.MemberPageQuery, map[string]any{"path": path, "login": "a", "after": members.Project.ProjectMembers.PageInfo.EndCursor}},
		} {
			var out struct {
				QueryComplexity struct {
					Score int `json:"score"`
				} `json:"queryComplexity"`
				Projects struct {
					Nodes []struct {
						MergeRequests struct {
							Nodes []struct {
								IID string `json:"iid"`
							} `json:"nodes"`
						} `json:"mergeRequests"`
					} `json:"nodes"`
				} `json:"projects"`
			}
			// The client selects no score; the spec asks for it beside the
			// document's own fields.
			scored := strings.Replace(q.doc, "{\n", "{\n  queryComplexity { score }\n", 1)
			Expect(scored).To(ContainSubstring("queryComplexity"), name)
			Expect(c.QueryVars(ctx, scored, q.vars, &out)).To(Succeed(), name)
			fmt.Fprintf(GinkgoWriter, "complexity of %s: %d\n", name, out.QueryComplexity.Score)
			Expect(out.QueryComplexity.Score).To(And(BeNumerically(">", 0), BeNumerically("<=", 200)), name)
			// The client checks that a read of one merge request answered
			// that one, so each such document must ask for its number.
			if name == "content" || name == "labels" || name == "approvers" {
				Expect(out.Projects.Nodes).To(HaveLen(1), name)
				Expect(out.Projects.Nodes[0].MergeRequests.Nodes).To(HaveExactElements(HaveField("IID", strconv.Itoa(iid))), name)
			}
		}
	})
})

// graphQL sends document with variables to the instance's GraphQL
// endpoint as a, and decodes the answer's data into out; an answer that
// reports an error fails the spec.
func (a actor) graphQL(ctx context.Context, document string, variables map[string]any, out any) {
	GinkgoHelper()
	endpoint := a
	endpoint.api = strings.TrimSuffix(a.api, "/v4")
	var answer struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	endpoint.do(ctx, http.MethodPost, "/graphql", map[string]any{"query": document, "variables": variables}, &answer)
	Expect(answer.Errors).To(BeEmpty())
	Expect(json.Unmarshal(answer.Data, out)).To(Succeed())
}

// openedIssue is an issue a live spec opened: its number and its global
// id's number.
type openedIssue struct {
	IID int   `json:"iid"`
	ID  int64 `json:"id"`
}

var _ = Describe("reading issues on the disposable GitLab", Ordered, Label("integration", "gitlab"), func() {
	const path = "grp/sub/app"
	var (
		c                               *gitlab.Client
		alice, bob, carol, dave         actor
		project                         int64
		bobs, notifys, incident, task   openedIssue
		shared                          int
		openIssue                       func(ctx context.Context, who actor, body map[string]any) openedIssue
		issueRefOf, mergeRequestRefOf   func(n int) forge.ThreadRef
		issueNodeOf, mergeRequestNodeOf func(n int) string
	)

	BeforeAll(func(ctx SpecContext) {
		env := liveEnv()
		client, err := gitlab.New().Client(forge.HostConfig{
			Name: "localhost", Web: env["CLAUDE_NOTIFY_GITLAB_WEB"], API: env["CLAUDE_NOTIFY_GITLAB_API"],
			HTTP: liveHTTP(env["CLAUDE_NOTIFY_GITLAB_CA"]), Token: tokenFile(env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY"]),
		})
		Expect(err).NotTo(HaveOccurred())
		c = as[*gitlab.Client](client)
		alice = newActor(env, "ALICE")
		bob, carol, dave = newActor(env, "BOB"), newActor(env, "CAROL"), newActor(env, "DAVE")
		// The account's own token only reads, so root's acts as it.
		notify := newActor(env, "ROOT")
		notify.sudo = env["CLAUDE_NOTIFY_GITLAB_ACCOUNT"]

		var p struct {
			ID int64 `json:"id"`
		}
		alice.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(path), nil, &p)
		project = p.ID
		issueRefOf = func(n int) forge.ThreadRef {
			return forge.ThreadRef{Host: "localhost", Repo: path, Space: gitlab.IssueSpace, Number: n}
		}
		mergeRequestRefOf = func(n int) forge.ThreadRef {
			return forge.ThreadRef{Host: "localhost", Repo: path, Space: gitlab.Space, Number: n}
		}
		issueNodeOf = func(n int) string { return fmt.Sprintf("gid://gitlab/Project/%d/issues/%d", project, n) }
		mergeRequestNodeOf = func(n int) string { return fmt.Sprintf("gid://gitlab/Project/%d/merge_requests/%d", project, n) }
		openIssue = func(ctx context.Context, who actor, body map[string]any) openedIssue {
			GinkgoHelper()
			var is openedIssue
			who.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/issues", project), body, &is)
			return is
		}

		bobs = openIssue(ctx, bob, map[string]any{"title": "bob's issue"})
		notifys = openIssue(ctx, notify, map[string]any{"title": "notify's issue"})
		incident = openIssue(ctx, alice, map[string]any{"title": "an incident", "issue_type": "incident"})

		// A task is made only through the work item API, under an issue.
		var types struct {
			Project struct {
				WorkItemTypes struct {
					Nodes []struct{ ID, Name string } `json:"nodes"`
				} `json:"workItemTypes"`
			} `json:"project"`
		}
		alice.graphQL(ctx, `query($p: ID!) { project(fullPath: $p) { workItemTypes { nodes { id name } } } }`,
			map[string]any{"p": path}, &types)
		i := slices.IndexFunc(types.Project.WorkItemTypes.Nodes, func(t struct{ ID, Name string }) bool { return t.Name == "Task" })
		Expect(i).To(BeNumerically(">=", 0), "the Task type")
		var created struct {
			WorkItemCreate struct {
				Errors   []string `json:"errors"`
				WorkItem struct {
					IID string `json:"iid"`
				} `json:"workItem"`
			} `json:"workItemCreate"`
		}
		alice.graphQL(ctx, `mutation($in: WorkItemCreateInput!) { workItemCreate(input: $in) { errors workItem { iid } } }`,
			map[string]any{"in": map[string]any{
				"projectPath": path, "title": "a task", "workItemTypeId": types.Project.WorkItemTypes.Nodes[i].ID,
				"hierarchyWidget": map[string]any{"parentId": fmt.Sprintf("gid://gitlab/WorkItem/%d", bobs.ID)},
			}}, &created)
		Expect(created.WorkItemCreate.Errors).To(BeEmpty())
		task.IID, err = strconv.Atoi(created.WorkItemCreate.WorkItem.IID)
		Expect(err).NotTo(HaveOccurred())

		// An issue and a merge request of one number: the two counters are
		// apart, so the one behind is opened until they meet.
		openMergeRequest := func(ctx context.Context) int {
			GinkgoHelper()
			branch := fmt.Sprintf("live-issues-%d", time.Now().UnixNano())
			alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/repository/commits", project), map[string]any{
				"branch": branch, "start_branch": "main", "commit_message": "a file for the issue specs",
				"actions": []map[string]any{{"action": "create", "file_path": branch + ".txt", "content": "one\n"}},
			}, nil)
			var mr struct {
				IID int `json:"iid"`
			}
			alice.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/merge_requests", project), map[string]any{
				"source_branch": branch, "target_branch": "main", "title": "the issue specs' merge request",
			}, &mr)
			return mr.IID
		}
		mr, is := openMergeRequest(ctx), openIssue(ctx, alice, map[string]any{"title": "an issue sharing a number"}).IID
		for range 30 {
			if mr == is {
				break
			}
			if mr < is {
				mr = openMergeRequest(ctx)
			} else {
				is = openIssue(ctx, alice, map[string]any{"title": "an issue sharing a number"}).IID
			}
		}
		Expect(is).To(Equal(mr), "an issue and a merge request of one number")
		shared = is
	})

	It("resolves bob's issue and notify's, only notify's as the account's own", func(ctx SpecContext) {
		for _, tc := range []struct {
			issue openedIssue
			own   bool
		}{{bobs, false}, {notifys, true}} {
			d, err := c.Resolve(ctx, issueRefOf(tc.issue.IID))

			Expect(err).NotTo(HaveOccurred())
			Expect(d.Fingerprint).To(MatchRegexp(`^[0-9a-f]{64}$`))
			Expect(d.UpdatedAt).NotTo(BeZero())
			d.Fingerprint, d.UpdatedAt = "", time.Time{}
			Expect(d).To(Equal(forge.Detection{
				Ref: issueRefOf(tc.issue.IID), NodeID: issueNodeOf(tc.issue.IID), RepoID: fmt.Sprintf("gid://gitlab/Project/%d", project),
				Kind: forge.Issue, State: "opened", ViewerIsAuthor: tc.own,
			}), "issue %d", tc.issue.IID)
		}
	})

	It("reads an issue, an incident and a task alike, Detect as Resolve does", func(ctx SpecContext) {
		numbers := []int{bobs.IID, notifys.IID, incident.IID, task.IID}
		ids := make([]string, len(numbers))
		for i, n := range numbers {
			ids[i] = issueNodeOf(n)
		}
		Eventually(func(g Gomega) {
			ds, _, err := c.Detect(ctx, ids)
			g.Expect(err).NotTo(HaveOccurred())
			for i, n := range numbers {
				r, err := c.Resolve(ctx, issueRefOf(n))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(r.Kind).To(Equal(forge.Issue))
				g.Expect(r.State).To(Equal("opened"))
				g.Expect(ds[i]).To(Equal(r), "issue %d", n)
			}
		}).WithContext(ctx).WithTimeout(time.Minute).WithPolling(time.Second).Should(Succeed())
	})

	It("keeps an issue and a merge request of one number apart", func(ctx SpecContext) {
		label := fmt.Sprintf("live-issue-%d", shared)
		alice.do(ctx, http.MethodPut, fmt.Sprintf("/projects/%d/issues/%d", project, shared), map[string]any{"add_labels": label}, nil)

		issue, err := c.Resolve(ctx, issueRefOf(shared))
		Expect(err).NotTo(HaveOccurred())
		mr, err := c.Resolve(ctx, mergeRequestRefOf(shared))
		Expect(err).NotTo(HaveOccurred())
		ds, _, err := c.Detect(ctx, []string{mergeRequestNodeOf(shared), issueNodeOf(shared)})
		Expect(err).NotTo(HaveOccurred())

		Expect([]any{issue.Kind, issue.Ref.Space, issue.NodeID}).To(Equal([]any{forge.Issue, gitlab.IssueSpace, issueNodeOf(shared)}))
		Expect([]any{mr.Kind, mr.Ref.Space, mr.NodeID}).To(Equal([]any{forge.Change, gitlab.Space, mergeRequestNodeOf(shared)}))
		Expect(issue.Labels).To(Equal([]string{label}))
		Expect(mr.Labels).NotTo(ContainElement(label))
		Expect([]any{ds[0].Err, ds[0].Kind, ds[0].NodeID}).To(Equal([]any{nil, forge.Change, mergeRequestNodeOf(shared)}))
		Expect([]any{ds[1].Err, ds[1].Kind, ds[1].NodeID}).To(Equal([]any{nil, forge.Issue, issueNodeOf(shared)}))
		Expect(ds[1].Labels).To(Equal([]string{label}))
		Expect(ds[1].HeadOID).To(BeEmpty())
	})

	// A note's createdAt has one-second resolution, so comments are made a
	// second apart.
	var commented time.Time
	comment := func(ctx SpecContext, who actor, path string, body map[string]any) string {
		GinkgoHelper()
		Eventually(func() time.Time { return time.Now().Truncate(time.Second) }).WithContext(ctx).
			WithTimeout(2 * time.Second).WithPolling(10 * time.Millisecond).
			Should(BeTemporally(">", commented.Truncate(time.Second)))
		var note struct {
			ID int64 `json:"id"`
		}
		who.do(ctx, http.MethodPost, path+"/notes", body, &note)
		commented = time.Now()
		return fmt.Sprintf("gid://gitlab/Note/%d", note.ID)
	}

	// I6 found that a reporter may close an issue, so carol closes it.
	It("reads comments with their standings, an internal note among them, and the label, close and reopen with their actors",
		func(ctx SpecContext) {
			is := openIssue(ctx, alice, map[string]any{"title": "comments and events"})
			issuePath := fmt.Sprintf("/projects/%d/issues/%d", project, is.IID)
			ids := []string{
				comment(ctx, bob, issuePath, map[string]any{"body": "bob's comment " + injected}),
				comment(ctx, carol, issuePath, map[string]any{"body": "carol's comment"}),
				comment(ctx, dave, issuePath, map[string]any{"body": "dave's comment"}),
				comment(ctx, bob, issuePath, map[string]any{"body": "bob's internal note", "internal": true}),
			}
			label := fmt.Sprintf("live-issue-events-%d", is.IID)
			bob.do(ctx, http.MethodPut, issuePath, map[string]any{"add_labels": label}, nil)
			carol.do(ctx, http.MethodPut, issuePath, map[string]any{"state_event": "close"}, nil)
			bob.do(ctx, http.MethodPut, issuePath, map[string]any{"state_event": "reopen"}, nil)

			d, err := c.Resolve(ctx, issueRefOf(is.IID))
			Expect(err).NotTo(HaveOccurred())
			ct, err := c.Content(ctx, d, 50)

			Expect(err).NotTo(HaveOccurred())
			Expect([]any{d.State, d.Labels}).To(Equal([]any{"opened", []string{label}}))
			maintainer := forge.Actor{Login: "bob", Standing: "MAINTAINER"}
			actors := []forge.Actor{maintainer, {Login: "carol", Standing: "REPORTER"}, {Login: "dave", Standing: "NONE"}, maintainer}
			Expect(ct.Items).To(HaveLen(len(ids)))
			for i, it := range ct.Items {
				Expect([]any{it.ID, it.Kind, it.Actor, it.EditedAt}).To(Equal([]any{ids[i], forge.Comment, actors[i], time.Time{}}), "comment %d", i)
			}
			Expect(ct.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 4}))
			Expect(ct.Overflow).To(BeFalse())
			Expect(ct.ReviewsComplete).To(BeFalse())
			Expect(ct.Events).To(Equal([]forge.Event{
				{Kind: forge.Labeled, Name: label, Actor: forge.Actor{Login: "bob", BotUnknown: true}},
				{Kind: forge.Closed, Actor: forge.Actor{Login: "carol", BotUnknown: true}},
				{Kind: forge.Reopened, Actor: forge.Actor{Login: "bob", BotUnknown: true}},
			}))
			Expect(fmt.Sprintf("%#v", ct)).NotTo(ContainSubstring(injected))
		})

	It("reads the content of an issue and a merge request of one number apart, each with its own comments and events",
		func(ctx SpecContext) {
			onIssue := comment(ctx, carol, fmt.Sprintf("/projects/%d/issues/%d", project, shared), map[string]any{"body": "on the issue"})
			onMR := comment(ctx, bob, fmt.Sprintf("/projects/%d/merge_requests/%d", project, shared), map[string]any{"body": "on the merge request"})
			issue, err := c.Resolve(ctx, issueRefOf(shared))
			Expect(err).NotTo(HaveOccurred())
			mr, err := c.Resolve(ctx, mergeRequestRefOf(shared))
			Expect(err).NotTo(HaveOccurred())

			// Read twice: a second read of each keeps them apart too.
			for range 2 {
				issueContent, err := c.Content(ctx, issue, 50)
				Expect(err).NotTo(HaveOccurred())
				mrContent, err := c.Content(ctx, mr, 50)
				Expect(err).NotTo(HaveOccurred())

				Expect(issueContent.Items).To(HaveExactElements(HaveField("ID", onIssue)))
				Expect(issueContent.Events).To(Equal([]forge.Event{{
					Kind: forge.Labeled, Name: fmt.Sprintf("live-issue-%d", shared), Actor: forge.Actor{Login: "alice", BotUnknown: true},
				}}))
				Expect(mrContent.Items).To(HaveExactElements(HaveField("ID", onMR)))
				Expect(mrContent.Events).To(BeEmpty())
			}
		})

	It("keeps every issue document at its full batch size within a complexity of 200", func(ctx SpecContext) {
		for _, l := range []string{"live-a", "live-b"} {
			alice.do(ctx, http.MethodPut, fmt.Sprintf("/projects/%d/issues/%d", project, bobs.IID), map[string]any{"add_labels": l}, nil)
		}
		one := map[string]any{"p": []string{fmt.Sprintf("gid://gitlab/Project/%d", project)}, "i": []string{strconv.Itoa(bobs.IID)}}
		var cursor struct {
			Projects struct {
				Nodes []struct {
					Issues struct {
						Nodes []struct {
							Labels struct {
								PageInfo struct {
									EndCursor string `json:"endCursor"`
								} `json:"pageInfo"`
							} `json:"labels"`
						} `json:"nodes"`
					} `json:"issues"`
				} `json:"nodes"`
			} `json:"projects"`
		}
		Expect(c.QueryVars(ctx, `query($p: [ID!]!, $i: [String!]!) {
  projects(ids: $p) { nodes { issues(iids: $i) { nodes { labels(first: 1) { pageInfo { endCursor } } } } } }
}`, one, &cursor)).To(Succeed())
		after := cursor.Projects.Nodes[0].Issues.Nodes[0].Labels.PageInfo.EndCursor
		Expect(after).NotTo(BeEmpty())
		iids := make([]string, gitlab.PerAlias)
		for i := range iids {
			iids[i] = strconv.Itoa(i + 1)
		}
		aliased := map[string]any{}
		for i := range gitlab.IssueSnapshotAliases {
			aliased["p"+strconv.Itoa(i)] = one["p"]
			aliased["i"+strconv.Itoa(i)] = iids
		}
		for name, q := range map[string]struct {
			doc  string
			vars map[string]any
		}{
			"snapshot": {gitlab.IssueSnapshotQuery(gitlab.IssueSnapshotAliases), aliased},
			"resolve":  {gitlab.IssueResolveQuery, map[string]any{"path": path, "iid": strconv.Itoa(bobs.IID)}},
			"labels":   {gitlab.IssueLabelsPageQuery, map[string]any{"p": one["p"], "i": one["i"], "after": after}},
			"content":  {gitlab.IssueContentQuery, map[string]any{"p": one["p"], "i": one["i"], "n": forge.MaxWindow}},
		} {
			var out struct {
				QueryComplexity struct {
					Score int `json:"score"`
				} `json:"queryComplexity"`
				Projects struct {
					Nodes []struct {
						Issues struct {
							Nodes []struct {
								IID string `json:"iid"`
							} `json:"nodes"`
						} `json:"issues"`
					} `json:"nodes"`
				} `json:"projects"`
			}
			scored := strings.Replace(q.doc, "{\n", "{\n  queryComplexity { score }\n", 1)
			Expect(c.QueryVars(ctx, scored, q.vars, &out)).To(Succeed(), name)
			fmt.Fprintf(GinkgoWriter, "complexity of the issue %s: %d\n", name, out.QueryComplexity.Score)
			Expect(out.QueryComplexity.Score).To(And(BeNumerically(">", 0), BeNumerically("<=", 200)), name)
			if name == "labels" || name == "content" {
				Expect(out.Projects.Nodes).To(HaveLen(1), name)
				Expect(out.Projects.Nodes[0].Issues.Nodes).To(HaveExactElements(HaveField("IID", strconv.Itoa(bobs.IID))), name)
			}
		}
	})
})
