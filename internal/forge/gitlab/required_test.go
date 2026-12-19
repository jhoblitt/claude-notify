package gitlab_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// A JSON path: object keys and list indices.
type jsonPath []any

// String writes p as keys joined by ".", a list index as "[]": the form the
// nullable meanings below are keyed by.
func (p jsonPath) String() string {
	if len(p) == 0 {
		return "(root)"
	}
	var b strings.Builder
	for _, step := range p {
		switch s := step.(type) {
		case string:
			if b.Len() > 0 {
				b.WriteString(".")
			}
			b.WriteString(s)
		case int:
			b.WriteString("[]")
		}
	}
	return b.String()
}

// valuePaths returns the path of every value in v, a list's first element
// standing for all of them, each written form once.
func valuePaths(v any) []jsonPath {
	var out []jsonPath
	seen := map[string]bool{}
	var walk func(v any, at jsonPath)
	walk = func(v any, at jsonPath) {
		if !seen[at.String()] {
			seen[at.String()] = true
			out = append(out, at)
		}
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				walk(child, append(append(jsonPath{}, at...), k))
			}
		case []any:
			if len(v) > 0 {
				walk(v[0], append(append(jsonPath{}, at...), 0))
			}
		}
	}
	walk(v, nil)
	return out
}

// edit deletes the value at p in root, or sets it to null. A list element
// is only set to null.
func edit(root any, p jsonPath, del bool) {
	GinkgoHelper()
	parent := root
	for _, step := range p[:len(p)-1] {
		switch s := step.(type) {
		case string:
			parent = as[map[string]any](parent)[s]
		case int:
			parent = as[[]any](parent)[s]
		}
	}
	switch last := p[len(p)-1].(type) {
	case string:
		if del {
			delete(as[map[string]any](parent), last)
		} else {
			as[map[string]any](parent)[last] = nil
		}
	case int:
		as[[]any](parent)[last] = nil
	}
}

// requiredCase is one read: a world holding a healthy merge request (or
// member) it reads, which requests of the read to edit, the read, and the
// meaning of each value GitLab may answer as null.
type requiredCase struct {
	setup    func(w *world)
	matches  func(c call) bool
	read     func(ctx SpecContext, c *gitlab.Client) (any, error)
	nullable map[string]func(res any, err error)
}

func kindIs(kind string) func(c call) bool { return func(c call) bool { return c.Kind == kind } }

func succeeds(check func(res any)) func(res any, err error) {
	return func(res any, err error) {
		GinkgoHelper()
		Expect(err).NotTo(HaveOccurred())
		if check != nil {
			check(res)
		}
	}
}

func noUser(_ any, err error) {
	GinkgoHelper()
	Expect(err).To(MatchError(ContainSubstring("no user")))
	Expect(err).NotTo(MatchError(forge.ErrMalformed))
}

func notFound(_ any, err error) {
	GinkgoHelper()
	Expect(err).To(MatchError(forge.ErrNotFound))
	Expect(err).NotTo(MatchError(forge.ErrMalformed))
}

// The healthy merge request every merge request read walks.
func healthyMR() *mergeRequest {
	return &mergeRequest{
		Project: 1, IID: 1, Head: head, Author: "notify", Labels: []string{"bug"}, Approvers: approversOf(1),
		Pipeline: detached(head, "FAILED"), Jobs: []map[string]any{job("failing", "FAILED", false)},
	}
}

const mrPath = "nodes[].mergeRequests.nodes[]"

// snapshotNullable are the meanings of a snapshot's nullable values under
// the merge request at at.
func snapshotNullable(at string, out map[string]func(res any, err error)) map[string]func(res any, err error) {
	det := func(check func(d forge.Detection)) func(res any, err error) {
		return succeeds(func(res any) { check(as[forge.Detection](res)) })
	}
	out[at+".diffHeadSha"] = det(func(d forge.Detection) {
		Expect(d.HeadOID).To(BeEmpty())
		Expect(d.Rollup).To(BeEmpty())
	})
	out[at+".author"] = det(func(d forge.Detection) { Expect(d.ViewerIsAuthor).To(BeFalse()) })
	out[at+".headPipeline"] = det(func(d forge.Detection) { Expect(d.Rollup).To(BeEmpty()) })
	out[at+".headPipeline.mergeRequestEventType"] = det(func(d forge.Detection) { Expect(d.Rollup).To(Equal("FAILED")) })
	out[at+".labels.pageInfo.endCursor"] = succeeds(nil)
	out[at+".approvedBy.pageInfo.endCursor"] = succeeds(nil)
	return out
}

func detectOneOf(ctx SpecContext, c *gitlab.Client) (any, error) {
	ds, _, err := c.Detect(ctx, []string{nodeID(1, 1)})
	if err != nil {
		return nil, err
	}
	return ds[0], ds[0].Err
}

func contentOneOf(ctx SpecContext, c *gitlab.Client) (any, error) {
	return c.Content(ctx, detectionOf(nodeID(1, 1), "opened"), 50)
}

func eventsOf1(res any) []forge.Event { return as[forge.Content](res).Events }

// The healthy issue every issue read walks.
func healthyIssue() *issue {
	return &issue{Project: 1, IID: 1, Author: "notify", Labels: []string{"bug"}}
}

const issuePath = "nodes[].issues.nodes[]"

// healthyIssueDetection is healthyIssue's detection from a walk's answer,
// whose path and label carry the marker.
func healthyIssueDetection() forge.Detection {
	return forge.Detection{
		Ref:    forge.ThreadRef{Host: "gitlab.example.test", Repo: "grp/app " + injected, Space: gitlab.IssueSpace, Number: 1},
		NodeID: issueID(1, 1), RepoID: gid(1), Kind: forge.Issue, State: "opened",
		UpdatedAt: time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC), ViewerIsAuthor: true, Labels: []string{"bug " + injected},
		Fingerprint: "4a5ec825cddc225cccc91ed5f41d8340ac7eda426500fa5b8e67724e164a0a10",
	}
}

// issueNullable are the meanings of an issue snapshot's nullable values
// under the issue at at.
func issueNullable(at string, out map[string]func(res any, err error)) map[string]func(res any, err error) {
	out[at+".author"] = succeeds(func(res any) {
		want := healthyIssueDetection()
		want.ViewerIsAuthor = false
		Expect(as[forge.Detection](res)).To(Equal(want))
	})
	out[at+".labels.pageInfo.endCursor"] = succeeds(nil)
	return out
}

var _ = Describe("the healthy issue every issue read walks", func() {
	It("is read, from the walk's marked answer, as healthyIssueDetection", func(ctx SpecContext) {
		w := newWorld()
		w.addIssue("grp/app", healthyIssue())
		w.onRequest(func(c call, _ int) *answer {
			w.mu.Lock()
			a := w.answer(c)
			w.mu.Unlock()
			return tainted(a, c)
		})

		d, err := detectOneIssueOf(ctx, w.client())

		Expect(err).NotTo(HaveOccurred())
		Expect(d).To(Equal(healthyIssueDetection()))
	})
})

func detectOneIssueOf(ctx SpecContext, c *gitlab.Client) (any, error) {
	ds, _, err := c.Detect(ctx, []string{issueID(1, 1)})
	if err != nil {
		return nil, err
	}
	return ds[0], ds[0].Err
}

func contentOneIssueOf(ctx SpecContext, c *gitlab.Client) (any, error) {
	return c.Content(ctx, issueDetectionOf(issueID(1, 1), "opened"), 50)
}

var requiredCases = map[string]requiredCase{
	"a snapshot": {
		setup:    func(w *world) { w.add("grp/app", healthyMR()) },
		matches:  kindIs("snapshot"),
		read:     detectOneOf,
		nullable: snapshotNullable("a0."+mrPath, map[string]func(any, error){"currentUser": noUser}),
	},
	"a resolve": {
		setup:   func(w *world) { w.add("grp/app", healthyMR()) },
		matches: kindIs("resolve"),
		read: func(ctx SpecContext, c *gitlab.Client) (any, error) {
			return c.Resolve(ctx, forge.ThreadRef{Repo: "grp/app", Space: gitlab.Space, Number: 1})
		},
		nullable: snapshotNullable("project.mergeRequest", map[string]func(any, error){
			"currentUser": noUser, "project": notFound, "project.mergeRequest": notFound,
		}),
	},
	"a page of labels": {
		setup: func(w *world) {
			mr := healthyMR()
			mr.Labels = labelsOf(101)
			w.add("grp/app", mr)
		},
		matches:  kindIs("labels"),
		read:     detectOneOf,
		nullable: map[string]func(any, error){"projects." + mrPath + ".labels.pageInfo.endCursor": succeeds(nil)},
	},
	"a page of approvers": {
		setup: func(w *world) {
			mr := healthyMR()
			mr.Approvers = approversOf(101)
			w.add("grp/app", mr)
		},
		matches:  kindIs("approvers"),
		read:     detectOneOf,
		nullable: map[string]func(any, error){"projects." + mrPath + ".approvedBy.pageInfo.endCursor": succeeds(nil)},
	},
	"a content read": {
		setup: func(w *world) {
			mr := healthyMR()
			n := note("gid://gitlab/DiffNote/5", "bob", "2026-12-15T16:00:00Z")
			n["lastEditedAt"], n["lastEditedBy"] = "2026-12-15T16:05:00Z", map[string]any{"username": "bob"}
			n["position"] = map[string]any{"positionType": "text"}
			mr.Comments = []map[string]any{n}
			w.add("grp/app", mr)
		},
		matches: kindIs("content"),
		read:    contentOneOf,
		nullable: func() map[string]func(any, error) {
			at := "projects." + mrPath + ".notes.nodes[]"
			comment := func(check func(it forge.Item)) func(any, error) {
				return succeeds(func(res any) {
					items := as[forge.Content](res).Items
					i := slicesIndex(items, func(it forge.Item) bool { return it.Kind != forge.Review })
					Expect(i).To(BeNumerically(">=", 0))
					check(items[i])
				})
			}
			return map[string]func(any, error){
				"currentUser":                  noUser,
				at + ".position":               comment(func(it forge.Item) { Expect(it.Kind).To(Equal(forge.Comment)) }),
				at + ".lastEditedBy":           comment(func(it forge.Item) { Expect(it.EditedAt).To(BeZero()) }),
				at + ".maxAccessLevelOfAuthor": comment(func(it forge.Item) { Expect(it.Actor.Standing).To(Equal("NONE")) }),
				"projects." + mrPath + ".approvedBy.pageInfo.endCursor": succeeds(nil),
			}
		}(),
	},
	"the state events": {
		setup: func(w *world) {
			mr := healthyMR()
			// The REST answer holds more than the read decodes; the walk is
			// over what it decodes.
			mr.StateEvents = []map[string]any{{
				"user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z", "state": "closed",
			}}
			w.add("grp/app", mr)
		},
		matches: func(c call) bool { return strings.HasSuffix(c.Kind, "/resource_state_events") },
		read:    contentOneOf,
		nullable: map[string]func(any, error){
			"[].user": succeeds(func(res any) {
				Expect(eventsOf1(res)).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{BotUnknown: true}}}))
			}),
		},
	},
	"the label events": {
		setup: func(w *world) {
			mr := healthyMR()
			mr.LabelEvents = []map[string]any{{
				"user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z",
				"action": "add", "label": map[string]any{"name": "bug"},
			}}
			w.add("grp/app", mr)
		},
		matches: func(c call) bool { return strings.HasSuffix(c.Kind, "/resource_label_events") },
		read:    contentOneOf,
		nullable: map[string]func(any, error){
			"[].user": succeeds(func(res any) {
				Expect(eventsOf1(res)).To(HaveExactElements(And(
					HaveField("Kind", forge.Labeled), HaveField("Actor", forge.Actor{BotUnknown: true}))))
			}),
			"[].label": succeeds(func(res any) { Expect(eventsOf1(res)).To(BeEmpty()) }),
		},
	},
	"an issue snapshot": {
		setup:    func(w *world) { w.addIssue("grp/app", healthyIssue()) },
		matches:  kindIs("snapshot"),
		read:     detectOneIssueOf,
		nullable: issueNullable("a0."+issuePath, map[string]func(any, error){"currentUser": noUser}),
	},
	"an issue resolve": {
		setup:   func(w *world) { w.addIssue("grp/app", healthyIssue()) },
		matches: kindIs("resolve"),
		read: func(ctx SpecContext, c *gitlab.Client) (any, error) {
			return c.Resolve(ctx, forge.ThreadRef{Repo: "grp/app", Space: gitlab.IssueSpace, Number: 1})
		},
		nullable: issueNullable("project.issues.nodes[]", map[string]func(any, error){
			"currentUser": noUser, "project": notFound,
		}),
	},
	"a page of an issue's labels": {
		setup: func(w *world) {
			is := healthyIssue()
			is.Labels = labelsOf(101)
			w.addIssue("grp/app", is)
		},
		matches:  kindIs("labels"),
		read:     detectOneIssueOf,
		nullable: map[string]func(any, error){"projects." + issuePath + ".labels.pageInfo.endCursor": succeeds(nil)},
	},
	"an issue content read": {
		setup: func(w *world) {
			is := healthyIssue()
			n := note("gid://gitlab/Note/5", "bob", "2026-12-15T16:00:00Z")
			n["lastEditedAt"], n["lastEditedBy"] = "2026-12-15T16:05:00Z", map[string]any{"username": "bob"}
			n["position"] = map[string]any{"positionType": "text"}
			is.Comments = []map[string]any{n}
			w.addIssue("grp/app", is)
		},
		matches: kindIs("content"),
		read:    contentOneIssueOf,
		nullable: func() map[string]func(any, error) {
			at := "projects." + issuePath + ".notes.nodes[]"
			comment := func(check func(it forge.Item)) func(any, error) {
				return succeeds(func(res any) {
					items := as[forge.Content](res).Items
					Expect(items).To(HaveLen(1))
					check(items[0])
				})
			}
			return map[string]func(any, error){
				"currentUser":                  noUser,
				at + ".position":               comment(func(it forge.Item) { Expect(it.Kind).To(Equal(forge.Comment)) }),
				at + ".lastEditedBy":           comment(func(it forge.Item) { Expect(it.EditedAt).To(BeZero()) }),
				at + ".maxAccessLevelOfAuthor": comment(func(it forge.Item) { Expect(it.Actor.Standing).To(Equal("NONE")) }),
			}
		}(),
	},
	"the issue's state events": {
		setup: func(w *world) {
			is := healthyIssue()
			is.StateEvents = []map[string]any{{
				"user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z", "state": "closed",
			}}
			w.addIssue("grp/app", is)
		},
		matches: func(c call) bool { return strings.HasSuffix(c.Kind, "/issues/1/resource_state_events") },
		read:    contentOneIssueOf,
		nullable: map[string]func(any, error){
			"[].user": succeeds(func(res any) {
				Expect(eventsOf1(res)).To(Equal([]forge.Event{{Kind: forge.Closed, Actor: forge.Actor{BotUnknown: true}}}))
			}),
		},
	},
	"the issue's label events": {
		setup: func(w *world) {
			is := healthyIssue()
			is.LabelEvents = []map[string]any{{
				"user": map[string]any{"username": "bob"}, "created_at": "2026-12-15T16:00:00Z",
				"action": "add", "label": map[string]any{"name": "bug"},
			}}
			w.addIssue("grp/app", is)
		},
		matches: func(c call) bool { return strings.HasSuffix(c.Kind, "/issues/1/resource_label_events") },
		read:    contentOneIssueOf,
		nullable: map[string]func(any, error){
			"[].user": succeeds(func(res any) {
				Expect(eventsOf1(res)).To(HaveExactElements(And(
					HaveField("Kind", forge.Labeled), HaveField("Actor", forge.Actor{BotUnknown: true}))))
			}),
			"[].label": succeeds(func(res any) { Expect(eventsOf1(res)).To(BeEmpty()) }),
		},
	},
	"a checks read": {
		setup:   func(w *world) { w.add("grp/app", healthyMR()) },
		matches: kindIs("checks"),
		read: func(ctx SpecContext, c *gitlab.Client) (any, error) {
			res, err := c.Checks(ctx, []forge.Detection{{NodeID: nodeID(1, 1)}})
			if err != nil {
				return nil, err
			}
			return res[nodeID(1, 1)], res[nodeID(1, 1)].Err
		},
		nullable: func() map[string]func(any, error) {
			at := "a0." + mrPath
			hc := func(check func(hc forge.HeadChecks)) func(any, error) {
				return succeeds(func(res any) { check(as[forge.HeadChecks](res)) })
			}
			return map[string]func(any, error){
				at + ".headPipeline":                       hc(func(hc forge.HeadChecks) { Expect(hc).To(Equal(forge.HeadChecks{HeadOID: head})) }),
				at + ".diffHeadSha":                        hc(func(hc forge.HeadChecks) { Expect(hc).To(Equal(forge.HeadChecks{})) }),
				at + ".headPipeline.mergeRequestEventType": hc(func(hc forge.HeadChecks) { Expect(hc.Checks).To(HaveLen(1)) }),
			}
		}(),
	},
	"a member lookup": {
		setup: func(w *world) {
			w.members["grp/sub/app"] = []map[string]any{member("alice", 40), member("alice-"+injected, 50)}
			w.users["alice"] = user(false)
		},
		matches: kindIs("member"),
		read: func(ctx SpecContext, c *gitlab.Client) (any, error) {
			return c.Member(ctx, "grp/sub/app", "alice")
		},
		nullable: map[string]func(any, error){
			"user":    notFound,
			"project": notFound,
			"project.projectMembers.nodes[].user": succeeds(func(res any) {
				Expect(res).To(Equal(forge.Membership{Standing: "NONE"}))
			}),
			"project.projectMembers.pageInfo.endCursor": succeeds(nil),
		},
	},
	"a later page of a member search": {
		setup: func(w *world) {
			var members []map[string]any
			for i := range 100 {
				members = append(members, member("xalice"+strconv.Itoa(i), 50))
			}
			w.members["grp/sub/app"] = append(members, member("alice", 40), member("alice-"+injected, 50))
			w.users["alice"] = user(false)
		},
		matches: kindIs("member-page"),
		read: func(ctx SpecContext, c *gitlab.Client) (any, error) {
			return c.Member(ctx, "grp/sub/app", "alice")
		},
		nullable: map[string]func(any, error){
			"project.projectMembers.nodes[].user": succeeds(func(res any) {
				Expect(res).To(Equal(forge.Membership{Standing: "NONE"}))
			}),
			"project.projectMembers.pageInfo.endCursor": succeeds(nil),
		},
	},
}

func slicesIndex[T any](xs []T, f func(T) bool) int {
	for i, x := range xs {
		if f(x) {
			return i
		}
	}
	return -1
}

// Every value a read selects is required: one left out, or null, fails the
// read as malformed, unless GitLab may answer it null, and then the read
// gives that null its documented meaning. The spec walks one healthy answer
// of each read, so a value selected tomorrow is covered without a spec of
// its own.
var _ = Describe("every value a read selects", func() {
	for name, rc := range requiredCases {
		It("is required in "+name+", or has its documented meaning when null", func(ctx SpecContext) {
			w := newWorld()
			rc.setup(w)
			var healthy any
			w.onRequest(func(c call, _ int) *answer {
				if !rc.matches(c) || healthy != nil {
					return nil
				}
				w.mu.Lock()
				a := w.answer(c)
				w.mu.Unlock()
				a = tainted(a, c)
				healthy = bodyValue(a.Body, c)
				return a
			})
			_, err := rc.read(ctx, w.client())
			Expect(err).NotTo(HaveOccurred(), "the healthy answer")
			Expect(fmt.Sprint(healthy)).To(ContainSubstring(injected), "the healthy answer carries the marker")
			Expect(healthy).NotTo(BeNil(), "no request of the read matched")

			paths := valuePaths(healthy)
			Expect(paths).NotTo(BeEmpty())
			used := map[string]bool{}
			var failures []string
			for _, p := range paths {
				for _, del := range []bool{true, false} {
					if del && len(p) > 0 {
						// A list element is only ever nulled.
						if _, isIndex := p[len(p)-1].(int); isIndex {
							continue
						}
					}
					w.onRequest(func(c call, _ int) *answer {
						if !rc.matches(c) {
							return nil
						}
						w.mu.Lock()
						a := w.answer(c)
						w.mu.Unlock()
						a = tainted(a, c)
						var doc any
						Expect(json.Unmarshal(a.Body, &doc)).To(Succeed())
						if len(p) == 0 {
							return editRoot(a, doc, c, del)
						}
						edit(rootOf(doc, c), p, del)
						raw, err := json.Marshal(doc)
						Expect(err).NotTo(HaveOccurred())
						return &answer{Status: a.Status, Header: a.Header, Body: raw}
					})
					res, err := rc.read(ctx, w.client())
					how := map[bool]string{true: "left out", false: "null"}[del] + " " + p.String()
					if err != nil && strings.Contains(err.Error(), injected) {
						failures = append(failures, how+": an error quoting the answer")
					}
					meaning, listed := rc.nullable[p.String()]
					switch {
					case listed && !del:
						used[p.String()] = true
						if failed := InterceptGomegaFailures(func() { meaning(res, err) }); len(failed) > 0 {
							failures = append(failures, how+": not its documented meaning")
						}
					case !errors.Is(err, forge.ErrMalformed):
						failures = append(failures, how+": not malformed")
					}
				}
			}
			Expect(failures).To(BeEmpty())
			for path := range rc.nullable {
				Expect(used).To(HaveKey(path), "a nullable value the healthy answer does not hold")
			}
		})
	}
})

// bodyValue is the part of a's body a read's values are in: a GraphQL
// answer's data, or a REST answer whole.
func bodyValue(body []byte, c call) any {
	GinkgoHelper()
	var doc any
	Expect(json.Unmarshal(body, &doc)).To(Succeed())
	return rootOf(doc, c)
}

func rootOf(doc any, c call) any {
	if c.Document != "" {
		return as[map[string]any](doc)["data"]
	}
	return doc
}

// taintedKeys are the values the walk's answers carry the marker in: free
// text whose content no read checks.
var taintedKeys = map[string]bool{"title": true, "name": true, "fullPath": true, "positionType": true}

// tainted is a with the marker appended to its free-text values: label
// titles, job and label names, project paths, position types, and the
// usernames of approvers and of REST events' users.
func tainted(a *answer, c call) *answer {
	GinkgoHelper()
	var doc any
	Expect(json.Unmarshal(a.Body, &doc)).To(Succeed())
	var walk func(v any, at jsonPath)
	walk = func(v any, at jsonPath) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				here := append(append(jsonPath{}, at...), k)
				text, isString := child.(string)
				path := here.String()
				username := k == "username" && (strings.Contains(path, "approvedBy") || path == "[].user.username")
				if isString && (taintedKeys[k] || username) {
					v[k] = text + " " + injected
					continue
				}
				walk(child, here)
			}
		case []any:
			for i, child := range v {
				walk(child, append(append(jsonPath{}, at...), i))
			}
		}
	}
	walk(rootOf(doc, c), nil)
	raw, err := json.Marshal(doc)
	Expect(err).NotTo(HaveOccurred())
	return &answer{Status: a.Status, Header: a.Header, Body: raw}
}

// editRoot leaves out or nulls a whole answer's values: a GraphQL answer's
// data, or a REST answer's body.
func editRoot(a *answer, doc any, c call, del bool) *answer {
	GinkgoHelper()
	body := []byte("null")
	switch {
	case c.Document != "" && del:
		delete(as[map[string]any](doc), "data")
		body = mustJSON(doc)
	case c.Document != "":
		as[map[string]any](doc)["data"] = nil
		body = mustJSON(doc)
	case del:
		body = nil
	}
	return &answer{Status: a.Status, Header: a.Header, Body: body}
}

func mustJSON(v any) []byte {
	GinkgoHelper()
	raw, err := json.Marshal(v)
	Expect(err).NotTo(HaveOccurred())
	return raw
}
