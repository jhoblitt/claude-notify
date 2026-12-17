package forge

import "errors"

var (
	// ErrNotFound reports a thread or repository the provider does not show.
	ErrNotFound = errors.New("not found")
	// ErrMalformed reports a response the client cannot interpret.
	ErrMalformed = errors.New("malformed response")
	// ErrBatchFailed marks the error of a thread whose batch request failed
	// as a whole, a transport or server failure that says nothing about
	// the thread itself.
	ErrBatchFailed = errors.New("batch request failed")
	// ErrDeferred reports a read the provider did not make now; asked again
	// later, it may.
	ErrDeferred = errors.New("read deferred")
	// ErrPanicked reports a call into a provider that panicked; the panic
	// was recovered, and the call failed.
	ErrPanicked = errors.New("a provider's call panicked")
)
