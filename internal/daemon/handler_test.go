package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

const secretToken = "tok-SECRET-0123"

func request(op, sess string, body any) control.Request {
	GinkgoHelper()
	raw, err := json.Marshal(body)
	Expect(err).NotTo(HaveOccurred())
	return control.Request{Op: op, Session: sess, Body: raw}
}

func threadReq(op, sess string, n int) control.Request {
	return request(op, sess, daemon.ThreadBody{Host: "github.com", Repo: "octo/repo", Number: n})
}

func promptBody() daemon.HookBody {
	return daemon.HookBody{
		Event: deliver.EventPrompt, Prompt: "fix the bug", Mode: "default", Cwd: "/work/s1",
		Socket: "/run/user/1000/cc-socks/4242.sock", Token: secretToken,
	}
}

var _ = Describe("Handle", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.sessions.RegisterStub = func(r session.Registration, source string) string {
			h.log("register:%s", r.ID)
			return ""
		}
		h.store.MoveSessionStub = func(from, to string) error {
			h.log("move:%s->%s", from, to)
			return nil
		}
		h.deliverer.MovedStub = func(from, to string) { h.log("moved:%s->%s", from, to) }
		h.deliverer.OnHookStub = func(_ context.Context, e deliver.HookEvent) deliver.HookReply {
			h.log("onhook:%s", e.Session)
			return deliver.HookReply{Context: "digest text", Token: "ack-1"}
		}
	})

	Describe("hook", func() {
		It("registers the session and returns the deliverer's reply", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
			var got daemon.HookResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got).To(Equal(daemon.HookResult{Context: "digest text", Token: "ack-1"}))

			reg, source := h.sessions.RegisterArgsForCall(0)
			Expect(reg).To(Equal(session.Registration{
				ID: s1, Socket: "/run/user/1000/cc-socks/4242.sock", Token: secretToken,
				Cwd: "/work/s1", Mode: "default", PID: 4242, RegisteredAt: t0,
			}))
			Expect(source).To(BeEmpty())
			_, ev := h.deliverer.OnHookArgsForCall(0)
			Expect(ev).To(Equal(deliver.HookEvent{
				Session: s1, Event: deliver.EventPrompt, Prompt: "fix the bug", Mode: "default", At: t0,
			}))
			Expect(h.called()).To(Equal([]string{"register:s1", "onhook:s1"}))
		})

		It("passes the acknowledged token and the start source to the deliverer", func(ctx SpecContext) {
			h.d.Handle(ctx, request(control.OpHook, s1, daemon.HookBody{Event: deliver.EventAck, AckToken: "ack-1"}))
			h.d.Handle(ctx, request(control.OpHook, s1, daemon.HookBody{
				Event: deliver.EventSessionStart, Source: session.SourceResume,
			}))

			_, ack := h.deliverer.OnHookArgsForCall(0)
			Expect(ack.AckToken).To(Equal("ack-1"))
			_, start := h.deliverer.OnHookArgsForCall(1)
			Expect(start.Source).To(Equal(session.SourceResume))
			_, source := h.sessions.RegisterArgsForCall(1)
			Expect(source).To(Equal(session.SourceResume))
		})

		It("keeps what the session registered before where the body is silent", func(ctx SpecContext) {
			h.regs[s1] = session.Registration{
				ID: s1, Socket: "/run/cc-socks/7.sock", PID: 7, Token: secretToken, Cwd: "/w", Mode: deliver.ModeBypass,
			}
			h.d.Handle(ctx, request(control.OpHook, s1, daemon.HookBody{Event: deliver.EventStop, Socket: "/run/bad-name"}))

			reg, _ := h.sessions.RegisterArgsForCall(0)
			Expect(reg).To(Equal(session.Registration{
				ID: s1, Socket: "/run/cc-socks/7.sock", PID: 7, Token: secretToken, Cwd: "/w",
				Mode: deliver.ModeBypass, RegisteredAt: t0,
			}))
		})

		It("moves a cleared session's records, then the deliverer's, before the event", func(ctx SpecContext) {
			h.sessions.RegisterStub = func(r session.Registration, _ string) string {
				h.log("register:%s", r.ID)
				return "old"
			}
			body := promptBody()
			body.Event, body.Source = deliver.EventSessionStart, session.SourceClear

			h.d.Handle(ctx, request(control.OpHook, s1, body))

			Expect(h.called()).To(Equal([]string{"register:s1", "move:old->s1", "moved:old->s1", "onhook:s1"}))
		})

		It("moves nothing when the clearing session has no pid", func(ctx SpecContext) {
			h.sessions.RegisterStub = nil
			h.sessions.RegisterReturns("old")
			body := daemon.HookBody{Event: deliver.EventSessionStart, Source: session.SourceClear}

			h.d.Handle(ctx, request(control.OpHook, s1, body))

			Expect(h.store.MoveSessionCallCount()).To(BeZero())
			Expect(h.deliverer.MovedCallCount()).To(BeZero())
			Expect(h.deliverer.OnHookCallCount()).To(Equal(1))
		})

		It("moves nothing when two sessions without sockets register and one clears", func(ctx SpecContext) {
			deps := h.deps()
			deps.Sessions = session.NewDirectory()
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())

			d.Handle(ctx, request(control.OpHook, "old", daemon.HookBody{Event: deliver.EventSessionStart, Source: session.SourceStartup}))
			d.Handle(ctx, request(control.OpHook, s1, daemon.HookBody{Event: deliver.EventSessionStart, Source: session.SourceClear}))

			Expect(h.store.MoveSessionCallCount()).To(BeZero())
			Expect(h.deliverer.MovedCallCount()).To(BeZero())
			_, kept := deps.Sessions.Get("old")
			Expect(kept).To(BeTrue(), "the other session must stay registered")
		})

		It("leaves the deliverer alone when the records could not be moved, and still answers", func(ctx SpecContext) {
			h.sessions.RegisterReturns("old")
			h.sessions.RegisterStub = nil
			h.store.MoveSessionStub = nil
			h.store.MoveSessionReturns(errors.New("disk full"))

			resp := h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			Expect(h.store.MoveSessionCallCount()).To(Equal(2), "a failed move is tried once more")
			Expect(h.deliverer.MovedCallCount()).To(BeZero())
			Expect(h.deliverer.OnHookCallCount()).To(Equal(1))
		})

		It("warns once a cleared session arrives from a process with no earlier registration", func(ctx SpecContext) {
			body := promptBody()
			body.Event, body.Source = deliver.EventSessionStart, session.SourceClear

			h.d.Handle(ctx, request(control.OpHook, s1, body))

			Expect(h.store.MoveSessionCallCount()).To(BeZero())
			Expect(strings.Count(h.logs.String(), `"level":"WARN"`)).To(Equal(1))
			Expect(h.logs.String()).To(ContainSubstring("can be moved with assign"))
			Expect(h.logs.String()).To(ContainSubstring(`"pid":4242`))

			body.Source = session.SourceStartup
			h.d.Handle(ctx, request(control.OpHook, s2, body))
			Expect(strings.Count(h.logs.String(), `"level":"WARN"`)).To(Equal(1), "a startup is no clear")
		})

		It("tries a move that failed again at the start of each sweep until it succeeds", func(ctx SpecContext) {
			h.sessions.RegisterStub = nil
			h.sessions.RegisterReturns("old")
			fail := true
			h.store.MoveSessionStub = func(from, to string) error {
				h.log("move:%s->%s", from, to)
				if fail {
					return errors.New("disk full")
				}
				return nil
			}

			h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))
			Expect(h.store.MoveSessionCallCount()).To(Equal(2))
			Expect(h.logs.String()).To(MatchRegexp(`"level":"ERROR","msg":"moving session records failed[^"]*","from":"old","to":"s1"`))

			h.cycle(ctx)
			Expect(h.store.MoveSessionCallCount()).To(Equal(3))
			Expect(h.deliverer.MovedCallCount()).To(BeZero())

			fail = false
			h.cycle(ctx)
			Expect(h.store.MoveSessionCallCount()).To(Equal(4))
			Expect(h.deliverer.MovedCallCount()).To(Equal(1))
			from, to := h.deliverer.MovedArgsForCall(0)
			Expect([]string{from, to}).To(Equal([]string{"old", s1}))

			h.cycle(ctx)
			Expect(h.store.MoveSessionCallCount()).To(Equal(4), "a move that succeeded is not tried again")
		})

		It("stops trying a move the store refuses for good", func(ctx SpecContext) {
			h.sessions.RegisterStub = nil
			h.sessions.RegisterReturns("old")
			h.store.MoveSessionStub = nil
			h.store.MoveSessionReturns(fmt.Errorf("moving: %w", registry.ErrSessionInUse))

			h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))
			h.cycle(ctx)

			Expect(h.store.MoveSessionCallCount()).To(Equal(2))
			Expect(h.logs.String()).To(ContainSubstring("moving session records refused"))
		})

		It("refuses a hook that names no session", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, request(control.OpHook, "", promptBody()))
			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeNoSession}))
			Expect(h.sessions.RegisterCallCount()).To(BeZero())
		})

		It("refuses a body that does not decode", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, control.Request{Op: control.OpHook, Session: s1, Body: json.RawMessage(`[1]`)})
			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
		})

		It("never writes the session's token to a log line", func(ctx SpecContext) {
			h.sessions.RegisterReturns("old")
			h.sessions.RegisterStub = nil
			h.store.MoveSessionStub = nil
			h.store.MoveSessionReturns(errors.New("disk full"))
			h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))
			body := promptBody()
			body.Socket = "/run/user/1000/cc-socks/not-a-pid.sock"
			h.d.Handle(ctx, request(control.OpHook, s2, body))

			Expect(h.logs.String()).To(ContainSubstring("moving session records failed"), "the spec must exercise logging")
			Expect(h.logs.String()).To(ContainSubstring("hook socket has no pid"))
			Expect(h.logs.String()).NotTo(ContainSubstring(secretToken))
		})
	})

	Describe("bind and watch", func() {
		var resolved forge.Detection

		BeforeEach(func() {
			resolved = detection(1)
			resolved.Ref.Repo = "Octo/Repo"
			h.forge.ResolveReturns(resolved, nil)
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
			h.regs[s2] = session.Registration{ID: s2, PID: 2}
		})

		It("resolves the reference and binds the session explicitly as a subscriber, under GitHub's spelling", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))

			Expect(resp).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			_, asked := h.forge.ResolveArgsForCall(0)
			Expect(asked).To(Equal(ref(1)))
			Expect(h.store.BindArgsForCall(0)).To(Equal(registry.Binding{
				Thread: resolved.Ref, NodeID: node(1), RepoID: "R_repo", Kind: forge.Change,
				Own: true, Session: s1, Role: registry.Subscriber, Origin: registry.OriginCommand,
			}))
		})

		It("binds a session it has not seen register, and says so", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, threadReq(control.OpBind, "s-typo", 1))

			Expect(resp).To(Equal(control.Response{
				OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"not_registered":true}`),
			}))
			Expect(h.store.BindArgsForCall(0)).To(HaveField("Session", "s-typo"))
		})

		It("binds a watcher explicitly", func(ctx SpecContext) {
			h.d.Handle(ctx, threadReq(control.OpWatch, s2, 1))
			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(
				HaveField("Role", registry.Watcher), HaveField("Origin", registry.OriginCommand), HaveField("Session", s2)))
		})

		It("binds nothing for a reference that does not resolve, and says so without GitHub's text", func(ctx SpecContext) {
			h.forge.ResolveReturns(forge.Detection{}, fmt.Errorf("resolving: SECRET-GITHUB-TEXT: %w", forge.ErrNotFound))

			resp := h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))

			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeNotFound}))
			Expect(h.store.BindCallCount()).To(BeZero())
		})

		It("binds nothing when GitHub could not be asked", func(ctx SpecContext) {
			h.forge.ResolveReturns(forge.Detection{}, errors.New("network down"))
			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))
			Expect(h.store.BindCallCount()).To(BeZero())
		})

		It("binds nothing when the thread resolved on another host than the one named", func(ctx SpecContext) {
			req := request(control.OpBind, s1, daemon.ThreadBody{Host: "ghe.example.com", Repo: "octo/repo", Number: 1})
			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{Outcome: daemon.OutcomeWrongHost}))
			Expect(h.store.BindCallCount()).To(BeZero())
		})

		It("subscribes one session and then another to one thread, refusing neither", func(ctx SpecContext) {
			h.store.BindStub = func(b registry.Binding) error {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.bindings = append(h.bindings, b)
				return nil
			}

			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s2, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

			Expect(h.store.BindCallCount()).To(Equal(2))
			for i, id := range []string{s1, s2} {
				Expect(h.store.BindArgsForCall(i)).To(SatisfyAll(
					HaveField("Session", id), HaveField("Role", registry.Subscriber), HaveField("Origin", registry.OriginCommand)))
			}
		})

		It("lets a session watch a thread another session is subscribed to", func(ctx SpecContext) {
			h.bind(s2, 1, registry.Subscriber)
			Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(HaveField("Session", s1), HaveField("Role", registry.Watcher)))
		})

		It("logs why it refused a binding change the store found not valid", func(ctx SpecContext) {
			h.store.BindReturns(fmt.Errorf("binding a thread: %w", registry.ErrInvalid))

			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{Outcome: daemon.OutcomeInvalid}))

			Expect(h.logs.String()).To(ContainSubstring(`"level":"WARN","msg":"binding change refused as not valid",` +
				`"error":"binding a thread: invalid argument"`))
		})

		Context("after the repository was renamed", func() {
			BeforeEach(func() {
				h.bind(s1, 1, registry.Subscriber)
				h.bindings[0].Thread.Repo = "octo/old-name"
			})

			It("subscribes another session to the node another session is subscribed to under the old name, "+
				"under the provider's name", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, threadReq(control.OpBind, s2, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(
					HaveField("Session", s2), HaveField("Role", registry.Subscriber), HaveField("Thread", resolved.Ref)))
			})

			It("lets another session watch it", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s2, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				Expect(h.store.BindArgsForCall(0)).To(HaveField("Thread", resolved.Ref))
			})

			It("updates the session's own binding under its stored name instead of adding one", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(
					HaveField("Thread.Repo", "octo/old-name"), HaveField("Role", registry.Watcher)))
			})

			It("finds the binding stored under the old name when unbinding by the new one", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, threadReq(control.OpUnbind, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				sess, t := h.store.UnbindArgsForCall(0)
				Expect([]any{sess, t.Repo}).To(Equal([]any{s1, "octo/old-name"}))
			})

			It("answers when GitHub does not within the resolve bound", func(ctx SpecContext) {
				h.cfg.ResolveTimeout = 50 * time.Millisecond
				h.rebuild()
				h.forge.ResolveStub = func(rctx context.Context, _ forge.ThreadRef) (forge.Detection, error) {
					<-rctx.Done()
					return forge.Detection{}, rctx.Err()
				}
				start := time.Now()

				resp := h.d.Handle(ctx, request(control.OpUnbind, s1, daemon.ThreadBody{Repo: "octo/typed", Number: 1}))

				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))
				Expect(time.Since(start)).To(BeNumerically("<", time.Second))
			}, SpecTimeout(2*time.Second))

			It("finds the binding stored under the old name when assigning by the new one", func(ctx SpecContext) {
				req := request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s2})
				Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				t, from, to := h.store.RebindArgsForCall(0)
				Expect([]any{t.Repo, from, to}).To(Equal([]any{"octo/old-name", s1, s2}))
			})
		})

		It("keeps the backport record of the session's own binding when it subscribes to it by hand", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bindings[0].Own, h.bindings[0].Origin, h.bindings[0].BackportOf = false, registry.OriginBackport, 19026
			resolved.ViewerIsAuthor = false
			h.forge.ResolveReturns(resolved, nil)

			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(
				HaveField("BackportOf", 19026), HaveField("Origin", registry.OriginCommand), HaveField("Own", false)))
		})

		It("drops the backport record when the session subscribed to the backport watches it instead", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bindings[0].Own, h.bindings[0].BackportOf = false, 19026

			Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(
				HaveField("Role", registry.Watcher), HaveField("BackportOf", 0)))
		})

		It("keeps the committed record and a backport's basis when the session subscribes by hand, "+
			"and drops them when it watches", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bindings[0].Own, h.bindings[0].Origin, h.bindings[0].Committed = false, registry.OriginCommitted, true
			h.bindings[0].BackportOf, h.bindings[0].Basis = 19026, registry.BasisAssigned
			resolved.ViewerIsAuthor = false
			h.forge.ResolveReturns(resolved, nil)

			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			Expect(h.d.Handle(ctx, threadReq(control.OpWatch, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(HaveField("Committed", true), HaveField("Origin", registry.OriginCommand),
				HaveField("BackportOf", 19026), HaveField("Basis", registry.BasisAssigned)))
			Expect(h.store.BindArgsForCall(1)).To(SatisfyAll(HaveField("Role", registry.Watcher),
				HaveField("Committed", false), HaveField("Basis", "")))
		})

		It("drops the committed record when GitHub now says the account opened the pull request", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bindings[0].Own, h.bindings[0].Committed = false, true

			Expect(h.d.Handle(ctx, threadReq(control.OpBind, s1, 1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

			Expect(h.store.BindArgsForCall(0)).To(SatisfyAll(HaveField("Own", true), HaveField("Committed", false)))
		})

		It("refuses a body that names no thread", func(ctx SpecContext) {
			req := request(control.OpBind, s1, daemon.ThreadBody{Repo: "no-slash", Number: 1})
			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
			Expect(h.forge.ResolveCallCount()).To(BeZero())
		})
	})

	Describe("unbind, mute and unmute", func() {
		BeforeEach(func() {
			h.bind(s1, 1, registry.Subscriber)
		})

		It("unbinds the session's binding, matching the repository without case, and drops its waiting facts", func(ctx SpecContext) {
			req := request(control.OpUnbind, s1, daemon.ThreadBody{Repo: "OCTO/repo", Number: 1})
			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			sess, t := h.store.UnbindArgsForCall(0)
			Expect([]any{sess, t}).To(Equal([]any{s1, ref(1)}))
			Expect(h.deliverer.DropCallCount()).To(Equal(1))
			_, sess, t = h.deliverer.DropArgsForCall(0)
			Expect([]any{sess, t}).To(Equal([]any{s1, ref(1)}))
		})

		DescribeTable("finds by name only the binding in the body's space",
			func(ctx SpecContext, space string) {
				for _, sp := range []string{"issue", "change"} {
					b := binding(s1, 1, registry.Subscriber)
					b.Thread.Space, b.NodeID = sp, "N_"+sp
					h.bindings = append(h.bindings, b)
				}
				body := daemon.ThreadBody{Host: "github.com", Repo: "octo/repo", Space: space, Number: 1}

				Expect(h.d.Handle(ctx, request(control.OpUnbind, s1, body))).
					To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				Expect(h.forge.ResolveCallCount()).To(BeZero(), "found by name")
				_, t := h.store.UnbindArgsForCall(0)
				want := ref(1)
				want.Space = space
				Expect(t).To(Equal(want))
			},
			Entry("the first space", "issue"),
			Entry("the second space", "change"),
		)

		It("resolves, in its space, a body no binding names in that space", func(ctx SpecContext) {
			h.addToy(h.forge, h.account)
			body := daemon.ThreadBody{Host: toyHost, Repo: "octo/repo", Space: "change", Number: 1}

			h.d.Handle(ctx, request(control.OpUnbind, s1, body))

			Expect(h.forge.ResolveCallCount()).To(Equal(1), "no binding matched by name")
			_, asked := h.forge.ResolveArgsForCall(0)
			Expect(asked).To(Equal(onToy(ref(1), "change")))
		})

		It("keeps the waiting facts when the unbind was not stored", func(ctx SpecContext) {
			h.store.UnbindReturns(errors.New("disk full"))
			Expect(h.d.Handle(ctx, threadReq(control.OpUnbind, s1, 1))).To(Equal(control.Response{Outcome: daemon.OutcomeStoreFailed}))
			Expect(h.deliverer.DropCallCount()).To(BeZero())
		})

		It("says a session not bound to the thread is not bound", func(ctx SpecContext) {
			Expect(h.d.Handle(ctx, threadReq(control.OpUnbind, s2, 1))).To(Equal(control.Response{Outcome: daemon.OutcomeNotBound}))
			Expect(h.store.UnbindCallCount()).To(BeZero())
		})

		It("mutes and unmutes by binding again with Muted changed, holding the waiting facts on a mute", func(ctx SpecContext) {
			h.d.Handle(ctx, threadReq(control.OpMute, s1, 1))
			muted := binding(s1, 1, registry.Subscriber)
			muted.Muted = true
			Expect(h.store.BindArgsForCall(0)).To(Equal(muted))
			Expect(h.deliverer.HoldCallCount()).To(Equal(1))
			_, sess, t := h.deliverer.HoldArgsForCall(0)
			Expect([]any{sess, t}).To(Equal([]any{s1, ref(1)}))

			h.bindings[0].Muted = true
			h.d.Handle(ctx, threadReq(control.OpUnmute, s1, 1))
			Expect(h.store.BindArgsForCall(1)).To(Equal(binding(s1, 1, registry.Subscriber)))
			Expect(h.deliverer.HoldCallCount()).To(Equal(1), "an unmute leaves the queue alone")
		})
	})

	Describe("assign", func() {
		const (
			s3 = "s3"
			s4 = "s4"
		)
		// oldName is thread 1 under the name its repository had before a
		// rename.
		oldName := func() forge.ThreadRef {
			t := ref(1)
			t.Repo = "octo/old-name"
			return t
		}
		assign := func(target string) control.Request {
			return request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: target})
		}
		assignFrom := func(from, target string) control.Request {
			return request(control.OpAssignFrom, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: target, From: from})
		}

		BeforeEach(func() {
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
			h.regs[s2] = session.Registration{ID: s2, PID: 2}
			h.store.RebindStub = func(t forge.ThreadRef, from, to string) error {
				h.log("rebind:%s->%s", from, to)
				return nil
			}
			h.deliverer.DropStub = func(_ context.Context, sess string, _ forge.ThreadRef) error {
				h.log("drop:%s", sess)
				return nil
			}
			h.deliverer.HoldStub = func(_ context.Context, sess string, t forge.ThreadRef) error {
				h.log("hold:%s:%s", sess, t.Repo)
				return nil
			}
			h.policy.MoveWakesStub = func(from, to string, _ *forge.ThreadRef) { h.log("wakes:%s->%s", from, to) }
		})

		Describe("of a thread one session is bound to", func() {
			BeforeEach(func() { h.bind(s1, 1, registry.Subscriber) })

			It("moves the binding, drops the moved-from session's waiting facts and offers it a binding-changed fact",
				func(ctx SpecContext) {
					Expect(h.d.Handle(ctx, assign(s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

					t, from, to := h.store.RebindArgsForCall(0)
					Expect([]any{t, from, to}).To(Equal([]any{ref(1), s1, s2}))
					Expect(h.called()).To(Equal([]string{"rebind:s1->s2", "wakes:s1->s2", "drop:s1", "decide:s1", "offer:s1"}))
					Expect(h.offered(s1)).To(Equal([][]policy.Decision{{{
						Fact: differ.Fact{Kind: differ.BindingChanged, Thread: ref(1)}, Disposition: policy.Hold,
					}}}))
					Expect(h.offered(s2)).To(BeEmpty(), "the request named the session moved to")
				})

			It("moves it from the session --from names", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assignFrom(s1, s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				Expect(h.called()).To(Equal([]string{"rebind:s1->s2", "wakes:s1->s2", "drop:s1", "decide:s1", "offer:s1"}))
			})

			It("holds the waiting facts of the session moved to when the binding is muted", func(ctx SpecContext) {
				h.bindings[0].Muted = true

				Expect(h.d.Handle(ctx, assign(s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				Expect(h.called()).To(Equal([]string{
					"rebind:s1->s2", "wakes:s1->s2", "hold:s2:octo/repo", "drop:s1", "decide:s1", "offer:s1",
				}))
			})

			It("says so when the binding changed but the notice could not be queued", func(ctx SpecContext) {
				h.deliverer.OfferStub = nil
				h.deliverer.OfferReturns(errors.New("disk full"))
				Expect(h.d.Handle(ctx, assign(s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeNoticeFailed}))
			})

			It("answers ok and changes nothing when the session named already holds the binding", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assign(s1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				Expect(h.d.Handle(ctx, assignFrom(s1, s1))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				Expect(h.called()).To(BeEmpty())
				Expect(h.store.RebindCallCount()).To(BeZero())
				Expect(h.deliverer.OfferCallCount()).To(BeZero())
			})

			It("moves the binding to a session it has not seen register, and says so", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assign("s-typo"))).To(Equal(control.Response{
					OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"not_registered":true}`),
				}))
				_, _, to := h.store.RebindArgsForCall(0)
				Expect(to).To(Equal("s-typo"))
			})

			It("refuses --from naming a session not bound to the thread", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assignFrom(s4, s2))).To(Equal(control.Response{Outcome: daemon.OutcomeNotBound}))
				Expect(h.called()).To(BeEmpty())
			})

			DescribeTable("refuses a body that does not fit its op",
				func(ctx SpecContext, op, from string) {
					req := request(op, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s2, From: from})
					Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
					Expect(h.called()).To(BeEmpty())
				},
				Entry("an assign naming a session to move from", control.OpAssign, s1),
				Entry("an assign_from naming none", control.OpAssignFrom, ""),
			)
		})

		It("moves the only binding, a watcher's, as it is, holding the waiting facts of the session moved to",
			func(ctx SpecContext) {
				h.bind(s1, 1, registry.Watcher)

				Expect(h.d.Handle(ctx, assign(s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				t, from, to := h.store.RebindArgsForCall(0)
				Expect([]any{t, from, to}).To(Equal([]any{ref(1), s1, s2}))
				Expect(h.called()).To(ContainElement("hold:s2:octo/repo"))
			})

		Describe("of a thread several sessions are bound to", func() {
			// s1 is subscribed, muted, bound at creation; s3 watches; s2, the
			// session moved to, watches under the name before a rename.
			BeforeEach(func() {
				h.bind(s1, 1, registry.Subscriber)
				h.bindings[0].Muted, h.bindings[0].Origin = true, registry.OriginCreation
				h.bind(s3, 1, registry.Watcher)
				h.bind(s2, 1, registry.Watcher)
				h.bindings[2].Thread = oldName()
			})

			It("refuses an assign that does not name the session to move from, and moves nothing", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assign(s2))).To(Equal(control.Response{Outcome: daemon.OutcomeSeveralBound}))

				Expect(h.called()).To(BeEmpty())
				Expect(h.store.UnbindCallCount()).To(BeZero())
			})

			It("moves the binding --from names, holding every waiting fact of the session moved to", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assignFrom(s1, s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				t, from, to := h.store.RebindArgsForCall(0)
				Expect([]any{t, from, to}).To(Equal([]any{ref(1), s1, s2}))
				Expect(h.called()).To(Equal([]string{
					"rebind:s1->s2", "wakes:s1->s2", "hold:s2:octo/repo", "hold:s2:octo/old-name",
					"drop:s1", "decide:s1", "offer:s1",
				}))
				_, _, moved := h.policy.MoveWakesArgsForCall(0)
				Expect(moved).To(Equal(new(ref(1))))
				Expect(h.store.UnbindCallCount()).To(BeZero(), "the binding replaced records no opt-out")
				Expect(h.offered(s3)).To(BeEmpty(), "the watcher not named")
			})

			It("refuses --from naming a session not bound to the thread", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assignFrom(s4, s2))).To(Equal(control.Response{Outcome: daemon.OutcomeNotBound}))
				Expect(h.called()).To(BeEmpty())
			})

			It("answers ok and changes nothing when --from names the session moved to", func(ctx SpecContext) {
				Expect(h.d.Handle(ctx, assignFrom(s2, s2))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				Expect(h.called()).To(BeEmpty())
			})
		})

		It("moves nothing when no session is bound to the thread", func(ctx SpecContext) {
			h.forge.ResolveReturns(detection(2), nil)
			req := request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 2, Target: s2})
			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{Outcome: daemon.OutcomeNoBinding}))
			Expect(h.store.RebindCallCount()).To(BeZero())
			Expect(h.deliverer.OfferCallCount()).To(BeZero())
		})
	})

	Describe("status", func() {
		It("reports sessions, their bindings and delivery, the last sweep and orphaned facts", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bindings[0].Thread.Repo = "octo/re po!"
			h.regs[s1] = session.Registration{ID: s1, PID: 4242, Mode: "default"}
			h.deliverer.StatusReturns([]deliver.SessionStatus{{
				Session: s1, Mode: "acceptEdits", Waiting: 2, WaitingWake: 1,
				Digests: []deliver.DigestStatus{{State: deliver.DigestWritten, Via: "socket", Facts: 1, Since: t0}},
			}})
			h.d.Handle(ctx, request(control.OpHook, "s3", daemon.HookBody{Event: deliver.EventStop}))
			h.pending["s3"] = []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(9)}}
			h.regs["s3"] = session.Registration{ID: "s3"}
			h.cycle(ctx)

			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			var got daemon.StatusResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got.Sessions).To(Equal([]daemon.SessionStatus{
				{
					Session: s1, Registered: true, PID: 4242, Mode: "acceptEdits",
					Bindings: []daemon.BindingStatus{{
						Thread: "github.com/octo/re-po#1", Role: daemon.RoleSubscriber, Own: true, Explicit: true, Origin: "command",
					}},
					Delivery: daemon.DeliveryStatus{
						Waiting: 2, WaitingWake: 1,
						Digests: []daemon.DigestStatus{{State: "written", Via: "socket", Facts: 1, Since: t0}},
					},
				},
			}))
			Expect(got.OtherRegistered).To(Equal(1), "s3 has nothing to show")
			Expect(got.OtherRegisteredIDs).To(Equal([]string{"s3"}))
			Expect(got.Sweep).To(Equal(daemon.SweepStatus{
				At: t0, Outcome: daemon.SweepOK, BudgetRemaining: 5000, BudgetResetAt: t0.Add(time.Hour),
			}))
			Expect(got.Orphaned).To(Equal([]daemon.OrphanedPending{{Session: "s3", Facts: 1}}))
			Expect(got.Live).To(Equal(daemon.LiveStatus{}), "no lister")
		})

		It("carries a recorded backport's number, and no number a binding could not hold", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.bind(s1, 2, registry.Subscriber)
			h.bindings[0].Own, h.bindings[0].BackportOf = false, 19026
			h.bindings[1].Kind, h.bindings[1].BackportOf = forge.Issue, 19026

			got := statusOf(ctx, h.d)

			Expect(got.Sessions).To(HaveExactElements(HaveField("Bindings", []daemon.BindingStatus{
				{Thread: "github.com/octo/repo#1", Role: daemon.RoleSubscriber, Explicit: true, Origin: "command", BackportOf: 19026},
				{Thread: "github.com/octo/repo#2", Role: daemon.RoleSubscriber, Own: true, Explicit: true, Origin: "command"},
			})))
		})

		It("carries the committed mark of a pull request, and none on an issue or a binding the account opened",
			func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				h.bind(s1, 2, registry.Subscriber)
				h.bind(s1, 3, registry.Subscriber)
				h.bindings[0].Own, h.bindings[0].Committed, h.bindings[0].Origin = false, true, registry.OriginCommitted
				h.bindings[1].Kind, h.bindings[1].Own, h.bindings[1].Committed = forge.Issue, false, true
				h.bindings[2].Committed = true

				got := statusOf(ctx, h.d)

				Expect(got.Sessions).To(HaveExactElements(HaveField("Bindings", []daemon.BindingStatus{
					{Thread: "github.com/octo/repo#1", Role: daemon.RoleSubscriber, Origin: "committed", Committed: true},
					{Thread: "github.com/octo/repo#2", Role: daemon.RoleSubscriber, Explicit: true, Origin: "command"},
					{Thread: "github.com/octo/repo#3", Role: daemon.RoleSubscriber, Own: true, Explicit: true, Origin: "command"},
				})))
			})

		It("carries how each binding was made in its stored word, none when that was not recorded, beside explicit",
			func(ctx SpecContext) {
				origins := []registry.Origin{
					registry.OriginUnknown, registry.OriginCommand, registry.OriginCreation, registry.OriginTranscript,
					registry.OriginCommitted, registry.OriginBackport, registry.OriginFork,
				}
				for i, o := range origins {
					h.bind(s1, i+1, registry.Subscriber)
					h.bindings[i].Origin = o
				}

				got := statusOf(ctx, h.d)

				Expect(got.Sessions).To(HaveExactElements(HaveField("Bindings", HaveExactElements(
					SatisfyAll(HaveField("Origin", ""), HaveField("Explicit", false)),
					SatisfyAll(HaveField("Origin", "command"), HaveField("Explicit", true)),
					SatisfyAll(HaveField("Origin", "creation"), HaveField("Explicit", false)),
					SatisfyAll(HaveField("Origin", "transcript"), HaveField("Explicit", false)),
					SatisfyAll(HaveField("Origin", "committed"), HaveField("Explicit", false)),
					SatisfyAll(HaveField("Origin", "backport"), HaveField("Explicit", false)),
					SatisfyAll(HaveField("Origin", "fork"), HaveField("Explicit", false)),
				))))
			})

		It("carries the incomplete-turn count and the time of the next attempt", func(ctx SpecContext) {
			h.deliverer.StatusReturns([]deliver.SessionStatus{{
				Session: s1, Faults: 1, RetryAt: t0.Add(time.Hour), IncompleteTurns: 1, TurnRetryAt: t0.Add(2 * time.Hour),
			}})

			got := statusOf(ctx, h.d)

			Expect(got.Sessions).To(HaveExactElements(HaveField("Delivery", daemon.DeliveryStatus{
				Faults: 1, RetryAt: t0.Add(time.Hour), IncompleteTurns: 1, TurnRetryAt: t0.Add(2 * time.Hour),
			})))
		})

		It("lists only the sessions with something to show and counts the other registered ones", func(ctx SpecContext) {
			for i := range 2000 {
				id := fmt.Sprintf("session-%04d-%s", i, strings.Repeat("x", 30))
				h.regs[id] = session.Registration{ID: id, PID: 10000 + i}
				h.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventStop}))
				if i%700 == 0 {
					h.bindings = append(h.bindings, binding(id, i, registry.Subscriber))
				}
			}

			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})

			Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
			raw, err := json.Marshal(resp)
			Expect(err).NotTo(HaveOccurred())
			Expect(len(raw)).To(BeNumerically("<", control.MaxMessageSize))
			var got daemon.StatusResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got.Sessions).To(HaveLen(3))
			Expect(got.OtherRegistered).To(Equal(1997))
			Expect(got.OtherRegisteredIDs).To(HaveLen(20))
			Expect(got.LeftOut).To(BeZero())
		})

		It("names up to 20 registered sessions with nothing to show, most recently registered first", func(ctx SpecContext) {
			var want []string
			for i := range 25 {
				id := fmt.Sprintf("idle-%02d", i)
				h.regs[id] = session.Registration{ID: id, PID: 100 + i, RegisteredAt: t0.Add(time.Duration(i) * time.Minute)}
				h.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventStop}))
				want = append([]string{id}, want...)
			}

			got := statusOf(ctx, h.d)

			Expect(got.OtherRegistered).To(Equal(25))
			Expect(got.OtherRegisteredIDs).To(Equal(want[:20]))
		})

		It("leaves out the sessions with the least to show when the answer would not fit, and says how many", func(ctx SpecContext) {
			var statuses []deliver.SessionStatus
			for i := range 2000 {
				id := fmt.Sprintf("session-%04d-%s", i, strings.Repeat("x", 30))
				statuses = append(statuses, deliver.SessionStatus{Session: id, Waiting: 1 + i%3})
			}
			heavy := "session-0001-" + strings.Repeat("x", 30)
			statuses[1].Waiting = 50
			h.deliverer.StatusReturns(statuses)
			h.regs["idle"] = session.Registration{ID: "idle", PID: 7}
			h.d.Handle(ctx, request(control.OpHook, "idle", daemon.HookBody{Event: deliver.EventStop}))

			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})

			raw, err := json.Marshal(resp)
			Expect(err).NotTo(HaveOccurred())
			Expect(len(raw)).To(BeNumerically("<", control.MaxMessageSize))
			var got daemon.StatusResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got.LeftOut).To(BeNumerically(">", 0))
			Expect(got.OtherRegistered).To(Equal(1))
			Expect(got.OtherRegisteredIDs).To(BeEmpty(), "the ids go before any session")
			Expect(len(got.Sessions) + got.LeftOut).To(Equal(2000))
			Expect(got.Sessions).To(ContainElement(HaveField("Session", heavy)))
			for _, s := range got.Sessions {
				Expect(s.Delivery.Waiting).To(BeNumerically(">=", 2), "a session with the least to show was kept: %s", s.Session)
			}
		})

		It("reports its own live listing and the registered, bound sessions missing from it", func(ctx SpecContext) {
			lister := &daemonfakes.FakeLister{}
			lister.LiveReturns([]session.Live{{PID: 2, SessionID: s2, Status: session.StatusIdle}}, nil)
			deps := h.deps()
			deps.Lister = lister
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())
			h.bind(s1, 1, registry.Subscriber)
			h.bind(s2, 2, registry.Subscriber)
			h.bind("s-gone", 3, registry.Subscriber)
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
			h.regs[s2] = session.Registration{ID: s2, PID: 2}

			got := statusOf(ctx, d)

			Expect(got.Live).To(Equal(daemon.LiveStatus{Read: true, Interactive: 1, Missing: []string{s1}}))
			lctx := lister.LiveArgsForCall(0)
			deadline, ok := lctx.Deadline()
			Expect(ok).To(BeTrue())
			Expect(time.Until(deadline)).To(BeNumerically("<=", 5*time.Second))
		})

		It("names each session as its live listing does, reduced and capped, and no session the listing does not show",
			func(ctx SpecContext) {
				long := strings.Repeat("n", 200)
				lister := &daemonfakes.FakeLister{}
				lister.LiveReturns([]session.Live{
					{PID: 1, SessionID: s1, Status: session.StatusIdle, Name: "rook-a2\x1b]0;zqx\x07"},
					{PID: 2, SessionID: s2, Status: session.StatusBusy, Name: long},
					{PID: 3, SessionID: "s3", Status: session.StatusIdle, Name: "my work zqx"},
					{PID: 4, SessionID: "s4", Status: session.StatusIdle, Name: "\u201d \u202e"},
					{PID: 5, SessionID: "s5", Status: session.StatusIdle},
				}, nil)
				deps := h.deps()
				deps.Lister = lister
				d, err := daemon.New(deps, h.cfg)
				Expect(err).NotTo(HaveOccurred())
				h.bind(s1, 1, registry.Subscriber)
				h.bind(s2, 2, registry.Subscriber)
				h.bind("s-gone", 3, registry.Subscriber)
				for i, id := range []string{s1, s2, "s3", "s4", "s5"} {
					h.regs[id] = session.Registration{ID: id, PID: i + 1}
					d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventStop}))
				}

				got := statusOf(ctx, d)

				Expect(got.Sessions).To(HaveExactElements(
					SatisfyAll(HaveField("Session", "s-gone"), HaveField("Name", "")),
					SatisfyAll(HaveField("Session", s1), HaveField("Name", "rook-a2-0-zqx")),
					SatisfyAll(HaveField("Session", s2), HaveField("Name", strings.Repeat("n", 64))),
				))
				Expect(got.OtherRegisteredIDs).To(ConsistOf("s3", "s4", "s5"))
				Expect(got.OtherRegisteredNames).To(Equal(map[string]string{"s3": "my-work-zqx"}),
					"a name that reduces to nothing is no name")
				Expect(h.logs.String()).NotTo(ContainSubstring("zqx"))
			})

		Describe("with pending", func() {
			It("previews what waits and is in flight for each session that has any, with the counts it was taken with",
				func(ctx SpecContext) {
					h.bind(s1, 1, registry.Subscriber)
					h.bind(s2, 2, registry.Subscriber)
					h.bind("s3", 3, registry.Subscriber)
					h.deliverer.StatusPreviewingReturns([]deliver.SessionStatus{
						{Session: s1, Waiting: 3, Preview: &deliver.Preview{
							Waiting: "waiting text", Omitted: 2,
							InFlight: []deliver.InFlightPreview{{Via: "socket", Since: t0, Text: "in flight text"}},
						}},
						{Session: s2, InFlight: 1, Preview: &deliver.Preview{}},
						{Session: "s3"},
					})

					got := statusWith(ctx, h.d, daemon.StatusBody{Pending: true})

					Expect(got.Pending).To(BeTrue())
					Expect(got.Sessions).To(HaveExactElements(
						SatisfyAll(HaveField("Session", s1), HaveField("Delivery.Waiting", 3), HaveField("Preview", Equal(&daemon.PendingPreview{
							Waiting: "waiting text", Omitted: 2,
							InFlight: []daemon.InFlightPreview{{Via: "socket", Since: t0, Text: "in flight text"}},
						}))),
						SatisfyAll(HaveField("Session", s2), HaveField("Preview", Equal(&daemon.PendingPreview{}))),
						SatisfyAll(HaveField("Session", "s3"), HaveField("Preview", BeNil())),
					))
					Expect(h.deliverer.StatusCallCount()).To(BeZero(), "the counts come from the call that previews")
					Expect(h.deliverer.StatusPreviewingCallCount()).To(Equal(1))
					previewed := h.deliverer.StatusPreviewingArgsForCall(0)
					Expect(previewed(s1)).To(BeTrue())
					Expect(previewed("any")).To(BeTrue())
				})

			It("asks for no preview and says nothing of one without it", func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				h.deliverer.StatusReturns([]deliver.SessionStatus{{Session: s1, Waiting: 1}})

				resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})

				Expect(h.deliverer.StatusPreviewingCallCount()).To(BeZero())
				Expect(string(resp.Body)).NotTo(ContainSubstring("pending"))
				Expect(string(resp.Body)).NotTo(ContainSubstring("preview"))
			})

			It("leaves out the largest preview first, before any session, marks it, and never leaves out an empty one",
				func(ctx SpecContext) {
					sizes := map[string]int{s1: 20000, s2: 30000, "s3": 20000, "s4": 10000, "s5": 100, "s6": 0}
					var statuses []deliver.SessionStatus
					for i, id := range []string{s1, s2, "s3", "s4", "s5", "s6"} {
						h.bind(id, i+1, registry.Subscriber)
						statuses = append(statuses, deliver.SessionStatus{Session: id, Waiting: 1, Preview: &deliver.Preview{
							Waiting: strings.Repeat("x", sizes[id]), Omitted: 1,
						}})
					}
					h.deliverer.StatusPreviewingReturns(statuses)

					resp := h.d.Handle(ctx, request(control.OpStatus, "", daemon.StatusBody{Pending: true}))

					raw, err := json.Marshal(resp)
					Expect(err).NotTo(HaveOccurred())
					Expect(len(raw)).To(BeNumerically("<", control.MaxMessageSize))
					var got daemon.StatusResult
					Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
					Expect(got.LeftOut).To(BeZero())
					left := map[string]bool{}
					for _, s := range got.Sessions {
						left[s.Session] = s.PreviewLeftOut
						if s.PreviewLeftOut {
							Expect(s.Preview).To(BeNil(), "session %s", s.Session)
						} else {
							Expect(s.Preview).To(HaveField("Waiting", HaveLen(sizes[s.Session])), "session %s", s.Session)
						}
					}
					Expect(left).To(Equal(map[string]bool{s1: false, s2: true, "s3": false, "s4": false, "s5": false, "s6": false}))
				})

			It("leaves out every preview with text before it leaves out a session", func(ctx SpecContext) {
				var statuses []deliver.SessionStatus
				for i := range 2000 {
					statuses = append(statuses, deliver.SessionStatus{
						Session: fmt.Sprintf("session-%04d-%s", i, strings.Repeat("x", 30)), Waiting: 1 + i%3,
						Preview: &deliver.Preview{Waiting: "a short preview"},
					})
				}
				h.deliverer.StatusPreviewingReturns(statuses)

				got := statusWith(ctx, h.d, daemon.StatusBody{Pending: true})

				Expect(got.LeftOut).To(BeNumerically(">", 0))
				Expect(got.Sessions).NotTo(BeEmpty())
				for _, s := range got.Sessions {
					Expect(s.Preview).To(BeNil(), "session %s", s.Session)
					Expect(s.PreviewLeftOut).To(BeTrue(), "session %s", s.Session)
				}
			})
		})

		Describe("limited to one session", func() {
			BeforeEach(func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				h.bind("s10", 2, registry.Subscriber)
				h.bind("other-a", 3, registry.Subscriber)
				h.bind("other-b", 4, registry.Subscriber)
				h.bind("unique-abc", 5, registry.Subscriber)
				for _, id := range []string{"idle-one", "s10"} {
					h.regs[id] = session.Registration{ID: id, PID: 7}
					h.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventStop}))
				}
				h.pending["gone"] = []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(9)}}
			})

			DescribeTable("answers for the one session a full id or a unique prefix names",
				func(ctx SpecContext, given, want string, others int) {
					got := statusWith(ctx, h.d, daemon.StatusBody{Session: given})

					Expect(got.Session).To(Equal(want))
					Expect(got.Sessions).To(HaveExactElements(HaveField("Session", want)))
					Expect(got.OtherRegistered).To(BeZero())
					Expect(got.OtherRegisteredIDs).To(BeEmpty())
					Expect(got.Orphaned).To(HaveLen(others))
				},
				Entry("a full id that begins another", s1, s1, 0),
				Entry("a unique prefix", "uni", "unique-abc", 0),
				Entry("a prefix of a registered session with nothing to show", "idle", "idle-one", 0),
				Entry("an orphaned session's id", "gone", "gone", 1),
			)

			It("previews only the sessions the id could pick", func(ctx SpecContext) {
				h.deliverer.StatusPreviewingReturns([]deliver.SessionStatus{
					{Session: s1, Waiting: 1}, {Session: "s10", Waiting: 1, Preview: &deliver.Preview{Waiting: "text"}},
				})

				got := statusWith(ctx, h.d, daemon.StatusBody{Session: "s10", Pending: true})

				Expect(got.Sessions).To(HaveExactElements(SatisfyAll(
					HaveField("Session", "s10"), HaveField("Preview", Equal(&daemon.PendingPreview{Waiting: "text"})))))
				previewed := h.deliverer.StatusPreviewingArgsForCall(0)
				Expect([]bool{previewed("s10"), previewed(s1), previewed("other-a")}).To(Equal([]bool{true, false, false}))
			})

			DescribeTable("refuses a session it cannot pick, saying which, with nothing of any session",
				func(ctx SpecContext, given, outcome string) {
					h.deliverer.StatusPreviewingReturns([]deliver.SessionStatus{
						{Session: "other-a", Waiting: 1, Preview: &deliver.Preview{Waiting: "zqx preview"}},
					})

					resp := h.d.Handle(ctx, request(control.OpStatus, "", daemon.StatusBody{Session: given, Pending: true}))

					Expect(resp).To(Equal(control.Response{Outcome: outcome}))
				},
				Entry("no match", "nobody", daemon.OutcomeNoMatch),
				Entry("two matches", "other-", daemon.OutcomeAmbiguous),
			)
		})

		It("refuses a status body it cannot read", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus, Body: json.RawMessage(`[1]`)})
			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
		})

		It("carries the wake-associations list, an empty one as an empty array", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})
			Expect(string(resp.Body)).To(ContainSubstring(`"wake_associations":[]`))

			h.policy.WakeAssociationsReturns([]string{"ANY", "BOT"})

			Expect(statusOf(ctx, h.d).WakeAssociations).To(Equal([]string{"ANY", "BOT"}))
		})

		It("says its live listing could not be read, without the error's text", func(ctx SpecContext) {
			lister := &daemonfakes.FakeLister{}
			lister.LiveReturns(nil, errors.New("SECRET exec: claude: not found"))
			deps := h.deps()
			deps.Lister = lister
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())

			resp := d.Handle(ctx, control.Request{Op: control.OpStatus})

			Expect(string(resp.Body)).NotTo(ContainSubstring("SECRET"))
			var got daemon.StatusResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got.Live).To(Equal(daemon.LiveStatus{}))
		})

		It("gives a paced host's pace, and its hold while the hold lasts", func(ctx SpecContext) {
			pacer := &daemonfakes.FakePacer{}
			pacer.PerMinuteReturns(60)
			pacer.HeldUntilReturns(t0.Add(2 * time.Minute))
			host, _ := toyAt(toyHost)
			host.Pace = pacer
			h.extra = []daemon.Host{host}
			h.rebuild()

			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})
			Expect(string(resp.Body)).To(ContainSubstring(`"pace":60,"held_until":"2026-12-09T12:02:00Z"`))
			Expect(decodeStatus(resp).Hosts).To(HaveExactElements(
				HaveField("Pace", 0), SatisfyAll(HaveField("Pace", 60), HaveField("HeldUntil", t0.Add(2*time.Minute)))))

			pacer.HeldUntilReturns(t0.Add(-time.Minute))
			resp = h.d.Handle(ctx, control.Request{Op: control.OpStatus})

			Expect(string(resp.Body)).To(ContainSubstring(`"pace":60`))
			Expect(string(resp.Body)).NotTo(ContainSubstring("held_until"))
		})

		It("has no pace, hold or skipped threads for a host with no pace and nothing skipped", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			h.cycle(ctx)

			resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})

			Expect(decodeStatus(resp).Hosts).To(HaveLen(1))
			Expect(string(resp.Body)).NotTo(Or(
				ContainSubstring(`"pace"`), ContainSubstring(`"held_until"`), ContainSubstring(`"skipped"`)))
		})
	})

	Describe("routing by host", func() {
		var tr *toy.Reader

		// withHosts makes the daemon read toyHost through tr, listed first,
		// and, with legacy, github.com, the legacy host, listed second.
		withHosts := func(legacy bool) {
			GinkgoHelper()
			h.addToy(tr, "toy-me")
			deps := h.deps()
			hosts := []daemon.Host{deps.Hosts[1]}
			if legacy {
				hosts = append(hosts, deps.Hosts[0])
			}
			deps.Hosts = hosts
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())
			h.d = d
		}
		toyBody := func(host string) daemon.ThreadBody {
			return daemon.ThreadBody{Host: host, Repo: "octo/repo", Space: "change", Number: 1}
		}

		BeforeEach(func() {
			tr = toy.New().Reader(toyHost)
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
		})

		It("routes a body naming no host to the legacy host, though it is listed second", func(ctx SpecContext) {
			withHosts(true)
			h.forge.ResolveReturns(detection(1), nil)

			resp := h.d.Handle(ctx, request(control.OpBind, s1, daemon.ThreadBody{Repo: "octo/repo", Number: 1}))

			Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
			Expect(h.forge.ResolveCallCount()).To(Equal(1))
			_, asked := h.forge.ResolveArgsForCall(0)
			Expect(asked).To(Equal(ref(1)))
			Expect(tr.Calls()).To(BeEmpty())
		})

		It("answers wrong_host to a body naming no host when there is no legacy host, reading and changing nothing",
			func(ctx SpecContext) {
				withHosts(false)
				tr.Put(toyDetection(1), content())
				h.bindings = append(h.bindings, toySubscriber(s1, 1))

				for _, op := range []string{control.OpBind, control.OpUnbind} {
					Expect(h.d.Handle(ctx, request(op, s1, toyBody("")))).
						To(Equal(control.Response{Outcome: daemon.OutcomeWrongHost}), op)
				}

				Expect(tr.Calls()).To(BeEmpty())
				Expect(h.store.BindCallCount() + h.store.UnbindCallCount()).To(BeZero())
			})

		It("asks the host's reader under the host's own name, whatever case the body names it in", func(ctx SpecContext) {
			withHosts(true)
			tr.PutResolve(toyRef(1), toyDetection(1))

			resp := h.d.Handle(ctx, request(control.OpBind, s1, toyBody("TOY.test")))

			Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
			Expect(h.store.BindArgsForCall(0)).To(HaveField("Thread", toyRef(1)))
		})

		It("answers unresolved, binding nothing, when the host answers in another number space than asked",
			func(ctx SpecContext) {
				withHosts(true)
				det := toyDetection(1)
				det.Ref.Space, det.Kind, det.HeadOID, det.Rollup = "issue", forge.Issue, "", ""
				tr.PutResolve(toyRef(1), det)

				resp := h.d.Handle(ctx, request(control.OpBind, s1, toyBody(toyHost)))

				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))
				Expect(h.store.BindCallCount()).To(BeZero())
				Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
					ContainSubstring(`"level":"WARN"`),
					ContainSubstring(`"msg":"resolved thread is in another number space"`),
					ContainSubstring(`"host":"toy.test"`),
					ContainSubstring(`"thread":"toy.test/octo/repo!1"`),
				)))
			})

		It("answers unresolved, binding nothing, to a detection numbered 0", func(ctx SpecContext) {
			withHosts(true)
			det := toyDetection(1)
			det.Ref.Number = 0
			tr.PutResolve(toyRef(1), det)

			resp := h.d.Handle(ctx, request(control.OpBind, s1, toyBody(toyHost)))

			Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))
			Expect(h.store.BindCallCount()).To(BeZero())
		})
	})
})

// statusOf asks d for its status and decodes the answer.
func statusOf(ctx context.Context, d *daemon.Daemon) daemon.StatusResult {
	GinkgoHelper()
	return decodeStatus(d.Handle(ctx, control.Request{Op: control.OpStatus}))
}

// statusWith asks d for its status with body and decodes the answer.
func statusWith(ctx context.Context, d *daemon.Daemon, body daemon.StatusBody) daemon.StatusResult {
	GinkgoHelper()
	return decodeStatus(d.Handle(ctx, request(control.OpStatus, "", body)))
}

func decodeStatus(resp control.Response) daemon.StatusResult {
	GinkgoHelper()
	Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
	var got daemon.StatusResult
	Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
	return got
}

var _ = Describe("a /clear, over the real registry", func() {
	It("carries the cleared session's opt-out to its new id, so no tool of the new id binds the thread",
		func(ctx SpecContext) {
			h := newHarness()
			h.forge.ResolveReturns(detection(1), nil)
			store, _, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)
			Expect(store.Bind(binding("old", 1, registry.Subscriber))).To(Succeed())
			Expect(store.Unbind("old", ref(1))).To(Succeed())
			h.sessions.RegisterStub = func(r session.Registration, _ string) string {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.regs[r.ID] = r
				return "old"
			}
			deps := h.deps()
			deps.Store = store
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())
			body := promptBody()
			body.Event, body.Source = deliver.EventSessionStart, session.SourceClear

			Expect(d.Handle(ctx, request(control.OpHook, s1, body)).OK).To(BeTrue())

			Expect(store.OptedOut(s1, ref(1))).To(BeTrue())
			Expect(store.OptedOut("old", ref(1))).To(BeFalse())
			Expect(d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: threadsOn("github.com", 1)})).OK).
				To(BeTrue())
			d.JudgeDue(ctx)
			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(store.Bindings()).To(BeEmpty())
		})
})

var _ = Describe("assign after a rename, over the real registry", func() {
	It("leaves the session moved to exactly one binding to the node, the one moved", func(ctx SpecContext) {
		h := newHarness()
		h.regs[s2] = session.Registration{ID: s2, PID: 2}
		store, _, err := registry.Open(filepath.Join(GinkgoT().TempDir(), "state"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		subscriber := binding(s1, 1, registry.Subscriber)
		subscriber.Thread.Repo = "octo/old-name"
		Expect(store.Bind(subscriber)).To(Succeed())
		Expect(store.Bind(binding(s2, 1, registry.Watcher))).To(Succeed(), "the target watches under the new name")
		deps := h.deps()
		deps.Store = store
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())

		resp := d.Handle(ctx, request(control.OpAssignFrom, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s2, From: s1}))

		Expect(resp).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		var forNode []registry.Binding
		for _, b := range store.Bindings() {
			if b.NodeID == node(1) {
				forNode = append(forNode, b)
			}
		}
		Expect(forNode).To(ConsistOf(SatisfyAll(
			HaveField("Session", s2), HaveField("Role", registry.Subscriber), HaveField("Thread.Repo", "octo/old-name"))))
		Expect(store.OptedOut(s2, ref(1))).To(BeFalse(), "removing the watcher binding records no opt-out")
	})
})

// statusCode is a read's failure with an HTTP status, as a client's is.
type statusCode int

func (s statusCode) Error() string   { return fmt.Sprintf("status %d from the forge", int(s)) }
func (s statusCode) HTTPStatus() int { return int(s) }

var (
	// countedIDs are the made-up advisories of o/r the status counts' specs
	// bind, in binding order, beside countedPull and countedIssue.
	countedIDs   = []string{"GHSA-2c3m-9v4x-q7rw", "GHSA-cfgh-jmpq-rvwx", "GHSA-2345-6789-cfgh"}
	countedPull  = forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 1}
	countedIssue = forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 2}
)

var _ = Describe("status of the advisories bound on a host", func() {
	advisory := func(i int) forge.ThreadRef {
		return forge.ThreadRef{Host: "github.com", Repo: "o/r", Space: github.AdvisorySpace, Ident: countedIDs[i]}
	}
	advisoryNode := func(i int) string { return "R_kgDOr/" + countedIDs[i] }

	var (
		w  *watched
		fg *daemonfakes.FakeForge
		mu sync.Mutex
		// failing is each node's detection error; short the nodes read
		// with fewer comments than they count.
		failing map[string]error
		short   map[string]bool
		// remaining is the budget a detection reports; during, when set,
		// runs once inside the next detection read.
		remaining int
		during    func()
	)
	fail := func(node string, err error) {
		mu.Lock()
		defer mu.Unlock()
		failing[node] = err
	}
	bindAll := func(advisories int, others bool) {
		GinkgoHelper()
		bind := func(t forge.ThreadRef, node string, kind forge.ThreadKind) {
			GinkgoHelper()
			Expect(w.store.Bind(registry.Binding{
				Thread: t, NodeID: node, RepoID: "R_kgDOr", Kind: kind,
				Session: sidA, Role: registry.Subscriber, Origin: registry.OriginCommand,
			})).To(Succeed())
		}
		if others {
			bind(countedPull, "PR_1", forge.Change)
		}
		for i := range advisories {
			bind(advisory(i), advisoryNode(i), forge.Advisory)
		}
		if others {
			bind(countedIssue, "I_2", forge.Issue)
		}
	}
	detection := func(id string) forge.Detection {
		if err := failing[id]; err != nil {
			return forge.Detection{NodeID: id, Err: err}
		}
		det := forge.Detection{NodeID: id, RepoID: "R_kgDOr", UpdatedAt: t0.Add(-time.Hour), Partial: short[id]}
		switch id {
		case "PR_1":
			det.Ref, det.Kind, det.State = countedPull, forge.Change, "OPEN"
		case "I_2":
			det.Ref, det.Kind, det.State = countedIssue, forge.Issue, "OPEN"
		default:
			for i := range countedIDs {
				if id == advisoryNode(i) {
					det.Ref, det.Kind, det.State = advisory(i), forge.Advisory, "DRAFT"
				}
			}
		}
		return det
	}
	kinds := func(ctx context.Context) []daemon.KindStatus {
		GinkgoHelper()
		st := statusOf(ctx, w.d)
		Expect(st.Hosts).To(HaveLen(1))
		return st.Hosts[0].Kinds
	}
	sweep := func(ctx context.Context) {
		GinkgoHelper()
		w.clock.advance(time.Minute)
		w.cycle(ctx)
	}

	BeforeEach(func() {
		w = newWatched()
		failing, short, remaining, during = map[string]error{}, map[string]bool{}, 5000, nil
		fg = &daemonfakes.FakeForge{}
		fg.DetectStub = func(_ context.Context, nodes []string) ([]forge.Detection, forge.Budget, error) {
			mu.Lock()
			defer mu.Unlock()
			if during != nil {
				during()
				during = nil
			}
			out := make([]forge.Detection, len(nodes))
			for i, id := range nodes {
				out[i] = detection(id)
			}
			return out, forge.Budget{Remaining: remaining, ResetAt: t0.Add(time.Hour)}, nil
		}
		fg.ContentReturns(forge.Content{Totals: map[forge.ItemKind]int{}}, nil)
		w.host = daemon.Host{Name: "github.com", Provider: github.New(), Reader: fg, Account: "octo", Legacy: true}
		w.pol = githubPolicy(policy.Config{}, "octo", nil)
	})

	It("counts the bound advisories and the one a sweep could not read, by its reason, and no other kind",
		func(ctx SpecContext) {
			bindAll(2, true)
			fail(advisoryNode(0), statusCode(403))
			w.start()

			sweep(ctx)

			Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
				{Kind: int(forge.Advisory), Bound: 2, Unread: 1, Reason: "status 403"},
			}))
		})

	It("gives the reason most of the unreadable advisories share", func(ctx SpecContext) {
		bindAll(3, true)
		fail(advisoryNode(0), statusCode(403))
		fail(advisoryNode(1), forge.ErrNotFound)
		fail(advisoryNode(2), forge.ErrNotFound)
		w.start()

		sweep(ctx)

		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
			{Kind: int(forge.Advisory), Bound: 3, Unread: 3, Reason: "not_found"},
		}))
	})

	It("gives, of the reasons that tie, the first in binding order", func(ctx SpecContext) {
		bindAll(2, false)
		fail(advisoryNode(0), forge.ErrNotFound)
		fail(advisoryNode(1), statusCode(403))
		w.start()

		sweep(ctx)

		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
			{Kind: int(forge.Advisory), Bound: 2, Unread: 2, Reason: "not_found"},
		}))
	})

	It("counts an advisory read short, and one read after it could not be as read", func(ctx SpecContext) {
		bindAll(2, false)
		fail(advisoryNode(0), statusCode(403))
		short[advisoryNode(1)] = true
		w.start()
		sweep(ctx)
		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
			{Kind: int(forge.Advisory), Bound: 2, Unread: 1, Reason: "status 403", Partial: 1},
		}))

		fail(advisoryNode(0), nil)
		sweep(ctx)

		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{{Kind: int(forge.Advisory), Bound: 2, Partial: 1}}))
	})

	It("counts an advisory whose content read failed as unread, by that read's reason", func(ctx SpecContext) {
		bindAll(1, false)
		fg.ContentReturns(forge.Content{}, statusCode(403))
		w.start()

		sweep(ctx)

		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
			{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "status 403"},
		}))
	})

	It("counts as unread an advisory whose detection failed though its binding went before the sweep processed it",
		func(ctx SpecContext) {
			bindAll(1, false)
			fail(advisoryNode(0), statusCode(403))
			during = func() { Expect(w.store.Unbind(sidA, advisory(0))).To(Succeed()) }
			w.start()

			sweep(ctx)

			Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
				{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "status 403"},
			}))
		})

	It("keeps an advisory unread through a sweep that makes no content read for the floor", func(ctx SpecContext) {
		bindAll(1, false)
		fg.ContentReturns(forge.Content{}, statusCode(403))
		w.start()
		sweep(ctx)
		unread := []daemon.KindStatus{{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "status 403"}}
		Expect(kinds(ctx)).To(Equal(unread))

		remaining = 0
		sweep(ctx)

		Expect(kinds(ctx)).To(Equal(unread))
		Expect(fg.ContentCallCount()).To(Equal(1), "no content read below the floor")
	})

	It("keeps an advisory unread, and its reason, through a sweep whose detection batch failed", func(ctx SpecContext) {
		bindAll(1, false)
		fail(advisoryNode(0), statusCode(403))
		w.start()
		sweep(ctx)
		unread := []daemon.KindStatus{{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "status 403"}}
		Expect(kinds(ctx)).To(Equal(unread))

		fail(advisoryNode(0), fmt.Errorf("%w: a 502 from the made-up host", forge.ErrBatchFailed))
		sweep(ctx)

		Expect(kinds(ctx)).To(Equal(unread))
	})

	It("forgets the mark of an advisory no longer bound, so bound again it counts as read until a sweep judges it",
		func(ctx SpecContext) {
			bindAll(1, false)
			fail(advisoryNode(0), statusCode(403))
			w.start()
			sweep(ctx)
			Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
				{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "status 403"},
			}))
			Expect(w.store.Unbind(sidA, advisory(0))).To(Succeed())
			sweep(ctx)
			Expect(kinds(ctx)).To(BeEmpty())

			bindAll(1, false)
			fail(advisoryNode(0), fmt.Errorf("put off: %w", forge.ErrDeferred))
			sweep(ctx)

			Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{{Kind: int(forge.Advisory), Bound: 1}}))
		})

	It("counts a deferred advisory neither unread nor partial until it is diffed unreadable", func(ctx SpecContext) {
		bindAll(1, false)
		fail(advisoryNode(0), fmt.Errorf("put off: %w", forge.ErrDeferred))
		w.cfg.SkippedUnreadableAfter = 3
		w.start()

		for range w.cfg.SkippedUnreadableAfter - 1 {
			sweep(ctx)
			Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{{Kind: int(forge.Advisory), Bound: 1}}))
		}
		sweep(ctx)

		Expect(kinds(ctx)).To(Equal([]daemon.KindStatus{
			{Kind: int(forge.Advisory), Bound: 1, Unread: 1, Reason: "other"},
		}))
	})

	It("adds no key to a host's status with no advisory bound", func(ctx SpecContext) {
		bindAll(0, true)
		w.start()
		sweep(ctx)

		resp := w.d.Handle(ctx, control.Request{Op: control.OpStatus})

		Expect(resp.OK).To(BeTrue())
		var st struct {
			Hosts []map[string]json.RawMessage `json:"hosts"`
		}
		Expect(json.Unmarshal(resp.Body, &st)).To(Succeed())
		Expect(st.Hosts).To(HaveLen(1))
		Expect(st.Hosts[0]).To(HaveLen(7), "host, provider, account, available, outcome and the budget's two")
		Expect(string(resp.Body)).NotTo(ContainSubstring("kinds"))
	})
})
