package cli_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = DescribeTable("ParseRef",
	func(in string, want forge.ThreadRef) {
		got, err := cli.ParseRef(in)

		if want == (forge.ThreadRef{}) {
			Expect(err).To(MatchError(ContainSubstring("OWNER/REPO#N")), "ref %q", in)
			return
		}
		Expect(err).NotTo(HaveOccurred(), "ref %q", in)
		Expect(got).To(Equal(want), "ref %q", in)
	},
	Entry("pull request URL", "https://github.com/rook/rook/pull/123",
		forge.ThreadRef{Host: "github.com", Repo: "rook/rook", Number: 123}),
	Entry("issue URL", "https://github.com/jhoblitt/claude-notify/issues/7",
		forge.ThreadRef{Host: "github.com", Repo: "jhoblitt/claude-notify", Number: 7}),
	Entry("URL with a trailing path, query and fragment", "https://github.com/o/r.go/pull/9/files?w=1#diff-1",
		forge.ThreadRef{Host: "github.com", Repo: "o/r.go", Number: 9}),
	Entry("short form", "octo-org/repo_x#42", forge.ThreadRef{Host: "github.com", Repo: "octo-org/repo_x", Number: 42}),
	Entry("another host", "https://example.com/o/r/pull/1", forge.ThreadRef{}),
	Entry("plain http", "http://github.com/o/r/pull/1", forge.ThreadRef{}),
	Entry("a URL that is not a thread", "https://github.com/o/r/commit/1", forge.ThreadRef{}),
	Entry("a URL with no number", "https://github.com/o/r/pull/", forge.ThreadRef{}),
	Entry("credentials in the URL", "https://u:p@github.com/o/r/pull/1", forge.ThreadRef{}),
	Entry("short form with no number", "o/r#", forge.ThreadRef{}),
	Entry("short form with no owner", "/r#1", forge.ThreadRef{}),
	Entry("short form with a nested path", "o/r/x#1", forge.ThreadRef{}),
	Entry("zero", "o/r#0", forge.ThreadRef{}),
	Entry("a signed number", "o/r#+1", forge.ThreadRef{}),
	Entry("a bare number", "42", forge.ThreadRef{}),
	Entry("a dot-dot repository", "o/..#1", forge.ThreadRef{}),
	Entry("an encoded slash in the path", "https://github.com/o/r/pull%2F5", forge.ThreadRef{}),
	Entry("an encoded owner", "https://github.com/o%2Dx/r/pull/5", forge.ThreadRef{}),
	Entry("a host with a port", "https://github.com:443/o/r/pull/5", forge.ThreadRef{}),
	Entry("an owner of 40 characters", strings.Repeat("a", 40)+"/r#1", forge.ThreadRef{}),
	Entry("an owner with a double hyphen", "o--x/r#1", forge.ThreadRef{}),
	Entry("a repository of 101 characters", "o/"+strings.Repeat("r", 101)+"#1", forge.ThreadRef{}),
	Entry("overlong input", "o/r#1"+strings.Repeat(" ", 600), forge.ThreadRef{}),
	Entry("a number with a leading zero", "o/r#05", forge.ThreadRef{}),
	Entry("a number too large", "o/r#99999999999", forge.ThreadRef{}),
	Entry("a number past the largest GitHub uses", "o/r#2147483648", forge.ThreadRef{}),
	Entry("the largest number", "o/r#2147483647", forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 2147483647}),
	Entry("a URL valid but for its length", "https://github.com/o/r/pull/1#"+strings.Repeat("a", 600), forge.ThreadRef{}),
	Entry("a URL at the length cap", "https://github.com/o/r/pull/1#"+strings.Repeat("a", 512-len("https://github.com/o/r/pull/1#")),
		forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 1}),
	Entry("a negative number", "o/r#-1", forge.ThreadRef{}),
	Entry("the longest owner and repository", strings.Repeat("a", 39)+"/"+strings.Repeat("r", 100)+"#1",
		forge.ThreadRef{Host: "github.com", Repo: strings.Repeat("a", 39) + "/" + strings.Repeat("r", 100), Number: 1}),
)

var _ = Describe("binding commands", func() {
	var stdout, stderr bytes.Buffer

	BeforeEach(func() {
		stdout.Reset()
		stderr.Reset()
	})

	ok := func(control.Request) control.Response { return control.Response{OK: true, Outcome: daemon.OutcomeOK} }

	threadBody := func(r control.Request) daemon.ThreadBody {
		var b daemon.ThreadBody
		Expect(json.Unmarshal(r.Body, &b)).To(Succeed())
		return b
	}

	DescribeTable("send the calling session's request for the thread",
		func(ctx SpecContext, command, op, done string) {
			GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
			h := startDaemon(ok)

			err := cli.Run(ctx, []string{command, "https://github.com/o/r/pull/5"}, nil, &stdout, &stderr)

			Expect(err).NotTo(HaveOccurred())
			Expect(requests(h)).To(HaveLen(1))
			Expect(requests(h)[0].Op).To(Equal(op))
			Expect(requests(h)[0].Session).To(Equal("sess-1"))
			Expect(threadBody(requests(h)[0])).To(Equal(daemon.ThreadBody{Host: "github.com", Repo: "o/r", Number: 5}))
			Expect(stdout.String()).To(Equal(done + " github.com/o/r#5 for session sess-1\n"))
		},
		Entry("subscribe", "subscribe", control.OpBind, "subscribed"),
		Entry("watch", "watch", control.OpWatch, "watching"),
		Entry("unsubscribe", "unsubscribe", control.OpUnbind, "unsubscribed"),
		Entry("mute", "mute", control.OpMute, "muted"),
		Entry("unmute", "unmute", control.OpUnmute, "unmuted"),
	)

	It("acts for the session --session names when run outside a session", func(ctx SpecContext) {
		h := startDaemon(ok)

		Expect(cli.Run(ctx, []string{"mute", "o/r#5", "--session", "other"}, nil, &stdout, &stderr)).To(Succeed())

		Expect(requests(h)[0].Session).To(Equal("other"))
	})

	It("accepts --session naming the calling session itself", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		h := startDaemon(ok)

		Expect(cli.Run(ctx, []string{"watch", "o/r#5", "--session", "sess-1"}, nil, &stdout, &stderr)).To(Succeed())

		Expect(requests(h)[0].Session).To(Equal("sess-1"))
	})

	It("refuses, inside a session, to change another session's binding", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		h := startDaemon(ok)

		err := cli.Run(ctx, []string{"unsubscribe", "o/r#5", "--session", "sess-2"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("for a person to run outside a Claude Code session")))
		Expect(h.HandleCallCount()).To(Equal(0))
	})

	It("needs a session to act for", func(ctx SpecContext) {
		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("pass --session")))
	})

	It("rejects a reference in no accepted form before calling the daemon", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		h := startDaemon(ok)

		err := cli.Run(ctx, []string{"subscribe", "o/r"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("OWNER/REPO#N")))
		Expect(h.HandleCallCount()).To(Equal(0))
	})

	It("reports the daemon's refusal and fails", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		startDaemon(func(control.Request) control.Response { return control.Response{Outcome: daemon.OutcomeOwned} })

		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError("daemon refused the request: another session owns the thread; " +
			"a person can move it with `claude-notify assign` (owned)"))
		Expect(stdout.String()).To(BeEmpty())
	})

	It("names the owning session, reduced, and how to move the thread", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		startDaemon(func(control.Request) control.Response {
			return control.Response{Outcome: daemon.OutcomeOwned, Body: json.RawMessage(`{"owner":"sess-\u001b2"}`)}
		})

		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError("daemon refused the request: session sess-2 owns the thread (owned); " +
			"a person can move it with `claude-notify assign REF SESSION`"))
	})

	DescribeTable("says what a refusal means and where its cause is",
		func(ctx SpecContext, outcome, want string) {
			GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
			startDaemon(func(control.Request) control.Response { return control.Response{Outcome: outcome} })

			err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

			Expect(err).To(MatchError("daemon refused the request: " + want))
		},
		Entry("invalid", daemon.OutcomeInvalid,
			"the daemon refused the binding change as not valid; its log has the cause (invalid)"),
		Entry("store_failed", daemon.OutcomeStoreFailed,
			"the daemon could not save the change; its log has the cause (store_failed)"),
	)

	It("binds a session the daemon has not seen, with a one-line note", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"not_registered":true}`)}
		})

		Expect(cli.Run(ctx, []string{"subscribe", "o/r#5", "--session", "sess-typo"}, nil, &stdout, &stderr)).To(Succeed())

		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(HaveLen(2))
		Expect(lines[0]).To(Equal("subscribed github.com/o/r#5 for session sess-typo"))
		Expect(lines[1]).To(HavePrefix("note: the daemon has not seen session sess-typo since it started; "))
	})

	It("reports an unknown refusal by its outcome, reduced", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		startDaemon(func(control.Request) control.Response { return control.Response{Outcome: "new\x1b[31m word"} })

		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError("daemon refused the request: new-31m-word"))
	})

	It("says a request refused before sending was refused locally, not that the daemon is unreachable", func(ctx SpecContext) {
		h := startDaemon(ok)

		err := cli.Run(ctx, []string{"subscribe", "o/r#5", "--session", strings.Repeat("s", 70_000)}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("request too large for the control socket; nothing was sent")))
		Expect(h.HandleCallCount()).To(Equal(0))
	})

	It("says an answer too large to read was too large, not that nothing was sent", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		path := control.SocketPath(runtimeDir())
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "unix", path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)
		served := make(chan error, 1)
		go func() {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				served <- acceptErr
				return
			}
			_, ioErr := bufio.NewReader(conn).ReadBytes('\n')
			if ioErr == nil {
				_, ioErr = conn.Write([]byte(`{"ok":true,"body":"` + strings.Repeat("x", control.MaxMessageSize) + "\"}\n"))
			}
			served <- errors.Join(ioErr, conn.Close())
		}()

		err = cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("the daemon's answer was too large to read")))
		Expect(err.Error()).NotTo(ContainSubstring("nothing was sent"))
		Eventually(served).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})

	It("fails when the daemon cannot be reached", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")

		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("claude-notify daemon unreachable")))
	})

	It("fails with no runtime directory, never falling back to another", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		Expect(os.Unsetenv("XDG_RUNTIME_DIR")).To(Succeed())

		err := cli.Run(ctx, []string{"subscribe", "o/r#5"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("XDG_RUNTIME_DIR is not set")))
	})

	Describe("assign", func() {
		It("is refused inside a session, before the daemon is called", func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
			h := startDaemon(ok)

			err := cli.Run(ctx, []string{"assign", "o/r#5", "sess-2"}, nil, &stdout, &stderr)

			Expect(err).To(MatchError(ContainSubstring("for a person to run outside a Claude Code session")))
			Expect(h.HandleCallCount()).To(Equal(0))
		})

		It("moves the thread to the session named", func(ctx SpecContext) {
			h := startDaemon(ok)

			Expect(cli.Run(ctx, []string{"assign", "o/r#5", "sess-2"}, nil, &stdout, &stderr)).To(Succeed())

			Expect(requests(h)).To(HaveLen(1))
			Expect(requests(h)[0].Op).To(Equal(control.OpAssign))
			Expect(requests(h)[0].Session).To(BeEmpty())
			Expect(threadBody(requests(h)[0])).To(Equal(daemon.ThreadBody{
				Host: "github.com", Repo: "o/r", Number: 5, Target: "sess-2",
			}))
			Expect(stdout.String()).To(Equal("assigned github.com/o/r#5 to session sess-2\n"))
		})

		It("says so when the former owner could not be told", func(ctx SpecContext) {
			startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeNoticeFailed}
			})

			Expect(cli.Run(ctx, []string{"assign", "o/r#5", "sess-2"}, nil, &stdout, &stderr)).To(Succeed())

			Expect(stdout.String()).To(Equal("assigned github.com/o/r#5 to session sess-2; the former owner could not be told\n"))
		})
	})
})
