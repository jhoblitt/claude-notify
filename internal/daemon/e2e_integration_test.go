//go:build integration

package daemon_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// The spec reads this repository and no other: the author's private
// throwaway, whose pull request e2eNumber the token's account opened. With
// a token that cannot read it, or for another account, the spec skips.
const (
	e2eRepo   = "jhoblitt/gh-event-spike-throwaway"
	e2eNumber = 3
	// e2ePID is above Linux's largest pid_max, so no process can have it.
	e2ePID     = 99999999
	e2eSession = "00000000-0000-4000-8000-0000000000e2"
	githubAPI  = "https://api.github.com"
	// githubReadTimeout bounds the token and account reads; the daemon's
	// own sweep and resolve timeouts bound the rest.
	githubReadTimeout = 30 * time.Second
)

// The forge client refuses every request but a GET and a GraphQL query, so
// nothing here can change GitHub.
var _ = Describe("the core loop against GitHub", Label("integration"), func() {
	It("holds a new binding's level statement, gives it to the next prompt, and empties the queue at the stop",
		SpecTimeout(4*time.Minute), func(ctx SpecContext) {
			readCtx, cancel := context.WithTimeout(ctx, githubReadTimeout)
			defer cancel()
			tokens := github.GHTokenSource(daemon.ExecRunner{})
			if _, err := tokens.Token(readCtx); err != nil {
				Skip("no GitHub token (set " + github.TokenEnv + " or log in with gh): " + err.Error())
			}
			fc := github.NewClient(&http.Client{Timeout: githubReadTimeout}, githubAPI, tokens)
			viewer, err := fc.Viewer(readCtx)
			Expect(err).NotTo(HaveOccurred(), "reading the token's account")
			target := forge.ThreadRef{Host: "github.com", Repo: e2eRepo, Number: e2eNumber}
			if det, resolveErr := fc.Resolve(readCtx, target); resolveErr != nil || !det.ViewerIsAuthor {
				Skip("this spec reads " + target.String() + ", the author's own throwaway pull request, " +
					"which the token's account cannot read or did not open")
			}

			dir := GinkgoT().TempDir()
			store, rec, err := registry.Open(filepath.Join(dir, "state"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)
			pol := githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, viewer.Login, daemon.GitCommitFinder{})
			sessions := session.NewDirectory()
			lister := &deliverfakes.FakeLister{}
			lister.LiveReturns([]session.Live{{PID: e2ePID, SessionID: e2eSession, Status: session.StatusIdle}}, nil)
			logger := slog.New(slog.NewJSONHandler(GinkgoWriter, nil))
			dl := deliver.New(deliver.Deps{
				Sender: deliver.SocketSender{}, Lister: lister, Sessions: sessions,
				Budget: pol, Trust: pol, Store: store, Authors: pol, Logger: logger,
			}, deliver.DefaultOptions())
			cfg := daemon.Defaults()
			cfg.SweepTimeout = time.Minute
			d, err := daemon.New(daemon.Deps{
				Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: fc, Legacy: true}},
				Store: store, Policy: pol, Deliverer: dl, Sessions: sessions,
				Logger: logger, Recovery: rec,
			}, cfg)
			Expect(err).NotTo(HaveOccurred())

			// The daemon takes the session's pid from its socket's file name.
			socket := filepath.Join(dir, strconv.Itoa(e2ePID)+".sock")
			writes := acceptOn(ctx, socket)

			call := func(op string, body any) control.Response {
				GinkgoHelper()
				raw, err := json.Marshal(body)
				Expect(err).NotTo(HaveOccurred())
				return d.Handle(ctx, control.Request{Op: op, Session: e2eSession, Body: raw})
			}
			hook := func(body daemon.HookBody) daemon.HookResult {
				GinkgoHelper()
				resp := call(control.OpHook, body)
				Expect(resp.Outcome).To(Equal(daemon.OutcomeOK), "hook %s", body.Event)
				var res daemon.HookResult
				Expect(json.Unmarshal(resp.Body, &res)).To(Succeed())
				return res
			}
			delivery := func() daemon.DeliveryStatus {
				GinkgoHelper()
				resp := d.Handle(ctx, control.Request{Op: control.OpStatus})
				var st daemon.StatusResult
				Expect(json.Unmarshal(resp.Body, &st)).To(Succeed())
				for _, s := range st.Sessions {
					if s.Session == e2eSession {
						Expect(s.Registered).To(BeTrue(), "session %s registered", e2eSession)
						Expect(s.PID).To(Equal(e2ePID))
						return s.Delivery
					}
				}
				Fail("status does not list session " + e2eSession)
				return daemon.DeliveryStatus{}
			}
			registration := daemon.HookBody{Mode: "default", Cwd: dir, Socket: socket, Token: "e2e-messaging-token"}

			start := registration
			start.Event, start.Source = deliver.EventSessionStart, "startup"
			hook(start)
			Expect(call(control.OpBind, daemon.ThreadBody{Host: "github.com", Repo: e2eRepo, Number: e2eNumber}).Outcome).
				To(Equal(daemon.OutcomeOK), "binding %s#%d", e2eRepo, e2eNumber)

			Expect(d.Cycle(ctx)).To(Succeed(), "first sweep")
			Expect(d.Cycle(ctx)).To(Succeed(), "second sweep")
			got := delivery()
			Expect(got.Waiting).To(BeNumerically(">=", 1), "the level statement waits")
			Expect(got.WaitingWake).To(Equal(0), "a level statement is held")
			Consistently(writes).WithTimeout(time.Second).WithPolling(50*time.Millisecond).
				ShouldNot(Receive(), "nothing is written to a session for a held fact")

			prompt := registration
			prompt.Event, prompt.Prompt = deliver.EventPrompt, "what changed on GitHub?"
			reply := hook(prompt)
			GinkgoWriter.Println(reply.Context)
			Expect(reply.Token).NotTo(BeEmpty(), "a reply carrying facts awaits acknowledgement")
			Expect(reply.Context).To(ContainSubstring(e2eRepo + "#" + strconv.Itoa(e2eNumber) + " (pull request you opened)"))
			Expect(reply.Context).To(MatchRegexp(`(?m)^\s*- Current level: (OPEN|CLOSED|MERGED)\b`))
			Expect(delivery().InFlight).To(BeNumerically(">=", 1), "the reply's facts are in flight")

			hook(daemon.HookBody{Event: deliver.EventAck, AckToken: reply.Token})
			hook(daemon.HookBody{Event: deliver.EventStop})
			Expect(delivery()).To(Equal(daemon.DeliveryStatus{}), "the stop completes the acknowledged reply")
			Expect(store.Pending(e2eSession)).To(BeEmpty())
			Consistently(writes).WithTimeout(time.Second).WithPolling(50 * time.Millisecond).ShouldNot(Receive())
		})
})

// acceptOn listens on a Unix socket at path for the spec's lifetime and
// passes on every connection made to it: one is the daemon writing a frame.
func acceptOn(ctx context.Context, path string) <-chan net.Conn {
	GinkgoHelper()
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(l.Close)
	conns := make(chan net.Conn, 8)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns <- conn
		}
	}()
	return conns
}
