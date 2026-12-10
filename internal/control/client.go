package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
)

// Call sends r to the server on the Unix socket at path and returns its
// response. It gives up when ctx ends. A request over MaxMessageSize is
// refused with ErrTooLarge before anything is sent.
func Call(ctx context.Context, path string, r Request) (Response, error) {
	line, err := encodeLine(r)
	if err != nil {
		return Response{}, fmt.Errorf("encoding %s request: %w", r.Op, err)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return Response{}, fmt.Errorf("connecting to control socket %s: %w", path, err)
	}
	stop := closeOnDone(ctx, conn)
	resp, err := roundTrip(conn, line)
	stop()
	if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
		err = errors.Join(err, cerr)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
		return Response{}, fmt.Errorf("calling %s on control socket %s: %w", r.Op, path, err)
	}
	return resp, nil
}

func roundTrip(conn net.Conn, line []byte) (Response, error) {
	if _, err := conn.Write(line); err != nil {
		return Response{}, fmt.Errorf("sending request: %w", err)
	}
	reply, err := readLine(conn)
	if err != nil {
		return Response{}, fmt.Errorf("reading response: %w", err)
	}
	var resp Response
	if err = json.Unmarshal(reply, &resp); err != nil {
		return Response{}, fmt.Errorf("decoding response: %w", err)
	}
	return resp, nil
}
