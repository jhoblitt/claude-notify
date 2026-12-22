package control_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
)

const (
	timeout = 5 * time.Second
	polling = 10 * time.Millisecond
)

// serving runs Serve on path until the spec ends and returns the channel
// its result arrives on. It waits until the server accepts on a socket of
// mode 0600.
func serving(path string, h control.Handler) <-chan error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		defer GinkgoRecover()
		done <- control.Serve(ctx, path, h)
	}()
	DeferCleanup(func() {
		cancel()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})
	var d net.Dialer
	Eventually(func() error {
		conn, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			return err
		}
		if cerr := conn.Close(); cerr != nil {
			return cerr
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if fi.Mode().Perm() != 0o600 {
			return fmt.Errorf("socket mode %v", fi.Mode())
		}
		return nil
	}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
	return done
}

// exchange writes raw to the server at path and returns its one reply line.
func exchange(ctx context.Context, path string, raw []byte) control.Response {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(conn.Close)
	_, err = conn.Write(raw)
	Expect(err).NotTo(HaveOccurred())
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	Expect(err).NotTo(HaveOccurred())
	var resp control.Response
	Expect(json.Unmarshal(line, &resp)).To(Succeed())
	return resp
}

// flakyListener fails its first Accepts with failures, in order, and then
// accepts from the listener it wraps.
type flakyListener struct {
	net.Listener

	mu       sync.Mutex
	failures []error
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if len(l.failures) > 0 {
		err := l.failures[0]
		l.failures = l.failures[1:]
		l.mu.Unlock()
		return nil, err
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

// deadSocket leaves at path the socket file of a server that has exited.
func deadSocket(path string) {
	GinkgoHelper()
	Expect(os.Mkdir(filepath.Dir(path), 0o700)).To(Succeed())
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	Expect(err).NotTo(HaveOccurred())
	ln.SetUnlinkOnClose(false)
	Expect(ln.Close()).To(Succeed())
	Expect(path).To(BeAnExistingFile())
}

var _ = Describe("control socket", func() {
	var (
		path    string
		handler *controlfakes.FakeHandler
	)

	BeforeEach(func() {
		path = control.SocketPath(GinkgoT().TempDir())
		handler = &controlfakes.FakeHandler{}
		handler.HandleReturns(control.Response{OK: true, Outcome: "bound", Body: json.RawMessage(`{"n":1}`)})
	})

	It("lives under the runtime directory it is given", func() {
		Expect(control.SocketPath("/run/user/1000")).To(Equal("/run/user/1000/claude-notify/control.sock"))
	})

	It("carries one request to the handler and its response back", func(ctx SpecContext) {
		serving(path, handler)
		req := control.Request{Op: control.OpBind, Session: "s1", Body: json.RawMessage(`{"thread":"o/r#1"}`)}

		resp, err := control.Call(ctx, path, req)

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{OK: true, Outcome: "bound", Body: json.RawMessage(`{"n":1}`)}))
		Expect(handler.HandleCallCount()).To(Equal(1))
		_, got := handler.HandleArgsForCall(0)
		Expect(got).To(Equal(req))
	})

	It("hands every named operation to the handler", func(ctx SpecContext) {
		serving(path, handler)
		ops := []string{
			control.OpHook, control.OpBind, control.OpWatch, control.OpUnbind,
			control.OpMute, control.OpUnmute, control.OpAssign, control.OpAssignFrom, control.OpStatus,
		}
		for _, op := range ops {
			resp, err := control.Call(ctx, path, control.Request{Op: op})
			Expect(err).NotTo(HaveOccurred(), "op %s", op)
			Expect(resp.Outcome).To(Equal("bound"), "op %s", op)
		}
		Expect(handler.HandleCallCount()).To(Equal(len(ops)))
	})

	It("refuses an unknown operation without calling the handler", func(ctx SpecContext) {
		serving(path, handler)

		resp, err := control.Call(ctx, path, control.Request{Op: "shutdown"})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeUnknownOp}))
		Expect(handler.HandleCallCount()).To(BeZero())
	})

	It("creates the socket 0600 in a directory of mode 0700", func() {
		serving(path, handler)

		fi, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(fi.Mode().Perm()).To(Equal(fs.FileMode(0o600)))
		di, err := os.Stat(filepath.Dir(path))
		Expect(err).NotTo(HaveOccurred())
		Expect(di.Mode().Perm()).To(Equal(fs.FileMode(0o700)))
	})

	It("tightens an existing directory to 0700", func() {
		Expect(os.Mkdir(filepath.Dir(path), 0o755)).To(Succeed())

		serving(path, handler)

		di, err := os.Stat(filepath.Dir(path))
		Expect(err).NotTo(HaveOccurred())
		Expect(di.Mode().Perm()).To(Equal(fs.FileMode(0o700)))
	})

	It("refuses a second server while the first is alive", func(ctx SpecContext) {
		serving(path, handler)

		Expect(control.Serve(ctx, path, handler)).To(MatchError(control.ErrAlreadyRunning))

		resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})
		Expect(err).NotTo(HaveOccurred(), "the first server must keep serving")
		Expect(resp.OK).To(BeTrue())
	})

	It("refuses to start over a socket something else is accepting on", func(ctx SpecContext) {
		Expect(os.Mkdir(filepath.Dir(path), 0o700)).To(Succeed())
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "unix", path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)

		Expect(control.Serve(ctx, path, handler)).To(MatchError(control.ErrAlreadyRunning))
		Expect(path).To(BeAnExistingFile(), "the live socket must be left alone")
	})

	It("replaces a socket file left by a dead server", func(ctx SpecContext) {
		deadSocket(path)

		serving(path, handler)

		resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.OK).To(BeTrue())
	})

	It("leaves a socket file alone when its context has already ended", func(ctx SpecContext) {
		deadSocket(path)
		ended, cancel := context.WithCancel(ctx)
		cancel()

		_, err := control.Listen(ended, path)

		Expect(err).To(MatchError(context.Canceled))
		Expect(path).To(BeAnExistingFile())
	})

	It("leaves a socket file alone when connecting fails other than by refusal", func(ctx SpecContext) {
		if os.Geteuid() == 0 {
			Skip("root connects to a socket whatever its mode")
		}
		deadSocket(path)
		Expect(os.Chmod(path, 0)).To(Succeed())

		_, err := control.Listen(ctx, path)

		Expect(err).To(HaveOccurred())
		Expect(err).NotTo(MatchError(control.ErrAlreadyRunning))
		Expect(path).To(BeAnExistingFile())
	})

	Describe("a Listener", func() {
		It("holds the socket before serving, so a second Listen fails", func(ctx SpecContext) {
			l, err := control.Listen(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(l.Close)

			_, err = control.Listen(ctx, path)
			Expect(err).To(MatchError(control.ErrAlreadyRunning))
		})

		It("answers a request sent before Serve once it serves", func(ctx SpecContext) {
			l, err := control.Listen(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			answered := make(chan control.Response, 1)
			go func() {
				defer GinkgoRecover()
				resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})
				Expect(err).NotTo(HaveOccurred())
				answered <- resp
			}()
			Consistently(answered).WithTimeout(100 * time.Millisecond).WithPolling(polling).ShouldNot(Receive())

			serveCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- l.Serve(serveCtx, handler) }()

			Eventually(answered).WithTimeout(timeout).WithPolling(polling).Should(Receive(HaveField("Outcome", "bound")))
			cancel()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
			Expect(path).NotTo(BeAnExistingFile())
		})

		It("releases the socket when closed without serving, and closes once", func(ctx SpecContext) {
			l, err := control.Listen(ctx, path)
			Expect(err).NotTo(HaveOccurred())

			Expect(l.Close()).To(Succeed())
			Expect(l.Close()).To(Succeed())
			Expect(path).NotTo(BeAnExistingFile())

			serving(path, handler)
			_, err = control.Call(ctx, path, control.Request{Op: control.OpStatus})
			Expect(err).NotTo(HaveOccurred())
		})
	})

	It("refuses to replace a file at the path that is not a socket", func(ctx SpecContext) {
		Expect(os.Mkdir(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte("keep me"), 0o600)).To(Succeed())

		Expect(control.Serve(ctx, path, handler)).NotTo(Succeed())
		Expect(os.ReadFile(path)).To(Equal([]byte("keep me")))
	})

	It("stops when its context ends, removes the socket, and lets a new server start", func(ctx SpecContext) {
		serveCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			done <- control.Serve(serveCtx, path, handler)
		}()
		Eventually(path).WithTimeout(timeout).WithPolling(polling).Should(BeAnExistingFile())

		cancel()

		var err error
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(&err))
		Expect(err).NotTo(HaveOccurred())
		Expect(path).NotTo(BeAnExistingFile())

		serving(path, handler)
		_, err = control.Call(ctx, path, control.Request{Op: control.OpStatus})
		Expect(err).NotTo(HaveOccurred())
	})

	It("closes a connection that sends nothing when its context ends, without waiting out the deadline", func(ctx SpecContext) {
		serveCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			done <- control.Serve(serveCtx, path, handler)
		}()
		var d net.Dialer
		var conn net.Conn
		Eventually(func() (err error) {
			conn, err = d.DialContext(ctx, "unix", path)
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		DeferCleanup(conn.Close)

		cancel()

		Eventually(done).WithTimeout(2 * time.Second).WithPolling(polling).Should(Receive(BeNil()))
	})

	Describe("an accept error", func() {
		var ln *flakyListener

		BeforeEach(func() {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			inner, err := net.Listen("unix", path)
			Expect(err).NotTo(HaveOccurred())
			ln = &flakyListener{Listener: inner}
		})

		It("that is temporary is retried after a pause, and serving goes on", func(ctx SpecContext) {
			ln.failures = []error{&net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept4", syscall.EMFILE)}}
			serveCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				done <- control.Accept(serveCtx, ln, handler)
			}()

			callCtx, cancelCall := context.WithTimeout(ctx, timeout)
			defer cancelCall()
			resp, err := control.Call(callCtx, path, control.Request{Op: control.OpStatus})

			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Outcome).To(Equal("bound"))
			Consistently(done).WithTimeout(100 * time.Millisecond).ShouldNot(Receive())
			cancel()
			Expect(ln.Close()).To(Succeed())
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})

		It("that is not temporary ends serving with the error", func(ctx SpecContext) {
			boom := errors.New("listener broke")
			ln.failures = []error{boom}
			DeferCleanup(ln.Close)

			err := control.Accept(ctx, ln, handler)

			Expect(err).To(MatchError(boom))
		})
	})

	It("refuses a request over the size limit without calling the handler", func(ctx SpecContext) {
		serving(path, handler)
		big := `{"op":"bind","body":"` + strings.Repeat("x", control.MaxMessageSize) + `"}` + "\n"

		resp := exchange(ctx, path, []byte(big))

		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeTooLarge}))
		Expect(handler.HandleCallCount()).To(BeZero())
	})

	It("refuses a request that is not JSON", func(ctx SpecContext) {
		serving(path, handler)

		resp := exchange(ctx, path, []byte("bind o/r#1\n"))

		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeMalformed}))
		Expect(handler.HandleCallCount()).To(BeZero())
	})

	It("replaces a response over the size limit with a refusal", func(ctx SpecContext) {
		serving(path, handler)
		huge, err := json.Marshal(strings.Repeat("y", control.MaxMessageSize))
		Expect(err).NotTo(HaveOccurred())
		handler.HandleReturns(control.Response{OK: true, Body: huge})

		resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeResponseTooLarge}))
	})

	It("replaces a response that is not valid JSON with a refusal", func(ctx SpecContext) {
		serving(path, handler)
		handler.HandleReturns(control.Response{OK: true, Body: json.RawMessage(`{"cut`)})

		resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeInternal}))
	})

	It("refuses to send a request over the size limit", func(ctx SpecContext) {
		serving(path, handler)
		body, err := json.Marshal(strings.Repeat("z", control.MaxMessageSize))
		Expect(err).NotTo(HaveOccurred())

		_, err = control.Call(ctx, path, control.Request{Op: control.OpBind, Body: body})

		Expect(err).To(MatchError(control.ErrTooLarge))
		Expect(handler.HandleCallCount()).To(BeZero())
	})

	It("fails when no server is listening", func(ctx SpecContext) {
		_, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})

		Expect(err).To(HaveOccurred())
	})

	It("gives up when its context ends before the response", func(ctx SpecContext) {
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })
		handler.HandleStub = func(hctx context.Context, _ control.Request) control.Response {
			select {
			case <-release:
			case <-hctx.Done():
			}
			return control.Response{OK: true}
		}
		serving(path, handler)
		callCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := control.Call(callCtx, path, control.Request{Op: control.OpStatus})

		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 2*time.Second))
	})
})
