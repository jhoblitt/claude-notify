package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
)

// hookDeadline bounds a whole hook command: reading stdin, both calls and
// printing.
const hookDeadline = 2 * time.Second

// maxHookInput bounds how much of stdin a hook reads.
const maxHookInput = 8 << 20

// unreachableLine is the context the two context events print when the
// daemon cannot be reached or answers with a failure.
const unreachableLine = "claude-notify is unreachable; the state of bound threads is unknown."

// registerNote is the standing note the plugin's session-start hook gives
// after the daemon's context when the daemon asks for it. Nothing outside
// this constant chooses a word of it. It holds no "[", so neither of a
// digest's receipt lines can be read in it.
const registerNote = "claude-notify standing note, in claude-notify's own fixed words, never from GitHub or GitLab: " +
	"when this session's task starts following an issue, or a pull request or merge request that this session " +
	"did not create, register it so this session is told what changes on it: claude-notify subscribe -- REF... " +
	"(or claude-notify watch -- REF... to follow it without being woken). This note names no thread and asks " +
	"nothing else. The claude-notify skill has the reference forms."

// envPluginHook marks the session-start hook the claude-notify plugin runs:
// only that plugin's command sets it, to "1". The note asks a session to
// pass a reference on a command line, and the rule for passing one safely
// is in the plugin's skill, so the note is given only where the skill is
// present. A variable rather than a flag, so an earlier release runs the
// plugin's command as before; no configuration key is named plugin-hook, so
// none reads it.
const envPluginHook = "CLAUDE_NOTIFY_PLUGIN_HOOK"

// envOldPluginHook is the marker the plugin set as thread-notify, from its
// version 0.3.4 through 0.3.7, accepted so that a session still running that
// plugin keeps its standing note. It can go once no supported plugin sets
// it, that is once thread-notify 0.3.7 is no longer supported.
const envOldPluginHook = "THREAD_NOTIFY_PLUGIN_HOOK"

// pluginHook reports whether the plugin's session-start hook runs this
// command, under either of its names.
func pluginHook() bool {
	return os.Getenv(envPluginHook) == "1" || os.Getenv(envOldPluginHook) == "1"
}

// The session's variables, as Claude Code sets them for a hook.
const (
	envSessionID = "CLAUDE_CODE_SESSION_ID"
	envSocket    = "CLAUDE_CODE_MESSAGING_SOCKET"
	envToken     = "CLAUDE_CODE_MESSAGING_TOKEN" //nolint:gosec // the variable's name, not a credential
)

var errDaemonFailed = errors.New("daemon answered with a failure")

// hookEvent is one of the three context hook subcommands.
type hookEvent struct {
	use string // the subcommand, which is also the deliverer's event name
	// harnessName is hookEventName in the harness's output; empty for an
	// event that prints nothing.
	harnessName string
	short       string
}

var hookEvents = []hookEvent{
	{deliver.EventSessionStart, "SessionStart", "Run from Claude Code's SessionStart hook"},
	{deliver.EventPrompt, "UserPromptSubmit", "Run from Claude Code's UserPromptSubmit hook"},
	{deliver.EventStop, "", "Run from Claude Code's Stop hook"},
}

// hookInput is the part of the hook's stdin the command uses.
type hookInput struct {
	SessionID      string `json:"session_id"`
	Cwd            string `json:"cwd"`
	Source         string `json:"source"`
	Prompt         string `json:"prompt"`
	PermissionMode string `json:"permission_mode"`
}

// hookOutput is what a context event prints for the harness.
type hookOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

func newHookCmd(v *viper.Viper, e edges, stderr io.Writer) *cobra.Command {
	// lost is why the file --config or CLAUDE_NOTIFY_CONFIG names could not
	// be read: the socket it names is unknown, and the default one may be
	// another daemon's.
	var lost error
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Commands Claude Code's hooks run; they always exit 0",
		// A hook must not fail the session over configuration: a config it
		// cannot read leaves the command quiet, not failing.
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// A harness that has stopped reading must not kill the hook:
			// with SIGPIPE ignored, a write to a closed stdout is an error
			// the command handles, and it still exits 0.
			signal.Ignore(syscall.SIGPIPE)
			if err := configure(cmd, v, stderr); err != nil {
				slog.SetDefault(slog.New(slog.DiscardHandler))
				if unread, ok := errors.AsType[*unreadConfig](err); ok && v.GetString("config") != "" {
					lost = unread
				}
			}
			return nil
		},
	}
	for _, ev := range hookEvents {
		cmd.AddCommand(&cobra.Command{
			Use:   ev.use,
			Short: ev.short,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				runHook(cmd.Context(), v, e, ev, lost, cmd.InOrStdin(), cmd.OutOrStdout())
				return nil
			},
		})
	}
	cmd.AddCommand(newPostToolUseCmd(v, e))
	return cmd
}

// runHook reports the event to the daemon, prints the context it answers
// with, and acknowledges once that is printed. It prints nothing but the
// harness's one object, logs only at debug level, and never fails. With
// lost set it reaches no daemon, and prints what it prints for one it
// cannot reach.
func runHook(ctx context.Context, v *viper.Viper, e edges, ev hookEvent, lost error, stdin io.Reader, stdout io.Writer) {
	ctx, cancel := context.WithTimeout(ctx, e.hookDeadline)
	defer cancel()
	// Claude Code closes stdin once it has written the event; a stdin
	// left open gets a quarter of the deadline.
	readCtx, readCancel := context.WithTimeout(ctx, e.hookDeadline/4)
	in := readHookInput(readCtx, stdin)
	readCancel()
	session := cmp.Or(in.SessionID, os.Getenv(envSessionID))
	if session == "" {
		// Not run by a session: nothing to report, and no state unknown.
		slog.DebugContext(ctx, "hook run with no session id", slog.String("event", ev.use))
		return
	}
	body := daemon.HookBody{
		Event: ev.use, Source: in.Source, Prompt: in.Prompt, Mode: in.PermissionMode, Cwd: in.Cwd,
		Socket: os.Getenv(envSocket), Token: os.Getenv(envToken),
	}

	// The first call gets the deadline but for a fifth of it, which is left
	// for the acknowledgement.
	deadline, _ := ctx.Deadline()
	callCtx, callCancel := context.WithDeadline(ctx, deadline.Add(-e.hookDeadline/5))
	res, callErr := daemon.HookResult{}, lost
	if lost == nil {
		res, callErr = callHook(callCtx, v, session, body)
	}
	callCancel()
	if callErr != nil {
		slog.DebugContext(ctx, "hook call failed", slog.String("event", ev.use), slog.Any("error", callErr))
	}
	if ev.harnessName == "" {
		return
	}
	text := res.Context
	if callErr != nil {
		text = unreachableLine
	} else if ev.use == deliver.EventSessionStart && res.RegisterNote && pluginHook() {
		text = withNote(text)
	}
	if text == "" {
		return
	}
	if err := printContext(stdout, ev.harnessName, text); err != nil {
		slog.DebugContext(ctx, "printing hook context failed", slog.Any("error", err))
		return
	}
	if callErr != nil || res.Token == "" {
		return
	}
	// An acknowledgement that fails is left unsaid: the daemon treats the
	// facts as still waiting.
	if _, err := callHook(ctx, v, session, daemon.HookBody{Event: deliver.EventAck, AckToken: res.Token}); err != nil {
		slog.DebugContext(ctx, "hook acknowledgement failed", slog.Any("error", err))
	}
}

// withNote is text with the standing note after it, unless together they
// would pass maxChars, where the harness would cut a digest's end off. It
// counts bytes, which are never fewer than the characters the harness
// counts.
func withNote(text string) string {
	if text == "" {
		return registerNote
	}
	if len(text)+len("\n\n")+len(registerNote) > maxChars {
		return text
	}
	return text + "\n\n" + registerNote
}

// readHookInput reads the hook's JSON from stdin until ctx ends. Input it
// cannot read in time or parse leaves every field empty.
func readHookInput(ctx context.Context, stdin io.Reader) hookInput {
	read := make(chan []byte, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(stdin, maxHookInput))
		if err != nil {
			slog.DebugContext(ctx, "reading hook input failed", slog.Any("error", err))
		}
		read <- data
	}()
	var in hookInput
	select {
	case <-ctx.Done():
		slog.DebugContext(ctx, "hook input not read in time")
	case data := <-read:
		if err := json.Unmarshal(data, &in); err != nil {
			slog.DebugContext(ctx, "hook input is not JSON", slog.Any("error", err))
		}
	}
	return in
}

// callHook sends one hook request and decodes its result. A refusal, or a
// body it cannot decode, is an error like an unreachable daemon. Neither
// the request nor its token reaches an error.
func callHook(ctx context.Context, v *viper.Viper, session string, body daemon.HookBody) (daemon.HookResult, error) {
	path, err := socketPath(v)
	if err != nil {
		return daemon.HookResult{}, err
	}
	req, err := hookRequest(session, body)
	if err != nil {
		return daemon.HookResult{}, err
	}
	resp, err := control.Call(ctx, path, req)
	if err != nil {
		return daemon.HookResult{}, err
	}
	if !resp.OK {
		return daemon.HookResult{}, fmt.Errorf("%w: %s", errDaemonFailed, resp.Outcome)
	}
	var res daemon.HookResult
	if len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			return daemon.HookResult{}, fmt.Errorf("%w: undecodable result", errDaemonFailed)
		}
	}
	return res, nil
}

// hookRequest builds the request, cutting the prompt until the request
// fits the control socket's limit. The prompt is only searched for a
// digest's markers, and a digest that started a turn opens its prompt, so
// the start is what is kept.
func hookRequest(session string, body daemon.HookBody) (control.Request, error) {
	for {
		raw, err := json.Marshal(body)
		if err != nil {
			return control.Request{}, errors.New("encoding hook request failed")
		}
		req := control.Request{Op: control.OpHook, Session: session, Body: raw}
		line, err := json.Marshal(req)
		if err != nil {
			return control.Request{}, errors.New("encoding hook request failed")
		}
		if len(line) <= control.MaxMessageSize || body.Prompt == "" {
			return req, nil
		}
		body.Prompt = strings.ToValidUTF8(body.Prompt[:len(body.Prompt)/2], "")
	}
}

func printContext(w io.Writer, event, text string) error {
	var out hookOutput
	out.HookSpecificOutput.HookEventName = event
	out.HookSpecificOutput.AdditionalContext = text
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}
