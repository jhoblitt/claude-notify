package control

import (
	"context"
	"net"
)

// Accept serves connections on ln with h until it is closed or fails.
func Accept(ctx context.Context, ln net.Listener, h Handler) error {
	return accept(ctx, ln, h)
}
