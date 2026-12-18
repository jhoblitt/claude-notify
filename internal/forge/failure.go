package forge

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"

	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

var (
	// ErrNoToken is matched by the error of a token source that found no
	// token, whichever provider's or setting's source it is.
	ErrNoToken = errors.New("no token")
	// ErrRefused is matched by the error of a request a provider's client
	// would not send, because it could write or leaves the provider's API.
	ErrRefused = errors.New("request refused")
	// ErrCAFile is matched by the error of a host's ca-file that cannot be
	// read or holds no certificate.
	ErrCAFile = errors.New("ca-file not usable")
)

// Mark returns an error whose text is err's that matches sentinel as well as
// everything err matches, so a provider's own error can be told by a shared
// sentinel without its text changing.
func Mark(err, sentinel error) error { return &marked{err: err, sentinel: sentinel} }

type marked struct{ err, sentinel error }

func (e *marked) Error() string   { return e.err.Error() }
func (e *marked) Unwrap() []error { return []error{e.err, e.sentinel} }

// Reason is a word from a closed set that names why a read, a token lookup
// or a request failed, for a log line or a person, in place of the error's
// text, which a forge or a token source could have shaped.
type Reason string

// The reasons Classify gives, in the order it tries them.
const (
	// ReasonPanicked: a call into the provider panicked.
	ReasonPanicked Reason = "panicked"
	// ReasonRefused: the provider's client would not send the request.
	ReasonRefused Reason = "refused"
	// ReasonUnsupportedHost: no provider can make a client for the host.
	ReasonUnsupportedHost Reason = "unsupported_host"
	// ReasonCAFile: the host's ca-file cannot be read or holds no
	// certificate.
	ReasonCAFile Reason = "ca_file"
	// ReasonNoToken: the token source found no token.
	ReasonNoToken Reason = "no_token"
	// ReasonHeldBack: the host answered 429 and its hold has not passed.
	ReasonHeldBack Reason = "held_back"
	// ReasonNoSlot: the host's pace had no request slot before the deadline.
	ReasonNoSlot Reason = "no_slot"
	// ReasonDeferred: the provider put the read off.
	ReasonDeferred Reason = "deferred"
	// ReasonTimeout: the request or the read ran out of time.
	ReasonTimeout Reason = "timeout"
	// ReasonCanceled: the read was canceled, as when the daemon stops.
	ReasonCanceled Reason = "canceled"
	// ReasonNotFound: the host does not show the thread or the resource.
	ReasonNotFound Reason = "not_found"
	// ReasonGraphQL: a GraphQL answer reported an error; Failure.Type names
	// its type when the provider reads one.
	ReasonGraphQL Reason = "graphql"
	// ReasonStatus: the host answered with a status the client did not want,
	// which Failure.Status holds.
	ReasonStatus Reason = "status"
	// ReasonMalformed: the answer could not be understood.
	ReasonMalformed Reason = "malformed"
	// ReasonTransport: the request got no answer: a connection, a name, TLS
	// or a redirect failed.
	ReasonTransport Reason = "transport"
	// ReasonBatchFailed: the batch the thread was read in failed as a whole,
	// for a reason none of the others names.
	ReasonBatchFailed Reason = "batch_failed"
	// ReasonOther: an error of no kind above.
	ReasonOther Reason = "other"
)

// Reasons returns every reason Classify can give, in the order it tries
// them.
func Reasons() []Reason {
	return []Reason{
		ReasonPanicked, ReasonRefused, ReasonUnsupportedHost, ReasonCAFile, ReasonNoToken, ReasonHeldBack,
		ReasonNoSlot, ReasonDeferred, ReasonTimeout, ReasonCanceled, ReasonNotFound, ReasonGraphQL, ReasonStatus,
		ReasonMalformed, ReasonTransport, ReasonBatchFailed, ReasonOther,
	}
}

// UnclassifiedType is a Failure's Type when the type an error gave is not a
// word of capitals and underscores.
const UnclassifiedType = "unclassified"

// maxType bounds the GraphQL type a Failure keeps.
const maxType = 64

// Failure is what may be told of an error: its reason, and for a status the
// code, for a GraphQL error the type. Nothing in it is the error's text.
type Failure struct {
	Reason Reason
	Status int    // the HTTP status, when Reason is ReasonStatus
	Type   string // the GraphQL error type, when Reason is ReasonGraphQL and the provider reads one
}

// Classify names err's failure by errors.Is and errors.As alone, trying the
// reasons in the order of their constants and taking the first that matches,
// so an error that joins several takes the first any of them has. A status
// is found on an error with an HTTPStatus() int method, a GraphQL type on
// one with a GraphQLType() string method, which returns a word of its
// provider's closed set or "" when the provider reads none; a provider's
// error that is either implements it. A nil error has no reason.
func Classify(err error) Failure {
	var (
		status interface{ HTTPStatus() int }
		query  interface{ GraphQLType() string }
	)
	switch {
	case err == nil:
		return Failure{}
	case errors.Is(err, ErrPanicked):
		return Failure{Reason: ReasonPanicked}
	case errors.Is(err, ErrRefused):
		return Failure{Reason: ReasonRefused}
	case errors.Is(err, ErrUnsupportedHost):
		return Failure{Reason: ReasonUnsupportedHost}
	case errors.Is(err, ErrCAFile):
		return Failure{Reason: ReasonCAFile}
	case errors.Is(err, ErrNoToken):
		return Failure{Reason: ReasonNoToken}
	case errors.Is(err, pace.ErrHeldBack):
		return Failure{Reason: ReasonHeldBack}
	case errors.Is(err, pace.ErrNoSlot):
		return Failure{Reason: ReasonNoSlot}
	case errors.Is(err, ErrDeferred):
		return Failure{Reason: ReasonDeferred}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), request(err, true):
		return Failure{Reason: ReasonTimeout}
	case errors.Is(err, context.Canceled):
		return Failure{Reason: ReasonCanceled}
	case errors.Is(err, ErrNotFound):
		return Failure{Reason: ReasonNotFound}
	case errors.As(err, &query):
		return Failure{Reason: ReasonGraphQL, Type: graphQLType(query.GraphQLType())}
	case errors.As(err, &status):
		return Failure{Reason: ReasonStatus, Status: status.HTTPStatus()}
	case errors.Is(err, ErrMalformed):
		return Failure{Reason: ReasonMalformed}
	case request(err, false):
		return Failure{Reason: ReasonTransport}
	case errors.Is(err, ErrBatchFailed):
		return Failure{Reason: ReasonBatchFailed}
	}
	return Failure{Reason: ReasonOther}
}

// request reports whether err holds the failure of a request, an HTTP
// client's *url.Error or a connection's *net.OpError, that timed out when
// timedOut is set. Not any net.Error: syscall.Errno is one, so a file the
// program failed to read would count.
func request(err error, timedOut bool) bool {
	var (
		ue *url.Error
		oe *net.OpError
	)
	switch {
	case errors.As(err, &ue):
		return !timedOut || ue.Timeout()
	case errors.As(err, &oe):
		return !timedOut || oe.Timeout()
	}
	return false
}

// graphQLType keeps t when it is a word of capitals and underscores, as every
// GraphQL type a provider names is; any other is UnclassifiedType.
func graphQLType(t string) string {
	if len(t) > maxType {
		return UnclassifiedType
	}
	for _, r := range t {
		if (r < 'A' || r > 'Z') && r != '_' {
			return UnclassifiedType
		}
	}
	return t
}

// Attr returns f for a log line, as attributes of the line itself: reason,
// and status whenever the reason is ReasonStatus, whatever its value, or
// type when f has one.
func (f Failure) Attr() slog.Attr {
	attrs := []slog.Attr{slog.String("reason", string(f.Reason))}
	if f.Reason == ReasonStatus {
		attrs = append(attrs, slog.Int("status", f.Status))
	}
	if f.Type != "" {
		attrs = append(attrs, slog.String("type", f.Type))
	}
	return slog.Attr{Value: slog.GroupValue(attrs...)}
}

// String names f for a person: its reason, followed by its status, always
// for ReasonStatus, or its type when it has one, such as "status 401" or
// "graphql FORBIDDEN".
func (f Failure) String() string {
	switch {
	case f.Reason == ReasonStatus:
		return string(f.Reason) + " " + strconv.Itoa(f.Status)
	case f.Type != "":
		return string(f.Reason) + " " + f.Type
	}
	return string(f.Reason)
}
