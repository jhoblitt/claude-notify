package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// postToolUse is the subcommand Claude Code's PostToolUse hook runs.
const postToolUse = "post-tool-use"

const (
	// maxScanned bounds how much of a tool's response, as the hook's input
	// holds it, is scanned for references.
	maxScanned = 1 << 20
	// maxResponseNesting bounds how deeply nested a response is followed.
	maxResponseNesting = 64
	// maxLoggedHookID caps an id the hook logs at debug.
	maxLoggedHookID = 128
	// maxSentTranscript and maxSentAgent are the longest transcript path and
	// agent id or type a nominate request carries; a longer one is left out.
	maxSentTranscript = 4096
	maxSentAgent      = 256
)

// urlText is URL-shaped text: a scheme and what follows it up to a
// character no URL in a tool's output carries unescaped.
var urlText = regexp.MustCompile("https?://[^\\s\"'<>`\\\\(){}\\[\\]|^]+")

// toolEvent is what the hook keeps of a PostToolUse event: the ids, and the
// threads the tool's response names.
type toolEvent struct {
	session, transcript, agent, agentType string
	refs                                  []forge.ThreadRef
	// decoded counts the bytes of the response a decoder read.
	decoded int64
}

func newPostToolUseCmd(v *viper.Viper, e edges) *cobra.Command {
	return &cobra.Command{
		Use:   postToolUse,
		Short: "Run from Claude Code's PostToolUse hook",
		Long: "Run from Claude Code's PostToolUse hook, in the background: names to the daemon the pull requests " +
			"and merge requests on configured hosts that a tool's result links, so the daemon can bind to the " +
			"session one the account just created that this session's tool output named first. It prints nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			runPostToolUse(cmd.Context(), v, e, cmd.InOrStdin())
			return nil
		},
	}
}

// runPostToolUse reads the event from stdin and, when the tool's response
// links threads on the configured hosts, nominates them to the daemon. It
// prints nothing, logs only at debug level, and never fails, a panic
// included; with nothing linked it does not reach the daemon.
func runPostToolUse(ctx context.Context, v *viper.Viper, e edges, stdin io.Reader) {
	ctx, cancel := context.WithTimeout(ctx, e.hookDeadline)
	defer cancel()
	defer func() {
		if recover() != nil {
			slog.DebugContext(ctx, "post-tool-use hook: panicked; it stopped there", slog.String("stack", string(debug.Stack())))
		}
	}()
	reg, hosts, _, err := e.configuredHosts(v)
	if err != nil {
		slog.DebugContext(ctx, "post-tool-use hook: reading the hosts failed", slog.Any("error", err))
		return
	}
	readCtx, readCancel := context.WithTimeout(ctx, e.hookDeadline/2)
	data := readHookBytes(readCtx, stdin)
	readCancel()
	ev := scanToolEvent(data, func(s string) (forge.ThreadRef, bool) { return recognize(ctx, reg, hosts, s) })
	session := cmp.Or(ev.session, os.Getenv(envSessionID))
	slog.DebugContext(ctx, "post-tool-use hook",
		slog.String("session", digest.ReduceOrEmpty(session, maxLoggedHookID)),
		slog.String("agent", digest.ReduceOrEmpty(ev.agent, maxLoggedHookID)),
		slog.String("agent_type", digest.ReduceOrEmpty(ev.agentType, maxLoggedHookID)),
		slog.Int("threads", len(ev.refs)))
	if len(ev.refs) == 0 || (session == "" && ev.transcript == "") {
		return
	}
	body := daemon.NominateBody{Threads: make([]daemon.ThreadBody, len(ev.refs))}
	for i, r := range ev.refs {
		body.Threads[i] = daemon.ThreadBody{Host: r.Host, Repo: r.Repo, Space: r.Space, Number: r.Number}
	}
	if len(ev.transcript) <= maxSentTranscript {
		body.Transcript = ev.transcript
	}
	if len(ev.agent) <= maxSentAgent && len(ev.agentType) <= maxSentAgent {
		body.Agent, body.AgentType = ev.agent, ev.agentType
	}
	if err := nominate(ctx, v, session, body); err != nil {
		slog.DebugContext(ctx, "post-tool-use hook: nominating failed", slog.Any("error", err))
	}
}

// recognize reads s as a reference on one of hosts, as reg's providers
// recognize one, keeping it only in a number space that holds a change: no
// other can name a thread to bind at its creation, and the daemon would
// spend a read refusing it. A provider whose recognition panics recognizes
// nothing, and the next is asked. The panic's value goes nowhere.
func recognize(ctx context.Context, reg *forge.Registry, hosts []forge.Host, s string) (forge.ThreadRef, bool) {
	ref, ok := recognizeAny(ctx, reg, hosts, s)
	if !ok {
		return forge.ThreadRef{}, false
	}
	decl := declarationOf(reg, hosts, ref.Host)
	if !decl.HoldsChange(ref.Space) {
		return forge.ThreadRef{}, false
	}
	return ref, true
}

// recognizeAny is recognize in any number space.
func recognizeAny(ctx context.Context, reg *forge.Registry, hosts []forge.Host, s string) (forge.ThreadRef, bool) {
	return reg.RecognizeWith(hosts, func(name string, p forge.Provider, hosts []forge.Host) (ref forge.ThreadRef, ok bool) {
		defer func() {
			if recover() != nil {
				slog.DebugContext(ctx, "post-tool-use hook: recognizing a reference panicked; that provider was skipped",
					slog.String("provider", name), slog.String("stack", string(debug.Stack())))
				ref, ok = forge.ThreadRef{}, false
			}
		}()
		return p.Recognize(s, hosts)
	})
}

// readHookBytes reads stdin, at most maxHookInput bytes of it, until ctx
// ends; what it read by then is all it returns.
func readHookBytes(ctx context.Context, stdin io.Reader) []byte {
	read := make(chan []byte, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(stdin, maxHookInput))
		if err != nil {
			slog.DebugContext(ctx, "reading hook input failed", slog.Any("error", err))
		}
		read <- data
	}()
	select {
	case <-ctx.Done():
		slog.DebugContext(ctx, "hook input not read in time")
		return nil
	case data := <-read:
		return data
	}
}

// nominate sends one nominate request. Neither the request nor the answer
// reaches an error's text.
func nominate(ctx context.Context, v *viper.Viper, session string, body daemon.NominateBody) error {
	path, err := socketPath(v)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return errors.New("encoding nominate request failed")
	}
	resp, err := control.Call(ctx, path, control.Request{Op: control.OpNominate, Session: session, Body: raw})
	if err != nil {
		return err
	}
	if !resp.OK {
		return errDaemonFailed
	}
	return nil
}

// scanToolEvent reads data, a PostToolUse event, keeping its ids, wherever
// they stand among its keys, and the references recognize finds in the
// URL-shaped text of tool_response's strings, never anything of tool_input.
// It steps over each value by its bytes alone, so only tool_response's
// first maxScanned bytes reach a decoder, and keeps at most
// daemon.MaxNominated distinct references. Input cut short, or that is not
// an object, ends it, keeping what it has.
func scanToolEvent(data []byte, recognize func(string) (forge.ThreadRef, bool)) toolEvent {
	var ev toolEvent
	ids := map[string]*string{
		"session_id": &ev.session, "transcript_path": &ev.transcript, "agent_id": &ev.agent, "agent_type": &ev.agentType,
	}
	i := skipSpace(data, 0)
	if i == len(data) || data[i] != '{' {
		return ev
	}
	i++
	for {
		i = skipSpace(data, i)
		if i < len(data) && data[i] == ',' {
			i = skipSpace(data, i+1)
		}
		if i == len(data) || data[i] != '"' {
			return ev
		}
		keyEnd, ok := valueEnd(data, i)
		var key string
		if !ok || json.Unmarshal(data[i:keyEnd], &key) != nil {
			return ev
		}
		i = skipSpace(data, keyEnd)
		if i == len(data) || data[i] != ':' {
			return ev
		}
		i = skipSpace(data, i+1)
		end, whole := valueEnd(data, i)
		switch field, isID := ids[key]; {
		case key == "tool_response":
			s := responseScan{recognize: recognize, seen: map[seenKey]bool{}}
			ev.decoded += s.walk(data[i:end])
			ev.refs = s.refs
		case isID && whole:
			var v string
			if json.Unmarshal(data[i:end], &v) == nil {
				*field = v
			}
		}
		if !whole {
			return ev
		}
		i = end
	}
}

// skipSpace returns the offset of the first byte of data from i that is not
// JSON whitespace.
func skipSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	return i
}

// valueEnd returns the offset just past the JSON value starting at i, read
// by its bytes alone: a string to its closing quote, an object or array to
// the bracket that closes it, anything else to the next delimiter. It
// reports false, with len(data), when data ends first.
func valueEnd(data []byte, i int) (end int, whole bool) {
	depth, inString := 0, false
	for j := i; j < len(data); j++ {
		c := data[j]
		switch {
		case inString && c == '\\':
			j++
		case inString && c == '"':
			inString = false
			if depth == 0 {
				return j + 1, true
			}
		case inString:
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			if depth == 0 {
				return j, true
			}
			depth--
			if depth == 0 {
				return j + 1, true
			}
		case depth == 0 && (c == ',' || c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			return j, true
		}
	}
	return len(data), false
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// responseScan scans one tool response.
type responseScan struct {
	recognize func(string) (forge.ThreadRef, bool)
	refs      []forge.ThreadRef
	seen      map[seenKey]bool
}

// walk decodes the first maxScanned bytes of value, a tool response, as far
// as maxResponseNesting levels, scanning each string in them, keys included,
// and returns how many bytes the decoder read. A string the bound cuts has
// what precedes the cut scanned as it stands.
func (s *responseScan) walk(value []byte) int64 {
	value = value[:min(len(value), maxScanned)]
	cr := &countingReader{r: bytes.NewReader(value)}
	dec := json.NewDecoder(cr)
	depth := 0
	for len(s.refs) < daemon.MaxNominated {
		before := dec.InputOffset()
		t, err := dec.Token()
		if errors.Is(err, io.ErrUnexpectedEOF) {
			s.scan(string(value[before:]))
		}
		if err != nil {
			break
		}
		switch v := t.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
			}
		case string:
			s.scan(v)
		}
		if depth == 0 || depth > maxResponseNesting {
			break
		}
	}
	return cr.n
}

// seenKey is a reference as the scan tells repeats apart: host and path
// case-folded, space and number exact.
type seenKey struct {
	host, repo, space string
	number            int
}

// scan keeps the references recognize finds in text's URL-shaped parts,
// leaving out one named by an identifier: a nomination binds a change, and
// no change is named so.
func (s *responseScan) scan(text string) {
	for _, u := range urlText.FindAllString(text, -1) {
		ref, ok := s.recognize(strings.TrimRight(u, ".,;:!?"))
		if !ok || ref.Ident != "" {
			continue
		}
		k := seenKey{strings.ToLower(ref.Host), strings.ToLower(ref.Repo), ref.Space, ref.Number}
		if s.seen[k] {
			continue
		}
		s.seen[k] = true
		s.refs = append(s.refs, ref)
		if len(s.refs) >= daemon.MaxNominated {
			return
		}
	}
}
