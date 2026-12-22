package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// callTimeout bounds a person's command on the control socket; a bind
// waits on the daemon's read of the thread's host.
const callTimeout = 15 * time.Second

// maxName caps a name the commands print.
const maxName = 200

var (
	// errBadRef reports a thread reference in none of the accepted forms;
	// badRef words it for the hosts the configuration has entries for.
	errBadRef = errors.New("not a thread reference")
	// errInSession reports a command only a person may run, run from inside
	// a Claude Code session.
	errInSession = errors.New("this command changes another session's binding; " +
		"it is for a person to run outside a Claude Code session")
	// errNoSession reports a binding command with no session to act for.
	errNoSession = errors.New("no session: run inside a Claude Code session or pass --session")
	// errNoTarget reports an assign naming no session to assign to.
	errNoTarget = errors.New("assign needs the session to move the binding to")
	// errTooLarge reports a request refused before it was sent.
	errTooLarge = errors.New("request too large for the control socket; nothing was sent")
	// errAnswerTooLarge reports an answer over the size limit, to a request
	// that was sent.
	errAnswerTooLarge = errors.New("the daemon's answer was too large to read")
	// errRefused reports a request the daemon refused.
	errRefused = errors.New("daemon refused the request")
	// errWrongHost marks a refusal of a thread as on another host; it adds
	// nothing to the refusal's text.
	errWrongHost = errors.New("the thread is on another host")
)

// parseRef reads s as a thread reference on one of hosts, as the registry's
// providers recognize one, else on one of off, the hosts the configuration
// switches off. Trying hosts first keeps a reference that reads on an
// enabled host on it; one on a switched-off host reaches the daemon, which
// refuses a binding there as on another host and still removes one. The
// error names the forms of the hosts either holds (badRef).
func parseRef(reg *forge.Registry, hosts, off []forge.Host, s string) (forge.ThreadRef, error) {
	if ref, ok := reg.Recognize(s, hosts); ok {
		return ref, nil
	}
	if ref, ok := reg.Recognize(s, off); ok {
		return ref, nil
	}
	return forge.ThreadRef{}, badRef(slices.Concat(hosts, off))
}

// The forms a reference on github.com and on a GitLab host takes.
const (
	gitHubForms = "https://github.com/OWNER/REPO/pull/N, https://github.com/OWNER/REPO/issues/N or OWNER/REPO#N, " +
		"or for a security advisory https://github.com/OWNER/REPO/security/advisories/GHSA-ID or OWNER/REPO#GHSA-ID"
	gitLabForms = "https://HOST/PATH/-/merge_requests/N or https://HOST/PATH/-/issues/N, HOST/PATH!N or HOST/PATH#N, " +
		"or PATH!N when one GitLab host is configured"
)

// gitLabIssueForms is what a refusal of ref as on another host adds when s,
// the reference as typed, is PATH#N, a short form naming no host, and ref
// is on a switched-off host while a GitLab host is on: a "#" with no host
// is never a GitLab issue, so it names the forms that are; else nothing. A
// reference that names its host was not meant for another one, and every
// form GitLab reads with a "#" names its host. A reference by identifier,
// such as OWNER/REPO#GHSA-ID, was never meant for an issue.
func gitLabIssueForms(hosts, off []forge.Host, ref forge.ThreadRef, s string) string {
	gitLab := func(h forge.Host) bool { return h.Provider == gitlab.Declaration().Name }
	offHost := slices.ContainsFunc(off, func(h forge.Host) bool { return strings.EqualFold(h.Name, ref.Host) })
	if !offHost || ref.Ident != "" || !slices.ContainsFunc(hosts, gitLab) || !hostlessIssueForm(s, ref.Host) {
		return ""
	}
	return "; for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N"
}

// hostlessIssueForm reports whether s is a short form with a "#" whose
// first segment is not host: no URL, and no HOST/PATH#N.
func hostlessIssueForm(s, host string) bool {
	if strings.Contains(s, "://") || !strings.Contains(s, "#") {
		return false
	}
	first, _, _ := strings.Cut(s, "/")
	return !strings.EqualFold(first, host)
}

// badRef is errBadRef naming the forms of github.com and of a GitLab host,
// each only when known, the hosts the configuration has entries for, holds
// one.
func badRef(known []forge.Host) error {
	gitHub := slices.ContainsFunc(known, func(h forge.Host) bool { return isLegacy(h.Name) })
	gitLab := slices.ContainsFunc(known, func(h forge.Host) bool { return h.Provider == gitlab.Declaration().Name })
	switch {
	case gitHub && gitLab:
		return fmt.Errorf("%w: use %s; for a GitLab host, %s", errBadRef, gitHubForms, gitLabForms)
	case gitHub:
		return fmt.Errorf("%w: use %s", errBadRef, gitHubForms)
	case gitLab:
		return fmt.Errorf("%w: for a GitLab host, use %s", errBadRef, gitLabForms)
	}
	return fmt.Errorf("%w on a host the configuration has an entry for", errBadRef)
}

// threadOp is one of the commands that change a session's own binding.
type threadOp struct {
	use, op, short, done string
}

var threadOps = []threadOp{
	{"subscribe", control.OpBind, "Bind a session to a thread as a subscriber, which a change can wake", "subscribed"},
	{"watch", control.OpWatch, "Bind a session to a thread as a watcher", "watching"},
	{"unsubscribe", control.OpUnbind, "Remove a session's binding to a thread", "unsubscribed"},
	{"mute", control.OpMute, "Stop a thread waking a session; its facts wait for the session's next turn", "muted"},
	{"unmute", control.OpUnmute, "Let a muted thread wake its session again", "unmuted"},
}

func newThreadCmds(v *viper.Viper, e edges) []*cobra.Command {
	cmds := make([]*cobra.Command, 0, len(threadOps)+1)
	for _, t := range threadOps {
		cmd := &cobra.Command{
			Use:   t.use + " REF...",
			Short: t.short,
			Long: t.short + ". On github.com, when the hosts block has an entry for it, REF is a pull request or " +
				"issue URL, or OWNER/REPO#N. On github.com it may also be a security advisory's URL, " +
				"OWNER/REPO#GHSA-ID, or GHSA-ID alone when a thread bound on github.com is in the advisory's " +
				"private fork. On a GitLab host that is on, it is a merge request or issue URL, " +
				"HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured; on one switched off, its URL. " +
				"The session is the calling one, $" + envSessionID + ", unless --session names another. " +
				"Each REF is handled in turn; the command fails if any of them does.",
			Args: cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				reg, hosts, off, err := e.configuredHosts(v)
				if err != nil {
					return err
				}
				if len(hosts) == 0 {
					return noHost(v)
				}
				one := func(arg string) error {
					ref, err := parseRef(reg, hosts, off, arg)
					if err != nil {
						return err
					}
					known := slices.Concat(hosts, off)
					session, err := actingSession(v.GetString("session"))
					if err != nil {
						return err
					}
					res, err := callThread(cmd.Context(), v, t.op, session, ref, "", declarationOf(reg, known, ref.Host).Title)
					if errors.Is(err, errWrongHost) {
						if hint := gitLabIssueForms(hosts, off, ref, arg); hint != "" {
							err = fmt.Errorf("%w%s", err, hint)
						}
					}
					if err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%s %s for session %s\n", t.done, boundName(reg, known, ref, arg, res),
						digest.Reduce(session, maxName))
					noteUnregistered(cmd.OutOrStdout(), res, session)
					return nil
				}
				return eachRef(cmd, args, one)
			},
		}
		cmd.Flags().String("session", "", "session to act for (default $"+envSessionID+")")
		cmds = append(cmds, cmd)
	}
	return append(cmds, newAssignCmd(v, e))
}

// newAssignCmd is the assign command. It sends OpAssign, or OpAssignFrom
// when --from names the session whose binding moves, so that a daemon of an
// earlier release refuses the request rather than moving another binding.
func newAssignCmd(v *viper.Viper, e edges) *cobra.Command {
	assign := &cobra.Command{
		Use:   "assign REF SESSION",
		Short: "Move a session's binding of a thread to SESSION",
		Long: "Move a session's binding of a thread to SESSION, keeping its role and whether it is muted. " +
			"When several sessions are bound to the thread, --from names the one whose binding moves. " +
			"Only a person runs this, outside any Claude Code session.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A guard against accidents, not a security control: any
			// process running as the user outside the sandbox can reach the
			// control socket and the state files directly.
			if os.Getenv(envSessionID) != "" {
				return errInSession
			}
			reg, hosts, off, err := e.configuredHosts(v)
			if err != nil {
				return err
			}
			if len(hosts) == 0 {
				return noHost(v)
			}
			ref, err := parseRef(reg, hosts, off, args[0])
			if err != nil {
				return err
			}
			known := slices.Concat(hosts, off)
			target := args[1]
			if target == "" {
				return errNoTarget
			}
			// Flags alone, not viper: no environment variable may choose
			// whose binding assign moves.
			from, err := cmd.Flags().GetString("from")
			if err != nil {
				return fmt.Errorf("reading --from: %w", err)
			}
			op := control.OpAssign
			if from != "" {
				op = control.OpAssignFrom
			}
			body := daemon.ThreadBody{
				Host: ref.Host, Repo: ref.Repo, Space: ref.Space, Number: ref.Number, Ident: ref.Ident, Target: target, From: from,
			}
			res, err := callBody(cmd.Context(), v, op, "", body, declarationOf(reg, known, ref.Host).Title)
			if errors.Is(err, errWrongHost) {
				if hint := gitLabIssueForms(hosts, off, ref, args[0]); hint != "" {
					err = fmt.Errorf("%w%s", err, hint)
				}
			}
			switch name := boundName(reg, known, ref, args[0], res); {
			case errors.Is(err, errNoticeFailed):
				fmt.Fprintf(cmd.OutOrStdout(), "assigned %s to session %s; the session it moved from could not be told\n",
					name, digest.Reduce(target, maxName))
			case err != nil:
				return err
			default:
				fmt.Fprintf(cmd.OutOrStdout(), "assigned %s to session %s\n", name, digest.Reduce(target, maxName))
			}
			noteUnregistered(cmd.OutOrStdout(), res, target)
			return nil
		},
	}
	assign.Flags().String("from", "", "session whose binding moves (needed when several are bound)")
	return assign
}

// boundName is ref as a binding command's success line names it: as
// refName does, and for a thread named by its identifier alone, with the
// path the daemon completed it with, or, when the answer gives none, as
// typed was, reduced.
func boundName(reg *forge.Registry, known []forge.Host, ref forge.ThreadRef, typed string, res daemon.BindResult) string {
	if ref.Repo == "" {
		if res.Repo == "" {
			return digest.Reduce(typed, maxName)
		}
		ref.Repo = res.Repo
	}
	return refName(reg, known, ref)
}

// errSomeRefsFailed reports a command given several references some of
// which failed; each failure was printed where it happened.
var errSomeRefsFailed = errors.New("references failed")

// eachRef runs one for every reference in args, in order. With one
// reference its error is the command's, as main prints it. With several, a
// failure is printed on stderr at once in main's form, after the reference
// as typed, reduced and cut to maxName as the session these commands name
// is, so the results stay in the order given; the command's error counts
// the failures.
func eachRef(cmd *cobra.Command, args []string, one func(string) error) error {
	if len(args) == 1 {
		return one(args[0])
	}
	failed := 0
	for _, arg := range args {
		if err := one(arg); err != nil {
			failed++
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s: %v\n", cmd.Root().Name(), digest.Reduce(arg, maxName), err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d %w", failed, len(args), errSomeRefsFailed)
	}
	return nil
}

// actingSession is the session a binding command acts for: the caller's,
// or the one --session names. Inside a session, naming another one is
// refused, as a guard against accidents and not a security control: any
// process running as the user outside the sandbox can reach the control
// socket and the state files directly.
func actingSession(flag string) (string, error) {
	own := os.Getenv(envSessionID)
	switch {
	case own != "" && flag != "" && flag != own:
		return "", errInSession
	case own != "":
		return own, nil
	case flag != "":
		return flag, nil
	}
	return "", errNoSession
}

var errNoticeFailed = errors.New("binding changed; the session it moved from could not be told")

// callThread sends one binding request and returns what the daemon said of
// a binding it made. A refusal is an error naming the daemon's outcome, and
// title, the forge of ref's host, where the outcome names one.
func callThread(ctx context.Context, v *viper.Viper, op, session string, ref forge.ThreadRef, target, title string,
) (daemon.BindResult, error) {
	return callBody(ctx, v, op, session, daemon.ThreadBody{
		Host: ref.Host, Repo: ref.Repo, Space: ref.Space, Number: ref.Number, Ident: ref.Ident, Target: target,
	}, title)
}

// callBody is callThread with the request's body given whole.
func callBody(ctx context.Context, v *viper.Viper, op, session string, tb daemon.ThreadBody, title string,
) (daemon.BindResult, error) {
	body, err := json.Marshal(tb)
	if err != nil {
		return daemon.BindResult{}, fmt.Errorf("encoding %s request: %w", op, err)
	}
	resp, err := call(ctx, v, control.Request{Op: op, Session: session, Body: body})
	if err != nil {
		return daemon.BindResult{}, err
	}
	if !resp.OK {
		return daemon.BindResult{}, refusal(resp, title)
	}
	var res daemon.BindResult
	if len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			// The change stands; only the note is lost.
			res = daemon.BindResult{}
		}
	}
	if resp.Outcome == daemon.OutcomeNoticeFailed {
		return res, errNoticeFailed
	}
	return res, nil
}

// refusal is the error for a refused binding request on a host of the forge
// title names: the outcome in words. A refusal of a thread as on another
// host is also errWrongHost.
func refusal(resp control.Response, title string) error {
	err := fmt.Errorf("%w: %s", errRefused, describeOutcome(resp.Outcome, title))
	if resp.Outcome == daemon.OutcomeWrongHost {
		return wrongHost{err}
	}
	return err
}

// wrongHost is a refusal as on another host: its text is the refusal's, and
// errors.Is finds errWrongHost in it beside what the refusal wraps.
type wrongHost struct{ refusal error }

func (w wrongHost) Error() string   { return w.refusal.Error() }
func (w wrongHost) Unwrap() []error { return []error{w.refusal, errWrongHost} }

// noteUnregistered prints a line when session is not registered with the
// daemon: the binding stands and takes effect once the session runs a hook
// or its kept registration is confirmed, or never, if the id is wrong.
func noteUnregistered(w io.Writer, res daemon.BindResult, session string) {
	if res.NotRegistered {
		fmt.Fprintf(w, "note: session %s is not registered with the daemon; "+
			"the binding takes effect when that session next runs a hook or its kept registration is confirmed "+
			"(see \"The daemon\" in the reference; check the id with `claude-notify status`)\n",
			digest.Reduce(session, maxName))
	}
}

// call sends r to the daemon within callTimeout.
func call(ctx context.Context, v *viper.Viper, r control.Request) (control.Response, error) {
	path, err := socketPath(v)
	if err != nil {
		return control.Response{}, err
	}
	if line, encErr := json.Marshal(r); encErr != nil || len(line) > control.MaxMessageSize {
		return control.Response{}, errTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := control.Call(ctx, path, r)
	if errors.Is(err, control.ErrTooLarge) {
		// The request fitted, so the answer did not.
		return control.Response{}, errAnswerTooLarge
	}
	if err != nil {
		return control.Response{}, fmt.Errorf("claude-notify daemon unreachable at %s; start it with "+
			"`claude-notify daemon`: %w", path, err)
	}
	return resp, nil
}

// outcomeText explains the daemon's refusals.
var outcomeText = map[string]string{
	daemon.OutcomeNoSession:    "no session was named",
	daemon.OutcomeBadBody:      "the daemon could not read the request",
	daemon.OutcomeWrongHost:    "the thread is on another host",
	daemon.OutcomeNotBound:     "the session is not bound to the thread",
	daemon.OutcomeSeveralBound: "several sessions are bound to the thread; name the one to move with --from SESSION",
	daemon.OutcomeNoBinding:    "no session is bound to the thread",
	daemon.OutcomeInvalid:      "the daemon refused the binding change as not valid; its log has the cause",
	daemon.OutcomeStoreFailed:  "the daemon could not save the change; its log has the cause",
	daemon.OutcomeNoRepository: "no thread bound on github.com is in this advisory's private fork, " +
		"so its repository is not known; name it as " + advisoryForms,
	daemon.OutcomeAmbiguousRepository: "threads bound on github.com in more than one repository are named as " +
		"this advisory's private fork, so its repository is not known; name it as " + advisoryForms,
	control.OutcomeMalformed:        "the daemon could not read the request",
	control.OutcomeTooLarge:         "the request was too large",
	control.OutcomeUnknownOp:        "the daemon does not know the request",
	control.OutcomeResponseTooLarge: "the answer was too large",
	control.OutcomeInternal:         "the daemon failed internally",
}

// advisoryForms are the forms that name an advisory with its repository,
// which a refusal to complete an advisory's id alone points to.
const advisoryForms = "https://github.com/OWNER/REPO/security/advisories/GHSA-xxxx-xxxx-xxxx or " +
	"OWNER/REPO#GHSA-xxxx-xxxx-xxxx"

// earlierRelease explains, with no outcome word, a refusal only a daemon of
// an earlier release sends: until it restarts, its rule of one subscriber a
// thread still holds.
const earlierRelease = "the daemon is still an earlier release, which allows one subscriber a thread; " +
	"restart it on this release"

// earlierOutcomes are the outcomes earlierRelease explains.
var earlierOutcomes = []string{
	daemon.OutcomeEarlierSubscribed, daemon.OutcomeEarlierNotSubscribed, daemon.OutcomeEarlierNoSubscriber,
}

// forgeOutcomeText explains the daemon's refusals that name the forge the
// thread is on, by its declaration's title.
var forgeOutcomeText = map[string]string{
	daemon.OutcomeNotFound:   "%s does not show that thread",
	daemon.OutcomeUnresolved: "the thread could not be read from %s",
}

// describeOutcome words outcome, naming title as the forge where the outcome
// names one, or "the host" when title is empty, as for a request that names
// no thread.
func describeOutcome(outcome, title string) string {
	if slices.Contains(earlierOutcomes, outcome) {
		return earlierRelease
	}
	word := digest.Reduce(outcome, maxName)
	if format, ok := forgeOutcomeText[outcome]; ok {
		return fmt.Sprintf(format, cmp.Or(title, "the host")) + " (" + word + ")"
	}
	if text, ok := outcomeText[outcome]; ok {
		return text + " (" + word + ")"
	}
	return word
}
