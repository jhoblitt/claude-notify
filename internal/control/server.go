package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

//go:generate go tool counterfeiter -generate

// connTimeout bounds one connection, from accept to the response written,
// and the Handler call within it.
const connTimeout = 10 * time.Second

// probeTimeout bounds the check for a server already accepting on the path.
const probeTimeout = time.Second

// The pause after a temporary accept error, doubling from the first to the
// last while the errors go on.
const (
	firstAcceptPause = 5 * time.Millisecond
	lastAcceptPause  = time.Second
)

// ErrAlreadyRunning reports that another server holds the control socket.
var ErrAlreadyRunning = errors.New("another claude-notify daemon holds the control socket")

// Handler answers one control request.
//
//counterfeiter:generate . Handler
type Handler interface {
	Handle(ctx context.Context, r Request) Response
}

// Serve is Listen and then Listener.Serve: it answers on the socket at path
// until ctx ends.
func Serve(ctx context.Context, path string, h Handler) error {
	l, err := Listen(ctx, path)
	if err != nil {
		return err
	}
	return l.Serve(ctx, h)
}

// Listener holds the control socket: the single-instance lock and the bound
// socket. Holding one means no other server runs on its path.
type Listener struct {
	lock *os.File
	ln   net.Listener
	once sync.Once
	err  error
}

// Listen takes the control socket at path, mode 0600 in a directory it
// creates or tightens to mode 0700, without serving it yet; requests that
// arrive before Serve wait in the socket's backlog.
//
// Only one server runs per path: the Listener holds an exclusive lock on
// path+".lock" until it is closed, and Listen returns ErrAlreadyRunning when
// another server holds it or something else is accepting on path. A socket
// file left by a dead server is replaced; ctx bounds the check for one.
func Listen(ctx context.Context, path string) (*Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating control directory %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs its search bit; 0700 is owner-only
		return nil, fmt.Errorf("restricting control directory %s: %w", dir, err)
	}
	lock, err := lockInstance(path + ".lock")
	if err != nil {
		return nil, err
	}
	ln, err := bind(ctx, path)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return &Listener{lock: lock, ln: ln}, nil
}

// bind replaces a stale socket at path and listens on it. The caller holds
// the instance lock.
func bind(ctx context.Context, path string) (net.Listener, error) {
	if err := removeStale(ctx, path); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listening on control socket %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("restricting control socket %s: %w", path, err), ln.Close())
	}
	return ln, nil
}

// Serve hands each request to h until ctx ends; it then waits for requests
// in progress, closes the Listener, which removes the socket and releases
// the lock, and returns nil. Each connection carries one request and one
// response.
func (l *Listener) Serve(ctx context.Context, h Handler) error {
	stop := closeOnDone(ctx, l.ln)
	err := accept(ctx, l.ln, h)
	stop()
	return errors.Join(err, l.Close())
}

// Close removes the socket and releases the lock, for a caller that fails
// before serving. Closing again does nothing.
func (l *Listener) Close() error {
	l.once.Do(func() {
		err := l.ln.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		l.err = errors.Join(err, l.lock.Close())
	})
	return l.err
}

// accept serves connections on ln until it is closed, then waits for the
// ones in progress, which ctx ending closes. A temporary accept error, such
// as running out of file descriptors, is retried after a pause; any other
// ends serving.
func accept(ctx context.Context, ln net.Listener, h Handler) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	pause := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if !temporary(err) {
				return fmt.Errorf("accepting on control socket: %w", err)
			}
			pause = min(max(2*pause, firstAcceptPause), lastAcceptPause)
			slog.WarnContext(ctx, "accepting on control socket failed; retrying",
				slog.Duration("pause", pause), slog.Any("error", err))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(pause):
			}
			continue
		}
		pause = 0
		wg.Go(func() {
			stop := closeOnDone(ctx, conn)
			defer stop()
			serveConn(ctx, conn, h)
		})
	}
}

// temporary reports whether an accept error can pass: the process or the
// system ran out of descriptors, buffers or memory, a connection was
// aborted before it was taken, or the call timed out or was interrupted.
func temporary(err error) bool {
	for _, errno := range []syscall.Errno{
		syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED, syscall.EINTR,
	} {
		if errors.Is(err, errno) {
			return true
		}
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// closeOnDone closes c when ctx ends, which unblocks an Accept, Read or
// Write in progress. The returned stop detaches it.
func closeOnDone(ctx context.Context, c io.Closer) (stop func() bool) {
	return context.AfterFunc(ctx, func() {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.DebugContext(ctx, "closing on cancel failed", slog.Any("error", err))
		}
	})
}

// lockInstance takes the single-instance lock at path. The lock lives as
// long as the returned file stays open, and the kernel drops it when the
// process dies, so a crashed server never blocks its successor.
func lockInstance(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // path is the daemon's own socket path plus ".lock"
	if err != nil {
		return nil, fmt.Errorf("opening control lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(ErrAlreadyRunning, closeErr)
		}
		return nil, errors.Join(fmt.Errorf("locking control lock %s: %w", path, err), closeErr)
	}
	return f, nil
}

// removeStale removes a socket file at path whose connection is refused,
// which is what a dead server leaves. It refuses a live socket, and leaves
// alone any other kind of file, a socket it could not test, and everything
// once ctx has ended.
func removeStale(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("checking control socket %s: %w", path, err)
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking control socket %s: %w", path, err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("control socket path %s holds a file that is not a socket", path)
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(probeCtx, "unix", path)
	switch {
	case err == nil:
		return errors.Join(ErrAlreadyRunning, conn.Close())
	case !errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("checking control socket %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing stale control socket %s: %w", path, err)
	}
	return nil
}

func serveConn(ctx context.Context, conn net.Conn, h Handler) {
	if err := conn.SetDeadline(time.Now().Add(connTimeout)); err != nil {
		slog.DebugContext(ctx, "control connection deadline not set", slog.Any("error", err))
	}
	resp, feed := answer(ctx, conn, h)
	line, err := encodeLine(resp)
	if errors.Is(err, ErrTooLarge) {
		line, err = encodeLine(Response{Outcome: OutcomeResponseTooLarge})
	} else if err != nil {
		line, err = encodeLine(Response{Outcome: OutcomeInternal})
	}
	if err == nil {
		_, err = conn.Write(line)
	}
	if feed != nil {
		if err == nil {
			stream(ctx, conn, feed)
		}
		feed.Close()
	}
	if err = errors.Join(err, conn.Close()); err != nil {
		slog.DebugContext(ctx, "control response not delivered", slog.Any("error", err))
	}
}

// answer reads the connection's one request and returns its response, and
// for a streaming request h opens, the feed that follows it.
func answer(ctx context.Context, conn net.Conn, h Handler) (Response, Feed) {
	line, err := readLine(conn)
	if errors.Is(err, ErrTooLarge) {
		return Response{Outcome: OutcomeTooLarge}, nil
	}
	if err != nil {
		return Response{Outcome: OutcomeMalformed}, nil
	}
	var r Request
	if err := json.Unmarshal(line, &r); err != nil {
		return Response{Outcome: OutcomeMalformed}, nil
	}
	hctx, cancel := context.WithTimeout(ctx, connTimeout)
	defer cancel()
	if s, ok := opener(h, r.Op); ok {
		return s.Open(hctx, r)
	}
	if !knownOp(r.Op) {
		return Response{Outcome: OutcomeUnknownOp}, nil
	}
	return h.Handle(hctx, r), nil
}
