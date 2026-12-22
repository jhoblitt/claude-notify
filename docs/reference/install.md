# Reference: install details

## Install details

Each [release](https://github.com/jhoblitt/claude-notify/releases) publishes
a linux/amd64 and a linux/arm64 archive with `claude-notify` at its root, a
`checksums.txt` over them, and a cosign keyless signature of that file.

`go install …@latest` resolves to the newest release; `@main` builds the
newest commit, which may not be released yet.

The daemon reads only the hosts its configuration file names, github.com
included, so a fresh install writes `~/.config/claude-notify/config.yaml`
before the daemon first starts. To read github.com it holds at least:

```yaml
hosts:
  github.com:
    provider: github
```

What each command and hook does with no host configured is in
[hosts](configuration.md#hosts).

claude-notify reads GitHub with the token in `CLAUDE_NOTIFY_GITHUB_TOKEN`, or
else the one `gh auth token` prints; with neither, log in with
`gh auth login` or set the variable. It only reads, so a read-only token is
enough. The token is looked up at most once an `interval`, so `gh auth
token` runs about once a minute. A token longer than 4096 bytes or holding
whitespace or a control character fails every read for the reason
`no_token`; the debug log's `token from GitHub's default source is not a
token` quotes nothing of it. A
GitLab host's token is described in [GitLab](gitlab.md#gitlab).

The hook commands always exit 0 and finish within 2 seconds. When the daemon
cannot be reached, or answers with a failure or with an answer the hook
cannot read, `session-start` and `user-prompt-submit` give the session the
line "claude-notify is unreachable; the state of bound threads is unknown.";
`stop` and `post-tool-use` never print anything. A hook given a
configuration file, by `--config` or `CLAUDE_NOTIFY_CONFIG`, that it cannot
read reaches no daemon, not even the default one, and so says the same; a
path that is not absolute is resolved against the directory the hook runs
in.
Releases v0.1.0 to v0.6.0
word that line "claude-notify is unreachable; GitHub thread state is
unknown." instead.

The thread-notify plugin, in
[`plugins/thread-notify`](../../plugins/thread-notify) and listed by the
marketplace in
[`.claude-plugin/marketplace.json`](../../.claude-plugin/marketplace.json),
declares the same hook commands in
[`hooks/hooks.json`](../../plugins/thread-notify/hooks/hooks.json), run from
the `PATH`: the three context hooks each with a 10-second timeout, and
`claude-notify hook post-tool-use` under `PostToolUse`, with no matcher, in
the background (`"async": true`), its output discarded so that a binary
older than the subcommand prints its help to no one. The redirection
discards the hook's own debug log too: to see it, run
`claude-notify hook post-tool-use --log-level debug` by hand with an event
on standard input. It has no timeout, since Claude Code applies none to a
background hook; its own 2-second deadline bounds it. A provider whose
recognition of a reference panics in it recognizes nothing there, the next
host's provider is asked, and the hook still prints nothing and exits 0.
When `claude-notify` is not on that `PATH`, each of them exits 0 and prints
nothing. Its skill is
[`claude-notify`](../../plugins/thread-notify/skills/claude-notify/SKILL.md),
on what a digest is, how to run the commands, and how a session registers
the threads its task follows. This skill renders rules of
[the reference](../reference.md) for a session, in the reference's words,
and adds a few instructions for a session alone that the reference does not
state. `SKILL.md` holds what every session that loads the skill needs, and
[`commands.md`](../../plugins/thread-notify/skills/claude-notify/commands.md)
beside it what a session reads before it runs a command or registers a
thread.

To wire the hooks by hand, a settings file's `hooks` holds:

```json
"SessionStart": [{"hooks": [{"type": "command", "command": "claude-notify hook session-start"}]}],
"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "claude-notify hook user-prompt-submit"}]}],
"Stop": [{"hooks": [{"type": "command", "command": "claude-notify hook stop"}]}],
"PostToolUse": [{"hooks": [{"type": "command", "command": "claude-notify hook post-tool-use >/dev/null 2>&1 || exit 0", "async": true}]}]
```

The `PostToolUse` hook is optional; without it a thread is bound at
creation only from the transcripts (see
[Automatic binding](binding.md#automatic-binding)).

The plugin and the hooks in a settings file are alternatives. With both,
Claude Code runs each hook twice, at the same time: a doubled prompt or
stop hook is harmless, since the second finds nothing to offer, but a
doubled session start gives the session its start digest twice under two
tokens, and after a `/clear` the daemon logs a warning that the cleared
session's bindings were not moved although they were.
