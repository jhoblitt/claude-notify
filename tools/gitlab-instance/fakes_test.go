package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"

	. "github.com/onsi/gomega"
)

// exitStatus is the fake's failed command, carrying an exit code the way
// *exec.ExitError does.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }

func (e exitStatus) ExitCode() int { return int(e) }

const (
	fakeRunnerToken = "glrt-fake-runner-secret"
	fakeBotToken    = "glpat-fake-bot-secret"
)

func fakeUserToken(user string) string { return "glpat-fake-" + user + "-secret" }

// fakePodman keeps the podman objects the tool creates and records every
// command, so a spec can read both what was asked and what is left.
type fakePodman struct {
	mu         sync.Mutex
	cmds       []Cmd
	ops        []string
	images     map[string]bool
	networks   map[string]map[string]string
	volumes    map[string]map[string]string
	pods       map[string]map[string]string
	containers map[string]string // container name to its pod
	registered bool
	rootToken  string
}

func newFakePodman() *fakePodman {
	return &fakePodman{
		images:     map[string]bool{},
		networks:   map[string]map[string]string{},
		volumes:    map[string]map[string]string{},
		pods:       map[string]map[string]string{},
		containers: map[string]string{},
	}
}

func (f *fakePodman) Run(_ context.Context, c Cmd) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, c)
	if c.Name != "podman" {
		return nil, fmt.Errorf("fake runs only podman, not %s", c.Name)
	}
	a := c.Args
	last := a[len(a)-1]
	has := func(m map[string]map[string]string, k string) error {
		if _, ok := m[k]; ok {
			return nil
		}
		return exitStatus(1)
	}
	switch {
	case a[0] == "image" && a[1] == "exists":
		if f.images[last] {
			return nil, nil
		}
		return nil, exitStatus(1)
	case a[0] == "pull":
		f.op("pull", last)
		f.images[last] = true
	case a[0] == "rmi":
		f.op("rmi", last)
		delete(f.images, last)
	case a[0] == "network" || a[0] == "volume" || a[0] == "pod":
		objs := map[string]map[string]map[string]string{"network": f.networks, "volume": f.volumes, "pod": f.pods}[a[0]]
		switch a[1] {
		case "exists":
			return nil, has(objs, last)
		case "inspect":
			if err := has(objs, last); err != nil {
				return nil, err
			}
			return []byte(objs[last][ownerLabel] + "\n"), nil
		case "create":
			name := last
			if a[0] == "pod" {
				name = flagValue(a, "--name")
			}
			f.op(a[0]+" create", name)
			objs[name] = labels(a)
		case "start":
			f.op("pod start", last)
		case "rm":
			f.op(a[0]+" rm", last)
			delete(objs, last)
			if a[0] == "pod" {
				for c, p := range f.containers {
					if p == last {
						delete(f.containers, c)
					}
				}
			}
		}
	case a[0] == "container" && a[1] == "exists":
		if _, ok := f.containers[last]; ok {
			return nil, nil
		}
		return nil, exitStatus(1)
	case a[0] == "create":
		name := flagValue(a, "--name")
		f.op("create", name)
		f.containers[name] = flagValue(a, "--pod")
	case a[0] == "cp":
		f.op("cp", strings.SplitN(last, ":", 2)[0])
	case a[0] == "exec":
		return f.exec(c)
	default:
		return nil, fmt.Errorf("fake podman does not know %q", a)
	}
	return nil, nil
}

func (f *fakePodman) exec(c Cmd) ([]byte, error) {
	args := slices.DeleteFunc(slices.Clone(c.Args[1:]), func(s string) bool { return s == "-i" })
	container, cmd := args[0], args[1:]
	if cmd[0] != "grep" {
		f.op("exec", container+" "+cmd[0])
	}
	switch {
	case cmd[0] == "gitlab-rails" && strings.Contains(strings.Join(cmd, " "), "personal_access_tokens"):
		f.rootToken = strings.TrimSpace(string(c.Stdin))
		return []byte("ok\n"), nil
	case cmd[0] == "gitlab-rails":
		return []byte(fakeRunnerToken), nil
	case cmd[0] == "grep":
		if f.registered {
			return nil, nil
		}
		return nil, exitStatus(1)
	case cmd[0] == "gitlab-runner":
		f.registered = true
		return []byte("Runner registered successfully\n"), nil
	}
	return nil, fmt.Errorf("fake podman exec does not know %q", cmd)
}

func (f *fakePodman) op(verb, name string) { f.ops = append(f.ops, verb+" "+name) }

func (f *fakePodman) takeOps() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ops := f.ops
	f.ops = nil
	return ops
}

func (f *fakePodman) left() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var left []string
	for n := range f.networks {
		left = append(left, "network "+n)
	}
	for n := range f.volumes {
		left = append(left, "volume "+n)
	}
	for n := range f.pods {
		left = append(left, "pod "+n)
	}
	for n := range f.containers {
		left = append(left, "container "+n)
	}
	for n := range f.images {
		left = append(left, "image "+n)
	}
	return left
}

func flagValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func labels(args []string) map[string]string {
	l := map[string]string{}
	for i, a := range args {
		if a == "--label" && i+1 < len(args) {
			k, v, _ := strings.Cut(args[i+1], "=")
			l[k] = v
		}
	}
	return l
}

// fakeGitLab answers the requests the tool makes, keeping what they create.
type fakeGitLab struct {
	mu       sync.Mutex
	podman   *fakePodman
	ready    bool
	nextID   int
	users    map[string]int
	groups   map[string]int
	projects map[string]int
	files    map[int]map[string]string
	commits  map[int]int
	settings map[string]any
	scopes   map[string][]string
	// visibility is each created group's and project's, by full path.
	visibility map[string]string
	// branches are each project's branches besides main; stale are those
	// deleted since the last listing, which still names them, as GitLab's
	// can for a moment after a deletion.
	branches, stale map[int][]string
}

func newFakeGitLab(p *fakePodman) (*fakeGitLab, *httptest.Server) {
	g := &fakeGitLab{
		podman: p, ready: true, nextID: 100,
		users:      map[string]int{"root": 1},
		groups:     map[string]int{},
		projects:   map[string]int{},
		files:      map[int]map[string]string{},
		commits:    map[int]int{},
		scopes:     map[string][]string{},
		visibility: map[string]string{},
		branches:   map[int][]string{},
		stale:      map[int][]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /-/readiness", func(w http.ResponseWriter, _ *http.Request) {
		if !g.ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/api/v4/", g.api)
	return g, httptest.NewTLSServer(mux)
}

func (g *fakeGitLab) id() int {
	g.nextID++
	return g.nextID
}

func (g *fakeGitLab) api(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Header.Get("PRIVATE-TOKEN") == "" || r.Header.Get("PRIVATE-TOKEN") != g.podman.rootToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
	seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
	str := func(k string) string { return field[string](body, k) }
	switch {
	case r.Method == http.MethodPut && path == "/application/settings":
		g.settings = body
		writeJSON(w, body)
	case r.Method == http.MethodGet && path == "/users":
		if id, ok := g.users[r.URL.Query().Get("username")]; ok {
			writeJSON(w, []map[string]any{{"id": id}})
			return
		}
		writeJSON(w, []any{})
	case r.Method == http.MethodPost && path == "/users":
		g.users[str("username")] = g.id()
		writeJSON(w, map[string]any{"id": g.users[str("username")]})
	case r.Method == http.MethodPost && len(seg) == 3 && seg[0] == "users" && seg[2] == "personal_access_tokens":
		for name, id := range g.users {
			if strconv.Itoa(id) == seg[1] {
				g.scopes[name] = strs(body["scopes"])
				writeJSON(w, map[string]any{"token": fakeUserToken(name)})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && len(seg) == 2 && seg[0] == "groups":
		g.getByPath(w, g.groups, seg[1])
	case r.Method == http.MethodPost && path == "/groups":
		full := str("path")
		for p, id := range g.groups {
			if fmt.Sprint(body["parent_id"]) == strconv.Itoa(id) {
				full = p + "/" + full
			}
		}
		g.groups[full] = g.id()
		g.visibility[full] = str("visibility")
		writeJSON(w, map[string]any{"id": g.groups[full]})
	case r.Method == http.MethodGet && len(seg) == 2 && seg[0] == "projects":
		g.getByPath(w, g.projects, seg[1])
	case r.Method == http.MethodPost && (path == "/projects" || len(seg) == 3 && seg[1] == "user"):
		ns := "notify"
		for p, id := range g.groups {
			if fmt.Sprint(body["namespace_id"]) == strconv.Itoa(id) {
				ns = p
			}
		}
		full := ns + "/" + str("path")
		g.projects[full] = g.id()
		g.visibility[full] = str("visibility")
		writeJSON(w, map[string]any{"id": g.projects[full]})
	case r.Method == http.MethodGet && len(seg) == 4 && seg[2] == "members":
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPost && len(seg) == 3 && seg[2] == "members":
		writeJSON(w, map[string]any{})
	case r.Method == http.MethodPost && len(seg) == 3 && seg[2] == "access_tokens":
		g.scopes["bot"] = strs(body["scopes"])
		writeJSON(w, map[string]any{"token": fakeBotToken})
	case r.Method == http.MethodGet && len(seg) == 4 && seg[3] == "tree":
		var tree []map[string]string
		for p := range g.files[atoi(seg[1])] {
			tree = append(tree, map[string]string{"path": p, "type": "blob"})
		}
		if tree == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, tree)
	case r.Method == http.MethodPost && len(seg) == 4 && seg[3] == "commits":
		id := atoi(seg[1])
		if g.files[id] == nil {
			g.files[id] = map[string]string{}
		}
		for _, a := range field[[]any](body, "actions") {
			act, ok := a.(map[string]any)
			Expect(ok).To(BeTrue(), "action %v", a)
			p := field[string](act, "file_path")
			if act["action"] == "delete" {
				delete(g.files[id], p)
				continue
			}
			content, ok := act["content"].(string)
			Expect(ok).To(BeTrue(), "action %v", act)
			g.files[id][p] = content
		}
		g.commits[id]++
		writeJSON(w, map[string]any{"id": "deadbeef"})
	case r.Method == http.MethodGet && len(seg) == 6 && seg[3] == "files":
		content, ok := g.files[atoi(seg[1])][strings.ReplaceAll(seg[4], "%2F", "/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, err := w.Write([]byte(content))
		Expect(err).NotTo(HaveOccurred())
	case r.Method == http.MethodGet && len(seg) == 4 && seg[3] == "branches":
		id := atoi(seg[1])
		list := []map[string]any{{"name": "main", "default": true}}
		for _, b := range slices.Concat(g.branches[id], g.stale[id]) {
			list = append(list, map[string]any{"name": b, "default": false})
		}
		delete(g.stale, id)
		writeJSON(w, list)
	case r.Method == http.MethodDelete && len(seg) == 5 && seg[3] == "branches":
		id := atoi(seg[1])
		i := slices.Index(g.branches[id], seg[4])
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]string{"message": "404 Branch Not Found"})
			return
		}
		g.branches[id] = slices.Delete(g.branches[id], i, i+1)
		g.stale[id] = append(g.stale[id], seg[4])
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && len(seg) == 3 && seg[2] == "merge_requests":
		writeJSON(w, []any{})
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (g *fakeGitLab) getByPath(w http.ResponseWriter, m map[string]int, escaped string) {
	id, ok := m[strings.ReplaceAll(escaped, "%2F", "/")]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"id": id})
}

// field is m[k] as a T, or T's zero value.
func field[T any](m map[string]any, k string) T {
	v, ok := m[k].(T)
	if !ok {
		var zero T
		return zero
	}
	return v
}

func strs(v any) []string {
	list, ok := v.([]any)
	Expect(ok).To(BeTrue(), "scopes %v", v)
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, fmt.Sprint(s))
	}
	return out
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	Expect(err).NotTo(HaveOccurred())
	return n
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	Expect(json.NewEncoder(w).Encode(v)).To(Succeed())
}
