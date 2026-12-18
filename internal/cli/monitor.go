package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/monitor"
)

// monitorRetry is how long monitor waits between attempts to reach a
// daemon that went away.
const monitorRetry = 3 * time.Second

// defaultReplay is how many recent lines monitor prints on attaching.
const defaultReplay = 50

var (
	// errOlderDaemon reports a daemon that does not know the monitor request.
	errOlderDaemon = errors.New("the running daemon is older than this command and cannot be monitored; " +
		"restart it with `claude-notify daemon`")
	// errNegativeReplay reports a --replay below zero.
	errNegativeReplay = errors.New("--replay must be 0 or more")
	// errTooManyMonitors reports a monitor refused while the most are attached.
	errTooManyMonitors = fmt.Errorf("%w: the daemon already has %d monitors attached; close one and try again (%s)",
		errRefused, monitor.MaxMonitors, daemon.OutcomeTooManyMonitors)
	// errStreamEnded reports a stream the daemon closed.
	errStreamEnded = errors.New("the daemon closed the stream")
)

func newMonitorCmd(v *viper.Viper, e edges) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "monitor",
		Short: "Follow what the daemon generates, decides, queues and delivers, for every session, until interrupted",
		Long: "Follow what the daemon generates, decides, queues and delivers, for every session, one line per event, " +
			"until interrupted. It first prints the most recent events the daemon keeps in memory (--replay, at most " +
			strconv.Itoa(monitor.Keep) + "), and when the daemon goes away it says so and attaches again once it is back. " +
			"--session limits the lines to the session with that id, or the one whose id begins with it. " +
			"At most " + strconv.Itoa(monitor.MaxMonitors) + " monitors attach at once.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Flags alone, not viper, as for status.
			only, err := cmd.Flags().GetString("session")
			if err != nil {
				return fmt.Errorf("reading --session: %w", err)
			}
			replay, err := cmd.Flags().GetInt("replay")
			if err != nil {
				return fmt.Errorf("reading --replay: %w", err)
			}
			if replay < 0 {
				return errNegativeReplay
			}
			path, err := socketPath(v)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			terminal := e.terminal
			if terminal == nil {
				terminal = isTerminal
			}
			p := linePrinter{w: w, color: terminal(w) && os.Getenv("NO_COLOR") == ""}
			return follow(cmd.Context(), path, daemon.MonitorBody{Session: only, Replay: replay}, p, cmp.Or(e.monitorRetry, monitorRetry))
		},
	}
	cmd.Flags().String("session", "", "show only the session with this id, or the one whose id begins with it")
	cmd.Flags().Int("replay", defaultReplay, "how many recent events to print on attaching, 0 for none")
	return cmd
}

// follow attaches to the daemon at path and prints each line it sends until
// ctx ends, which is no failure. A daemon that cannot be reached, or goes
// away, is said so once and tried again every retry; on attaching again
// that is said, and the replay follows as on the first attach. A refusal,
// or a daemon that predates the request, ends it with an error, but for a
// --session a daemon attached to before does not know: one restarted knows
// a session only once it is bound, runs a hook or has its registration from
// before the restart confirmed, so that is said once and tried again every
// retry.
func follow(ctx context.Context, path string, body daemon.MonitorBody, p linePrinter, retry time.Duration) error {
	away, attached, unknown := false, false, false
	for {
		err := attach(ctx, path, body, p, func() {
			switch {
			case away && attached:
				p.note("attached to the daemon again")
			case away:
				p.note("attached to the daemon")
			}
			away, attached, unknown = false, true, false
		})
		if ctx.Err() != nil {
			return nil //nolint:nilerr // an interrupt ends monitor, and is no failure
		}
		var refused *monitorRefused
		switch {
		case attached && errors.As(err, &refused) && refused.outcome == daemon.OutcomeNoMatch:
			if !unknown {
				p.note("the daemon does not know session " + reduced(body.Session) + " yet; trying again every " +
					retry.String())
			}
			away, unknown = true, true
		case errors.Is(err, errOlderDaemon) || errors.Is(err, errRefused):
			return err
		case !away:
			gone := "the daemon cannot be reached"
			if attached {
				gone = "the daemon went away"
			}
			p.note(gone + "; trying again every " + retry.String())
			away = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retry):
		}
	}
}

// attach makes one monitor request and prints its lines, calling attached
// once the daemon has accepted it, until the stream ends.
func attach(ctx context.Context, path string, body daemon.MonitorBody, p linePrinter, attached func()) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encoding monitor request: %w", err)
	}
	resp, st, err := control.Open(ctx, path, control.Request{Op: control.OpMonitor, Body: raw})
	if err != nil {
		return err
	}
	if st == nil {
		return &monitorRefused{outcome: resp.Outcome, err: monitorRefusal(resp, body.Session)}
	}
	defer func() { _ = st.Close() }() //nolint:errcheck // the stream is done with either way
	attached()
	for {
		var fr daemon.MonitorFrame
		if err := st.Next(&fr); err != nil {
			if errors.Is(err, io.EOF) {
				return errStreamEnded
			}
			return err
		}
		p.frame(fr)
	}
}

// monitorRefused is a monitor request the daemon refused with outcome.
type monitorRefused struct {
	outcome string
	err     error
}

func (e *monitorRefused) Error() string { return e.err.Error() }
func (e *monitorRefused) Unwrap() error { return e.err }

// monitorRefusal is the error for a monitor request the daemon refused.
func monitorRefusal(resp control.Response, session string) error {
	switch resp.Outcome {
	case control.OutcomeUnknownOp:
		return errOlderDaemon
	case daemon.OutcomeTooManyMonitors:
		return errTooManyMonitors
	case daemon.OutcomeNoMatch:
		return fmt.Errorf("%w: no session's id is or begins with %s (%s)", errRefused, reduced(session), daemon.OutcomeNoMatch)
	case daemon.OutcomeAmbiguous:
		return fmt.Errorf("%w: more than one session's id begins with %s; give more of the id (%s)",
			errRefused, reduced(session), daemon.OutcomeAmbiguous)
	}
	return fmt.Errorf("%w: %s", errRefused, describeOutcome(resp.Outcome, ""))
}

// The widths the kind and the subject are padded to.
const (
	kindWidth    = 8
	subjectWidth = 22
)

// lineKinds are the kinds a line may show, each with its color.
var lineKinds = map[string]string{
	daemon.LineSweep:   "36",
	daemon.LineFact:    "1",
	daemon.LineQueued:  "32",
	daemon.LineHeld:    "33",
	daemon.LineDropped: "35",
	daemon.LineWaiting: "33",
	daemon.LineSent:    "32",
	daemon.LineDone:    "32",
	daemon.LineBound:   "34",
	daemon.LineCap:     "33",
	daemon.LineHost:    "31",
	daemon.LineMonitor: "2",
}

// linePrinter writes a monitor's lines: the time of day, the kind, the
// subject and the text, colored when color is set.
type linePrinter struct {
	w     io.Writer
	color bool
}

// frame writes what the daemon composed, every part of it shown again only
// as a known kind or a reduced name, and the text with only its printable
// characters.
func (p linePrinter) frame(fr daemon.MonitorFrame) {
	kind := fr.Kind
	if _, ok := lineKinds[kind]; !ok {
		kind = reduced(kind)
	}
	p.line(fr.At, kind, subjectName(fr.Subject), printable(fr.Text))
}

// note writes a line of the monitor's own, at the time it is written.
func (p linePrinter) note(text string) {
	p.line(time.Now(), daemon.LineMonitor, "", text)
}

func (p linePrinter) line(at time.Time, kind, subject, text string) {
	var b strings.Builder
	clock := at.Local().Format(time.TimeOnly)
	padded := fmt.Sprintf("%-*s", kindWidth, kind)
	if code, ok := lineKinds[kind]; ok && p.color {
		clock = "\x1b[2m" + clock + "\x1b[0m"
		padded = "\x1b[" + code + "m" + kind + "\x1b[0m" + padded[len(kind):]
	}
	b.WriteString(clock + " " + padded + " ")
	if subject != "" {
		fmt.Fprintf(&b, "%-*s ", subjectWidth, subject)
	}
	b.WriteString(text)
	fmt.Fprintln(p.w, b.String())
}

// subjectName shows a thread, session or host name with every character
// outside [A-Za-z0-9._/-] and the sigils '#', '!' and '?' as '-', capped.
func subjectName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._/-#!?", r)) {
			return r
		}
		return '-'
	}, s)
	return s[:min(len(s), maxName)]
}

// printable is text with every character that is not printable as '-'.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '-'
	}, text)
}

// isTerminal reports whether w is a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
