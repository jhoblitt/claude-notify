//go:build advisory

package github_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// The live advisory suite. These specs check, through the daemon's own
// client, what GitHub answers for the probe advisory in probeRepo: which of
// its two reads each kind of change moves, and the facts a sweep makes of
// them. Who runs them, who writes their environment file and what an agent
// never does with it are in AGENTS.md, "Never against a real thread".
//
// The environment file is `.advisory-live/env`, git-ignored, which `make
// test-advisory` names in CLAUDE_NOTIFY_ADVISORY_LIVE and probeLiveEnv
// reads. It holds two keys:
//
//	CLAUDE_NOTIFY_ADVISORY_ID=      the advisory's GHSA id in canonical
//	                                case: GHSA- and the rest in lower case
//	CLAUDE_NOTIFY_ADVISORY_MARKER=  the developer's agent marker line,
//	                                verbatim, as probeMarkerOK admits it
//
// The token is github.GHTokenSource's. What the writer may send, and when,
// is stated where it is enforced: probeAllowed, probeOnly and probeWriter.
//
// One run, in order: the precondition (BeforeAll); step 1, quiet; step 2,
// closed to draft; step 3, a comment added; step 4, that comment edited;
// step 5, draft to closed; the AfterAll.
//
// Timeouts. The -timeout `make test-advisory` gives `go test` must exceed
// the sum of this container's node timeouts plus Ginkgo's grace period for
// each node, since go test's alarm ends the run without running the
// AfterAll.
//
// Assertions. The advisory is embargoed: no assertion matches a string, a
// detection, a fact or an error, since a failure prints the actual value,
// which could hold the advisory's reference. Each is a bool given to
// probeMust, and a failure message names the step, the statuses of the
// GETs, counts and forge.Classify's closed reason. The client logs to
// slog.DiscardHandler. The suite reports, in Ginkgo report entries that
// `go test -v` prints, the x-ratelimit-used of each answer of step 1's two
// detections and whether the comments read fall short of the advisory's
// count: numbers and a boolean.

const (
	probeRepo    = "jhoblitt/claude-notify-advisory-probe"
	probeAPI     = "https://api.github.com"
	probeAPIHost = "api.github.com"
	// probeAdvisories is the probe repository's advisories; the writer
	// sends only under the one its environment file names.
	probeAdvisories = "/repos/" + probeRepo + "/security-advisories/"

	probeLiveVar   = "CLAUDE_NOTIFY_ADVISORY_LIVE"
	probeIDKey     = "CLAUDE_NOTIFY_ADVISORY_ID"
	probeMarkerKey = "CLAUDE_NOTIFY_ADVISORY_MARKER"
	// probeMaxMarker bounds the marker line, in bytes.
	probeMaxMarker = 200

	probeCommentText = "claude-notify live spec: a comment the advisory suite added."
	probeEdited      = " It was edited."
	// probeMaxAdds is how many comments one run adds.
	probeMaxAdds = 1
	// probeMaxBody bounds how much of a write's answer is read.
	probeMaxBody = 1 << 20

	// After a write the advisory is detected every probePoll until the
	// change shows, for at most probeWait.
	probePoll = 5 * time.Second
	probeWait = 60 * time.Second

	probeSession = "00000000-0000-4000-8000-0000000000b5"
)

// probeQuotes are the characters a marker line may not be wrapped in.
const probeQuotes = "\"'`“”‘’«»"

// errProbeRefused is a write the writer will not send.
var errProbeRefused = errors.New("refused: the probe writer does not send that")

// probeMust fails the spec with the message format and args make unless ok.
// Only a bool reaches the matcher, so a failure prints nothing but the
// message.
func probeMust(ok bool, format string, args ...any) {
	GinkgoHelper()
	Expect(ok).To(BeTrue(), fmt.Sprintf(format, args...))
}

// probeRunner runs gh for the real token source.
type probeRunner struct{}

func (probeRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

// probeEnv is the environment file's two values.
type probeEnv struct {
	id, marker string
}

// probeLiveEnv reads the environment file probeLiveVar names, refusing one
// group or others have any access to. It is the BeforeAll's first call and
// newProbeWriter, which judges the values, its second, so a run without
// the file, or with a value refused, fails before any request; it never
// skips.
func probeLiveEnv() probeEnv {
	GinkgoHelper()
	const keeper = "the probe's keeper writes .advisory-live/env by hand; " +
		"see the head of internal/forge/github/advisory_live_test.go"
	path := os.Getenv(probeLiveVar)
	probeMust(path != "", "%s is not set: %s", probeLiveVar, keeper)
	info, err := os.Stat(path)
	probeMust(err == nil, "the environment file %s cannot be read: %s", path, keeper)
	probeMust(info.Mode().Perm()&0o077 == 0, "the environment file %s must give group and others no access", path)
	raw, err := os.ReadFile(path)
	probeMust(err == nil, "the environment file %s cannot be read: %s", path, keeper)
	env := map[string]string{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "="); ok {
			env[k] = v
		}
	}
	return probeEnv{id: env[probeIDKey], marker: env[probeMarkerKey]}
}

// probeCanonical reports whether ghsa is a GHSA id in canonical case.
func probeCanonical(ghsa string) bool {
	c, ok := github.CanonicalGHSA(ghsa)
	return ok && c == ghsa
}

// probeMarkerOK reports whether m can open a comment that can never be
// deleted: valid UTF-8, not empty, at most probeMaxMarker bytes, one line,
// no white space at either end, and not wrapped in a pair of probeQuotes.
func probeMarkerOK(m string) bool {
	if m == "" || len(m) > probeMaxMarker || !utf8.ValidString(m) ||
		strings.ContainsAny(m, "\n\r\v\f\u0085\u2028\u2029") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(m)
	last, _ := utf8.DecodeLastRuneInString(m)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return false
	}
	return utf8.RuneCountInString(m) < 2 ||
		!strings.ContainsRune(probeQuotes, first) || !strings.ContainsRune(probeQuotes, last)
}

// probeAllowed reports whether the writer may send method to path for the
// advisory ghsa, a GHSA id in canonical case: with P its path under
// probeAdvisories, PATCH P, POST P/comments, or PATCH P/comments/<id>, the
// id 1 to 19 decimal digits with no leading zero. The comment's two forms
// are those GitHub accepted when an earlier write probe of this advisory,
// run as a script, added and edited a comment.
func probeAllowed(method, path, ghsa string) bool {
	if !probeCanonical(ghsa) {
		return false
	}
	p := probeAdvisories + ghsa
	switch path {
	case p:
		return method == http.MethodPatch
	case p + "/comments":
		return method == http.MethodPost
	}
	id, ok := strings.CutPrefix(path, p+"/comments/")
	if !ok || method != http.MethodPatch || id == "" || len(id) > 19 || id[0] == '0' {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// probeOnly is the writer's transport: it sends a request over https to
// api.github.com, with no user, query, fragment or escaped path, that
// probeAllowed admits for the advisory ghsa, and refuses every other one
// before it reaches the network.
type probeOnly struct {
	ghsa string
	next http.RoundTripper
}

func (t probeOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL
	if u.Scheme != "https" || u.Host != probeAPIHost || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.RawPath != "" || !probeAllowed(req.Method, u.Path, t.ghsa) {
		if req.Body != nil {
			return nil, errors.Join(errProbeRefused, req.Body.Close())
		}
		return nil, errProbeRefused
	}
	return t.next.RoundTrip(req)
}

// probeWriter is the only code in internal/forge/github that writes to
// GitHub, and no build of the binary compiles it. It sends through its own
// http.Client, which follows no redirect, over probeOnly. Its methods take
// no repository and no advisory: it writes only to the advisory its
// environment file names in probeRepo, and only once armed. It moves that
// advisory to draft or to closed, adds probeMaxAdds comments of one fixed
// body, and edits a comment only by an id its own add returned, once. Of
// an answer it decodes only the added comment's id, so it never reads a
// comment's body.
type probeWriter struct {
	http  *http.Client
	token forge.TokenSource
	ghsa  string
	body  string

	armed bool
	// draft is set when a move to draft was sent and no move to closed has
	// answered 200 since; while it is, the AfterAll closes the advisory,
	// whatever failed.
	draft bool
	adds  int
	// added holds the id of each comment this run added, true once edited.
	added map[int64]bool
}

// newProbeWriter returns an unarmed writer for env's advisory; problem names
// the environment file's key that cannot be used, and is empty otherwise.
func newProbeWriter(token forge.TokenSource, env probeEnv, next http.RoundTripper) (_ *probeWriter, problem string) {
	if !probeCanonical(env.id) {
		return nil, probeIDKey + " is not a GHSA id in canonical case"
	}
	if !probeMarkerOK(env.marker) {
		return nil, fmt.Sprintf("%s must be one line of at most %d bytes, with no white space at either end, not wrapped in quotes",
			probeMarkerKey, probeMaxMarker)
	}
	return &probeWriter{
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: probeOnly{ghsa: env.id, next: next},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		token: token,
		ghsa:  env.id,
		body:  env.marker + "\n\n" + probeCommentText,
		added: map[int64]bool{},
	}, ""
}

// arm lets the writer write; the last line of a passing step 1 calls it.
func (w *probeWriter) arm() { w.armed = true }

// moveTo moves the advisory to state, "draft" or "closed", with a PATCH of
// its state alone, and returns the answer's status.
func (w *probeWriter) moveTo(ctx context.Context, state string) (int, error) {
	if !w.armed || (state != "draft" && state != "closed") {
		return 0, errProbeRefused
	}
	if state == "draft" {
		w.draft = true
	}
	status, err := w.send(ctx, http.MethodPatch, probeAdvisories+w.ghsa, struct {
		State string `json:"state"`
	}{state}, nil)
	if state == "closed" && err == nil && status == http.StatusOK {
		w.draft = false
	}
	return status, err
}

// closeIfDraft is the AfterAll's close: while draft is set, it moves the
// advisory to closed and reports that it sent the move, with the answer's
// status; otherwise it sends nothing. A nil writer sends nothing.
func (w *probeWriter) closeIfDraft(ctx context.Context) (sent bool, status int, err error) {
	if w == nil || !w.draft {
		return false, 0, nil
	}
	status, err = w.moveTo(ctx, "closed")
	return true, status, err
}

// probeAdded reports whether status answers a comment's addition: 201, or
// 200.
func probeAdded(status int) bool { return status == http.StatusCreated || status == http.StatusOK }

// addComment adds the writer's comment to the advisory, and returns the
// answer's status and the new comment's id, the only field it decodes.
func (w *probeWriter) addComment(ctx context.Context) (id int64, status int, err error) {
	if !w.armed || w.adds >= probeMaxAdds {
		return 0, 0, errProbeRefused
	}
	w.adds++
	var out struct {
		ID int64 `json:"id"`
	}
	status, err = w.send(ctx, http.MethodPost, probeAdvisories+w.ghsa+"/comments", struct {
		Body string `json:"body"`
	}{w.body}, &out)
	if err != nil || !probeAdded(status) || out.ID <= 0 {
		return 0, status, err
	}
	w.added[out.ID] = false
	return out.ID, status, nil
}

// editComment appends probeEdited to the comment id, which this run's add
// returned and which has not been edited, and returns the answer's status.
func (w *probeWriter) editComment(ctx context.Context, id int64) (int, error) {
	edited, ok := w.added[id]
	if !w.armed || !ok || edited {
		return 0, errProbeRefused
	}
	w.added[id] = true
	return w.send(ctx, http.MethodPatch, probeAdvisories+w.ghsa+"/comments/"+strconv.FormatInt(id, 10), struct {
		Body string `json:"body"`
	}{w.body + probeEdited}, nil)
}

// send sends payload as JSON to path with method, and returns the answer's
// status, decoding a 2xx answer into out when out is not nil. Its error
// never holds the request's URL, which names the advisory.
func (w *probeWriter) send(ctx context.Context, method, path string, payload, out any) (int, error) {
	if !w.armed || !probeAllowed(method, path, w.ghsa) {
		return 0, errProbeRefused
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encoding the write: %w", err)
	}
	tok, err := w.token.Token(ctx)
	if err != nil {
		return 0, errors.New("getting the token failed")
	}
	req, err := http.NewRequestWithContext(ctx, method, probeAPI+path, bytes.NewReader(raw))
	if err != nil {
		return 0, errors.New("building the write failed")
	}
	req.Header.Set("Authorization", "bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := w.http.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			return 0, fmt.Errorf("sending the write: %w", ue.Err)
		}
		return 0, errors.New("sending the write failed")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeMaxBody))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return resp.StatusCode, errors.New("reading the write's answer failed")
	}
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && json.Unmarshal(body, out) != nil {
		return resp.StatusCode, errors.New("decoding the write's answer failed")
	}
	return resp.StatusCode, nil
}

// probeRequest is what the counting transport keeps of one GET of the
// advisory or its comments: never a value the request or its answer held.
type probeRequest struct {
	comments    bool // a page of the comments; else the advisory
	status      int  // 0 when no answer came
	conditional bool // sent with If-None-Match
	// matched is set when the If-None-Match sent equalled the ETag of the
	// last 200 of the same read.
	matched bool
	used    int // the answer's x-ratelimit-used; -1 when it gave none
}

// probeCounter is the daemon's client's transport underneath its own: it
// records each GET under the probe repository's advisories, holding only a
// hash of each read's last ETag to tell whether the next one sent it back.
type probeCounter struct {
	next http.RoundTripper

	mu    sync.Mutex
	etags map[string][sha256.Size]byte // by "advisory" or "comments <page>"
	reqs  []probeRequest
}

func (c *probeCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(req)
	rest, ok := strings.CutPrefix(strings.ToLower(req.URL.Path), strings.ToLower(probeAdvisories))
	if req.Method != http.MethodGet || !ok {
		return resp, err
	}
	r := probeRequest{comments: strings.HasSuffix(rest, "/comments"), used: -1}
	key := "advisory"
	if r.comments {
		key = "comments " + req.URL.Query().Get("page")
	}
	sent := req.Header.Get("If-None-Match")
	c.mu.Lock()
	defer c.mu.Unlock()
	last, had := c.etags[key]
	r.conditional = sent != ""
	r.matched = r.conditional && had && sha256.Sum256([]byte(sent)) == last
	if err == nil {
		r.status = resp.StatusCode
		if n, convErr := strconv.Atoi(resp.Header.Get("X-Ratelimit-Used")); convErr == nil {
			r.used = n
		}
		if resp.StatusCode == http.StatusOK {
			c.etags[key] = sha256.Sum256([]byte(resp.Header.Get("ETag")))
		}
	}
	c.reqs = append(c.reqs, r)
	return resp, err
}

// take returns the requests recorded since the last take.
func (c *probeCounter) take() []probeRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.reqs
	c.reqs = nil
	return out
}

// probeStatuses returns the statuses of rs's advisory GETs and of its
// comment GETs, in order.
func probeStatuses(rs []probeRequest) (advisory, comments []int) {
	for _, r := range rs {
		if r.comments {
			comments = append(comments, r.status)
		} else {
			advisory = append(advisory, r.status)
		}
	}
	return advisory, comments
}

// probeAllAre reports whether statuses holds at least one status and every
// one is code.
func probeAllAre(statuses []int, code int) bool {
	for _, s := range statuses {
		if s != code {
			return false
		}
	}
	return len(statuses) > 0
}

// probeFailure is err's closed reason, printable as a failure message.
func probeFailure(err error) string {
	f := forge.Classify(err)
	return fmt.Sprintf("reason %q, status %d, type %q", string(f.Reason), f.Status, f.Type)
}

// probeRun is the daemon's own client reading the advisory, and what the
// specs read and told of it so far.
type probeRun struct {
	reader  forge.Client
	counter *probeCounter
	decl    forge.Declaration
	policy  *policy.Policy
	binding registry.Binding
	nodeID  string

	// last is the last detection a step settled on; delivered what the
	// session was told up to it.
	last          forge.Detection
	delivered     differ.Delivered
	haveDelivered bool
}

// detect detects the advisory once, which must succeed, and returns its
// detection and the advisory GETs the detection made.
func (r *probeRun) detect(ctx context.Context, step string) (forge.Detection, []probeRequest) {
	GinkgoHelper()
	got, _, err := r.reader.Detect(ctx, []string{r.nodeID})
	reqs := r.counter.take()
	advisory, comments := probeStatuses(reqs)
	probeMust(err == nil, "%s: the detection failed (%s); advisory %v, comments %v", step, probeFailure(err), advisory, comments)
	n := len(got)
	probeMust(n == 1, "%s: %d detections of one advisory", step, n)
	probeMust(got[0].NodeID == r.nodeID, "%s: the detection is of another node", step)
	probeMust(got[0].Err == nil, "%s: the advisory's read failed (%s); advisory %v, comments %v",
		step, probeFailure(got[0].Err), advisory, comments)
	return got[0], reqs
}

// await detects the advisory every probePoll, for at most probeWait, until
// done says the change is seen in a detection and the advisory GETs every
// detection since the call made. It returns the last detection, those GETs,
// and whether done said so.
func (r *probeRun) await(ctx context.Context, step string, done func(forge.Detection, []probeRequest) bool) (
	forge.Detection, []probeRequest, bool,
) {
	GinkgoHelper()
	var all []probeRequest
	deadline := time.Now().Add(probeWait)
	for {
		select {
		case <-ctx.Done():
			probeMust(false, "%s: interrupted while waiting for the change", step)
		case <-time.After(probePoll):
		}
		d, reqs := r.detect(ctx, step)
		all = append(all, reqs...)
		if done(d, all) {
			return d, all, true
		}
		if !time.Now().Before(deadline) {
			return d, all, false
		}
	}
}

// content reads d's content, which must succeed: from the client's memory,
// with no request.
func (r *probeRun) content(ctx context.Context, step string, d forge.Detection) forge.Content {
	GinkgoHelper()
	c, err := r.reader.Content(ctx, d, forge.MaxWindow)
	probeMust(err == nil, "%s: the content read failed (%s)", step, probeFailure(err))
	return c
}

// total is how many comments d's content read holds.
func (r *probeRun) total(ctx context.Context, step string, d forge.Detection) int {
	GinkgoHelper()
	return r.content(ctx, step, d).Totals[forge.Comment]
}

// tell diffs d and its content against what the session was told, and
// returns the facts, recording d as told.
func (r *probeRun) tell(ctx context.Context, step string, d forge.Detection) []differ.Fact {
	GinkgoHelper()
	c := r.content(ctx, step, d)
	facts, next := differ.Diff(differ.Input{
		Decl: &r.decl, Prev: r.delivered, HavePrev: r.haveDelivered, Cur: d, Content: &c, Now: time.Now(),
	}, 0, 0)
	r.delivered, r.haveDelivered, r.last = next, true, d
	return facts
}

var _ = Describe("the probe advisory on GitHub", Label("integration", "advisory"), Ordered, func() {
	var (
		run    *probeRun
		writer *probeWriter
		// commentID is the comment step 3 added.
		commentID int64
	)

	BeforeAll(func(ctx SpecContext) {
		env := probeLiveEnv()
		token := github.GHTokenSource(probeRunner{})
		var problem string
		writer, problem = newProbeWriter(token, env, http.DefaultTransport)
		probeMust(problem == "", "the environment file: %s", problem)

		counter := &probeCounter{next: http.DefaultTransport, etags: map[string][sha256.Size]byte{}}
		client := github.NewClient(&http.Client{Timeout: 30 * time.Second, Transport: counter}, probeAPI, token)
		decl := github.Declaration()
		reader := boundary.Wrap("github.com", decl, client, slog.New(slog.DiscardHandler))

		account, err := reader.Account(ctx)
		probeMust(err == nil, "before the steps: reading the account failed (%s)", probeFailure(err))
		d, err := reader.Resolve(ctx, forge.ThreadRef{Host: "github.com", Repo: probeRepo, Space: github.AdvisorySpace, Ident: env.id})
		advisory, comments := probeStatuses(counter.take())
		probeMust(err == nil, "before the steps: resolving the advisory failed (%s); advisory %v", probeFailure(err), advisory)
		_, ghsa, split := github.SplitAdvisoryID(d.NodeID)
		probeMust(d.Kind == forge.Advisory && split && ghsa == env.id && d.Ref.Ident == env.id &&
			strings.EqualFold(d.Ref.Repo, probeRepo),
			"before the steps: the advisory resolved is not the one in %s the environment file names; advisory %v, comments %v",
			probeRepo, advisory, comments)
		probeMust(d.State == "CLOSED", "before the steps: the advisory is not closed, so nothing is written")

		pc := policy.Config{WakeAssociations: []string{policy.AnyAccount}}
		pol := policy.New([]policy.Host{policy.HostFromConfig("github.com", "https://github.com", decl, pc)}, pc.Budgets, nil)
		pol.SetViewer("github.com", account.Login)
		run = &probeRun{
			reader: reader, counter: counter, decl: decl, policy: pol, nodeID: d.NodeID,
			binding: registry.Binding{
				Thread: d.Ref, NodeID: d.NodeID, RepoID: d.RepoID, Kind: forge.Advisory, Session: probeSession,
				Role: registry.Subscriber, Origin: registry.OriginCommand, Own: true,
			},
		}
	}, NodeTimeout(time.Minute))

	AfterAll(func(ctx SpecContext) {
		sent, status, err := writer.closeIfDraft(ctx)
		probeMust(!sent || (err == nil && status == http.StatusOK),
			"after the steps: closing the advisory again answered %d; close it by hand", status)
	}, NodeTimeout(time.Minute))

	It("step 1: reads both the advisory and its comments as 304 when nothing changed", func(ctx SpecContext) {
		const step = "step 1"
		d1, first := run.detect(ctx, step)
		d, second := run.detect(ctx, step)
		advisory, comments := probeStatuses(second)
		AddReportEntry(step+": x-ratelimit-used of each answer",
			fmt.Sprintf("first detection %v, second %v", probeUsed(first), probeUsed(second)))
		AddReportEntry(step+": the comments read fall short of the advisory's count", d.Partial)

		probeMust(len(advisory) == 1 && len(comments) >= 1, "%s: advisory %v, comments %v", step, advisory, comments)
		probeMust(probeAllAre(advisory, http.StatusNotModified) && probeAllAre(comments, http.StatusNotModified),
			"%s: the second detection was not all 304; advisory %v, comments %v", step, advisory, comments)
		sentBack := true
		for _, r := range second {
			sentBack = sentBack && r.conditional && r.matched
		}
		probeMust(sentBack, "%s: a read of the second detection did not send back its last ETag", step)
		probeMust(d.Fingerprint == d1.Fingerprint, "%s: the fingerprint moved", step)

		facts := run.tell(ctx, step, d)
		n := len(facts)
		probeMust(n == 1, "%s: %d facts at the baseline", step, n)
		probeMust(facts[0].Kind == differ.LevelStated && facts[0].Value == "CLOSED", "%s: the baseline does not state CLOSED", step)

		writer.arm()
	}, SpecTimeout(time.Minute))

	It("step 2: closed to draft moves the advisory alone and is told as a state change with no actor", func(ctx SpecContext) {
		const step = "step 2"
		before := run.last
		status, err := writer.moveTo(ctx, "draft")
		probeMust(err == nil && status == http.StatusOK, "%s: moving the advisory to draft answered %d", step, status)

		d, reqs, seen := run.await(ctx, step, func(d forge.Detection, _ []probeRequest) bool { return d.State == "DRAFT" })
		advisory, comments := probeStatuses(reqs)
		probeMust(seen, "%s: the state did not read DRAFT within %s; advisory %v, comments %v", step, probeWait, advisory, comments)
		probeMust(slices.Contains(advisory, http.StatusOK), "%s: no advisory 200; advisory %v, comments %v", step, advisory, comments)
		probeMust(probeAllAre(comments, http.StatusNotModified), "%s: the comments moved; advisory %v, comments %v", step, advisory, comments)
		probeMust(d.Fingerprint == before.Fingerprint, "%s: the fingerprint moved", step)

		facts := run.tell(ctx, step, d)
		n := len(facts)
		probeMust(n == 1, "%s: %d facts", step, n)
		probeMust(facts[0].Kind == differ.StateChanged && facts[0].Value == "DRAFT" && facts[0].Actor == (forge.Actor{}),
			"%s: the fact is not a state change to DRAFT with no actor", step)
	}, SpecTimeout(2*time.Minute))

	It("step 3: a comment the account adds moves both reads and is held", func(ctx SpecContext) {
		const step = "step 3"
		before := run.last
		was := run.total(ctx, step, before)
		id, status, err := writer.addComment(ctx)
		probeMust(err == nil && probeAdded(status) && id > 0, "%s: adding a comment answered %d", step, status)
		commentID = id

		d, reqs, seen := run.await(ctx, step, func(d forge.Detection, rs []probeRequest) bool {
			advisory, _ := probeStatuses(rs)
			return slices.Contains(advisory, http.StatusOK) && run.total(ctx, step, d) == was+1
		})
		advisory, comments := probeStatuses(reqs)
		probeMust(seen, "%s: the comment did not show on both reads within %s; advisory %v, comments %v",
			step, probeWait, advisory, comments)
		probeMust(slices.Contains(comments, http.StatusOK), "%s: no comments 200; advisory %v, comments %v", step, advisory, comments)
		probeMust(d.Fingerprint != before.Fingerprint, "%s: the fingerprint did not move", step)
		probeMust(d.UpdatedAt.Equal(before.UpdatedAt), "%s: the advisory's updated_at moved", step)

		facts := run.tell(ctx, step, d)
		n := len(facts)
		probeMust(n == 1, "%s: %d facts", step, n)
		f := facts[0]
		probeMust(f.Kind == differ.ItemsAdded && f.Count == 1 && f.ItemKind == forge.Comment && f.Actor.IsViewer,
			"%s: the fact is not one comment added by the account", step)
		decided := run.policy.DecideAll(ctx, facts, run.binding, "")
		n = len(decided)
		probeMust(n == 1, "%s: %d decisions", step, n)
		probeMust(decided[0].Disposition == policy.Hold, "%s: the account's own comment is not held (disposition %d)",
			step, int(decided[0].Disposition))
	}, SpecTimeout(2*time.Minute))

	It("step 4: editing that comment moves the comments alone and is told as an edit", func(ctx SpecContext) {
		const step = "step 4"
		before := run.last
		status, err := writer.editComment(ctx, commentID)
		probeMust(err == nil && status == http.StatusOK, "%s: editing the comment answered %d", step, status)

		d, reqs, seen := run.await(ctx, step, func(d forge.Detection, _ []probeRequest) bool {
			return d.Fingerprint != before.Fingerprint
		})
		advisory, comments := probeStatuses(reqs)
		probeMust(seen, "%s: the fingerprint did not move within %s; advisory %v, comments %v", step, probeWait, advisory, comments)
		probeMust(probeAllAre(advisory, http.StatusNotModified), "%s: the advisory moved; advisory %v, comments %v", step, advisory, comments)
		probeMust(slices.Contains(comments, http.StatusOK), "%s: no comments 200; advisory %v, comments %v", step, advisory, comments)

		facts := run.tell(ctx, step, d)
		n := len(facts)
		probeMust(n == 1, "%s: %d facts", step, n)
		f := facts[0]
		probeMust(f.Kind == differ.ItemsEdited && f.Count == 1 && f.ItemKind == forge.Comment && f.Actor.IsViewer,
			"%s: the fact is not one comment edited by the account", step)
	}, SpecTimeout(2*time.Minute))

	It("step 5: draft to closed moves the advisory alone and is told as a state change", func(ctx SpecContext) {
		const step = "step 5"
		before := run.last
		status, err := writer.moveTo(ctx, "closed")
		probeMust(err == nil && status == http.StatusOK, "%s: moving the advisory to closed answered %d", step, status)

		d, reqs, seen := run.await(ctx, step, func(d forge.Detection, _ []probeRequest) bool { return d.State == "CLOSED" })
		advisory, comments := probeStatuses(reqs)
		probeMust(seen, "%s: the state did not read CLOSED within %s; advisory %v, comments %v", step, probeWait, advisory, comments)
		probeMust(slices.Contains(advisory, http.StatusOK), "%s: no advisory 200; advisory %v, comments %v", step, advisory, comments)
		probeMust(probeAllAre(comments, http.StatusNotModified), "%s: the comments moved; advisory %v, comments %v", step, advisory, comments)
		probeMust(d.Fingerprint == before.Fingerprint, "%s: the fingerprint moved", step)

		facts := run.tell(ctx, step, d)
		n := len(facts)
		probeMust(n == 1, "%s: %d facts", step, n)
		probeMust(facts[0].Kind == differ.StateChanged && facts[0].Value == "CLOSED", "%s: the fact is not a state change to CLOSED", step)
	}, SpecTimeout(2*time.Minute))
})

// probeUsed returns the x-ratelimit-used of each of rs's answers, -1 where
// one gave none, for the run's record.
func probeUsed(rs []probeRequest) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.used
	}
	return out
}

// probeSent is a request the fake transport underneath probeOnly took.
type probeSent struct {
	method, path, body string
}

// probeFake is a transport that answers each request with the next of
// bodies and statuses, in order, recording it; it never reaches a network.
type probeFake struct {
	bodies   []string
	statuses []int
	sent     []probeSent
}

func (f *probeFake) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	f.sent = append(f.sent, probeSent{method: req.Method, path: req.URL.Path, body: string(raw)})
	if len(f.bodies) == 0 || len(f.statuses) == 0 {
		return nil, errors.New("no answer left")
	}
	resp := &http.Response{
		StatusCode: f.statuses[0], Header: http.Header{}, Request: req,
		Body: io.NopCloser(strings.NewReader(f.bodies[0])),
	}
	f.bodies, f.statuses = f.bodies[1:], f.statuses[1:]
	return resp, nil
}

// probeToken is a made-up token source.
type probeToken struct{}

func (probeToken) Token(context.Context) (string, error) { return "made-up-token", nil }

// These specs make no request and need no environment file; like the rest
// of this file, they build and run only under the advisory tag.
var _ = Describe("the probe writer's limits, with no request", Label("advisory"), func() {
	const (
		madeUp = "GHSA-2c3m-9v4x-q7rw"
		other  = "GHSA-cfgh-jmpq-rvwx"
		p      = probeAdvisories + madeUp
	)

	DescribeTable("admits exactly three requests, all on the advisory the file names",
		func(method, path string, want bool) {
			Expect(probeAllowed(method, path, madeUp)).To(Equal(want))
		},
		Entry("its state", http.MethodPatch, p, true),
		Entry("a new comment", http.MethodPost, p+"/comments", true),
		Entry("a comment's edit", http.MethodPatch, p+"/comments/12345", true),
		Entry("a POST to the advisory", http.MethodPost, p, false),
		Entry("a PATCH of the comment list", http.MethodPatch, p+"/comments", false),
		Entry("a POST to a comment", http.MethodPost, p+"/comments/12345", false),
		Entry("a GET", http.MethodGet, p, false),
		Entry("a DELETE of a comment", http.MethodDelete, p+"/comments/12345", false),
		Entry("another advisory", http.MethodPatch, probeAdvisories+other, false),
		Entry("another advisory's comment", http.MethodPatch, probeAdvisories+other+"/comments/1", false),
		Entry("the id in lower case", http.MethodPatch, probeAdvisories+"ghsa-2c3m-9v4x-q7rw", false),
		Entry("another repository", http.MethodPatch, "/repos/octo/demo/security-advisories/"+madeUp, false),
		Entry("an issue's comment", http.MethodPatch, "/repos/"+probeRepo+"/issues/comments/1", false),
		Entry("the advisory list", http.MethodPost, probeAdvisories, false),
		Entry("a trailing slash", http.MethodPatch, p+"/", false),
		Entry("an empty comment id", http.MethodPatch, p+"/comments/", false),
		Entry("a comment id with a leading zero", http.MethodPatch, p+"/comments/012", false),
		Entry("a comment id that is not decimal", http.MethodPatch, p+"/comments/1a", false),
		Entry("a negative comment id", http.MethodPatch, p+"/comments/-1", false),
		Entry("a comment id over 19 digits", http.MethodPatch, p+"/comments/"+strings.Repeat("9", 20), false),
		Entry("a dot segment", http.MethodPatch, p+"/comments/../1", false),
		Entry("a path below a comment", http.MethodPatch, p+"/comments/1/x", false),
	)

	It("admits nothing for an id not in canonical case", func() {
		Expect(probeAllowed(http.MethodPatch, probeAdvisories+"ghsa-2c3m-9v4x-q7rw", "ghsa-2c3m-9v4x-q7rw")).To(BeFalse())
		Expect(probeAllowed(http.MethodPost, probeAdvisories+"comments", "")).To(BeFalse())
	})

	It("sends through its transport only over https to api.github.com, with no user, query, fragment or escape", func(ctx SpecContext) {
		next := &probeFake{bodies: []string{"{}", "{}", "{}"}, statuses: []int{200, 201, 200}}
		t := probeOnly{ghsa: madeUp, next: next}
		send := func(method, target string) error {
			GinkgoHelper()
			req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader("{}"))
			Expect(err).NotTo(HaveOccurred())
			resp, err := t.RoundTrip(req)
			if resp != nil {
				Expect(resp.Body.Close()).To(Succeed())
			}
			return err
		}
		Expect(send(http.MethodPatch, probeAPI+p)).To(Succeed())
		Expect(send(http.MethodPost, probeAPI+p+"/comments")).To(Succeed())
		Expect(send(http.MethodPatch, probeAPI+p+"/comments/7")).To(Succeed())
		for _, target := range []string{
			"http://api.github.com" + p,
			"https://example.com" + p,
			"https://api.github.com:443" + p,
			"https://user@api.github.com" + p,
			probeAPI + p + "?state=published",
			probeAPI + p + "#x",
			probeAPI + "/repos/" + probeRepo + "/security%2Dadvisories/" + madeUp,
		} {
			Expect(errors.Is(send(http.MethodPatch, target), errProbeRefused)).To(BeTrue(), target)
		}
		Expect(next.sent).To(HaveLen(3))
	})

	It("refuses an environment file's id not in canonical case, and a marker it would not post", func() {
		_, problem := newProbeWriter(probeToken{}, probeEnv{id: "ghsa-2c3m-9v4x-q7rw", marker: "made-up marker"}, &probeFake{})
		Expect(problem).To(ContainSubstring(probeIDKey))
		_, problem = newProbeWriter(probeToken{}, probeEnv{id: madeUp, marker: `"made-up marker"`}, &probeFake{})
		Expect(problem).To(ContainSubstring(probeMarkerKey))
	})

	It("writes nothing until armed, then only the run's four writes, in order", func(ctx SpecContext) {
		next := &probeFake{bodies: []string{"{}", `{"id": 7}`, "{}", "{}"}, statuses: []int{200, 201, 200, 200}}
		w, problem := newProbeWriter(probeToken{}, probeEnv{id: madeUp, marker: "made-up marker"}, next)
		Expect(problem).To(BeEmpty())
		refused := func(err error) bool { return errors.Is(err, errProbeRefused) }

		_, err := w.moveTo(ctx, "draft")
		Expect(refused(err)).To(BeTrue())
		_, _, err = w.addComment(ctx)
		Expect(refused(err)).To(BeTrue())
		Expect(w.draft).To(BeFalse())

		w.arm()
		_, err = w.moveTo(ctx, "published")
		Expect(refused(err)).To(BeTrue())
		status, err := w.moveTo(ctx, "draft")
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))
		Expect(w.draft).To(BeTrue())
		id, status, err := w.addComment(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusCreated))
		Expect(id).To(Equal(int64(7)))
		_, _, err = w.addComment(ctx)
		Expect(refused(err)).To(BeTrue())
		_, err = w.editComment(ctx, 8)
		Expect(refused(err)).To(BeTrue())
		status, err = w.editComment(ctx, 7)
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))
		_, err = w.editComment(ctx, 7)
		Expect(refused(err)).To(BeTrue())
		status, err = w.moveTo(ctx, "closed")
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))
		Expect(w.draft).To(BeFalse())

		body := `made-up marker\n\n` + probeCommentText
		Expect(next.sent).To(Equal([]probeSent{
			{method: http.MethodPatch, path: p, body: `{"state":"draft"}`},
			{method: http.MethodPost, path: p + "/comments", body: `{"body":"` + body + `"}`},
			{method: http.MethodPatch, path: p + "/comments/7", body: `{"body":"` + body + probeEdited + `"}`},
			{method: http.MethodPatch, path: p, body: `{"state":"closed"}`},
		}))
	})

	It("stays in draft, for the AfterAll to close, while the move back to closed is refused", func(ctx SpecContext) {
		next := &probeFake{bodies: []string{"{}", "{}", "{}"}, statuses: []int{200, 422, 200}}
		w, problem := newProbeWriter(probeToken{}, probeEnv{id: madeUp, marker: "made-up marker"}, next)
		Expect(problem).To(BeEmpty())
		w.arm()
		status, err := w.moveTo(ctx, "draft")
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))

		status, err = w.moveTo(ctx, "closed")

		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusUnprocessableEntity))
		Expect(w.draft).To(BeTrue())

		sent, status, err := w.closeIfDraft(ctx)

		Expect(sent).To(BeTrue())
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))
		Expect(w.draft).To(BeFalse())
		sent, _, err = w.closeIfDraft(ctx)
		Expect(sent).To(BeFalse(), "a second close once one answered 200")
		Expect(err).NotTo(HaveOccurred())
		Expect(next.sent).To(Equal([]probeSent{
			{method: http.MethodPatch, path: p, body: `{"state":"draft"}`},
			{method: http.MethodPatch, path: p, body: `{"state":"closed"}`},
			{method: http.MethodPatch, path: p, body: `{"state":"closed"}`},
		}))
	})

	It("counts a move to draft whose answer never came as made, for the AfterAll to close", func(ctx SpecContext) {
		next := &probeFake{}
		w, problem := newProbeWriter(probeToken{}, probeEnv{id: madeUp, marker: "made-up marker"}, next)
		Expect(problem).To(BeEmpty())
		w.arm()

		_, err := w.moveTo(ctx, "draft")

		Expect(err).To(HaveOccurred())
		Expect(w.draft).To(BeTrue())
		Expect(next.sent).To(HaveLen(1), "the move was sent")

		next.bodies, next.statuses = []string{"{}"}, []int{200}
		sent, status, err := w.closeIfDraft(ctx)

		Expect(sent).To(BeTrue())
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(http.StatusOK))
		Expect(w.draft).To(BeFalse())
		Expect(next.sent).To(Equal([]probeSent{
			{method: http.MethodPatch, path: p, body: `{"state":"draft"}`},
			{method: http.MethodPatch, path: p, body: `{"state":"closed"}`},
		}))
	})

	It("closes nothing after the steps when no move to draft was sent", func(ctx SpecContext) {
		next := &probeFake{}
		w, problem := newProbeWriter(probeToken{}, probeEnv{id: madeUp, marker: "made-up marker"}, next)
		Expect(problem).To(BeEmpty())
		w.arm()

		sent, _, err := w.closeIfDraft(ctx)

		Expect(sent).To(BeFalse())
		Expect(err).NotTo(HaveOccurred())
		var none *probeWriter
		sent, _, err = none.closeIfDraft(ctx)
		Expect(sent).To(BeFalse(), "a writer the BeforeAll never made")
		Expect(err).NotTo(HaveOccurred())
		Expect(next.sent).To(BeEmpty())
	})

	DescribeTable("posts a marker line only as one plain line",
		func(m string, want bool) {
			Expect(probeMarkerOK(m)).To(Equal(want))
		},
		Entry("one plain line", "made-up marker: an agent wrote this", true),
		Entry("200 bytes", strings.Repeat("m", 200), true),
		Entry("a quoted word inside", `a "quoted" word`, true),
		Entry("a quote at one end only", `"made-up marker`, true),
		Entry("empty", "", false),
		Entry("201 bytes", strings.Repeat("m", 201), false),
		Entry("two lines", "made-up\nmarker", false),
		Entry("a carriage return", "made-up\rmarker", false),
		Entry("a vertical tab", "made-up\vmarker", false),
		Entry("a form feed", "made-up\fmarker", false),
		Entry("a next line", "made-up\u0085marker", false),
		Entry("a line separator", "made-up\u2028marker", false),
		Entry("a paragraph separator", "made-up\u2029marker", false),
		Entry("a leading space", " made-up marker", false),
		Entry("a trailing tab", "made-up marker\t", false),
		Entry("a trailing no-break space", "made-up marker\u00a0", false),
		Entry("double quotes around it", `"made-up marker"`, false),
		Entry("single quotes around it", `'made-up marker'`, false),
		Entry("typographic quotes around it", "“made-up marker”", false),
		Entry("invalid UTF-8", "made-up \xff marker", false),
	)
})
