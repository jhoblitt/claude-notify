package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// replayed is what monitor prints of a toy daemon's two sweeps, the second
// finding the proposal finished.
var replayed = []string{
	"16:42:07 fact     toy.test/fleet/east!1  Current level: ACTIVE. Review decision: undecided. CI on head 1111111: PASSED.",
	"16:42:07 held     toy.test/fleet/east!1  for rgw-go: this kind of change never wakes; waits for its next digest",
	"16:42:07 sweep    ok, 1 thread read",
	"16:42:09 fact     toy.test/fleet/east!1  Finished.",
	"16:42:09 queued   toy.test/fleet/east!1  wake (the account's own thread), for rgw-go",
	"16:42:09 sweep    ok, 1 thread read",
	"16:42:09 sent     rgw-go                 2 facts, over its socket",
}

var _ = Describe("monitor", func() {
	const (
		sid   = "0024afcc-a85e-494f-828d-98ad458cf00b"
		host  = "toy.test"
		login = "toy-me"
		head  = "1111111111111111111111111111111111111111"
		retry = 20 * time.Millisecond
	)

	var (
		p      *toy.Provider
		tr     *toy.Reader
		store  *registry.Store
		clock  *specClock
		edges  cli.TestEdges
		stdout *syncBuffer
	)

	proposal := func(n int) forge.ThreadRef {
		return forge.ThreadRef{Host: host, Repo: "fleet/east", Space: "change", Number: n}
	}
	detection := func(n int) forge.Detection {
		return forge.Detection{
			Ref: proposal(n), NodeID: fmt.Sprintf("T_%d", n), RepoID: "R_fleet", Kind: forge.Change, State: "active",
			UpdatedAt: clock.Now().Add(-time.Hour), HeadOID: head, Rollup: "CALM", ViewerIsAuthor: true,
		}
	}

	BeforeEach(func() {
		p = toy.New()
		tr = p.Reader(host)
		clock = &specClock{now: time.Date(2026, 12, 17, 16, 42, 7, 0, time.Local)}
		stdout = &syncBuffer{}
		edges = cli.TestEdges{MonitorRetry: retry}
		var err error
		store, _, err = registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		Expect(store.Bind(registry.Binding{
			Thread: proposal(1), NodeID: "T_1", RepoID: "R_fleet", Kind: forge.Change, Own: true,
			Session: sid, Role: registry.Subscriber, Origin: registry.OriginCommand,
		})).To(Succeed())
		tr.Put(detection(1), forge.Content{Totals: map[forge.ItemKind]int{}})
		tr.PutChecks("T_1", forge.HeadChecks{HeadOID: head, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}}})
	})

	// newRig is a daemon over the toy host, for sid named rgw-go, with a
	// fresh event log, as after a restart.
	newRig := func() rig {
		decl := p.Declaration()
		pol := policy.New([]policy.Host{{
			Name: host, Web: "https://" + host, Decl: decl, TrustedPaths: []string{"fleet"}, WakeList: decl.DefaultWake,
		}}, policy.Budgets{}, nil)
		pol.SetViewer(host, login)
		return rig{
			Hosts:  []daemon.Host{{Name: host, Provider: p, Reader: tr, Account: login}},
			Policy: pol, Store: store, Sender: &deliverfakes.FakeSender{}, Clock: clock, Config: daemon.Defaults(),
			Sessions: []session.Registration{{ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock"}},
			Events:   monitor.New(clock.Now, monitor.Options{}),
			Names:    map[string]string{sid: "rgw-go"},
		}
	}

	// sweepTwice sweeps once for the baseline, then two seconds later with
	// the proposal finished.
	sweepTwice := func(ctx context.Context, d *daemon.Daemon) {
		GinkgoHelper()
		Expect(d.Cycle(ctx)).To(Succeed())
		clock.advance(2 * time.Second)
		finished := detection(1)
		finished.State, finished.UpdatedAt = "done", clock.Now()
		tr.Put(finished, forge.Content{Totals: map[forge.ItemKind]int{}})
		Expect(d.Cycle(ctx)).To(Succeed())
	}

	// run runs monitor with args until the returned stop is called, which
	// returns what the command returned.
	run := func(args ...string) (stop func() error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- cli.RunWith(ctx, edges, append([]string{"monitor"}, args...), nil, stdout, &syncBuffer{})
		}()
		stopped := false
		stop = func() error {
			if !stopped {
				stopped = true
				cancel()
			}
			var err error
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(&err))
			return err
		}
		DeferCleanup(func() {
			if !stopped {
				Expect(stop()).To(Succeed())
			}
		})
		return stop
	}

	// untimed is the output's lines with their time of day cut off.
	untimed := func() []string {
		var out []string
		for l := range strings.Lines(stdout.String()) {
			Expect(l).To(MatchRegexp(`^\d\d:\d\d:\d\d `))
			out = append(out, strings.TrimSuffix(l[len("15:04:05 "):], "\n"))
		}
		return out
	}

	It("prints each line the daemon composed, by its local time of day, until interrupted", func(ctx SpecContext) {
		sweepTwice(ctx, newRig().serve(ctx))

		stop := run()

		Eventually(stdout.String).WithTimeout(timeout).Should(Equal(strings.Join(replayed, "\n") + "\n"))
		Expect(stop()).To(Succeed(), "an interrupt is no failure")
	})

	It("replays only as many lines as --replay asks for, and then what happens", func(ctx SpecContext) {
		d := newRig().serve(ctx)
		Expect(d.Cycle(ctx)).To(Succeed())

		run("--replay", "1")
		Eventually(stdout.String).WithTimeout(timeout).Should(Equal(replayed[2] + "\n"))
		clock.advance(2 * time.Second)
		Expect(d.Cycle(ctx)).To(Succeed())
		Eventually(stdout.String).WithTimeout(timeout).Should(Equal(replayed[2] + "\n" + "16:42:09 sweep    ok, 1 thread read\n"))
	})

	It("colors the kind and dims the time only on a terminal, and not under NO_COLOR", func(ctx SpecContext) {
		sweepTwice(ctx, newRig().serve(ctx))
		edges.Terminal = func(w io.Writer) bool { return w == io.Writer(stdout) }

		stop := run("--replay", "1")
		Eventually(stdout.String).WithTimeout(timeout).Should(Equal(
			"\x1b[2m16:42:09\x1b[0m \x1b[32msent\x1b[0m     rgw-go                 2 facts, over its socket\n"))
		Expect(stop()).To(Succeed())

		GinkgoT().Setenv("NO_COLOR", "1")
		stdout = &syncBuffer{}
		run("--replay", "1")
		Eventually(stdout.String).WithTimeout(timeout).Should(Equal(replayed[6] + "\n"))
	})

	It("says when the daemon goes away, and attaches again with its replay once it is back", func(ctx SpecContext) {
		path := control.SocketPath(runtimeDir())
		first := newRig()
		d := first.build()
		sweepTwice(ctx, d)
		l, err := control.Listen(ctx, path)
		Expect(err).NotTo(HaveOccurred())
		sctx, stopServing := context.WithCancel(context.Background())
		served := make(chan error, 1)
		go func() { served <- l.Serve(sctx, d) }()

		run("--replay", "2")
		Eventually(untimed).WithTimeout(timeout).Should(HaveLen(2))
		stopServing()
		Eventually(served).WithTimeout(timeout).Should(Receive(BeNil()))
		Eventually(untimed).WithTimeout(timeout).Should(HaveLen(3))
		Consistently(untimed).WithTimeout(5*retry).Should(HaveLen(3), "said once, however many tries")

		restarted := newRig()
		d = restarted.build()
		Expect(d.Cycle(ctx)).To(Succeed())
		serveHandler(d)

		Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{
			"sweep    ok, 1 thread read",
			"sent     rgw-go                 2 facts, over its socket",
			"monitor  the daemon went away; trying again every 20ms",
			"monitor  attached to the daemon again",
			"sweep    ok, 1 thread read",
			"sent     rgw-go                 2 facts, over its socket",
		}), "the restarted daemon's replay: the facts in flight when it stopped are sent again")
	})

	Describe("a --session the daemon does not know after a restart", func() {
		const (
			known   = "abcd1111-0000-4000-8000-000000000000"
			another = "abcd2222-0000-4000-8000-000000000000"
		)

		// register has d see id run a session-start hook.
		register := func(ctx context.Context, d *daemon.Daemon, id string) {
			GinkgoHelper()
			body, err := json.Marshal(daemon.HookBody{Event: deliver.EventSessionStart})
			Expect(err).NotTo(HaveOccurred())
			Expect(d.Handle(ctx, control.Request{Op: control.OpHook, Session: id, Body: body}).OK).To(BeTrue())
		}

		// restarted serves a daemon that knows the session known only by its
		// registration, runs monitor --session abcd against it, stops it, and
		// returns the daemon that replaces it, not yet served, and what waits
		// for the command to end by itself.
		restarted := func(ctx SpecContext) (*daemon.Daemon, func() error) {
			GinkgoHelper()
			first := newRig()
			d := first.build()
			register(ctx, d, known)
			l, err := control.Listen(ctx, control.SocketPath(runtimeDir()))
			Expect(err).NotTo(HaveOccurred())
			sctx, stopServing := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- l.Serve(sctx, d) }()
			mctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- cli.RunWith(mctx, edges, []string{"monitor", "--session", "abcd", "--replay", "0"}, nil, stdout, &syncBuffer{})
			}()
			ended := false
			wait := func() error {
				var err error
				Eventually(done).WithTimeout(timeout).Should(Receive(&err))
				ended = true
				return err
			}
			DeferCleanup(func() {
				cancel()
				if !ended {
					Expect(wait()).To(Succeed())
				}
			})
			Eventually(first.Events.Attached).WithTimeout(timeout).Should(Equal(1))
			stopServing()
			Eventually(served).WithTimeout(timeout).Should(Receive(BeNil()))
			Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{
				"monitor  the daemon went away; trying again every 20ms",
			}))
			return newRig().build(), wait
		}

		It("says so once and keeps trying until the daemon knows it", func(ctx SpecContext) {
			d, _ := restarted(ctx)
			serveHandler(d)
			Eventually(untimed).WithTimeout(timeout).Should(HaveLen(2))
			Consistently(untimed).WithTimeout(5*retry).Should(Equal([]string{
				"monitor  the daemon went away; trying again every 20ms",
				"monitor  the daemon does not know session abcd yet; trying again every 20ms",
			}), "said once, however many tries")

			register(ctx, d, known)

			Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{
				"monitor  the daemon went away; trying again every 20ms",
				"monitor  the daemon does not know session abcd yet; trying again every 20ms",
				"monitor  attached to the daemon again",
			}))
		})

		It("ends when the session it names is no longer one session", func(ctx SpecContext) {
			d, wait := restarted(ctx)
			register(ctx, d, known)
			register(ctx, d, another)
			serveHandler(d)

			Expect(wait()).To(MatchError("daemon refused the request: more than one session's id begins with abcd; " +
				"give more of the id (ambiguous)"))
		})
	})

	It("waits for a daemon that is not running yet", func(ctx SpecContext) {
		run("--replay", "1")
		Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{"monitor  the daemon cannot be reached; trying again every 20ms"}))

		d := newRig().build()
		Expect(d.Cycle(ctx)).To(Succeed())
		serveHandler(d)

		Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{
			"monitor  the daemon cannot be reached; trying again every 20ms",
			"monitor  attached to the daemon",
			"sweep    ok, 1 thread read",
		}))
	})

	It("says in one line that a daemon which does not know the request is older than the command", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response { return control.Response{OK: true} })

		err := cli.RunWith(ctx, edges, []string{"monitor"}, nil, stdout, &syncBuffer{})

		Expect(err).To(MatchError("the running daemon is older than this command and cannot be monitored; " +
			"restart it with `claude-notify daemon`"))
		Expect(stdout.String()).To(BeEmpty())
	})

	It("is refused while eight monitors are attached", func(ctx SpecContext) {
		newRig().serve(ctx)
		body, err := json.Marshal(daemon.MonitorBody{})
		Expect(err).NotTo(HaveOccurred())
		for range monitor.MaxMonitors {
			_, st, openErr := control.Open(ctx, control.SocketPath(runtimeDir()), control.Request{Op: control.OpMonitor, Body: body})
			Expect(openErr).NotTo(HaveOccurred())
			DeferCleanup(st.Close)
		}

		err = cli.RunWith(ctx, edges, []string{"monitor"}, nil, stdout, &syncBuffer{})

		Expect(err).To(MatchError("daemon refused the request: the daemon already has 8 monitors attached; " +
			"close one and try again (too_many_monitors)"))
	})

	It("shows only the session --session picks, and refuses one it does not", func(ctx SpecContext) {
		sweepTwice(ctx, newRig().serve(ctx))

		run("--session", "0024a")
		Eventually(untimed).WithTimeout(timeout).Should(Equal([]string{
			"fact     toy.test/fleet/east!1  Current level: ACTIVE. Review decision: undecided. CI on head 1111111: PASSED.",
			"held     toy.test/fleet/east!1  for rgw-go: this kind of change never wakes; waits for its next digest",
			"fact     toy.test/fleet/east!1  Finished.",
			"queued   toy.test/fleet/east!1  wake (the account's own thread), for rgw-go",
			"sent     rgw-go                 2 facts, over its socket",
		}), "no sweep line")

		err := cli.RunWith(ctx, edges, []string{"monitor", "--session", "ffff"}, nil, &syncBuffer{}, &syncBuffer{})
		Expect(err).To(MatchError("daemon refused the request: no session's id is or begins with ffff (no_match)"))
	})

	It("refuses a negative --replay", func(ctx SpecContext) {
		Expect(cli.RunWith(ctx, edges, []string{"monitor", "--replay", "-1"}, nil, stdout, &syncBuffer{})).
			To(MatchError("--replay must be 0 or more"))
	})
})
