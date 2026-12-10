package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
)

type authLine struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

type frameLine struct {
	Type    string       `json:"type"`
	From    string       `json:"from"`
	Message frameMessage `json:"message"`
}

type frameMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// WriteFrame delivers text to the session listening on socket as one
// user-role message from the sender named from (spec C1). When token is not
// empty an auth line carrying it goes first (C4). The socket answers
// nothing (C3), so WriteFrame opens it, writes, and closes without reading;
// a nil error means the bytes were written, not that the session took them.
func WriteFrame(ctx context.Context, socket, token, from, text string) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if token != "" {
		if err := enc.Encode(authLine{Type: "auth", Token: token}); err != nil {
			return fmt.Errorf("encoding auth line: %w", err)
		}
	}
	frame := frameLine{Type: "user", From: from, Message: frameMessage{Role: "user", Content: text}}
	if err := enc.Encode(frame); err != nil {
		return fmt.Errorf("encoding frame: %w", err)
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("connecting to session socket %s: %w", socket, err)
	}
	stop := context.AfterFunc(ctx, func() {
		if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			slog.DebugContext(ctx, "closing session socket on cancel failed", slog.Any("error", cerr))
		}
	})
	err = write(ctx, conn, buf.Bytes())
	stop()
	if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
		err = errors.Join(err, cerr)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
		return fmt.Errorf("writing to session socket %s: %w", socket, err)
	}
	return nil
}

func write(ctx context.Context, conn net.Conn, b []byte) error {
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetWriteDeadline(deadline); err != nil {
			return err
		}
	}
	_, err := conn.Write(b)
	return err
}
