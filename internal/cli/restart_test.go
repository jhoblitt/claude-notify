package cli_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/cli/clifakes"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// listingRunner answers `gh auth token` with "tok" and `claude agents
// --json` with the listing last set, failing while none is.
type listingRunner struct {
	mu      sync.Mutex
	listing string
}

func (l *listingRunner) set(listing string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listing = listing
}

func (l *listingRunner) runner() *clifakes.FakeCommandRunner {
	run := &clifakes.FakeCommandRunner{}
	run.OutputStub = func(_ context.Context, name string, args ...string) ([]byte, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch {
		case name == "gh" && slices.Equal(args, []string{"auth", "token"}):
			return []byte("tok\n"), nil
		case name == "claude" && slices.Equal(args, []string{"agents", "--json"}) && l.listing != "":
			return []byte(l.listing), nil
		}
		return nil, errors.New("no such program here")
	}
	return run
}

var _ = Describe("a session registered before the daemon restarts", func() {
	const (
		sessionID = "6d1e0c4a-2b7f-4f3e-9c55-1a8e3b2d7f90"
		cleared   = "9f2a7c13-4e8d-4b6a-8f01-c3d5e7a9b2f4"
		pid       = 4242
	)

	var (
		token  string
		thread forge.ThreadRef
		tr     *toy.Reader
		runner *listingRunner
		edges  cli.TestEdges
		ctl    string
		sock   string
		cwd    string
		// frames are what was written to the session's socket, one a
		// connection.
		frames chan string
		// logs are what the daemons and the commands logged; outputs every
		// reply, command output and monitor line.
		logs    []*syncBuffer
		outputs []string
	)

	// put makes the thread, the account's own, read in state with head,
	// whose checks are none.
	put := func(state, head string) {
		tr.Put(forge.Detection{
			Ref: thread, NodeID: "T_1", RepoID: "R_fleet", Kind: forge.Change, State: state,
			UpdatedAt: time.Now().Add(-time.Hour), HeadOID: head, ViewerIsAuthor: true,
		}, forge.Content{Totals: map[forge.ItemKind]int{}})
		tr.PutChecks("T_1", forge.HeadChecks{HeadOID: head, Checks: []forge.Check{}})
	}

	listed := func(id string) string {
		return `[{"kind":"interactive","pid":` + strconv.Itoa(pid) + `,"sessionId":"` + id + `","status":"idle"}]`
	}

	git := func(args ...string) string {
		GinkgoHelper()
		cmd := exec.Command("git", append([]string{
			"-C", cwd, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}

	BeforeEach(func() {
		// Assembled at run time, and unlike anything else a spec writes.
		token = "zqx-" + strconv.Itoa(os.Getpid()) + "-session-socket-token-qzx"
		GinkgoT().Setenv("CLAUDE_NOTIFY_INTERVAL", "100ms")
		GinkgoT().Setenv("CLAUDE_NOTIFY_LOG_LEVEL", "debug")
		thread = forge.ThreadRef{Host: "toy.test", Repo: "fleet/east", Space: "change", Number: 1}
		p := toy.New()
		tr = p.Reader("toy.test")
		tr.SetAccount("toy-me", nil)
		tr.SetBudget(forge.Budget{Remaining: 5000, ResetAt: time.Now().Add(time.Hour)})
		put("active", strings.Repeat("1", 40))
		gh := newFakeGitHub(nil)
		runner = &listingRunner{}
		edges = cli.TestEdges{Run: runner.runner(), GitHubAPI: gh.URL, Providers: func() (*forge.Registry, []forge.Host) {
			reg, err := forge.NewRegistry(github.New(), p)
			Expect(err).NotTo(HaveOccurred())
			return reg, []forge.Host{
				{Name: "github.com", Provider: "github", Web: "https://github.com"},
				{Name: "toy.test", Provider: "toy", Web: "https://toy.test"},
			}
		}}
		ctl = control.SocketPath(runtimeDir())
		logs, outputs = nil, nil

		cwd = filepath.Join(home, "work")
		Expect(os.Mkdir(cwd, 0o700)).To(Succeed())
		git("init", "-q")
		git("commit", "-q", "--allow-empty", "-m", "work")

		socks := filepath.Join(home, "cc")
		Expect(os.Mkdir(socks, 0o700)).To(Succeed())
		sock = filepath.Join(socks, strconv.Itoa(pid)+".sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "unix", sock)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)
		frames = make(chan string, 8)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				raw, _ := bufio.NewReader(conn).ReadString(0) //nolint:errcheck // EOF ends the frame
				_ = conn.Close()                              //nolint:errcheck // read to the end already
				frames <- raw
			}
		}()
	})

	// start runs the daemon command until the returned stop is called, and
	// waits until it answers.
	start := func(ctx context.Context) (stop func()) {
		GinkgoHelper()
		runCtx, cancel := context.WithCancel(ctx)
		buf := &syncBuffer{}
		logs = append(logs, buf)
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, buf) }()
		Eventually(func() error {
			_, err := control.Call(ctx, ctl, control.Request{Op: control.OpStatus})
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		stopped := false
		stop = func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		}
		DeferCleanup(stop)
		return stop
	}

	call := func(ctx context.Context, op, id string, body any) control.Response {
		GinkgoHelper()
		raw, err := json.Marshal(body)
		Expect(err).NotTo(HaveOccurred())
		resp, err := control.Call(ctx, ctl, control.Request{Op: op, Session: id, Body: raw})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.OK).To(BeTrue(), "%s: %s", op, resp.Outcome)
		outputs = append(outputs, string(resp.Body))
		return resp
	}

	hook := func(event, source, mode string) daemon.HookBody {
		return daemon.HookBody{Event: event, Source: source, Socket: sock, Token: token, Cwd: cwd, Mode: mode}
	}

	status := func(ctx context.Context) daemon.StatusResult {
		GinkgoHelper()
		resp := call(ctx, control.OpStatus, "", nil)
		var st daemon.StatusResult
		Expect(json.Unmarshal(resp.Body, &st)).To(Succeed())
		out, errs := &syncBuffer{}, &syncBuffer{}
		// The command installs the process's default logger, writing to errs.
		logs = append(logs, errs)
		Expect(cli.Run(ctx, []string{"status", "--pending"}, nil, out, errs)).To(Succeed())
		outputs = append(outputs, out.String())
		return st
	}

	sessionIn := func(st daemon.StatusResult, id string) daemon.SessionStatus {
		for _, s := range st.Sessions {
			if s.Session == id {
				return s
			}
		}
		return daemon.SessionStatus{}
	}

	detects := func() int {
		n := 0
		for _, c := range tr.Calls() {
			if c == "Detect:T_1" {
				n++
			}
		}
		return n
	}

	// sweeps waits for n more sweeps that read the thread to begin, so the
	// sweep before them has ended.
	sweeps := func(n int) {
		GinkgoHelper()
		from := detects()
		Eventually(detects).WithTimeout(timeout).WithPolling(polling).Should(BeNumerically(">=", from+n))
	}

	// register runs the first daemon: the session registers with mode,
	// binds the thread, and the thread is baselined; then the daemon stops.
	register := func(ctx context.Context, mode string) {
		GinkgoHelper()
		runner.set(listed(sessionID))
		stop := start(ctx)
		call(ctx, control.OpHook, sessionID, hook(deliver.EventSessionStart, session.SourceStartup, mode))
		call(ctx, control.OpBind, sessionID,
			daemon.ThreadBody{Host: thread.Host, Repo: thread.Repo, Space: thread.Space, Number: thread.Number})
		sweeps(2)
		stop()
		Expect(frames).NotTo(Receive(), "nothing woke the session before the restart")
	}

	file := func() string { return filepath.Join(runtimeDir(), "claude-notify", session.RegistrationsFile) }

	// tokenNowhere checks the token is in no log line, no reply, no output
	// and no file but the registrations file.
	tokenNowhere := func() {
		GinkgoHelper()
		var all strings.Builder
		for _, l := range logs {
			all.WriteString(l.String())
		}
		Expect(all.String()).To(ContainSubstring(`"level":"DEBUG"`), "logged at debug level")
		Expect(strings.Contains(all.String(), token)).To(BeFalse(), "the token is in it")
		for _, out := range outputs {
			Expect(strings.Contains(out, token)).To(BeFalse(), "the token is in it")
		}
		Expect(filepath.WalkDir(home, func(path string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() || path == file() {
				return err
			}
			raw, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Contains(string(raw), token)).To(BeFalse(), "file %s", path)
			return nil
		})).To(Succeed())
	}

	// monitorUntil reads a monitor's lines, the replay first, until each of
	// want is in one of them.
	monitorUntil := func(ctx context.Context, want ...string) {
		GinkgoHelper()
		raw, err := json.Marshal(daemon.MonitorBody{Replay: monitor.Keep})
		Expect(err).NotTo(HaveOccurred())
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		_, st, err := control.Open(readCtx, ctl, control.Request{Op: control.OpMonitor, Body: raw})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(st.Close)
		var lines []string
		seen := func(w string) bool {
			return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, w) })
		}
		for slices.ContainsFunc(want, func(w string) bool { return !seen(w) }) {
			var fr daemon.MonitorFrame
			Expect(st.Next(&fr)).To(Succeed(), "lines so far: %v", lines)
			lines = append(lines, fr.Kind+": "+fr.Subject+" "+fr.Text)
			outputs = append(outputs, lines[len(lines)-1])
		}
	}

	It("is written to once a live listing confirms it, with no hook in between, and nothing is written before",
		func(ctx SpecContext) {
			register(ctx, "default")
			fi, err := os.Lstat(file())
			Expect(err).NotTo(HaveOccurred(), "a clean stop leaves the file")
			Expect(fi.Mode()).To(Equal(fs.FileMode(0o600)))
			put("done", strings.Repeat("1", 40))
			runner.set("")

			start(ctx)
			sweeps(3)

			Expect(frames).NotTo(Receive(), "nothing is written before a listing confirms the session")
			Expect(sessionIn(status(ctx), sessionID).Registered).To(BeFalse())

			runner.set(listed(sessionID))
			var frame string
			Eventually(frames).WithTimeout(timeout).WithPolling(polling).Should(Receive(&frame))
			auth, rest, _ := strings.Cut(frame, "\n")
			// Compared so that a failure prints no token.
			Expect(strings.Compare(auth, `{"type":"auth","token":"`+token+`"}`)).To(BeZero(),
				"the frame opens with the token's auth line")
			Expect(rest).To(ContainSubstring(`"type":"user"`))
			Expect(rest).To(ContainSubstring("fleet/east"))
			st := sessionIn(status(ctx), sessionID)
			Expect(st.Registered).To(BeTrue())
			Expect(st.PID).To(Equal(pid))
			Expect(st.Mode).To(Equal("default"))

			// The session's own push, its head a commit in its directory, is
			// suppressed: the restored working directory is used.
			put("done", git("rev-parse", "HEAD"))
			monitorUntil(ctx, "over its socket", "for "+sessionID[:8]+": the session's own push; never shown")

			// A /clear in the session moves its bindings to its new id.
			call(ctx, control.OpHook, cleared, hook(deliver.EventSessionStart, session.SourceClear, "default"))
			after := status(ctx)
			Expect(sessionIn(after, cleared).Bindings).To(HaveLen(1))
			Expect(sessionIn(after, sessionID).Bindings).To(BeEmpty())

			tokenNowhere()
			raw, err := os.ReadFile(file())
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Contains(string(raw), `"id":"`+cleared+`"`)).To(BeTrue(), "the hook's registration replaced the entry")
			Expect(strings.Contains(string(raw), sessionID)).To(BeFalse(), "the cleared session's entry is gone")
		})

	// inFlightAtStop runs a daemon in which the thread finishes and a frame
	// is written to the session, which, when shown is set, a prompt then
	// shows; the daemon stops cleanly while the frame is in flight, its
	// deadlines a minute off, far beyond any stall between the frame's
	// arrival and the stop. It returns the frame.
	inFlightAtStop := func(ctx context.Context, shown bool) string {
		GinkgoHelper()
		GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_IDLE_DEADLINE", "1m")
		GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_END_CONFIRM", "1m")
		register(ctx, "default")
		put("done", strings.Repeat("1", 40))
		stop := start(ctx)
		var frame string
		Eventually(frames).WithTimeout(timeout).WithPolling(polling).Should(Receive(&frame))
		if shown {
			body := hook(deliver.EventPrompt, "", "default")
			body.Prompt = frame
			call(ctx, control.OpHook, sessionID, body)
		}
		stop()
		return frame
	}

	// unconfirmed starts the daemon again with no listing to read, and
	// checks that it writes nothing and keeps the frame's facts in flight in
	// a digest in state, while the session is not registered.
	unconfirmed := func(ctx context.Context, state string) {
		GinkgoHelper()
		runner.set("")
		start(ctx)
		sweeps(3)
		Expect(frames).NotTo(Receive(), "nothing is written before a listing confirms the session")
		st := sessionIn(status(ctx), sessionID)
		Expect(st.Registered).To(BeFalse())
		Expect(st.Delivery.InFlight).To(BeNumerically(">", 0), "nothing is lost")
		Expect(st.Delivery.Digests).To(ConsistOf(HaveField("State", state)))
	}

	It("keeps a frame in flight at a clean stop, writes nothing before a listing confirms the session, and once "+
		"one does, with no hook, gives the frame back after the idle deadline and writes its facts again",
		func(ctx SpecContext) {
			GinkgoT().Setenv("CLAUDE_NOTIFY_TICK_INTERVAL", "100ms")
			GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_STATUS_INTERVAL", "100ms")
			inFlightAtStop(ctx, false)
			GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_IDLE_DEADLINE", "300ms")

			unconfirmed(ctx, string(deliver.DigestWritten))

			runner.set(listed(sessionID))
			var again string
			Eventually(frames).WithTimeout(timeout).WithPolling(polling).Should(Receive(&again))
			// A fault for the frame given back would have held this one back
			// for retry-gap, an hour; this one is in turn given back, with a
			// fault of its own, once the idle session leaves it unshown.
			Expect(again).To(ContainSubstring("fleet/east"))
			tokenNowhere()
		})

	It("keeps a frame a prompt showed in a turn running at a clean stop, writes nothing before a listing "+
		"confirms the session, and once one does, with no hook, gives it back when the session is seen idle "+
		"through end-confirm and writes its facts again", func(ctx SpecContext) {
		GinkgoT().Setenv("CLAUDE_NOTIFY_TICK_INTERVAL", "100ms")
		GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_STATUS_INTERVAL", "100ms")
		inFlightAtStop(ctx, true)
		GinkgoT().Setenv("CLAUDE_NOTIFY_DELIVERY_END_CONFIRM", "2500ms")

		unconfirmed(ctx, string(deliver.DigestDelivered))

		runner.set(listed(sessionID))
		var again string
		Eventually(frames).WithTimeout(2 * timeout).WithPolling(polling).Should(Receive(&again))
		Expect(again).To(ContainSubstring("fleet/east"))
		Expect(sessionIn(status(ctx), sessionID).Delivery.IncompleteTurns).To(BeZero())
		tokenNowhere()
	})

	It("keeps a recorded bypass-permissions mode, which gets no socket digest", func(ctx SpecContext) {
		register(ctx, deliver.ModeBypass)
		put("done", strings.Repeat("1", 40))

		start(ctx)
		Eventually(func() bool { return sessionIn(status(ctx), sessionID).Registered }).
			WithTimeout(timeout).WithPolling(polling).Should(BeTrue())
		sweeps(3)

		Expect(sessionIn(status(ctx), sessionID).Mode).To(Equal(deliver.ModeBypass))
		Expect(frames).NotTo(Receive(), "a bypass-permissions session gets nothing on its socket")
		tokenNowhere()
	})

	It("forgets a session whose socket is gone once a listing read after its last hook does not show it",
		func(ctx SpecContext) {
			runner.set(listed("another-session"))
			start(ctx)
			call(ctx, control.OpHook, sessionID, hook(deliver.EventSessionStart, session.SourceStartup, "default"))
			// registered reads status, which reads the listing first.
			registered := func() bool {
				st := status(ctx)
				return sessionIn(st, sessionID).Registered || slices.Contains(st.OtherRegisteredIDs, sessionID)
			}
			Expect(registered()).To(BeTrue(), "its socket is there")

			Expect(os.Remove(sock)).To(Succeed())

			Expect(registered()).To(BeFalse())
		})

	It("forgets, with no wake traffic and no status, the sessions that registered and ended, and then reads "+
		"no more listings than a daemon of live sessions", func(ctx SpecContext) {
		run, ok := edges.Run.(*clifakes.FakeCommandRunner)
		Expect(ok).To(BeTrue())
		// listings counts the live listings read so far.
		listings := func() int {
			n := 0
			for i := range run.OutputCallCount() {
				if _, name, _ := run.OutputArgsForCall(i); name == "claude" {
					n++
				}
			}
			return n
		}
		register(ctx, "default")
		runner.set(listed(sessionID))
		start(ctx)
		call(ctx, control.OpHook, sessionID, hook(deliver.EventSessionStart, session.SourceResume, "default"))
		sweeps(2)
		for i := range 5 {
			ended := filepath.Join(filepath.Dir(sock), strconv.Itoa(5000+i)+".sock")
			var lc net.ListenConfig
			ln, err := lc.Listen(ctx, "unix", ended)
			Expect(err).NotTo(HaveOccurred())
			body := hook(deliver.EventSessionStart, session.SourceStartup, "default")
			body.Socket = ended
			call(ctx, control.OpHook, fmt.Sprintf("ended-%d", i), body)
			Expect(ln.Close()).To(Succeed(), "the session ends and its socket goes")
		}
		// A hook of the live session writes the file, which finds them gone.
		call(ctx, control.OpHook, sessionID, hook(deliver.EventStop, "", "default"))
		before := listings()

		sweeps(2)

		Expect(listings()).To(BeNumerically(">", before), "a sweep read a listing, with no wake and no status")
		Expect(status(ctx).OtherRegistered).To(BeZero(), "none of them is registered")
		after := listings()
		sweeps(3)
		Expect(listings()).To(Equal(after), "with only live sessions, a sweep reads none")
	})

	It("starts with no registrations when the file does not load, removing it with a warning that quotes nothing",
		func(ctx SpecContext) {
			Expect(os.MkdirAll(filepath.Dir(file()), 0o700)).To(Succeed())
			Expect(os.WriteFile(file(), []byte(`{"version":1,"sessions":"`+token+`"}`), 0o600)).To(Succeed())

			start(ctx)

			Expect(sessionIn(status(ctx), sessionID).Registered).To(BeFalse())
			_, err := os.Lstat(file())
			Expect(err).To(MatchError(fs.ErrNotExist))
			Expect(logs[0].String()).To(ContainSubstring(`"level":"WARN","msg":"session registrations file did not load; removed"`))
			Expect(strings.Contains(logs[0].String(), token)).To(BeFalse(), "the token is in it")
		})
})
