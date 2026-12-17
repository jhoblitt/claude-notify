package control_test

import (
	"context"
	"errors"
	"io"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
)

// chanFeed writes what arrives on lines until it is closed or the stream's
// context ends, and records that the server closed it.
type chanFeed struct {
	lines  chan any
	closed chan struct{}
	once   sync.Once
}

func newChanFeed() *chanFeed { return &chanFeed{lines: make(chan any), closed: make(chan struct{})} }

func (f *chanFeed) Next(ctx context.Context) (any, bool) {
	select {
	case v, ok := <-f.lines:
		return v, ok
	case <-ctx.Done():
		return nil, false
	}
}

func (f *chanFeed) Close() { f.once.Do(func() { close(f.closed) }) }

// streamer is a handler that streams feed after an ok response to the
// monitor request, and answers every other request with handled.
type streamer struct {
	controlfakes.FakeHandler

	mu     sync.Mutex
	feed   *chanFeed
	refuse bool
	opened []control.Request
}

// requests returns the requests Open was given.
func (s *streamer) requests() []control.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]control.Request(nil), s.opened...)
}

func (s *streamer) Open(_ context.Context, r control.Request) (control.Response, control.Feed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened = append(s.opened, r)
	if s.refuse {
		return control.Response{Outcome: "too_many"}, nil
	}
	return control.Response{OK: true, Outcome: "ok"}, s.feed
}

type line struct {
	N int `json:"n"`
}

var _ = Describe("a streaming request", func() {
	var (
		path string
		s    *streamer
	)

	BeforeEach(func() {
		path = control.SocketPath(GinkgoT().TempDir())
		s = &streamer{feed: newChanFeed()}
		serving(path, s)
	})

	It("reads the response, then each line the feed gives, until the feed ends", func(ctx SpecContext) {
		resp, st, err := control.Open(ctx, path, control.Request{Op: control.OpMonitor, Body: []byte(`{"replay":5}`)})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(st.Close)
		Expect(resp).To(Equal(control.Response{OK: true, Outcome: "ok"}))
		Expect(s.requests()).To(HaveLen(1))
		Expect(string(s.requests()[0].Body)).To(Equal(`{"replay":5}`))

		go func() {
			for n := 1; n <= 3; n++ {
				s.feed.lines <- line{N: n}
			}
			close(s.feed.lines)
		}()
		for n := 1; n <= 3; n++ {
			var got line
			Expect(st.Next(&got)).To(Succeed())
			Expect(got.N).To(Equal(n))
		}
		var got line
		Expect(st.Next(&got)).To(MatchError(io.EOF))
		Eventually(s.feed.closed).WithTimeout(timeout).Should(BeClosed())
	})

	It("ends the feed when the client goes away", func(ctx SpecContext) {
		_, st, err := control.Open(ctx, path, control.Request{Op: control.OpMonitor})
		Expect(err).NotTo(HaveOccurred())

		Expect(st.Close()).To(Succeed())

		Eventually(s.feed.closed).WithTimeout(timeout).WithPolling(polling).Should(BeClosed())
	})

	It("ends the client's reading when its context ends", func() {
		ctx, cancel := context.WithCancel(context.Background())
		_, st, err := control.Open(ctx, path, control.Request{Op: control.OpMonitor})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(st.Close)

		cancel()

		var got line
		err = st.Next(&got)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "%v", err)
	})

	It("gives no stream for a refusal", func(ctx SpecContext) {
		s.mu.Lock()
		s.refuse = true
		s.mu.Unlock()
		resp, st, err := control.Open(ctx, path, control.Request{Op: control.OpMonitor})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{Outcome: "too_many"}))
		Expect(st).To(BeNil())
	})

	It("is an unknown request to a handler that does not stream, as to a daemon that predates it", func(ctx SpecContext) {
		plain := control.SocketPath(GinkgoT().TempDir())
		h := &controlfakes.FakeHandler{}
		serving(plain, h)

		resp, st, err := control.Open(ctx, plain, control.Request{Op: control.OpMonitor})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{Outcome: control.OutcomeUnknownOp}))
		Expect(st).To(BeNil())
		Expect(h.HandleCallCount()).To(BeZero())
	})

	It("leaves every other request to Handle", func(ctx SpecContext) {
		s.HandleReturns(control.Response{OK: true, Outcome: "handled"})
		resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Outcome).To(Equal("handled"))
		Expect(s.requests()).To(BeEmpty())
	})

	It("ends a stream in progress when the server stops", func() {
		sctx, stop := context.WithCancel(context.Background())
		other := control.SocketPath(GinkgoT().TempDir())
		l, err := control.Listen(sctx, other)
		Expect(err).NotTo(HaveOccurred())
		done := make(chan error, 1)
		go func() { done <- l.Serve(sctx, s) }()
		_, st, err := control.Open(context.Background(), other, control.Request{Op: control.OpMonitor})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(st.Close)

		stop()

		Eventually(done).WithTimeout(timeout).Should(Receive(BeNil()))
		var got line
		Expect(st.Next(&got)).To(HaveOccurred())
		Expect(s.feed.closed).To(BeClosed())
	})
})
