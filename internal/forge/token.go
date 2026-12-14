package forge

import "context"

//go:generate go tool counterfeiter -generate

// TokenSource supplies the token each request is sent with.
//
//counterfeiter:generate . TokenSource
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// CommandRunner runs a program and returns its standard output.
//
//counterfeiter:generate . CommandRunner
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}
