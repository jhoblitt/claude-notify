package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"
)

// OpMonitor attaches a monitor: a successful response is followed by one
// line per event until either side closes the connection.
const OpMonitor = "monitor"

var streamOps = []string{OpMonitor}

// Streamer is a Handler that also answers the requests that keep their
// connection open. A Handler that is not one answers them as unknown, as a
// server that predates them does.
type Streamer interface {
	Handler
	// Open answers r. With a successful response it returns the feed whose
	// lines follow the response; with none, the connection closes after it.
	Open(ctx context.Context, r Request) (Response, Feed)
}

// Feed is what a stream writes after its response.
type Feed interface {
	// Next returns the next value to write as one JSON line, waiting until
	// there is one; ok false ends the stream. It returns once ctx ends,
	// which it does when the client goes away or the server stops.
	Next(ctx context.Context) (v any, ok bool)
	// Close releases what the feed holds. The server calls it once the
	// stream has ended, whatever ended it.
	Close()
}

// opener returns h as a Streamer when op is a streaming request h answers.
func opener(h Handler, op string) (Streamer, bool) {
	s, ok := h.(Streamer)
	return s, ok && slices.Contains(streamOps, op)
}

// stream writes feed's lines to conn after its response, with no deadline,
// until the feed ends, a write fails, the client closes its end, or ctx
// ends, which closes conn. The server never waits on a client's reading
// except here, in the client's own connection.
func stream(ctx context.Context, conn net.Conn, feed Feed) {
	if err := conn.SetDeadline(time.Time{}); err != nil {
		slog.DebugContext(ctx, "control stream deadline not cleared", slog.Any("error", err))
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	// The client sends nothing after its request; its end closing ends the
	// read, and so the stream.
	wg.Go(func() {
		_, _ = io.Copy(io.Discard, conn) //nolint:errcheck // any end of the read ends the stream
		cancel()
	})
	defer func() {
		if err := conn.SetReadDeadline(time.Now()); err != nil {
			slog.DebugContext(ctx, "control stream read not ended", slog.Any("error", err))
		}
		wg.Wait()
	}()
	for {
		v, ok := feed.Next(ctx)
		if !ok {
			return
		}
		line, err := encodeLine(v)
		if err != nil {
			slog.DebugContext(ctx, "control stream line not encoded", slog.Any("error", err))
			continue
		}
		if _, err := conn.Write(line); err != nil {
			slog.DebugContext(ctx, "control stream ended by a failed write", slog.Any("error", err))
			return
		}
	}
}

// Stream is the client's end of a stream: the lines after the response.
type Stream struct {
	conn net.Conn
	br   *bufio.Reader
	stop func() bool
	ctx  context.Context
}

// Open sends r to the server on the Unix socket at path and returns its
// response and, when the response is a success, the stream of lines that
// follows it, which the caller closes. Reading ends when ctx ends.
func Open(ctx context.Context, path string, r Request) (Response, *Stream, error) {
	line, err := encodeLine(r)
	if err != nil {
		return Response{}, nil, fmt.Errorf("encoding %s request: %w", r.Op, err)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return Response{}, nil, fmt.Errorf("connecting to control socket %s: %w", path, err)
	}
	s := &Stream{conn: conn, br: bufio.NewReader(conn), stop: closeOnDone(ctx, conn), ctx: ctx}
	var resp Response
	if _, err = conn.Write(line); err != nil {
		err = fmt.Errorf("sending request: %w", err)
	} else {
		err = s.Next(&resp)
	}
	if err != nil || !resp.OK {
		if cerr := s.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err != nil {
			return Response{}, nil, fmt.Errorf("calling %s on control socket %s: %w", r.Op, path, err)
		}
		return resp, nil, nil
	}
	return resp, s, nil
}

// Next reads the next line into v. It returns io.EOF when the server ended
// the stream, and the context's error, joined, once the context ended.
func (s *Stream) Next(v any) error {
	line, err := readStreamLine(s.br)
	if err != nil {
		if s.ctx.Err() != nil {
			return errors.Join(s.ctx.Err(), err)
		}
		return err
	}
	if err := json.Unmarshal(line, v); err != nil {
		return fmt.Errorf("decoding stream line: %w", err)
	}
	return nil
}

// Close ends the stream.
func (s *Stream) Close() error {
	s.stop()
	if err := s.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

// readStreamLine reads one newline-terminated line of at most
// MaxMessageSize bytes from br, which reads on past it.
func readStreamLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		switch {
		case len(line) > MaxMessageSize+1:
			return nil, ErrTooLarge
		case err == nil:
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return nil, fmt.Errorf("line ended without a newline: %w", io.ErrUnexpectedEOF)
		}
		return nil, err
	}
}
