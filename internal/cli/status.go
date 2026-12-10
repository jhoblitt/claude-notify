package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

func newStatusCmd(v *viper.Viper) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show bindings by session, the last sweep, the GitHub budget and delivery state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := fetchStatus(cmd.Context(), v)
			if err != nil {
				return err
			}
			printStatus(cmd.OutOrStdout(), st)
			return nil
		},
	}
}

func fetchStatus(ctx context.Context, v *viper.Viper) (daemon.StatusResult, error) {
	resp, err := call(ctx, v, control.Request{Op: control.OpStatus})
	if err != nil {
		return daemon.StatusResult{}, err
	}
	if !resp.OK {
		return daemon.StatusResult{}, fmt.Errorf("%w: %s", errRefused, describeOutcome(resp.Outcome))
	}
	var st daemon.StatusResult
	if err := json.Unmarshal(resp.Body, &st); err != nil {
		return daemon.StatusResult{}, fmt.Errorf("decoding status: %w", err)
	}
	return st, nil
}

// printStatus writes st for a person. Every string in it is printed
// reduced, whatever the daemon already did to it.
func printStatus(w io.Writer, st daemon.StatusResult) {
	sw := st.Sweep
	fmt.Fprintf(w, "last sweep: %s (%s)\n", when(sw.At), reduced(sw.Outcome))
	if sw.BudgetResetAt.IsZero() {
		fmt.Fprintln(w, "github budget: not read yet")
	} else {
		fmt.Fprintf(w, "github budget: %d remaining, resets %s\n", sw.BudgetRemaining, when(sw.BudgetResetAt))
	}
	printWakeAssociations(w, st.WakeAssociations)
	if st.Recovery.BindingsRestored {
		fmt.Fprintln(w, "at start: bindings were restored from their backup")
	}
	if st.Recovery.StateReset {
		fmt.Fprintln(w, "at start: observed state and pending facts were lost; bindings were baselined")
	}
	printLive(w, st.Live)
	if len(st.Sessions) == 0 {
		fmt.Fprintln(w, "no sessions with bindings or facts")
	}
	for i := range st.Sessions {
		printSession(w, &st.Sessions[i])
	}
	if st.OtherRegistered > 0 {
		printOthers(w, st.OtherRegistered, st.OtherRegisteredIDs, st.OtherRegisteredNames)
	}
	if st.LeftOut > 0 {
		fmt.Fprintf(w, "%d sessions with less to show were left out to fit the answer\n", st.LeftOut)
	}
	for _, o := range st.Orphaned {
		fmt.Fprintf(w, "orphaned: session %s holds %d facts and no binding\n", reduced(o.Session), o.Facts)
	}
}

// printWakeAssociations writes the wake-associations list, and in words
// what ANY and BOT in it let wake a session. A daemon that predates the
// list sends none, which is not an empty list.
func printWakeAssociations(w io.Writer, list []string) {
	if list == nil {
		fmt.Fprintln(w, "wake-associations: not reported by the daemon")
		return
	}
	if len(list) == 0 {
		fmt.Fprintln(w, "wake-associations: none; only the wake-logins can wake a session")
		return
	}
	names := make([]string, len(list))
	for i, a := range list {
		names[i] = reduced(a)
	}
	fmt.Fprintf(w, "wake-associations: %s", strings.Join(names, ", "))
	anyAccount, bots := slices.Contains(list, policy.AnyAccount), slices.Contains(list, policy.AnyBot)
	switch {
	case anyAccount && bots:
		fmt.Fprint(w, "; any account that can comment on a bound thread can wake its session, and bots can too")
	case anyAccount:
		fmt.Fprint(w, "; any account that can comment on a bound thread can wake its session")
	case bots:
		fmt.Fprint(w, "; bots can wake a session too")
	}
	fmt.Fprintln(w)
}

// printOthers writes the count of registered sessions with nothing to show,
// then the ones the daemon named, each with its listed name, and how many
// more there are.
func printOthers(w io.Writer, n int, ids []string, listed map[string]string) {
	fmt.Fprintf(w, "%d other registered sessions have no bindings or facts", n)
	if len(ids) > 0 {
		names := make([]string, len(ids))
		for i, id := range ids {
			names[i] = reduced(id) + sessionName(listed[id])
		}
		fmt.Fprintf(w, ": %s", strings.Join(names, ", "))
		if rest := n - len(ids); rest > 0 {
			fmt.Fprintf(w, ", and %d more", rest)
		}
	}
	fmt.Fprintln(w)
}

// printLive writes what the daemon's own live listing showed.
func printLive(w io.Writer, l daemon.LiveStatus) {
	if !l.Read {
		fmt.Fprintln(w, "live listing: the daemon could not read it; no socket digest is written until it can "+
			"(the daemon needs claude on its PATH and your sessions' CLAUDE_CONFIG_DIR; its log has the cause)")
		return
	}
	fmt.Fprintf(w, "live listing: the daemon sees %d interactive sessions", l.Interactive)
	if len(l.Missing) > 0 {
		names := make([]string, len(l.Missing))
		for i, id := range l.Missing {
			names[i] = reduced(id)
		}
		fmt.Fprintf(w, "; not in it, so no socket digest reaches them: %s", strings.Join(names, ", "))
	}
	fmt.Fprintln(w)
}

func printSession(w io.Writer, s *daemon.SessionStatus) {
	fmt.Fprintf(w, "session %s%s", reduced(s.Session), sessionName(s.Name))
	switch {
	case s.Registered:
		fmt.Fprintf(w, " registered pid %d", s.PID)
	case len(s.Bindings) > 0:
		fmt.Fprint(w, " not registered (bindings can be moved with assign)")
	default:
		fmt.Fprint(w, " not registered")
	}
	if s.Mode != "" {
		fmt.Fprintf(w, " mode %s", reduced(s.Mode))
	}
	fmt.Fprintln(w)
	for _, b := range s.Bindings {
		var flags []string
		for _, f := range []struct {
			on   bool
			name string
		}{
			{b.Own, "own"},
			{b.Explicit, "explicit"},
			{b.Role == daemon.RoleOwner && !b.Explicit, "inferred"},
			{b.Muted, "muted"},
		} {
			if f.on {
				flags = append(flags, f.name)
			}
		}
		fmt.Fprintf(w, "  %s %s", reduced(b.Role), threadName(b.Thread))
		if len(flags) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(flags, ", "))
		}
		fmt.Fprintln(w)
	}
	d := s.Delivery
	fmt.Fprintf(w, "  delivery: %d waiting (%d wake), %d in flight", d.Waiting, d.WaitingWake, d.InFlight)
	if d.Faults > 0 {
		fmt.Fprintf(w, ", %d undelivered", d.Faults)
		if !d.RetryAt.IsZero() {
			fmt.Fprintf(w, ", retry %s", when(d.RetryAt))
		}
	}
	fmt.Fprintln(w)
	if d.Faults >= 2 {
		fmt.Fprintln(w, "  no socket digest until this session runs a hook")
	}
	switch {
	case d.IncompleteTurns >= 2:
		fmt.Fprintln(w, "  no socket digest until this session completes a turn")
	case d.IncompleteTurns == 1 && !d.TurnRetryAt.IsZero():
		fmt.Fprintf(w, "  a turn ended without a stop; next attempt after %s\n", when(d.TurnRetryAt))
	}
	for _, dg := range d.Digests {
		fmt.Fprintf(w, "  digest %s via %s: %d facts since %s\n", reduced(dg.State), reduced(dg.Via), dg.Facts, when(dg.Since))
	}
}

// reduced is name reduced for printing.
func reduced(name string) string { return digest.Reduce(name, maxName) }

// maxSessionName caps a session's listed name.
const maxSessionName = 64

// sessionName is a session's listed name as it follows the id: a space and
// the name, reduced and capped again, between quotes; nothing for a name
// that reduces to nothing.
func sessionName(name string) string {
	if name = digest.ReduceOrEmpty(name, maxSessionName); name == "" {
		return ""
	}
	return ` "` + name + `"`
}

// threadName reduces a thread name of the form HOST/OWNER/REPO#N, keeping
// the number's '#'.
func threadName(s string) string {
	name, n, ok := strings.Cut(s, "#")
	if !ok {
		return reduced(s)
	}
	return reduced(name) + "#" + reduced(n)
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}
