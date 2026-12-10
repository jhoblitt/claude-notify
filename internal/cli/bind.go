package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// defaultHost is the only host a reference names.
const defaultHost = "github.com"

// callTimeout bounds a person's command on the control socket; a bind
// waits on the daemon's GitHub read.
const callTimeout = 15 * time.Second

// maxName caps a name the commands print.
const maxName = 200

var (
	// errBadRef reports a thread reference in none of the accepted forms.
	errBadRef = errors.New("not a thread reference: use https://github.com/OWNER/REPO/pull/N, " +
		"https://github.com/OWNER/REPO/issues/N or OWNER/REPO#N")
	// errInSession reports a command only a person may run, run from inside
	// a Claude Code session.
	errInSession = errors.New("this command changes another session's binding; " +
		"it is for a person to run outside a Claude Code session")
	// errNoSession reports a binding command with no session to act for.
	errNoSession = errors.New("no session: run inside a Claude Code session or pass --session")
	// errNoTarget reports an assign naming no session to assign to.
	errNoTarget = errors.New("assign needs the session to make the owner")
	// errTooLarge reports a request refused before it was sent.
	errTooLarge = errors.New("request too large for the control socket; nothing was sent")
	// errAnswerTooLarge reports an answer over the size limit, to a request
	// that was sent.
	errAnswerTooLarge = errors.New("the daemon's answer was too large to read")
	// errRefused reports a request the daemon refused.
	errRefused = errors.New("daemon refused the request")
)

// maxRef caps a reference's length before it is parsed.
const maxRef = 512

var (
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	numberPattern = regexp.MustCompile(`^[1-9]\d{0,9}$`)
)

// validOwner reports whether owner can be a GitHub user or organization.
func validOwner(owner string) bool {
	return forge.ValidLogin(owner) && !strings.HasSuffix(owner, "[bot]")
}

// validRepoName reports whether name can be a GitHub repository's name.
func validRepoName(name string) bool {
	return repoPattern.MatchString(name) && name != "." && name != ".."
}

// parseRef reads a thread reference: a GitHub pull request or issue URL,
// with or without anything after the number, or OWNER/REPO#N. A URL is
// judged on its path as written, so an escaped character is refused
// rather than decoded into a different reference.
func parseRef(s string) (forge.ThreadRef, error) {
	if len(s) > maxRef {
		return forge.ThreadRef{}, errBadRef
	}
	var owner, repo, number string
	if strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil || !strings.EqualFold(u.Host, defaultHost) || u.User != nil {
			return forge.ThreadRef{}, errBadRef
		}
		parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
		if len(parts) < 4 || (parts[2] != "pull" && parts[2] != "issues") {
			return forge.ThreadRef{}, errBadRef
		}
		owner, repo, number = parts[0], parts[1], parts[3]
	} else {
		name, n, ok := strings.Cut(s, "#")
		if !ok {
			return forge.ThreadRef{}, errBadRef
		}
		if owner, repo, ok = strings.Cut(name, "/"); !ok {
			return forge.ThreadRef{}, errBadRef
		}
		number = n
	}
	if !validOwner(owner) || !validRepoName(repo) || !numberPattern.MatchString(number) {
		return forge.ThreadRef{}, errBadRef
	}
	n, err := strconv.Atoi(number)
	if err != nil || n > math.MaxInt32 {
		return forge.ThreadRef{}, errBadRef
	}
	return forge.ThreadRef{Host: defaultHost, Repo: owner + "/" + repo, Number: n}, nil
}

// threadOp is one of the commands that change a session's own binding.
type threadOp struct {
	use, op, short, done string
}

var threadOps = []threadOp{
	{"subscribe", control.OpBind, "Bind a session to a thread as its owner", "subscribed"},
	{"watch", control.OpWatch, "Bind a session to a thread as a watcher", "watching"},
	{"unsubscribe", control.OpUnbind, "Remove a session's binding to a thread", "unsubscribed"},
	{"mute", control.OpMute, "Stop a thread waking a session; its facts wait for the session's next turn", "muted"},
	{"unmute", control.OpUnmute, "Let a muted thread wake its session again", "unmuted"},
}

func newThreadCmds(v *viper.Viper) []*cobra.Command {
	cmds := make([]*cobra.Command, 0, len(threadOps)+1)
	for _, t := range threadOps {
		cmd := &cobra.Command{
			Use:   t.use + " REF",
			Short: t.short,
			Long: t.short + ". REF is a GitHub pull request or issue URL, or OWNER/REPO#N. " +
				"The session is the calling one, $" + envSessionID + ", unless --session names another.",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				ref, err := parseRef(args[0])
				if err != nil {
					return err
				}
				session, err := actingSession(v.GetString("session"))
				if err != nil {
					return err
				}
				res, err := callThread(cmd.Context(), v, t.op, session, ref, "")
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s for session %s\n", t.done, refName(ref), digest.Reduce(session, maxName))
				noteUnregistered(cmd.OutOrStdout(), res, session)
				return nil
			},
		}
		cmd.Flags().String("session", "", "session to act for (default $"+envSessionID+")")
		cmds = append(cmds, cmd)
	}
	return append(cmds, &cobra.Command{
		Use:   "assign REF SESSION",
		Short: "Make SESSION the owner of a thread, whoever owns it now",
		Long: "Make SESSION the owner of a thread, whoever owns it now. " +
			"Only a person runs this, outside any Claude Code session.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A guard against accidents, not a security control: any
			// process running as the user outside the sandbox can reach the
			// control socket and the state files directly.
			if os.Getenv(envSessionID) != "" {
				return errInSession
			}
			ref, err := parseRef(args[0])
			if err != nil {
				return err
			}
			target := args[1]
			if target == "" {
				return errNoTarget
			}
			res, err := callThread(cmd.Context(), v, control.OpAssign, "", ref, target)
			switch {
			case errors.Is(err, errNoticeFailed):
				fmt.Fprintf(cmd.OutOrStdout(), "assigned %s to session %s; the former owner could not be told\n",
					refName(ref), digest.Reduce(target, maxName))
			case err != nil:
				return err
			default:
				fmt.Fprintf(cmd.OutOrStdout(), "assigned %s to session %s\n", refName(ref), digest.Reduce(target, maxName))
			}
			noteUnregistered(cmd.OutOrStdout(), res, target)
			return nil
		},
	})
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

var errNoticeFailed = errors.New("binding changed; the former owner could not be told")

// callThread sends one binding request and returns what the daemon said of
// a binding it made. A refusal is an error naming the daemon's outcome.
func callThread(ctx context.Context, v *viper.Viper, op, session string, ref forge.ThreadRef, target string,
) (daemon.BindResult, error) {
	body, err := json.Marshal(daemon.ThreadBody{Host: ref.Host, Repo: ref.Repo, Number: ref.Number, Target: target})
	if err != nil {
		return daemon.BindResult{}, fmt.Errorf("encoding %s request: %w", op, err)
	}
	resp, err := call(ctx, v, control.Request{Op: op, Session: session, Body: body})
	if err != nil {
		return daemon.BindResult{}, err
	}
	if !resp.OK {
		return daemon.BindResult{}, refusal(resp)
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

// refusal is the error for a refused binding request: the outcome in words,
// and for an owned thread the owning session and the way to move it.
func refusal(resp control.Response) error {
	var owned daemon.OwnedResult
	if resp.Outcome == daemon.OutcomeOwned && json.Unmarshal(resp.Body, &owned) == nil && owned.Owner != "" {
		return fmt.Errorf("%w: session %s owns the thread (%s); a person can move it with "+
			"`claude-notify assign REF SESSION`", errRefused, digest.Reduce(owned.Owner, maxName), daemon.OutcomeOwned)
	}
	return fmt.Errorf("%w: %s", errRefused, describeOutcome(resp.Outcome))
}

// noteUnregistered prints a line when the daemon has not seen session
// register: the binding stands and takes effect once the session runs a
// hook, or never, if the id is wrong.
func noteUnregistered(w io.Writer, res daemon.BindResult, session string) {
	if res.NotRegistered {
		fmt.Fprintf(w, "note: the daemon has not seen session %s since it started; "+
			"the binding takes effect when that session next runs a hook (check the id with `claude-notify status`)\n",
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
	daemon.OutcomeNoSession:         "no session was named",
	daemon.OutcomeBadBody:           "the daemon could not read the request",
	daemon.OutcomeNotFound:          "GitHub does not show that thread",
	daemon.OutcomeUnresolved:        "the thread could not be read from GitHub",
	daemon.OutcomeWrongHost:         "the thread is on another host",
	daemon.OutcomeOwned:             "another session owns the thread; a person can move it with `claude-notify assign`",
	daemon.OutcomeNotBound:          "the session is not bound to the thread",
	daemon.OutcomeNotOwner:          "the session does not own the thread",
	daemon.OutcomeNoOwner:           "no session owns the thread",
	daemon.OutcomeInvalid:           "the daemon refused the binding change as not valid; its log has the cause",
	daemon.OutcomeStoreFailed:       "the daemon could not save the change; its log has the cause",
	control.OutcomeMalformed:        "the daemon could not read the request",
	control.OutcomeTooLarge:         "the request was too large",
	control.OutcomeUnknownOp:        "the daemon does not know the request",
	control.OutcomeResponseTooLarge: "the answer was too large",
	control.OutcomeInternal:         "the daemon failed internally",
}

func describeOutcome(outcome string) string {
	word := digest.Reduce(outcome, maxName)
	if text, ok := outcomeText[outcome]; ok {
		return text + " (" + word + ")"
	}
	return word
}

// refName prints ref as status does.
func refName(ref forge.ThreadRef) string {
	return digest.Reduce(ref.Host, maxName) + "/" + digest.Reduce(ref.Repo, maxName) + "#" + strconv.Itoa(ref.Number)
}
