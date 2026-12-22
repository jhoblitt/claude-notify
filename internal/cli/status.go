package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

var (
	// errNoSelect reports a --session the daemon did not apply.
	errNoSelect = errors.New("the daemon did not limit status to one session: it predates status --session; restart it")
	// errEmptySession reports a --session given with no value, as an unset
	// variable expands to, which must not widen the answer to every session.
	errEmptySession = errors.New("--session must not be empty: name a session, or leave --session out for every session")
)

func newStatusCmd(v *viper.Viper, e edges) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show bindings by session, the last sweep, the GitHub budget, each GitLab host's pace and delivery state",
		Long: "Show bindings by session, the last sweep, the GitHub budget, each GitLab host's pace and delivery state. " +
			"--pending adds, under each session with facts waiting or in flight, a preview of the digest its " +
			"waiting facts would make now, as its next prompt hook would compose it, and of the facts each " +
			"digest in flight carries; it changes nothing and delivers nothing. " +
			"--session limits the answer to the session with that id, or the one whose id begins with it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Flags alone, not viper: no environment variable may change what
			// a plain status shows.
			pending, err := cmd.Flags().GetBool("pending")
			if err != nil {
				return fmt.Errorf("reading --pending: %w", err)
			}
			only, err := cmd.Flags().GetString("session")
			if err != nil {
				return fmt.Errorf("reading --session: %w", err)
			}
			if only == "" && cmd.Flags().Changed("session") {
				return errEmptySession
			}
			reg, hosts, _, err := e.configuredHosts(v)
			if err != nil {
				return err
			}
			req := daemon.StatusBody{Pending: pending, Session: only}
			st, err := fetchStatus(cmd.Context(), v, req)
			if err != nil {
				return err
			}
			if req.Session != "" && st.Session == "" {
				return errNoSelect
			}
			printStatus(cmd.OutOrStdout(), st, req.Pending, reg, hosts)
			return nil
		},
	}
	cmd.Flags().Bool("pending", false, "also preview what waits for each session and what is in flight")
	cmd.Flags().String("session", "", "show only the session with this id, or the one whose id begins with it")
	return cmd
}

// fetchStatus asks the daemon for its status; a request asking for nothing
// more carries no body, as before either flag existed.
func fetchStatus(ctx context.Context, v *viper.Viper, req daemon.StatusBody) (daemon.StatusResult, error) {
	r := control.Request{Op: control.OpStatus}
	if req != (daemon.StatusBody{}) {
		body, err := json.Marshal(req)
		if err != nil {
			return daemon.StatusResult{}, fmt.Errorf("encoding status request: %w", err)
		}
		r.Body = body
	}
	resp, err := call(ctx, v, r)
	if err != nil {
		return daemon.StatusResult{}, err
	}
	switch {
	case resp.OK:
	case resp.Outcome == daemon.OutcomeNoMatch:
		return daemon.StatusResult{}, fmt.Errorf("%w: no session's id is or begins with %s (%s)",
			errRefused, reduced(req.Session), daemon.OutcomeNoMatch)
	case resp.Outcome == daemon.OutcomeAmbiguous:
		return daemon.StatusResult{}, fmt.Errorf("%w: more than one session's id begins with %s; give more of the id (%s)",
			errRefused, reduced(req.Session), daemon.OutcomeAmbiguous)
	default:
		return daemon.StatusResult{}, fmt.Errorf("%w: %s", errRefused, describeOutcome(resp.Outcome, ""))
	}
	var st daemon.StatusResult
	if err := json.Unmarshal(resp.Body, &st); err != nil {
		return daemon.StatusResult{}, fmt.Errorf("decoding status: %w", err)
	}
	return st, nil
}

// printStatus writes st for a person, with each session's preview when
// pending asked for them. Every string in it is printed reduced, whatever
// the daemon already did to it, and a session's name is quoted as well. The
// one exception is a preview's text, which is digest text printed with only
// its printable characters. A binding's words are its host's declaration's,
// as reg and hosts give it. The budget and wake lines are the legacy host's,
// left out when the daemon does not read it.
func printStatus(w io.Writer, st daemon.StatusResult, pending bool, reg *forge.Registry, hosts []forge.Host) {
	sw := st.Sweep
	legacy := readsLegacy(st.Hosts)
	fmt.Fprintf(w, "last sweep: %s (%s)\n", when(sw.At), reduced(sw.Outcome))
	switch {
	case !legacy:
	case sw.BudgetResetAt.IsZero():
		fmt.Fprintln(w, "github budget: not read yet")
	default:
		fmt.Fprintf(w, "github budget: %d remaining, resets %s\n", sw.BudgetRemaining, when(sw.BudgetResetAt))
	}
	printHosts(w, st.Hosts)
	if legacy {
		printWake(w, st.WakeAssociations)
	}
	if st.Recovery.BindingsRestored {
		fmt.Fprintln(w, "at start: bindings were restored from their backup")
	}
	if st.Recovery.StateReset {
		fmt.Fprintln(w, "at start: observed state and pending facts were lost; bindings were baselined")
	}
	printLive(w, st.Live)
	if pending && !st.Pending {
		fmt.Fprintln(w, "pending: not reported by the daemon, which predates status --pending; restart it to see what waits")
	}
	if len(st.Sessions) == 0 {
		fmt.Fprintln(w, "no sessions with bindings or facts")
	}
	for i := range st.Sessions {
		printSession(w, &st.Sessions[i], reg, hosts)
		if pending {
			printPreview(w, &st.Sessions[i], st.Session != "")
		}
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
	switch u := st.OrphanedUnnamed; u.Sessions {
	case 0:
	case 1:
		fmt.Fprintf(w, "orphaned: 1 session whose id is not a session id holds %d facts and no binding\n", u.Facts)
	default:
		fmt.Fprintf(w, "orphaned: %d sessions whose ids are not session ids hold %d facts and no binding\n",
			u.Sessions, u.Facts)
	}
}

// readsLegacy reports whether the daemon whose hosts these are reads the
// legacy host. A daemon that predates hosts sends none, and read only the
// legacy host.
func readsLegacy(hosts []daemon.HostStatus) bool {
	return hosts == nil || slices.ContainsFunc(hosts, func(h daemon.HostStatus) bool { return isLegacy(h.Host) })
}

// printHosts writes a line for each host, except for a daemon whose one
// host is the legacy host and available, whose failures the last sweep line
// already shows. A paced host's line gives its pace in place of a budget,
// and its hold while it lasts.
func printHosts(w io.Writer, hosts []daemon.HostStatus) {
	if len(hosts) == 1 && hosts[0].Available && isLegacy(hosts[0].Host) {
		return
	}
	for i := range hosts {
		h := &hosts[i]
		if !h.Available {
			fmt.Fprintf(w, "host %s: unavailable since %s; its threads are not read\n", reduced(h.Host), when(h.Since))
			continue
		}
		fmt.Fprintf(w, "host %s: reads as %s", reduced(h.Host), reduced(h.Account))
		if h.Outcome != daemon.SweepOK && h.Outcome != daemon.SweepNone {
			fmt.Fprintf(w, "; last read %s", reduced(h.Outcome))
		}
		switch {
		case h.Pace > 0:
			fmt.Fprintf(w, "; pace %d requests a minute", h.Pace)
			if !h.HeldUntil.IsZero() {
				fmt.Fprintf(w, "; held back until %s", when(h.HeldUntil))
			}
		case h.BudgetResetAt.IsZero():
			fmt.Fprint(w, "; budget not read yet")
		default:
			fmt.Fprintf(w, "; budget %d remaining, resets %s", h.BudgetRemaining, when(h.BudgetResetAt))
		}
		switch {
		case h.Skipped == 1:
			fmt.Fprint(w, "; due reads of 1 thread skipped")
		case h.Skipped > 1:
			fmt.Fprintf(w, "; due reads of %d threads skipped", h.Skipped)
		}
		fmt.Fprintln(w)
	}
}

// printWake writes the legacy host's wake list, and in words what ANY and
// BOT in it let wake a session. A daemon that predates the list sends none,
// which is not an empty list.
func printWake(w io.Writer, list []string) {
	const head = "wake (" + legacyHost + "): "
	if list == nil {
		fmt.Fprintln(w, head+"not reported by the daemon")
		return
	}
	if len(list) == 0 {
		fmt.Fprintln(w, head+"none; only its wake-logins can wake a session")
		return
	}
	names := make([]string, len(list))
	for i, a := range list {
		names[i] = reduced(a)
	}
	fmt.Fprint(w, head+strings.Join(names, ", "))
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

func printSession(w io.Writer, s *daemon.SessionStatus, reg *forge.Registry, hosts []forge.Host) {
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
		// A daemon of an earlier release sends its own word for the role.
		if b.Role == daemon.RoleEarlierSubscriber {
			b.Role = daemon.RoleSubscriber
		}
		// A daemon names no host for a binding on the legacy host, and one
		// that predates hosts names none for any.
		decl := declarationOf(reg, hosts, cmp.Or(b.Host, legacyHost))
		thread, sigil := threadName(b.Thread, sigils(&decl))
		var flags []string
		derived := ""
		if decl.Derived != nil && b.BackportOf > 0 && b.BackportOf <= math.MaxInt32 {
			derived = decl.Derived.Status + " " + sigil + strconv.Itoa(b.BackportOf)
		}
		for _, f := range []struct {
			on   bool
			name string
		}{
			{derived != "", derived},
			{b.Own && derived == "", "own"},
			{b.Committed && !b.Own && derived == "", "committed to"},
			{b.Explicit, "explicit"},
			{b.Role == daemon.RoleSubscriber && !b.Explicit, daemon.InferredMark(b.Origin)},
			{b.Muted, "muted"},
		} {
			if f.on {
				flags = append(flags, f.name)
			}
		}
		fmt.Fprintf(w, "  %s %s", reduced(b.Role), thread)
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

// printPreview writes s's preview under fixed headings that call it one,
// and how many waiting facts it does not show; or says it was left out and,
// unless the answer was for this one session, how to get it.
func printPreview(w io.Writer, s *daemon.SessionStatus, one bool) {
	switch {
	case s.PreviewLeftOut && one:
		fmt.Fprintln(w, "  preview too large to show in the answer")
		return
	case s.PreviewLeftOut:
		fmt.Fprintf(w, "  preview left out to fit the answer; see it with claude-notify status --pending --session %s\n",
			reduced(s.Session))
		return
	}
	p := s.Preview
	if p == nil {
		return
	}
	switch {
	case p.Waiting != "":
		fmt.Fprintln(w, "  waiting (preview of the next digest):")
		printText(w, p.Waiting)
		if p.Omitted > 0 {
			fmt.Fprintf(w, "  waiting facts not in this preview, behind a digest in flight or for a later digest: %d\n",
				p.Omitted)
		}
	case s.Delivery.Waiting > 0 || p.Omitted > 0:
		fmt.Fprintln(w, "  waiting (preview of the next digest): none of the waiting facts would go into a digest now")
	}
	for _, f := range p.InFlight {
		fmt.Fprintf(w, "  in flight via %s since %s (preview):\n", reduced(f.Via), when(f.Since))
		printText(w, f.Text)
	}
}

// printText writes text indented under its heading, a blank line left
// blank, with every character that is not printable shown as '-'.
func printText(w io.Writer, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			fmt.Fprintln(w)
			continue
		}
		fmt.Fprintf(w, "    %s\n", strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return '-'
		}, line))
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

// sigils are the sigils of decl's spaces, or '#' when it declares none, as
// for a thread on a host the daemon does not read.
func sigils(decl *forge.Declaration) string {
	var b strings.Builder
	for _, sp := range decl.Spaces {
		b.WriteString(sp.Sigil)
	}
	return cmp.Or(b.String(), "#")
}

// threadName reduces a thread name of the form HOST/PATH<sigil>N, keeping
// the first of sigils in it, and returns that sigil; or '#' when there is
// none.
func threadName(s, sigils string) (name, sigil string) {
	i := strings.IndexAny(s, sigils)
	if i < 0 {
		return reduced(s), "#"
	}
	sigil = s[i : i+1]
	return reduced(s[:i]) + sigil + reduced(s[i+1:]), sigil
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}
