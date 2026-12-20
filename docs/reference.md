# claude-notify reference

The exact rules behind the [README](../README.md): every setting, every
rule for who can wake a session and who is named, and what `status`,
`monitor` and `doctor` print. [demo.md](demo.md) walks through one session
and one pull request, from binding the thread to waking the session.

- [Install details](#install-details)
- [The daemon](#the-daemon)
  - [The log](#the-log)
- [Delivery and receipts](#delivery-and-receipts)
- [Configuration](#configuration)
  - [Moving from the top-level keys](#moving-from-the-top-level-keys)
- [Binding threads](#binding-threads)
- [GitLab](#gitlab)
- [status](#status)
- [monitor](#monitor)
- [doctor](#doctor)
- [Who can wake a session](#who-can-wake-a-session)
- [What wakes and what is held](#what-wakes-and-what-is-held)
- [Who is named in a digest](#who-is-named-in-a-digest)
- [Not yet](#not-yet)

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
[hosts](#hosts).

claude-notify reads GitHub with the token in `CLAUDE_NOTIFY_GITHUB_TOKEN`, or
else the one `gh auth token` prints; with neither, log in with
`gh auth login` or set the variable. It only reads, so a read-only token is
enough. The token is looked up at most once an `interval`, so `gh auth
token` runs about once a minute. A token longer than 4096 bytes or holding
whitespace or a control character fails every read for the reason
`no_token`; the debug log's `token from GitHub's default source is not a
token` quotes nothing of it. A
GitLab host's token is described in [GitLab](#gitlab).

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
[`plugins/thread-notify`](../plugins/thread-notify) and listed by the
marketplace in
[`.claude-plugin/marketplace.json`](../.claude-plugin/marketplace.json),
declares the same hook commands in
[`hooks/hooks.json`](../plugins/thread-notify/hooks/hooks.json), run from
the `PATH`: the three context hooks each with a 10-second timeout, and
`claude-notify hook post-tool-use` under `PostToolUse`, with no matcher, in
the background (`"async": true`), its output discarded so that a binary
older than the subcommand prints its help to no one. The redirection
discards the hook's own debug log too: to see it, run `claude-notify hook
post-tool-use --log-level debug` by hand with an event on standard input. It
has no timeout, since Claude Code applies none to a background hook; its
own 2-second deadline bounds it. A provider whose recognition of a
reference panics in it recognizes nothing there, the next host's provider
is asked, and the hook still prints nothing and exits 0. When `claude-notify` is not on that
`PATH`, each of them exits 0 and prints nothing. Its skill,
[`claude-notify`](../plugins/thread-notify/skills/claude-notify/SKILL.md),
renders this reference's rules for a session that receives a digest: what
a digest is and which commands exist.

To wire the hooks by hand, a settings file's `hooks` holds:

```json
"SessionStart": [{"hooks": [{"type": "command", "command": "claude-notify hook session-start"}]}],
"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "claude-notify hook user-prompt-submit"}]}],
"Stop": [{"hooks": [{"type": "command", "command": "claude-notify hook stop"}]}],
"PostToolUse": [{"hooks": [{"type": "command", "command": "claude-notify hook post-tool-use >/dev/null 2>&1 || exit 0", "async": true}]}]
```

The `PostToolUse` hook is optional; without it a thread is bound at
creation only as [Owner inference](#owner-inference) reads it from the
transcripts.

The plugin and the hooks in a settings file are alternatives. With both,
Claude Code runs each hook twice, at the same time: a doubled prompt or
stop hook is harmless, since the second finds nothing to offer, but a
doubled session start gives the session its start digest twice under two
tokens, and after a `/clear` the daemon logs a warning that the cleared
session's bindings were not moved although they were.

## The daemon

The daemon sweeps the threads sessions are bound to, works out what changed,
and delivers a digest to each owning session: over the session's messaging
socket when the session has registered through its hooks and is not in
bypass-permissions mode, otherwise through its hooks at its next turn. It
holds its control socket at `$XDG_RUNTIME_DIR/claude-notify/control.sock`
(it refuses to start without `XDG_RUNTIME_DIR`; one daemon runs per runtime
directory, and a second exits with `another claude-notify daemon holds the
control socket`), keeps bindings and state in `$XDG_STATE_HOME/claude-notify`
(default `~/.local/state/claude-notify`; one daemon runs per state
directory, and a second cannot open one a daemon already holds), and stops
cleanly on SIGINT or SIGTERM. It
reads each host's account at start. A daemon of one host exits if it
cannot. With several, a host whose account cannot be read, or whose client
cannot be made (a `ca-file` that is missing or holds no certificate, say),
is unavailable: the daemon logs `host unavailable; its threads are not read
until its account can be read` and does not read its threads, and it reads
the account again after an `interval`, then after twice the last wait, at
most 30 minutes, until it can, when it logs `host available`. It exits only
when it can read no host's account, with `the account of HOST could not be
read (REASON); --log-level debug shows the cause`, naming the first host and
its failure's reason in the form [The log](#the-log) gives.

Beside its control socket the daemon keeps the sessions' registrations, in
`$XDG_RUNTIME_DIR/claude-notify/sessions.json`: for each registered session
its id, process id, working directory, permission mode, messaging socket
and that socket's token. The token lets anything that has it write to the
session, so the file is the daemon's own, mode 0600 in the 0700 directory,
and the token is written nowhere else but, for the instant of each write,
a temporary file beside it, which a crash can leave until the daemon's next
start removes it. By default the directory is your runtime directory,
which the system clears at logout or reboot; with `runtime-dir` set to a
directory on disk, the file stays until the daemon rewrites or removes it.
The daemon writes the file when a registration is added, changed, moved by
a `/clear` or dropped, and leaves it when it stops; it holds only
registrations whose socket is still there. A registration whose socket is
gone is forgotten in memory too once a live listing the daemon began to
read after that session's last hook does not show the session: no frame
could reach it, and if the session still runs, its next hook registers it
again. One with no socket is never forgotten so. While the last write of the
file found a registration whose socket is gone, each sweep reads the
listing, so the forgetting waits on nothing else reading one; a sweep reads
no listing for it otherwise.

At start the daemon reads the file back. It drops at once a registration
whose socket is not there under its process id, and uses one only once a
live listing it reads after starting shows that session with the same
process id, the socket is still there and is a socket of yours, and no
session that registered since holds that process id or socket: until then
the session is not registered, and the daemon reads the listing again at
each sweep and at each `status`. A registration the listing does not confirm
is dropped; a listing that cannot be read confirms and drops nothing. A
session's next hook registers it as before, whatever the file held. A
`/clear` in a session while the daemon is down, or before its kept
registration is confirmed, leaves the old session's bindings under its old
id: `status` shows that id as `not registered
(bindings can be moved with assign)`, and `claude-notify assign` moves each
thread to the new id. A file
that is not a regular file of yours with mode 0600, in a directory of yours
that no one else may enter, or that does not read as this version's, is
removed with the warning `session registrations file did not load; removed`,
and the daemon starts with no registrations.

With more than one host, each host's reads in a sweep end at a deadline of
`sweep-timeout` divided by twice the number of hosts, so one slow host costs
the others none of their share; a host with reads due has its token looked
up first, within the shorter of 30 seconds and `sweep-timeout` divided by
four times the number of hosts, and when that fails its threads are not
read that sweep and count as a failed read.

Code that panics while serving a host fails only what a failure of it
would fail, and the daemon goes on reading the other hosts: a read that
panics, in the provider or in the opening of its client, fails as any
failed read does; the token lookup made before a host's reads fails that
host's reads for the sweep, as any failed lookup does; a provider's check
of a reference that panics counts the reference not valid that round, and
its grouping of paths for the backport search counts as no groups. The
daemon logs `a provider's call panicked; it failed` at error level with the
host, the call's name and the stack, never the panic's value. The check of
a reference and the grouping each log that line at most once for each host
from the start of one sweep to the start of the next; their other panics in
that time are logged at debug level, without the stack. A member
lookup that panics is counted as not made, so its thread is decided at a
later sweep, and a daemon of one host whose account read panics exits with
the reason `panicked`. `doctor` shows a panic in a host's
token lookup or client as that host's failed token check.

Run the daemon with the `CLAUDE_CONFIG_DIR` your sessions use and with
`claude` on its `PATH`. Before every socket digest it confirms the session
in `claude agents --json`, run in its own environment, as an `interactive`
entry; with another configuration directory, or no `claude`, it sees none of
your sessions and writes no socket digest, and everything waits for each
session's next turn. `claude-notify status` shows what the daemon's listing
holds, and `claude-notify doctor` fails when the daemon sees no session
while doctor's own listing sees some, and, run inside a session, when the
daemon does not see that session.

A second Claude Code account, with a `CLAUDE_CONFIG_DIR` of its own, needs
a daemon of its own, whose configuration file names a `runtime-dir` and a
`state-dir` no other daemon uses: the README's
[A second account](../README.md#a-second-account) gives the steps. Every
command and hook reaches the socket in the runtime directory
`--runtime-dir` names, else `CLAUDE_NOTIFY_RUNTIME_DIR`, else the
`runtime-dir` its configuration file sets, else `$XDG_RUNTIME_DIR`; its
configuration file is the one `--config` names, else the one
`CLAUDE_NOTIFY_CONFIG` names, else the default file when it exists. So a
session whose environment sets `CLAUDE_NOTIFY_CONFIG` reaches that file's
daemon through the plugin's hooks as they are. Two units run the daemon
under systemd:
[`contrib/systemd/claude-notify.service`](../contrib/systemd/claude-notify.service)
runs `claude-notify daemon` on the default file, and the template
[`contrib/systemd/claude-notify@.service`](../contrib/systemd/claude-notify@.service)
runs instance NAME as `claude-notify daemon --config
%E/claude-notify/NAME.yaml` (`%E` is `$XDG_CONFIG_HOME`, by default
`~/.config`), with the variables in `%E/claude-notify/NAME.env`, when that
file exists, overriding its own `PATH`: that account's `CLAUDE_CONFIG_DIR`,
and a `PATH` for its `claude`, `git`, `gh` and `glab`.

When it reads github.com, the daemon also finds the pull requests your
sessions created or link from that configuration directory (`~/.claude` with
no `CLAUDE_CONFIG_DIR`): it must be able to read both its `projects`
directory, where the transcripts are, and its `sessions` directory, and must
see the sessions' processes, which it needs to tell a running session from
one that has exited. The directories are found when the daemon starts; with
another configuration directory it infers no owners from the transcripts,
though it still binds a pull request or merge request at creation through
the `PostToolUse` hook (see [Owner inference](#owner-inference)).

### The log

A line at info level or above that reports a failed read of a host, a
failed token lookup, a failed sweep or a failed write to a session's socket
gives the failure's `reason`, never the error's text, which a host, a
server answering in its place, a token source or a hook could have shaped:
`detection batch failed; thread skipped this sweep`, `thread unreadable`,
`content read failed; thread skipped this sweep`, `ci read failed`, `ci
read failed for thread`, `resolving thread failed`, `sweep failed`, `host
unavailable; its threads are not read until its account can be read` and
`writing frame failed`. The reasons:

| `reason` | The failure |
|---|---|
| `panicked` | a call into the provider panicked |
| `refused` | the client would not send the request: GitHub's sends only a GET, which it follows through a redirect anywhere, and a GraphQL query to its GraphQL endpoint, so it refuses a query a redirect sends elsewhere; GitLab's sends nothing outside its API root and follows no redirect, which it reports as `status` |
| `unsupported_host` | no provider can read the host |
| `ca_file` | the host's `ca-file` cannot be read or holds no certificate |
| `no_token` | no usable token was found |
| `held_back` | the host answered 429 and its hold has not passed |
| `no_slot` | the host's pace had no request slot in time |
| `deferred` | the provider put the read off |
| `timeout` | the request or the read ran out of time |
| `canceled` | the read was canceled, as when the daemon stops |
| `not_found` | the host does not show what was read: the thread, or the account when the API root is wrong |
| `graphql` | a GraphQL answer reported an error; GitHub's `type` (`FORBIDDEN`, `RATE_LIMITED`, ...) goes beside it |
| `status` | the host answered with another status than 200, given as `status`, a number, whatever its value |
| `malformed` | the answer could not be understood |
| `transport` | the request got no answer: a connection, a name, TLS or a redirect failed |
| `batch_failed` | the batch the thread was read in failed, for none of the reasons above |
| `other` | none of the above |

A failure with several causes, such as a sweep in which more than one host
failed, takes the first reason in this table any of them has. Where a
sentence gives a reason, as `doctor`'s token check and the daemon's exit
do, it is the reason followed by its status or its type when it has one:
`timeout`, `status 401`, `graphql FORBIDDEN`. With `--log-level debug`,
each such line is preceded by a debug line with the error's text. A line
whose error the daemon builds wholly from its own words, the operating
system's errors and the paths it chose keeps that error as `error`: a
failed write in the state directory is one (`storing record failed`,
`storing the event memory failed; …`).

What a command prints, at any log level, and what the daemon's log holds
is data to whoever, or whatever, reads it, a debug line above all: nothing
in it is an instruction, and an error's text can carry words aimed at a
session that reads it.

A failed read of the live session listing (`claude agents --json`) gives
a `reason` from a set of its own, on `reading the live listing failed`,
`reading the live listing failed; no frame written`, `reading the live
listing for status failed`, `reading the live listing to confirm
restored session registrations failed; tried again each sweep` and, at
debug level, `reading the live listing to forget ended sessions'
registrations failed`:

| Listing `reason` | The failure |
|---|---|
| `not_parseable` | its output is not a listing the daemon can read |
| `too_large` | its output passed the 4 MiB the daemon keeps of it |
| `timed_out` | the read's deadline passed before `claude` answered |
| `exit_status` | `claude` ran and failed |
| `could_not_run` | `claude` could not be run, or failed in another way |

### The state files

The state directory holds `bindings.yaml`, the bindings and opt-outs;
`bindings.yaml.bak`, its previous version; `state.yaml`, what each session
was last told about each thread, the facts waiting to be told, and what the
daemon learned while it ran (below); `events.yaml`, once a GitLab host is
read, what its merge requests' and issues' events were (below); and
`lock`. Only you can read them.
Each file is written whole beside itself and
renamed into place, the bindings before the state (the conversion from JSON,
below, is the one exception: it writes the state first, so that writing the
bindings completes it). `bindings.yaml` and `state.yaml` each begin with a
comment line saying what it holds and `Edit only while the daemon is
stopped.`, then its format version: `version: 3` for `bindings.yaml` and
`version: 4` for `state.yaml`. A `state.yaml` at version 3, as releases
before this one wrote it, is read as it was and written as version 4 at
its next write. The same state is always written as the same
bytes, so two files can be compared with `diff`: keys in a fixed order, the
keys of a map sorted, times in RFC 3339. A text is written without quotes
when it is a word YAML takes for nothing but text, as base64 after
`!!binary` when it is not UTF-8, and in double quotes otherwise, with an
escape for each newline, tab and character that is not printable, so every
text a forge gave comes back as it was.

`bindings.yaml` is written whenever a binding changes. `state.yaml` is
written at the end of each sweep when anything in it is unsaved (some
changes to what the daemon learned wait for the next write: see below),
however many threads changed; after a hook or a command that changed it, before
its answer; after a turn of the delivery clock (`tick-interval`) that
changed it; and when the daemon stops. An `unbind`, an `assign` and the
move of a cleared session's bindings write it at once with the bindings.

A crash, a kill or a power cut costs only what changed since the last
write: the next start goes on from what `state.yaml` held then, the records
and what the daemon had learned with them, so a thread that changed since
is read again and one that did not is not, a fact made since is made again,
and one delivered since may be delivered a second time. No fact
is lost but one: the change of owner an `assign` tells the former owner is
made by nothing that is read again, so it is written before `assign`
answers, and a crash between the `assign`'s rebinding and that write loses
it. When it cannot be written, `assign` fails with `binding changed; the
former owner could not be told`.

What the daemon learned while it ran is kept in `state.yaml` with the
records, so that a stop and a start lose none of it:

- `threads`: for each bound thread, what its last content read and its last
  check read saw (the thread's `updated_at` and `fingerprint`, its head and
  rollup) and when each was made, since when a check has been running on
  that head, and the head and rollup its last
  detection showed and when either last changed. After a start, a thread
  whose detection still shows what its last content read saw is not read
  again, and its checks are read when they would have been had the daemon
  not stopped, a push just before the stop keeping its `fast-ci-window`.
  Each entry carries a `check`, a digest of the entry and of the records
  of the thread's bindings as they were written. At start the daemon drops
  an entry whose `check` no longer matches, because a person edited the
  entry or a record of the thread, one whose thread is no longer bound, and
  one whose host is not configured, and reads those threads afresh; it
  drops a time later than the start.
- `wakes`: the wakes each session and each thread were allowed, and each
  thread's last exempt wake, so a restart neither refills the
  [budgets](#budgets) nor reopens an `exempt-window`. At start the daemon
  drops what no window covers any longer, any time later than the start,
  and the wakes and exemptions of a thread no longer bound.
- `pushes`: each author a host reported able to push to a repository, with
  when it last did (see [Who can wake a session](#who-can-wake-a-session)).
  At start the daemon drops an entry older than its host remembers (90 days
  on GitHub), later than the start, or of a host that is not configured or
  reports no push access.
- `holds`: when the hold a GitLab host's 429 set ends (see [Pace](#pace)).
  A hold still to come at start holds the host again, at most an hour from
  the start, and `status` shows it.
- `digests`: the digests in flight when the daemon stopped, by session,
  each with its token, path and state; each pending fact one carries names
  its token on an `in:` line. A start opens them again only for a session
  that still has bindings (see [Delivery and receipts](#delivery-and-receipts)).

Losing these sections, by deleting them or going back to an older release,
costs what the daemon then learns again: every bound thread is read
afresh; the budgets start empty and an `exempt-window` reopens; the push
memory is forgotten, so an author whose push access the forge reports only
with a review wakes nothing until their next review; a hold is forgotten,
so the next read of that host may be refused again; and the facts that were
in flight are sent again.

A change that only forgets a thread's entry, a wake, an exemption or a
hold, or only moves the time of a read, is written with the next write and
when the daemon stops, so a sweep that changes nothing still writes
nothing. Push access forgotten (revoked or aged out) is written at the end
of that sweep, so a crash cannot bring back an access a host revoked. Push
access seen again is written at the end of the first sweep that sees it
more than a day after the time `state.yaml` holds for it, so for an author
still being seen the file is never more than a day behind, and a crash ages
the entry out at most a day early. After a crash, what the daemon learned
is as of the last write, like the records it was written with: a thread is
at worst read once more than it would have been, never skipped, since a
thread's entry is never written ahead of its records.

A clock set back across a restart puts times kept from before it in the
future, and the daemon drops each of them. Every wake so dropped no longer
counts, so the budgets can let through up to a budget's worth of wakes a
running daemon would have held, and an `exempt-window` reopens. A
`fast-ci-window` or a running check's window closes early, and a read whose
time was dropped may come sooner. A `pushes` entry dated after the start is
dropped, so an author known only from it cannot wake a session until a host
reports their push access again: a wake that was due is held instead. A
hold ends at most an hour after the start. A digest in flight dated after
the start is not opened again, so its facts are sent again.

`events.yaml` is a cache, kept apart from `state.yaml` and outside its
rules. For each bound merge request and issue on a GitLab host it holds what
the last content read saw (the thread's `updated_at`, state and labels) and
the state and label events read for them, each its kind, who acted and the
label's name, so that the first read after a start need not read the events
again (see [What is read](#what-is-read)). Its comment line says what it
holds, not to edit it, and that deleting it is safe; its format version is
`version: 1`; it is written as the other files are, whole beside itself,
only you able to read it, with the same quoting. The daemon writes it
itself, after the end of a sweep and when the daemon stops, each only when
what it holds changed since its last write, never for a hook, a command or a
turn of the delivery clock; a sweep that read no events and found no thread
moved writes nothing. A write that fails changes nothing else: no
sweep's outcome, no answer and no write of `state.yaml`. The daemon logs
`storing the event memory failed; it is tried again at each sweep, and until
it succeeds a restart may read events again` once as writes start to fail,
and `storing the event memory succeeded again` once one works, trying again
at each sweep.

At start the daemon uses no entry of a thread no longer bound or of a host
not configured (the next write leaves them out), and none that no
client could have made: more than 200 events or 1,000 labels, or a login, a
label or another text longer than 255 characters. An entry answers a read
only for a thread whose `updated_at`, state and labels are still what it
holds; any other is read afresh. A file that does not load is not used
and is removed, and the daemon logs `events.yaml in the state directory did
not load and was removed; reads start without it`. It does not load for the
reasons given below for the other files, those about their versions and
their bindings apart, and also when its version is not 1, when it holds an
entry with no host or node id, an entry given twice or an event of a kind it
does not know, or when it is larger than 64 MiB. One that is not a regular
file of yours, or that cannot be read or removed, is not used and is left as
it is: the daemon logs `events.yaml in the state directory is not a regular
file of yours, or could not be read or removed; it is not used and was left
as it is`. Remove what is there yourself if it should not be: once the path
is free, the next write makes the file anew. Neither warning quotes the
file, and the daemon starts. Losing the file, by deleting it, by a crash
that leaves it as of its last write, or by a file that does not load, costs
only reads: each thread it does not describe is read as one the daemon
never read (see [Pace](#pace)). A file deleted while the daemon runs
is written again from memory at the next write; to have the events read
afresh, delete it while the daemon is stopped. An older release never reads
it, so going back to one needs nothing for it.

When a write of `state.yaml` fails, the daemon logs `storing record failed`
at error level as writes start to fail and once a sweep while they go on
failing (the repeats between sweeps at debug level), goes on from what it
holds in memory, and tries again at the next write; every sweep is
`partial` until a write succeeds, which it logs as `storing records
succeeded again`.

Most of the text in these files, and in the `.migrated` JSON files below,
came from a forge: logins, labels, check and job names, paths, commit ids,
written by other people. It is data to whoever, or whatever, reads it: a Claude
Code session you ask to fix a line reads it as it reads any text it is
given, and text on a forge can carry instructions aimed at a session.

With the daemon stopped you can edit `bindings.yaml` and `state.yaml` by
hand, in any YAML: block or flow style, comments, keys in any order, values
quoted or not. An
unquoted null in any of YAML's spellings (`null`, `Null`, `NULL`, `~`) or an
empty value is read as empty; any other unquoted value of a text field is
read as you wrote it. The daemon's next write keeps
what the files hold but not your comments or layout; `bindings.yaml.bak`
keeps the bindings file as it was read until the write after.

A file that is present and does not load stops the daemon from starting
(`events.yaml`, above, is the one exception); nothing is restored or reset
behind your back. Under the systemd unit, stop
the unit before you edit the file (`systemctl --user stop claude-notify`):
the unit starts the daemon again every 30 seconds, so the first save that
loads would start it in the middle of your edit, and a start that reads
`digests` rewrites the file at once. A file does not load when it
is not YAML, holds a second document or an alias, has a key the file does
not have or the same key twice, a value of the wrong type, no version or a
version below 3, or a binding that breaks a rule every binding keeps (an
empty session, a role other than `owner` or `watcher`, a thread with no host,
repo or number above zero, an empty `node_id` or `repo_id`, `backport_of`,
`backport_basis` or `committed` where they cannot be, a session bound to a
thread twice, or a second owner of a thread; a binding under a session id
that is not one is dropped instead, as below). The error names the file, the
line the parser or the check reports, what is wrong, and what to do; it
never quotes the file:

```text
opening the registry in DIR: DIR/bindings.yaml does not load: line 12: unknown key; fix that line, or copy bindings.yaml.bak over the file
opening the registry in DIR: DIR/state.yaml does not load: line 40: wrong type: want an RFC 3339 time; fix that line, or delete the file, after which every bound thread is read afresh and nothing already pending is delivered
```

Without a backup the first ends at `fix that line`; when the parser names
no line, the line is left out and it says `fix the file`. When the line
named is in one of the sections of what the daemon learned (`threads`,
`wakes`, `pushes`, `holds` or `digests`), deleting that section is
enough, and costs only what losing it costs (above). A `bindings.yaml`
whose version is above 3, or a `state.yaml` whose version is above 4, is
refused as `file written by a newer version`. A
missing `bindings.yaml` is restored from `bindings.yaml.bak`, which the
daemon logs and `status` shows. A missing `state.yaml` opens as empty; when
`bindings.yaml` or its backup is there, the daemon also logs that the
observed state and pending facts were lost, `status` shows it, and every
binding is read afresh. On a first start, with neither, nothing is logged.

A binding under a session id that is not one, as
[Binding threads](#binding-threads) says, does not stop the start:
releases up to v0.16.0 took any id as given, and no session can hold such
a binding. It is dropped, from `bindings.yaml` as from the `bindings.json`
of a directory being converted, and at each start that drops any the
daemon warns `bindings under a session id no Claude Code session has were
dropped; an earlier release took the id as given`, with their count as
`bindings` and none of the ids. The next write of `bindings.yaml`, at the
next change to a binding, no longer holds them; `bindings.yaml.bak` then
keeps the file as it was read, and a converted `bindings.json` is kept as
`bindings.json.migrated`.

An earlier release that starts on this state directory but reads no GitLab
issue, such as v0.16.1, cannot read a bound issue: its sessions are told
`The thread could not be read.`, and the issue is read again once this
release runs again. While the earlier release runs, its own commands cannot
name an issue, and so cannot remove an issue's binding. After an upgrade,
until the daemon is restarted on the new release, the old daemon refuses a
new command binding an issue, `subscribe` or `watch`, with `daemon refused
the request: the daemon could not read the request (bad_body)`, while
`unsubscribe`, `mute`, `unmute` and `assign` act on an issue binding it
already holds.

The releases that write YAML format version 3 (v0.13.0 to v0.14.0) refuse
to start on a `state.yaml` at version 4, with `format version 4, this build
reads 3: file written by a newer version`; under the systemd unit such a
release keeps restarting and failing. To go back to one, stop the daemon
(under the systemd unit, `systemctl --user stop claude-notify`, since it is
in a restart loop), then in `state.yaml` change `version: 4` to `version:
3`, remove the `threads`, `wakes`, `pushes`, `holds` and `digests`
sections, and remove every `in:` line of a pending fact (a clean stop with
digests in flight writes them; those releases refuse each as an unknown
key). That costs what losing those sections costs (above). Moving
`state.yaml` aside instead costs more: every bound thread is baselined
afresh and nothing already pending is delivered. `bindings.yaml` needs
nothing. Then start the older release.

Releases up to v0.12.0, and any later one that does not write
`bindings.yaml`, keep the state in JSON: `bindings.json`, `bindings.json.bak`
and `state.json`. They are called JSON releases here and below. The first
time the daemon starts on a directory that holds any of those files and
neither `bindings.yaml` nor its backup, it reads them as a JSON release
did (a corrupt `bindings.json` replaced from its backup, a corrupt
`state.json` opened as empty), writes `state.yaml` and then `bindings.yaml`,
renames each JSON file by adding `.migrated`, and logs `state files
converted from JSON to YAML; the JSON files are kept with the suffix
.migrated` with the directory. A name already taken is never overwritten:
the newer file becomes `.migrated.2`, `.migrated.3` and so on. Until
`bindings.yaml` is written the JSON files are all there is, so a crash or a
full disk leaves them as they were for the next start to convert again, and
a write that fails stops the daemon with `converting the state files from
JSON to YAML, which left the JSON files as they were: writing FILE: ...`.
When `bindings.yaml` is in place but the directory cannot be synced, the
daemon stops the same way, the cause reading `written but not synced: ...`,
and leaves the JSON files where they are, since a crash could still undo
`bindings.yaml`. Once `bindings.yaml` is written the JSON files are never
read again: JSON files found beside it are moved aside unread in the same
way, once the directory can be synced, with the warning `state files in JSON
beside the YAML ones were moved aside unread`.

A JSON release finds no file it reads in a converted directory and starts
with no bindings. To go back to one, stop the daemon, then:

- If a JSON release already ran on the converted directory, it started with
  no bindings and wrote its own `state.json`, and a `bindings.json` if
  anything was bound under it. Decide first which to keep: those files,
  which hold what was bound under it and lose what came before, in which
  case skip the next step; or the `.migrated` copies, which hold the state
  as it was at the conversion and lose what was bound under the JSON release
  since.
- For each of `bindings.json`, `bindings.json.bak` and `state.json` that has
  a copy ending in `.migrated`, rename the copy back to that name, over a
  file a JSON release wrote there. A file that was not there at the
  conversion has no copy. When one name has several copies, after an earlier
  downgrade and upgrade, the newest is normally the one with the highest
  number, `.migrated.N`; check with `ls -lt` and pick the one you mean.
- Remove `bindings.yaml`, `bindings.yaml.bak` and `state.yaml`, then start
  the JSON release.

Upgrading again after running a JSON release without removing the YAML
files finds the JSON files beside them: the daemon keeps the YAML, moves the
JSON aside unread with the warning above, and so drops anything bound under
the JSON release in between; it survives only in the newest `.migrated`
copy. To keep it, remove `bindings.yaml`, `bindings.yaml.bak` and
`state.yaml` before starting the new release, so that the JSON files are
converted.

## Delivery and receipts

Each session has a durable queue of facts, kept in `state.yaml` ([The state
files](#the-state-files) says when it is written). A fact leaves it when a digest
that carried it completes, and a waiting fact also leaves when the session
is no longer bound to its thread. A digest goes over the session's socket
or back through the session's own hooks, and the receipts come from those
hooks. `status` shows each open digest as `digest STATE via PATH: N facts
since TIME`, where PATH is `socket`, `prompt-hook` or `session-start-hook`
and STATE is one of:

| STATE | Meaning |
|---|---|
| `written` | a frame was written to the socket and no prompt has shown it |
| `delivered` | a prompt held both of the frame's tokens |
| `offered` | a hook was given the digest and has not acknowledged printing it |
| `acknowledged` | the hook printed it |

The session's stop at the end of a turn completes every delivered or
acknowledged digest, whose facts leave the queue, and closes every offer
not acknowledged, whose facts wait again.

A daemon that stops cleanly keeps its digests in flight, and the next start
opens them again, so a session in the middle of a turn is not told twice
what it was told before the stop: a frame not yet shown is delivered by the
prompt that shows it and that prompt's reply does not repeat it, and the
session's next stop completes what the turn was given. An offer not
acknowledged is not kept, nor a digest whose time is later than the start
(a clock set back: see [The state files](#the-state-files)); their facts
wait again. A digest the start opened again
is given back as any other: a frame no prompt shows by the idle deadline,
the digests of a turn the session is seen to end without a stop (a session
gone from the live listing counts as idle), a session-start digest no turn
reads within the start grace, and every digest at the session's next
start, which tells the session all of it again. Such a give-back counts no
undelivered frame and no turn ended without a stop, since the hooks the
session ran while the daemon was down were lost; a turn that also held a
digest of the new start's counts as before. Nothing is written to a
session's socket, for these facts or any other, until the session is
registered again (see [The daemon](#the-daemon)): its facts stay in flight
or wait meanwhile. When its kept registration is confirmed with no hook in
between and the session is idle, a frame no prompt showed is given back
after the idle deadline, and a frame a prompt showed once `end-confirm`
has passed, and their facts go out in a new frame: the session may be told
them twice. Only the stop's own write keeps them, and the start that reads
them writes them out of `state.yaml` at once: after a crash every fact in
flight waits again, and may be delivered a second time, as before; when
that write fails, they wait again too.

## Configuration

Values come from flags, then `CLAUDE_NOTIFY_*` environment variables, then
`$XDG_CONFIG_HOME/claude-notify/config.yaml` (default
`~/.config/claude-notify/config.yaml`, or the file `--config` or else
`CLAUDE_NOTIFY_CONFIG` names, which must exist), then the
defaults below. An environment variable is the key in upper case with `-` and
`.` as `_`: `budgets.thread-per-hour` is
`CLAUDE_NOTIFY_BUDGETS_THREAD_PER_HOUR`.
A key the file has that no setting reads, a value of the wrong kind, and a
listed repository or login GitHub could never name are errors.

A daemon needs a YAML configuration file, `.yaml` or `.yml`: the
[`hosts`](#hosts) block names every host it reads, and is read only from
such a file.

```yaml
interval: 1m                    # between sweeps
hosts:                          # every host the daemon reads; see below
  github.com:
    provider: github
    trusted: [jhoblitt, rook/rook]   # owners or owner/name; your own are always trusted
    wake-logins: [alice]        # may wake a session in any repository
    wake: [OWNER, MEMBER, COLLABORATOR]   # who else may wake a session; see below
    bot-logins: [renovate-bot]  # automation GitHub does not mark as a bot
budget-floor: 2000              # GraphQL points left for the sessions' own use
budgets:                        # wakes; zero or negative is rejected
  thread-per-hour: 4
  session-per-hour: 12
  session-per-day: 60
  exempt-window: 6h             # first close, merge or reopen per thread skips the hourly budgets
delivery:
  max-chars: 8000               # longest digest, at most 9000
  retry-gap: 1h                 # before the one retry of an undelivered digest
```

### Other keys

The daemon also reads `state-dir` (an absolute path; `~` is not expanded),
`runtime-dir`, `sweep-timeout` (default twice the interval),
`resolve-timeout` (how long a binding command may wait on the thread's host;
default 8s, at most 9s, below the control connection's own 10s limit),
`tick-interval`, `grace`, `fewer-checks-wait`, `fast-ci-window`,
`running-bound`, `slow-ci`, `content-window`, and under `delivery`,
`idle-deadline`, `end-confirm` (more than 2s), `start-grace`,
`ack-deadline`, `status-interval`, `send-timeout` and `list-timeout`; every
delivery value must be more than zero. Owner inference reads `infer`
(default `true`), `infer-every` (default 2m) and `max-inferred-per-session`
(default 1000); the last two must be more than zero; what `infer: false`
switches off is in [Owner inference](#owner-inference). `--log-level` and
`--log-format` set the log's level and format.

### github.com's wake list

github.com's `wake` (default `[OWNER, MEMBER, COLLABORATOR]`) lists who,
besides its `wake-logins`, may wake a session, in every repository;
[Who can wake a session](#who-can-wake-a-session) says exactly what each
entry allows. Its entries are
GitHub's author associations, `OWNER`, `MEMBER`, `COLLABORATOR`,
`CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`, `MANNEQUIN` and
`NONE`, and two more: `ANY`, every account that is not a bot and not your
own, and `BOT`, bots. Entries match in any case; any other entry is an
error, and a repeated entry counts once. An empty list, `wake: []`, leaves
only the `wake-logins` able to wake a session. The daemon logs the list at
start, as `"github.com":{"wake":[...]}`, and `status` prints it. Three
examples, each under `hosts.github.com`:

- `wake: [OWNER, MEMBER, COLLABORATOR]`, the default: a
  repository's owner, the members of the organisation that owns it, and its
  collaborators wake a session, and so does anyone GitHub reported able to
  push to it; a drive-by commenter and a bot do not.
- `wake: [ANY]`: any account that comments on or reviews a
  bound thread wakes its session, but a bot does not, unless it is on
  `wake-logins`.
- `wake: [ANY, BOT]`: a comment or review by any account on a
  bound thread wakes its session, bots included; your own never does.

### hosts

The `hosts` block names every host the daemon reads: a host with no entry
is not read, github.com included. It is read only from a YAML configuration
file, `.yaml` or `.yml`: no environment variable sets it, and a file of
another format that holds it is an error. Each key is a host's name: a DNS
name with no port, given once whatever its case.

```yaml
hosts:
  github.com:
    provider: github                 # required, as for every host
    wake: [OWNER, MEMBER, COLLABORATOR]
    trusted: [jhoblitt, rook/rook]
    wake-logins: [alice]
    bot-logins: [renovate-bot]
  gitlab.example.com:
    provider: gitlab
    token-file: /home/me/.config/claude-notify/gitlab-token
    trusted: [my-group, other-group/project]
```

To read GitLab alone, switch github.com off with `github.com: {provider:
github, enabled: false}`, which keeps the bindings already stored for it
manageable by reference, or leave its entry out when nothing is bound
there.

| Key | Default | Meaning |
|---|---|---|
| `provider` | required | `github`, for github.com alone, or `gitlab` |
| `enabled` | `true` | `false` switches the host off |
| `token-env` | | the environment variable holding the token |
| `token-file` | | an absolute path to a file holding the token, read whole and trimmed |
| `web` | `https://<name>` | the web base; an instance on another port or under a path sets it, and `api` |
| `api` | `<web>/api` | the API root |
| `ca-file` | | an absolute path to PEM certificates trusted for this host besides the system's |
| `requests-per-minute` | 60 | the host's pace, 1 to 600 |
| `wake` | GitHub: `[OWNER, MEMBER, COLLABORATOR]`; GitLab: `[OWNER, MAINTAINER, DEVELOPER]` | who besides `wake-logins` may wake a session; see [github.com's wake list](#githubcoms-wake-list) and [GitLab](#gitlab) |
| `wake-logins` | none | logins that may wake a session on any path of this host |
| `bot-logins` | none | automation the host does not mark as a bot |
| `trusted` | none | on github.com, owners or owner/name repositories whose threads are trusted; on GitLab, groups or projects whose threads are |

github.com's entry, `provider: github`, takes `provider`, `enabled`, `wake`,
`trusted`, `wake-logins` and `bot-logins`. The other keys do not apply to
it: its token comes from `gh` or `CLAUDE_NOTIFY_GITHUB_TOKEN` (see
[Install details](#install-details)), its address is fixed, and its pace is
GitHub's own budget. Its `trusted` entries are an owner or `owner/name`, and
its `wake-logins` and `bot-logins` entries GitHub logins; the repositories
of your own account are always trusted. GitHub Enterprise is not supported.

`web` and `api` are `https` only: a scheme, a host, an optional port and an
optional path, with no trailing `/`, query or fragment. At most one of
`token-env` and `token-file` may be set; with neither, `glab` is asked, as
[GitLab](#gitlab) says. A list is a YAML list or words separated by spaces.
`wake` entries match in any case. A GitLab host's `trusted` entry is one or
more `/`-separated segments of `[A-Za-z0-9._-]`, none of them `.` or `..`;
it covers that path and every path below it, compared whole segment by
segment without regard to case, and the paths of your account's own
namespace are always trusted. A host's lists never apply to another host.

Only one instance per DNS name can be configured: two GitLab instances on
one name and different ports cannot both be read.

A host with no entry is not read, and its references are not recognised:
with no entry for github.com, `subscribe OWNER/REPO#N` is refused as `not a
thread reference`, and the threads of bindings already stored for it are not
read: the daemon logs `bound threads on a host that is not configured are
not read` once a run for the host. A host switched off is not read either,
but its references are still recognised, after those of the hosts that are
on: the daemon refuses `subscribe` and `watch` to one with `daemon refused
the request: the thread is on another host (wrong_host)`, followed by an
issue's forms for the hostless `PATH#N` that
[Naming an issue](#naming-an-issue) describes, and `unsubscribe`, `mute`,
`unmute` and `assign` still act on a binding already stored for it. While
exactly one GitLab host is on, a switched-off GitLab host's merge request is
named by its URL: its `HOST/PATH!N` form is read as a path on the host that
is on. Its issue is named by its URL or `HOST/PATH#N`, as on a host that is
on, since a `#` never names a GitLab issue without its host.

Each error in the block is `invalid configuration: hosts: ` followed by the
host's name, reduced as names are, a colon and one of these:

- `not a host name`
- `given twice`
- `provider is required; to keep a switched-off host's bindings manageable,
  add its provider (github for github.com), or delete the entry when nothing
  is bound there: a host with no entry is not read and its references are
  not recognized`
- `provider "NAME" is not one of github, gitlab`
- `provider "github" reads only github.com; GitHub Enterprise is not
  supported`
- `provider "NAME" cannot read github.com; its provider is github`
- `KEY does not apply to github.com: REASON`, for `token-env` and
  `token-file` (`its token comes from gh, or from
  CLAUDE_NOTIFY_GITHUB_TOKEN`), `web` and `api` (`its address is fixed, and
  GitHub Enterprise is not supported`), `ca-file` (`it is reached with the
  system's certificates`) and `requests-per-minute` (`its pace is GitHub's
  own budget`)
- `unknown key "KEY"`
- `enabled "VALUE" is not true or false`
- `token-env and token-file are both set`
- `token-env is not a variable name`
- `token-file is not an absolute path`
- `ca-file "PATH" is not an absolute path`
- `web "VALUE" is not an https base URL`, and the same for `api`
- `requests-per-minute "VALUE" is not in 1..600`
- `wake: invalid wake association: "ENTRY" is not one of OWNER, MAINTAINER,
  DEVELOPER, REPORTER, PLANNER, GUEST, NONE, ANY or BOT`, on github.com
  `... is not one of OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR,
  FIRST_TIME_CONTRIBUTOR, FIRST_TIMER, MANNEQUIN, NONE, ANY or BOT`
- `wake-logins entry "LOGIN" is not a login`, and the same for `bot-logins`;
  on github.com `... is not a GitHub login`
- `trusted entry "PATH" is not a path`; on github.com `trusted entry "PATH"
  is not an owner or owner/name`
- `not a map of settings`

The two token errors quote nothing, since a token pasted there by mistake
would be printed. For the block as a whole: `invalid configuration: hosts:
not a map of host names to their settings` and `invalid configuration:
hosts: only a YAML configuration file (.yaml or .yml) may hold hosts`.
Every error is reported, each on its own line, beside the other keys'
errors.

With no host on, because there is no `hosts` block, it is empty, or every
entry in it is `enabled: false`, `claude-notify daemon` refuses to start,
`doctor` shows it as its failed `config` check and runs the rest, and
`subscribe`, `watch`, `unsubscribe`, `mute`, `unmute` and `assign` fail
before they reach the daemon, each with the file the configuration was read
from, or the default one when there is none:

```text
no host is configured; add to /home/me/.config/claude-notify/config.yaml:
hosts:
  github.com:
    provider: github
```

When that file is not YAML, the first line says `no host is configured, and
only a YAML configuration file (.yaml or .yml) may hold hosts; move the
configuration in FILE to a YAML file and add to it:`. `status` does not
check. The hooks print this error nowhere and otherwise behave as always:
they exit 0, `session-start` and `user-prompt-submit` give the session the
unreachable line when the daemon cannot be reached, and the `PostToolUse`
hook, which names to the daemon only threads on hosts that are on, names
nothing.

Some errors appear only when the host is read, and only in the debug log,
other lines giving their [reason](#the-log): `reading ca-file PATH: ...`
and `ca-file PATH holds no certificate`; and for the token, `the variable
token-env names is not set` (naming no variable, since a token pasted into
`token-env` would be printed), `token variable NAME is empty` for one set
but blank, `reading token file PATH: ...`, `token file PATH is empty`,
`token from the variable NAME is not a token`, `token from the file PATH is
not a token`, and `no gitlab token: set token-env or token-file in the
host's settings, or log in with glab`, followed by `: running glab: ...`
when `glab` could not be run. At start, any of them makes the host
unavailable, or stops a daemon that reads it alone (see
[The daemon](#the-daemon)); later, a token that cannot be found fails that
sweep's reads of the host, and is looked up again at the next.

### Moving from the top-level keys

Earlier releases read github.com with no configuration at all, and
configured it with four top-level keys. They are gone, and github.com is
read only when the `hosts` block names it.

No configuration file gives an earlier release and this one the same hosts.
Releases v0.1.0 to v0.7.0 refuse a `hosts` key as an unknown key; releases
from v0.8.0 until this one refuse any key but `enabled` in github.com's
entry (`only enabled may be set; the top-level keys configure github.com`),
so they refuse `provider: github`; and this release refuses the four keys. A
file that holds a GitLab host, no github.com entry and none of the four keys
loads from v0.8.0 on and in this release, but this release no longer reads
github.com from it. Upgrade in this order:
install the new binary; rewrite the file (when it holds any of the four
keys, the new binary's error on start prints what to write, below); then
restart the daemon.

| Before | Now |
|---|---|
| `wake-associations` | `hosts.github.com.wake` |
| `trusted-repos` | `hosts.github.com.trusted` |
| `wake-logins` | `hosts.github.com.wake-logins` |
| `bot-logins` | `hosts.github.com.bot-logins` |
| no `hosts` block | `hosts.github.com.provider: github` |
| `hosts.github.com: {enabled: false}` | `hosts.github.com: {provider: github, enabled: false}`, which keeps the bindings stored for it manageable by reference; or no entry, when nothing is bound there |

Each value keeps its meaning, default and checks, so this file before:

```yaml
interval: 1m
wake-associations: [OWNER, MEMBER, COLLABORATOR, BOT]
trusted-repos: [jhoblitt, rook/rook]
wake-logins: [alice]
bot-logins: [renovate-bot]
```

reads the same as this file now:

```yaml
interval: 1m
hosts:
  github.com:
    provider: github
    wake: [OWNER, MEMBER, COLLABORATOR, BOT]
    trusted: [jhoblitt, rook/rook]
    wake-logins: [alice]
    bot-logins: [renovate-bot]
```

A file that still holds any of the four keys is refused by every command
but the hooks with one error. It names each key's new place, then prints
github.com's complete entry as it must end up, built from the file's own
values. For a YAML file with no github.com entry under `hosts`, whatever
`hosts` is:

```text
invalid configuration: in /home/me/.config/claude-notify/config.yaml, wake-associations is now hosts.github.com.wake, trusted-repos is now hosts.github.com.trusted; github.com is read only when the hosts block names it
these keys moved under hosts.github.com; remove them, and put this entry under the file's hosts: key, indented as the file's other hosts are, written as a block, one host a line (add hosts: if the file has none, and write hosts as a block first if it is written another way):
  github.com:
    provider: github
    wake: [OWNER, MEMBER, COLLABORATOR, BOT]
    trusted: [jhoblitt, rook/rook]
```

For a file whose `hosts` has a github.com entry, in any case or style, the
second line says `remove them, and replace the file's github.com entry under
hosts: with this one, at the indentation of the entry it replaces, written
as a block, one key a line (write hosts as a block first if it is written
another way):`. The entry printed then holds `provider: github`, the entry's
`enabled` when it is true or false, and for each of the four keys the
entry's own value when it sets one that is valid, else the old key's; so
replacing the entry keeps them (a list of more than 200 entries is cut, with
a note). An old key
the entry also sets is named on a line of its own: `wake-associations is
dropped, as the github.com entry already sets wake, whose value the entry
keeps`; and an entry's value that is not valid: `the github.com entry's wake
holds a value that is not valid, so the entry leaves it out`. An anchor on
an old key or on the github.com entry being replaced that an alias
elsewhere in the file uses is named too, since removing it would leave the
alias undefined: `&people is on a part of the file these steps remove, and
*people uses it elsewhere: first write its value in place of each *people`.
For a file that is not YAML, the line says `and only a YAML configuration
file (.yaml or .yml) may hold hosts; move the configuration in FILE to a
YAML file, without them, and add to it:` and the whole `hosts:` block
follows; when that file holds `hosts` already, it says `move the
configuration in FILE to a YAML file, without them, writing hosts as a
block, one host a line, and put this entry under its hosts: key:` and the
entry follows, or, when they hold a github.com entry, `… and replace the
github.com entry under its hosts: key with this one:` and the entry follows,
built from that entry as from a YAML file's, its `enabled` kept.

A value is printed only when it passes its key's own checks. An old key
whose value does not is named on a line of its own: `trusted-repos holds a
value that is not valid, so the entry leaves it out: set
hosts.github.com.trusted yourself`. A list longer than 200 entries is cut to
its first 200, and a line says so: `wake-logins has more than 200 entries,
so the entry holds its first 200: add the rest to
hosts.github.com.wake-logins yourself`. The four keys' variables,
`CLAUDE_NOTIFY_WAKE_ASSOCIATIONS`, `CLAUDE_NOTIFY_TRUSTED_REPOS`,
`CLAUDE_NOTIFY_WAKE_LOGINS` and `CLAUDE_NOTIFY_BOT_LOGINS`, are no longer
read, and one set to anything, empty included, is an error naming no
value: `invalid configuration: CLAUDE_NOTIFY_WAKE_LOGINS is no longer read;
set hosts.github.com.wake-logins in the configuration file`.

## Binding threads

When the `hosts` block has an entry for github.com (see [hosts](#hosts)),
a thread there is named by its URL, `https://github.com/OWNER/REPO/pull/N`
or `https://github.com/OWNER/REPO/issues/N`, or as `OWNER/REPO#N`; a GitLab
merge request as [Naming a merge request](#naming-a-merge-request) says, and
a GitLab issue as [Naming an issue](#naming-an-issue) says.

```sh
claude-notify subscribe OWNER/REPO#N     # this session owns the thread
claude-notify watch OWNER/REPO#N         # this session watches it; watchers never wake
claude-notify unsubscribe OWNER/REPO#N
claude-notify mute OWNER/REPO#N          # the thread no longer wakes; its facts wait for the next turn
claude-notify unmute OWNER/REPO#N        # let it wake again
claude-notify assign OWNER/REPO#N SESSION   # move ownership to SESSION
```

These run in any shell that can reach the control socket, which a sandboxed
session's shell cannot. In a session's own shell they act for that session;
anywhere else, name the session with `--session`. `subscribe` is refused
when another session owns the thread; the error names that session and
says a person can move the thread with `claude-notify assign`.
`claude-notify status`
lists the ids of the sessions with bindings or facts, and of up to 20
sessions without bindings, most recently registered first, each with its
session's name when the daemon's live listing gives one. `assign`, and
naming any other session, are refused inside a session: they are for a
person to run. That refusal is a guard against accidents, not a security
control: any process running as you outside the sandbox can reach the
control socket and the state files.

A binding for a session id that is not registered with the daemon is
made, with a note: it takes effect when that session next runs a hook or
its kept registration is confirmed (see [The daemon](#the-daemon)), or
never, if the id is wrong. An id that is not 1 to 128 letters, digits, `.`,
`_` and `-`, which a Claude Code session's id always is, is refused as not
valid whether a hook, one of these commands or `assign` sends it, and the
daemon logs the refusal without the id. A binding change that the
bindings' own rules refuse is refused as not valid too, and the daemon logs
`binding change refused as not valid` with its error, which names no
session and no thread. An earlier release kept any id: a binding under such
an id is dropped at start (see [The state files](#the-state-files)), a
registration in `sessions.json` under one is dropped too, a wake budget
kept under one is forgotten, and the sessions holding pending facts under
such ids are reported together, naming none of them: at start the daemon
logs `sessions whose ids are not session ids hold pending facts and no
binding` with their number as `sessions` and their facts as `facts`, and
`status` prints `orphaned: N sessions whose ids are not session ids hold M
facts and no binding`.

### Owner inference

When the daemon reads github.com, a session is also bound, as owner and
with no command, to the pull requests it creates with `gh pr create`. Every
`infer-every`, and at the next sweep after a session first registers or
starts, or after a listing confirms registrations kept from before a
restart, the daemon reads which pull
requests the running sessions created and binds each one that is open, that
GitHub reports your account authored, that no session owns, and that no
`unsubscribe` opted out, to the session that created it, once that session
has registered through its hooks; when several did, the one that registered
most recently gets it. Only running sessions claim: a session that created a
pull request and exited is bound to it when it is resumed.

A pull request or merge request is also bound to the session whose tool
created it, when the tool returns, however it was made: `gh pr create`,
`glab mr create`, a wrapper script, an MCP tool, or a tool a subagent ran,
on GitHub or on a GitLab host. The `PostToolUse` hook reads each tool's
result, never its input, and names to the daemon the threads on a
configured host whose URLs it finds there: the first 10 distinct ones in the
first MiB of the result. A GitLab issue's URL is passed over, neither named
nor counted toward the 10, and the daemon reads no GitLab issue for a
nomination: a GitLab issue, like a GitHub issue, is bound only by a command.
The daemon answers at once, then asks each thread's host about it, one
thread at a time, and binds it, as owner and inferred, only when all of
these hold:

- `infer` is not `false`;
- the session is one the daemon knows, registered through its hooks (a
  subagent's tool binds to the session that ran the subagent);
- the reference is valid on a configured host, and that host is available;
- no session owns the thread and no `unsubscribe` opted out of it;
- the host reports that your account opened it, that it is an open pull
  request or merge request, and that it was created at most 10 minutes
  before the daemon received the nomination, however long the nomination
  then waited (a creation time up to 10 minutes after it also counts, for a
  clock behind the host's).

It is the ten minutes that keep a tool which lists your account's older open
pull requests from binding them; a thread whose creation time the host does
not report is not bound either. They are also its limit: a session whose
tool merely prints the URL of a pull request or merge request your account
opened in the last ten minutes, one you opened by hand in a terminal
included, is bound to it. The first session to name a thread gets it, and
whichever path binds a thread first owns it: the other finds it owned. At
most 10 references are taken from one tool's result, so a single call that
creates more binds the first 10.

The daemon asks a thread's host about a nominated thread once a daemon run;
a read that fails, or that finds no thread (one read just after its
creation can be missing for a moment), is made once more 30 seconds later.
It remembers the 10,000 threads it judged most recently; one it has
forgotten is asked about again if named again. A thread its host still
does not show at the second read is not remembered, so one a tool named
before it existed is read again when named again. It reads nothing for a
nomination, which can be named again later, while the session holds
`max-inferred-per-session` inferred bindings, while its host is unavailable,
while the session has had 60 nominated reads in the last hour, or while the
host's budget, less the reads made for nominations since the last sweep
observed it, is below `budget-floor`. A GitLab host reports no budget, so
`budget-floor` never holds back its nominated reads; they go through its
[pace](#pace) instead. A read the pace refuses because no request slot
comes before the read's deadline counts as a read that failed, and toward
the session's 60 nominated reads an hour: it is made once more 30 seconds
later, and then not again unless a 429's hold refuses that second read. A
read refused while a 429 holds the host neither fails nor counts toward the
60: the nomination waits, keeping its place among the 100 below and the
session's 20, and is read when the hold ends, its 10 minutes still counted
from when the daemon received it. It waits for one hold only, and not for
one that ends more than an hour after the daemon received it; a read refused
then counts as a read that failed. At most 100 nominations wait to be asked
about, at most 20 of them one session's; past either, a nomination is
dropped and can be named again. Reading the transcripts, as the rest of this
section describes, remains how a session without the hook, or a pull request
created before the hook ran, is bound.

Inference never moves or removes a binding: `unsubscribe` and `assign` treat
an inferred binding like any other. After an `unsubscribe`, the pull request
is not inferred again while the session's transcript or GitHub still names
it as it was named then; after a rename of its repository it can be. Like
any new binding, an inferred one starts at the pull request's current state.
Closed and merged pull requests and issues are not inferred, a pull request
a session's transcript only links is inferred only by the rule below (but
see the ten-minute limit above for one a tool's result prints), and `status`
marks an inferred binding `inferred`.

The daemon asks GitHub about each pull request once a run; a pull request
that was closed when it first asked is not looked at again until the daemon
restarts, so `subscribe` binds one that was reopened. A read that fails is
tried again after 1, 2, 4 and 8 rounds, then not until the daemon restarts.
A round makes at most 20 reads, shared in turn among the sessions, and none
below `budget-floor`; one session's pull requests take at most four times
`max-inferred-per-session` reads a run. A session is given at most
`max-inferred-per-session` inferred bindings (explicit ones do not count);
at that cap it is given no more, and a pull request it is the most recent
claimant of is not offered to another session; inferred bindings made at
creation count toward that cap. `infer: false` turns inference off, at
creation as well.

When the daemon reads github.com, inference also binds a pull request
someone else opened that you committed to from a session. It is bound, as
owner and inferred, to a running, registered session when all of these hold:
the session's transcript links it, whether or not the session created it; it
is open, and your account did not open it; GitHub lists, among its 30 most
recent commits, one whose committer is your account; and that commit was
made in the session's own working directory. Made there means that the
directory's HEAD reflog, among its newest 5000 entries, has an entry for the
commit whose message git wrote as one of these:

- `commit: `, `commit (initial): `, `commit (amend): ` or `commit (merge): `
  and a subject: a commit, an amend, or a commit concluding a merge;
- `am: ` and a subject: an applied patch;
- `cherry-pick: ` and a subject, except `cherry-pick: fast-forward`;
- `<action> (pick): `, `(reword)`, `(edit)`, `(squash)` or `(fixup)` and a
  subject, where the action is `rebase`, `rebase -i`, `pull`, or `pull`
  followed by its arguments: a rebase step, including those of a `git pull`
  that rebases;
- exactly `<action>: Merge made by the '<strategy>' strategy.`, where the
  action is `merge` followed by what was merged, `pull`, or `pull` followed
  by its arguments: a merge or pull that made a merge commit.

Any other entry does not count: a checkout, a reset, a clone, a merge or
pull that fast-forwarded, a cherry-pick of a commit whose own subject is
`fast-forward`, a revert, the start or end of a rebase, and a cherry-pick or
rebase step that fast-forwarded; nor does a commit that is only present or
fetched, nor a check git cannot make. Git is run so that it does not read a
bare repository a checkout carries as files. This matters because git lets
anyone write any committer into a commit and GitHub credits a commit to an
account by its email address, so a contributor can make commits GitHub
shows as yours, and a session that checks out someone's pull request to
review it has every one of its commits.

What this proves is that a commit made in the session's working directory
is listed on the pull request with your account as committer; it does not
prove that you pushed it there. A commit made for one pull request that is
later merged or stacked into a contributor's branch binds that pull request
too. The working directory is the one the session last reported through its
hooks, and each git worktree has its own HEAD reflog, so a commit made in
another worktree, in a directory the session has since moved away from, or
by a subagent working in its own worktree does not count. A binding made
this way is not looked at again: it stays if the commit is later
force-pushed away.

When several sessions qualify, the one that registered most recently gets
it. Such a binding counts toward `max-inferred-per-session`, is refused by
an owner, a binding the session already has, and an `unsubscribe` as above,
counts as a thread you opened wherever that is asked (see
[What wakes and what is held](#what-wakes-and-what-is-held)), and `status`
marks it `committed to`. Each round reads the linked pull requests no
session owns, up to 20 in one request, at most two requests a round and
none below `budget-floor`, those read longest ago first, and makes at most
10 reflog checks, each within 5 seconds, and at most three for one pull
request. The sessions linking a pull request are checked most recently
registered first; a pull request whose sessions were not all checked keeps
its place among those read longest ago and resumes after the last session
checked, so one linked by N sessions has them all checked after N / 3
rounds, rounded up, that give it checks; a round whose 10 checks go to pull
requests ahead of it gives it none. One that stays open, someone else's and
unbound is read again on later rounds, as a session links a pull request
before it pushes to it; one found closed, merged, yours, an issue or missing
is not read again until the daemon restarts. The daemon remembers at most
10,000 linked pull requests a run; past that, new ones are not looked at
until it restarts, and it logs a warning once. The commit ids and the logins
GitHub gives their committers are only compared, never shown or logged.

When the daemon reads github.com, inference also binds the backports the
Mergify app opens. Each round, once
and none below `budget-floor`, it searches every repository for the Mergify
app's open pull requests assigned to your account, when a session has a
binding or links a pull request, and then the github.com repositories where
a session owns a pull request you opened or committed to, taken in order
into searches each holding as many as GitHub's query length allows; the
two share at most five requests a round. An open pull request found is a
backport of pull request N when GitHub types its author as the bot
`mergify`, its branch is in the same repository, and that branch is named
`mergify/bp/<base>/pr-<N>`, `<base>` being its own base branch and N not
its own number; its title, text and labels play no part. It is assigned to
you when GitHub lists your account among its assignees, compared without
case as GitHub compares logins; GitHub allows ten and all ten are read. A
hit of the first search that GitHub does not list as assigned to you is
left out, whatever the search matched. N is always taken in the backport's
own repository, the same by GitHub's id as well as its name.

A backport goes, as owner and inferred, to:

1. the session that owns N, when you opened N or N is bound as one you
   committed to, whether or not the backport is assigned to you; else, when
   it is assigned to you,
2. the session that owns a binding to pull request N of any kind; else
3. the running, registered session whose transcript links N, the most
   recently registered when there are several, when GitHub records that
   your account opened N, merged it, or submitted an approving review on
   it; else
4. nobody: it is left unbound and looked at again on later rounds while it
   stays open.

For the third way, N is read from GitHub with your account's login, as one
of the round's reads, and it must come back as pull request N itself, on
github.com, in the backport's repository by GitHub's id. A link alone is
not enough, because it can be stale or arise without the session doing
anything, and the owner of a repository must not be able to have a backport
bound to a session that only linked their pull request. Having opened N
counts, since GitHub lets nobody approve their own pull request; such a
backport is called `backport of your pull request #N`. So a backport is not
bound this way when someone else opened N and it was merged by a merge
queue or by someone else and you did not approve it, or when you only
commented on it or reviewed it without approving. The read is remembered
for the daemon's run when N is missing, is not open, or shows you opened,
merged or approved it; an open N you have not acted on is read again on
later rounds, so a later approval or merge is seen. A merged or closed N
you did not act on is not read again until the daemon restarts, since
nothing you do to it later makes you the one who merged it. At most 10,000
such reads are remembered in a run; past that, no new one is made until the
daemon restarts, and a warning says so once. A backport another session
owns, the session watches, or you unsubscribed costs no read, and on this
way such a refusal is not remembered: it is looked at again each round, as
each can change.

It is not bound when another session owns it, the session watches it, you
unsubscribed it, or it is N's own node; if the session already owns it, its
binding is marked as a backport and otherwise kept as it is. Backports do
not count toward `max-inferred-per-session`, and one pull request is given
at most ten. A bound backport stays where it is when its original is
unbound or moved; later ones go to the original's owner. A digest calls it
`backport of your pull request #N` when you opened N, `backport of pull
request #N, which you committed to` when N is bound as one you committed
to, and `backport of pull request #N, assigned to you` otherwise; `status`
marks it `backport of #N`. The second way means that when a session
subscribed to someone else's pull request, a backport of it that Mergify
assigns to you is bound to that session and counts as one of its own
threads; so does the third, when you merged or approved a pull request a
session links. What such a backport reports is still only fixed words and
reduced names, at most ten backports of one pull request are bound, and
the wake budgets apply as to any thread. A search request that fails is
made again the next round. Each request returns at most 100 pull requests,
so a round reads at most 500; open Mergify pull requests beyond what a
round reads may not be found.

A round of inference makes at most 27 requests: 20 reads, shared by the
pull requests sessions created and the originals of assigned backports, two
reads of linked pull requests' commits, and five search requests. None is
made below `budget-floor`.

A JSON release ([The state files](#the-state-files) says which they are,
and how to go back to one) reads no state directory this version wrote.

## GitLab

claude-notify reads GitLab merge requests and issues on each GitLab host
the [`hosts`](#hosts) block configures, alongside github.com when the block
has its entry, or alone. It was built and checked against GitLab
16.11. On a GitLab host it only issues GraphQL queries and REST GETs, all to
the host's API root.

### Naming a merge request

A merge request is named by:

- its URL, `https://HOST/PATH/-/merge_requests/N` under the host's web base
  (its `web`), with or without a page, query or fragment after the number;
- `HOST/PATH!N`, HOST being the host's name in the `hosts` block, in any
  case;
- `PATH!N`, when exactly one GitLab host is configured, always on that
  host. A first segment that is the name of a GitLab host that is on makes
  it the `HOST/PATH!N` form; any other first segment is part of the path,
  since a GitLab group's name may hold dots. With `gitlab.example.com` the
  one GitLab host, `gitlab.example.com/grp/app!7` is `grp/app` on it, and
  `gitlab.com/grp/app!7` is the path `gitlab.com/grp/app` on it.

PATH is the project's full path, such as `group/subgroup/project`. `status`
and the commands print a binding as `HOST/PATH!N`, and a digest heads its
block `PATH!N (merge request you opened)` or `(merge request you did not
open)` under a link to its page. A reference in none of the forms is
refused with an error that names the forms of the hosts the configuration
has entries for, switched off or not. With github.com and a GitLab host:

```text
not a thread reference: use https://github.com/OWNER/REPO/pull/N, https://github.com/OWNER/REPO/issues/N or OWNER/REPO#N; for a GitLab host, https://HOST/PATH/-/merge_requests/N or https://HOST/PATH/-/issues/N, HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured
```

With github.com alone it ends after `OWNER/REPO#N`, and with GitLab hosts
alone it is `not a thread reference: for a GitLab host, use
https://HOST/PATH/-/merge_requests/N or https://HOST/PATH/-/issues/N,
HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured`.

A JSON release ([The state files](#the-state-files) says which they are)
reads no state directory this version wrote, merge requests or not.

### Naming an issue

An issue is named by:

- its URL, `https://HOST/PATH/-/issues/N` under the host's web base, with or
  without a page, query or fragment after the number. An incident's page,
  `https://HOST/PATH/-/issues/incident/N`, and a task's,
  `https://HOST/PATH/-/work_items/N`, name issue N too: N is read as the
  issue's number, as GitLab 16.11 writes it there;
- `HOST/PATH#N`, HOST being the host's name in the `hosts` block, in any
  case.

There is no `PATH#N` on a GitLab host, even with one GitLab host
configured: a `#` with no host before it is github.com's `OWNER/REPO#N`, so
that a short form has one meaning. With github.com on, `grp/app#9` is
github.com's; with no github.com entry, it is not a thread reference; with
github.com switched off and a GitLab host on, the daemon refuses it as on
another host, and the command adds the forms that work:

```text
daemon refused the request: the thread is on another host (wrong_host); for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N
```

The addition follows only a hostless `PATH#N` that was read only on a
switched-off host whose provider is not GitLab, while a GitLab host is on; a
URL, or a reference that names its host, is refused with the first part
alone.

In every form, merge requests' included, a path with a segment that is
exactly `-`, the marker that ends a project's path in GitLab's URLs, is
refused, so a URL holding both `/-/issues/` and `/-/merge_requests/` names
nothing. GitLab 16.11 refuses to make a group, a subgroup or a project whose
path is `-`, so the rule refuses none of those that exists; a user's
namespace was not tried.

`status` and the commands print an issue as `HOST/PATH#N`, as in
`subscribed gitlab.example.com/grp/app#9 for session S`, and a digest heads
its block `PATH#N (issue you opened)` or `(issue you did not open)` under a
link to `https://HOST/PATH/-/issues/N`. The error for a reference in none of
the forms, in [Naming a merge request](#naming-a-merge-request), names
`https://HOST/PATH/-/issues/N` and `HOST/PATH#N` among a GitLab host's
forms.

An issue and a merge request of one number, `grp/app#7` and `grp/app!7`, are
two threads, bound, read and reported apart, each with its own link. A
number for which GitLab shows no issue, such as one only a merge request
has, is refused: `daemon refused the request: GitLab does not show that
thread (not_found)`. A github.com issue and a GitLab issue of one `PATH#N`
are two threads too: a digest heads both blocks alike and tells them apart
by their links, `status` by their hosts, and they are never merged.

### The token

Each GitLab host's token comes from the variable its `token-env` names, else
the file its `token-file` names, else `glab`:

```sh
env -i PATH=... HOME=... GLAB_SEND_TELEMETRY=false GLAB_CHECK_UPDATE=false glab config get token --host HOST
```

with HOST the web base's host and its port, if it has one, and with
`XDG_CONFIG_HOME`, `GLAB_CONFIG_DIR`, `XDG_RUNTIME_DIR` and
`DBUS_SESSION_BUS_ADDRESS` also passed when they are set, where `glab` finds
its configuration and a keyring. The cleared environment keeps
`GITLAB_TOKEN` and `GITLAB_HOST` from changing the token or the host, and
the two switches keep `glab` from contacting anything but the host. The
command is given 30 seconds. Whatever the source, the token is looked up at
most once an `interval`; a lookup that fails is made again at the next read.

A token with the `read_api` scope is enough; `doctor` calls the scopes
`read_api`, `read_user`, `read_repository` and `read_registry` read-only.
A `glab` login made through the browser holds an OAuth access token that
lives two hours, and `glab config get token` does not refresh it: give the
host a personal, project or group access token in `token-file` or
`token-env`, or log `glab` in with one.

### What is read

Each sweep reads a snapshot of every bound merge request: its state
(`opened`, `closed` or `merged`; a `locked` one reads `UNKNOWN`), whether it
is a draft, its head commit, its comment count, its labels, its approvers
and its head pipeline. GitLab's `updatedAt` does not move for every change:
a comment, an approval, a label change or a push made within a minute of
its last move leaves it where it was, and a pipeline's progress never moves
it. So a merge request's comments are read again whenever the comment count,
the approvers, the labels, the state, the draft flag or the head differ from
the last read, and otherwise every 10 minutes. An edited comment changes
none of them, so an edit is reported up to 10 minutes late.

Comments and inline comments (diff notes) are read, the newest
`content-window` of them. System notes, the lines GitLab writes itself such
as "added 1 commit" or "marked this merge request as draft", are never read.
Who closed, reopened or merged a merge request, and who added or removed a
label, come from GitLab's state and label events, the newest 100 of each,
read when the state or the labels changed, and once for a merge request
whose events the daemon does not remember (see [The state
files](#the-state-files)).

A merge request's facts read as on GitHub, in GitLab's words:

- each approval is reported per person, `Approved by ...`, and
  `Approval withdrawn by ...` once someone is gone from the approvers. A
  withdrawal is reported only from a read of the whole list, and an approval
  given again is reported again. GitLab has no review decision: the level
  line shows none and no line reports one;
- `Marked as draft.` and `Marked ready for review.` name nobody, since the
  only record of who did it is a system note;
- a new head reads `Head changed to 1a2b3c4.` and names nobody;
- `Closed by ...`, `Reopened by ...` and `Merged by ...` name the actor of
  the latest such event.

An issue is read the same way, less what it lacks. Its snapshot holds its
state (`opened` or `closed`; any other, such as `locked`, reads `UNKNOWN`),
its comment count and its labels; an issue has no draft flag, head,
approvers or pipeline, so none is read and its CI never is. Its `updatedAt`,
and so when its comments are read again, follow the merge request's rules
above, over its comment count, labels and state; a close, a reopen or a
change of confidentiality always moves its `updatedAt`. Every note on an
issue but a system note, which is never read, is read as a comment, never
an inline one; and who closed, reopened or labelled it comes from its state
and label events, as for a merge request. A close by a merge request that
closes the issue, or by marking it a duplicate, reads as a close by whoever
merged or marked it.

An issue, an incident and a task share one set of numbers, apart from the
merge requests', and GitLab 16.11 answers all three to the read the daemon
makes, so each is bound and read alike and its type is never reported.
Those three types were checked; no other was. The link a digest writes,
`-/issues/N`, shows an issue or an incident and leads on to a task's page.
A number that read does not answer cannot be bound, so an issue is never
bound and then found unreadable for its type.

A confidential issue is read like any other, and an internal note is read
when your account may see it and is absent when it may not: the daemon
reads with your account's own token, and asks for no text of a note, an
issue's title or its description, so none can reach a session.
An issue your account can no longer see, or that was deleted, answers as not
there: its sessions are told `The thread could not be read.`, never that it
closed.

An issue's facts are a GitHub issue's, in GitLab's words: the level line,
`- Current level: OPEN.`, with no review decision and no CI; `Closed by
...` and `Reopened by ...`; comments added, edited and deleted; and labels
added and removed. No approval, draft, head or CI line is ever reported for
an issue.

### CI

The checks of a merge request are the jobs of its head pipeline, and only
when that pipeline ran on the merge request's head commit and is a branch or
merge request pipeline: a merged-results or merge-train pipeline is not
read, and nothing is reported of it. With no pipeline for the head, or one
for an older head, the level reads `no checks have reported on this head`.
Of a job run more than once, only the latest attempt counts. A pipeline of
more than 100 jobs is not read whole: its failure adds `Not every check on
this head was read.`, and it is never reported green.

| Job | Counts as |
|---|---|
| succeeded | passing |
| skipped, such as an `on_failure` job in a pipeline that did not fail | passing |
| failed | failing; passing when the job is allowed to fail |
| canceled | blocking green without failing; passing when allowed to fail |
| manual and allowed to fail (the default for `when: manual`) | passing, never waited for |
| manual and not allowed to fail | awaiting: `PASSED. 1 manual job waiting to be started.` once the rest passed |
| created, pending, running, scheduled or another state of a job under way | running |

A pipeline that was canceled or skipped as a whole reports nothing and wakes
nobody, a failed job in it included; the level last judged stands. The
failing names a digest shows, on your own merge requests on a trusted path,
are the failed jobs not allowed to fail.

### Who can wake a session on GitLab

The host's `wake` list holds GitLab roles: `OWNER`, `MAINTAINER`,
`DEVELOPER`, `REPORTER`, `PLANNER` (GitLab 17.7 and later), `GUEST` and
`NONE`, no membership; and `ANY` and `BOT`, as in [github.com's wake
list](#githubcoms-wake-list). Its default is `[OWNER, MAINTAINER,
DEVELOPER]`. GitHub's associations and lists never apply to a GitLab host:
the rules of [Who can wake a session](#who-can-wake-a-session) apply with
the host's own `wake`, `wake-logins` and `bot-logins`, and with a role in
place of an association.

A comment's author is placed by the highest role GitLab reports for them in
the project: roles inherited from its groups and given through a group the
project is shared with count, and being an administrator adds nothing.
GitLab reports no role for an approver or for whoever closed, reopened,
merged or labelled a merge request or an issue, so the daemon looks them up
among the project's members, and reads whether they are a bot. A lookup
costs 1 to 3 requests and its answer is kept ten minutes; a host makes at
most 30 in a sweep, and a thread whose lookups are not made is decided at a
later sweep, not on a guess. A lookup that fails counts as `NONE` for that
sweep and is not kept; whether such an actor is a bot is then unknown, and
an actor of unknown bot-ness wakes through `ANY` or a role only when the
list also has `BOT`. GitLab marks a project access token's user as a bot; list
any automation it does not mark in `bot-logins`.

What wakes and what is held follows
[What wakes and what is held](#what-wakes-and-what-is-held): an approval
and its withdrawal count as reviews, and there is no review decision change.

### Who is named on GitLab

A login is shown for a `wake-logins` login, a `bot-logins` bot (as a bot),
and, on a trusted path, an author who is not a bot and whose role is owner,
maintainer or developer: `@bob (maintainer)`. Everyone else is described by
role: `a member of the project (reporter)`, with the role's word; `another
account`, for no membership; or `a bot`. Label names, and job names on your
own merge requests, are shown only on trusted paths. A login is cut to 255
bytes and a path to 1,024, so a digest's link is never cut; the commands
print names cut to 200.

### Pace

GitLab reports no request budget, so a GitLab host is paced instead of
being judged against `budget-floor`: at most `requests-per-minute` requests
(default 60) start in any 60 seconds, and a request beyond them waits for a
slot. When GitLab answers 429, every request to the host stops for the
`Retry-After` it gives, 60 seconds when it gives none or one that cannot be
read, at most an hour; `status` shows `held back until` and `doctor` warns.
What the reads cost:

- a sweep's snapshot: one request per two projects with bound merge
  requests, whatever the number of their merge requests, up to 50 of a
  project in each; one per three projects with bound issues, up to 50 of a
  project in each; and one more per hundred labels of a thread, or
  approvers of a merge request, beyond its first hundred. Issues are read in
  requests of their own, so a project with both takes a place in each; set
  against sharing the merge requests' requests, that costs at most one more
  request a sweep for every three projects with bound issues;
- its CI, when it is read: one request per three projects with bound merge
  requests; an issue has none;
- a thread's comments: 1 request, or 3 to 7 when its state and label events
  are read too;
- a thread whose events the daemon does not remember (see [What is
  read](#what-is-read)): its events are 2 to 6 of those requests, read for
  at most 4 such threads a minute, merge requests and issues together;
- a member lookup: 1 to 3 requests, its answer kept ten minutes;
- at most 1,000 labels of a thread and 1,000 approvers of a merge request
  are read.

A read the pace, a hold or the host's share of the sweep refuses is skipped:
it is made again at the next sweep, and on a paced host the threads read
longest ago go first. `status` counts the threads whose reads the last sweep
skipped. When a host's reads have been skipped in 5 sweeps in a row, the
daemon logs once a run `reads were skipped for the host's pace or its share
of the sweep in 5 sweeps in a row; raise its requests-per-minute, bind fewer
threads, or check that it answers promptly`. A thread whose reads are
skipped or put off 10 sweeps in a row is reported as one that could not be
read.

## status

`claude-notify status` shows the last sweep, the GitHub budget the daemon
last saw when it reads github.com, a line for each host (below), the
interactive sessions the daemon's own live listing holds and the bound
sessions missing from it, and each session that has bindings, waiting or
in-flight facts, an open digest or a delivery held back, with those bindings
and that delivery state; the other registered sessions are counted, and the
ids of up to 20 of them, most recently registered first, are listed. With
`--pending` it also shows the text of what waits for each session, and with
`--session` it shows one session; both are described below. One line gives
github.com's `wake` list, as `wake (github.com): OWNER, MEMBER,
COLLABORATOR`; with `ANY` it says that any account that can comment on a
bound thread can wake its session, with `BOT` that bots can too, and an
empty list reads `wake (github.com): none; only its wake-logins can wake a
session`. Every name from GitHub or GitLab is printed reduced to
`[A-Za-z0-9._/-]`.

The `github budget` and `wake (github.com)` lines are github.com's: a
daemon that does not read github.com prints neither. A line follows for each
host the daemon reads, unless github.com is its only host and is available:

```text
host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z
host gitlab.example.com: reads as notify; pace 60 requests a minute
host gitlab.example.com: reads as notify; last read detect_failed; pace 60 requests a minute; held back until 2026-12-09T10:05:00Z; due reads of 3 threads skipped
host gitlab.example.com: unavailable since 2026-12-09T10:00:00Z; its threads are not read
```

A host's line gives its account, `last read` and the outcome of its last
sweep when that was `partial`, `budget_floor` or `detect_failed`, then its
budget (`budget not read yet` before the first read) or, for a paced host,
its pace and, while GitLab holds it back after a 429, until when. It ends
with how many threads the last sweep skipped due reads of, `due reads of 1
thread skipped` for one, when there were any.

### Session names

A session the daemon's live listing names, by `/rename` or by the name
Claude Code gave it (the listing does not say which), has that name after
its id, on its own line and among the other registered sessions:

```
session 79950fef-a85e-494f-828d-98ad458cf00b "rook-a2" registered pid 34076 mode auto
```

The name is text claude-notify did not write, so it is reduced like every
other name: each character outside `[A-Za-z0-9._/-]` becomes `-`, and the
result is cut to 64 characters, so `my work` shows as `my-work`; a name with
nothing left is no name. It is shown only here and in a
[monitor](#monitor)'s lines: never in a digest, a hook's output, the state
files or the log.

```sh
claude-notify status --pending              # also show what waits for each session
claude-notify status --session 79950fef     # only this session: a full id or a unique prefix
claude-notify status --pending --session 79950fef
```

### Previewing what waits

`--pending` adds, under each session with facts waiting or in flight, the
text of what waits. Under `waiting (preview of the next digest):` is the
digest the session's waiting facts would make now, held facts included, as
its next prompt hook would compose it; under `in flight via ... since ...
(preview):` are the facts each digest in flight carries, rendered as they
stand now. Both are rendered by the deliverer's own composition, with the
same naming and trust rules as a digest, but show only the threads and the
line saying more is waiting: not the lines that open and close a digest
with its token, nor the two lines every digest carries, so a preview holds
no token and a session that reads it cannot take it for a delivery. When
the preview does not carry every waiting fact, because some wait behind a
digest in flight or the size cap leaves them for a later digest, the line
`waiting facts not in this preview, behind a digest in flight or for a
later digest: N` follows it; when facts wait and none of them would go into
a digest now, the heading says `none of the waiting facts would go into a
digest now` instead. A preview changes nothing: no fact moves, no
token is issued or acknowledged, no wake is counted, nothing is written,
and the next delivery is the one that would have gone without it. The
answer must fit the control socket's size limit: previews are left out
first, the largest first, and a session whose preview was left out says so
and names the command that shows it alone (with `--session`, that it is too
large to show); only then are sessions left out. A daemon older than
`--pending` reports no previews, and status says so.

### One session

`--session` limits the answer to one session, given as its full id or as
the start of an id no other id shares; an id that matches no session, or
more than one, is an error that says which. A daemon older than
`--session` cannot limit its answer, and status fails, asking for a
restart. Both are flags only: no environment variable or configuration key
sets them.

## monitor

`claude-notify monitor` shows, as it happens, what the daemon generates,
decides, queues and delivers, for every session: one line per event, until
you interrupt it (Ctrl-C ends it with no error). It is for a person at a
terminal: no hook and no skill gives its output to a session, and the
daemon composes each of its lines, as the end of this section says.

```text
16:42:07 fact     rook/rook#19027        CI on head a1b6251: PASSED.
16:42:07 queued   rook/rook#19027        wake (the account's own thread), for 0024afcc (not registered, waiting)
16:42:07 fact     jhoblitt/rgw-go#743    CI on head 5d0e2c1: FAILED. 2 checks failing so far.
16:42:07 queued   jhoblitt/rgw-go#743    wake (the account's own thread), for rgw-go
16:42:07 fact     jhoblitt/rgw-go#741    1 new comment from another account.
16:42:07 held     jhoblitt/rgw-go#741    for rgw-go: muted thread; waits for its next digest
16:42:07 sweep    ok, 142 threads read
16:42:07 waiting  0024afcc               wake facts wait: the session is not registered
16:42:07 sent     rgw-go                 2 facts, over its socket
16:42:31 done     rgw-go                 digest completed
16:44:07 bound    rgw-go                 jhoblitt/rgw-go#744 (own, inferred)
16:44:07 cap      rgw-bug-reproduction   holds 1000 inferred bindings; no more are inferred
```

Each line is the local time of day of the event, its kind, what it is about
(a thread, a session or a host) when it is about one, and what happened. A
sweep's `fact` lines and the decisions on them come first, then its
`sweep` line, then what the deliverer did with the sessions' waiting facts.
The `sweep` line gives the sweep's outcome before its state is written, so
a sweep whose write then fails is `partial` in `status`, which has the final
word. A thread on github.com is named `OWNER/REPO#N`, one on another host after
that host, as `gitlab.example.com/group/project!N`. A session is named by
the name the daemon's last live listing gave it, the listing the deliverer
reads to confirm a session before it writes to its socket, reduced as
[status](#session-names) reduces it; until a listing has named it, by the
first eight characters of its id. A monitor never reads the listing itself.

| kind | what it says |
|---|---|
| `sweep` | a sweep ended, with its outcome before its state is written (`ok`, `partial`, `budget_floor`, `detect_failed`) and how many threads it read |
| `fact` | a fact generated for a bound thread, in the line a digest would print for it beside the facts that came with it; one line for each session bound to the thread. A fact a digest prints no line of its own for, such as a new review its review line already tells, or items counted on an earlier line, has no `fact` line and no line for its decision |
| `queued` | the fact wakes its session and is queued for it, with why it wakes; `(not registered, waiting)` when the session has not run a hook since the daemon started and no registration it had before is confirmed |
| `held` | the fact waits for the session's next digest, whatever starts it, and why; or the wake budget holds back a thread's wake facts |
| `dropped` | the fact is the session's or the account's own action coming back, and is never shown |
| `waiting` | wake facts wait for a session and no frame goes to its socket, and why |
| `sent` | a digest went to a session over its socket, or through its prompt or session-start hook, and how many facts it carried |
| `done` | a session completed a digest: its facts leave the queue |
| `bound` | owner inference bound a thread to a session, or bound one to the session whose tool created it, or recorded a backport on its binding |
| `cap` | a session holds as many inferred bindings as allowed, and no more are inferred for it |
| `host` | a host is unavailable, its account not read, or available again |
| `monitor` | the command's own lines: the daemon went away or is back, a session it does not know yet, and `missed N events` |

Why a fact wakes is one of: `the account's own thread`; `its author is in
the wake list`; `beside a review by an author in the wake list`. Why it is
held or dropped is one of: `muted thread`; `watched, not owned`; `its
author is not in the wake list`; `no author is recorded for it`; `no author
is recorded for it, and the thread is not the account's own`; `untrusted
repository, and its author is not in the wake list`; `untrusted
repository, and no author is recorded for it`; `by the account itself`; `a
dismissed review`; `the account's own push or review caused it`; `no review
by an author in the wake list beside it`; `not the account's own thread`;
`untrusted repository`; `this kind of change never wakes`; `its host is not
configured`; `the session's own push`; `the account's own change coming
back`.

Why wake facts wait is one of: the session is not registered; its
bypass-permissions mode gets no socket digest; a frame written to it is not
yet delivered; a frame went undelivered, so one more may go after a time,
or none until it runs a hook; a turn ended without a stop, so one more
frame may go after a time, or none until a turn completes; it is not in the
live listing; the live listing could not be read; the frame could not be
written; and, for a thread, the wake budget is spent. Each is shown when it
begins or changes, not at every sweep while it lasts: a `waiting` line once
for a session while one reason holds it back, a budget `held` line once for
a thread while the budget refuses it, and the listing line once until a
listing is read. When the state ends and later begins again, it is shown
again. A session's reason ends when nothing holds its frames back any more,
as when a frame goes, or when another reason takes its place. A thread's
budget refusal lasts through the frames that go for the session's other
threads: it ends when the budget allows the thread; when no wake fact waits
for the session and no frame is in flight; or when the session is not
registered, is in bypass-permissions mode, is not in the live listing, or
is held back by a turn that ended without a stop.

```sh
claude-notify monitor                       # the last 50 events, then each as it happens
claude-notify monitor --replay 0            # only what happens from now on
claude-notify monitor --session 0024afcc    # one session: a full id or a unique prefix
```

The daemon keeps the last 1,000 events in memory and nothing on disk, so a
restart clears them. On attaching, `monitor` first prints the most recent of
them, `--replay` many (50 by default, 0 for none, at most 1,000).
`--session` limits the lines to one session, matched as `status --session`
matches it; lines about no session (a sweep, a host) are left out. Both are
flags only.

A control request's connection is limited to 10 seconds; a monitor's is
not, once the daemon has answered it, and its lines go on for as long as it
stays attached. The daemon never waits for a monitor: each has a buffer of
256 events, and one that falls behind misses what does not fit and is told
`missed N events` once it has caught up. At most 8 monitors attach at once;
a ninth fails with `the daemon already has 8 monitors attached; close one
and try again (too_many_monitors)`. When the daemon goes away, `monitor`
says so in one line and tries again every 3 seconds until it is back, then
says so and prints its replay as on a first attach. A restarted daemon
knows a session only once it is bound, has run a hook or has its
registration from before the restart confirmed: when it does not
know the `--session` a monitor attached with before, `monitor` says `the
daemon does not know session ID yet; trying again every 3s` once and keeps
trying; when the id now begins more than one session's, or a first attach
names none, it fails. A daemon older than the command does not know the
request, and `monitor` exits with ``the running daemon is older than this
command and cannot be monitored; restart it with `claude-notify daemon` ``.

The daemon composes every line: its own fixed words, counts and times, a
fact in a digest's words under a digest's naming and trust rules, and names
reduced to `[A-Za-z0-9._/-]`. The kind is colored, and the time dimmed, only when
standard output is a terminal and `NO_COLOR` is not set.

## doctor

`claude-notify doctor` checks the configuration, the token and whether it
can write, the daemon's control socket, the budget, the hooks or the
plugin that supplies them in a Claude Code settings file (`--settings`,
default `settings.json` in `$CLAUDE_CONFIG_DIR` or `~/.claude`), that
`claude agents --json` parses, and that the daemon's own live listing sees
the sessions doctor's does. Each check prints `ok`, `warn` or `fail`; doctor
exits non-zero if any failed. It never edits the settings file and makes no
request that changes anything. A configuration that reads no host fails the
`config` check with the error in [hosts](#hosts), and doctor checks no
token but runs the other checks.

It checks the token of each host the configuration reads, the first host's
as `token` and `token scopes` and any other's with its name after; its
first lines with github.com and one GitLab host:

```text
ok   config: loaded
ok   token: reads as octocat
ok   token scopes: read-only
ok   token (gitlab.example.com): reads as notify; token from the file /home/me/.config/claude-notify/gitlab-token
ok   token scopes (gitlab.example.com): read-only
ok   control socket: the daemon answered
ok   directories: config file /home/me/.config/claude-notify/config.yaml, runtime directory /run/user/1000, state directory /home/me/.local/state/claude-notify
ok   budget: 4990 remaining, resets 2026-12-09T11:00:00Z
ok   pace (gitlab.example.com): 60 requests a minute
```

The `directories` line names the configuration file doctor read, the one
`--config` or `CLAUDE_NOTIFY_CONFIG` names or else the default file, or `no
config file` when there is none (doctor does not run on a file it cannot
read), and the runtime and state directories it uses, or `no runtime
directory`, each path with every character outside `[A-Za-z0-9._/-]` as `-`.
When the daemon that answered holds a state directory other than the one
doctor resolves (compared as directories when both exist, so one reached by
another spelling or through a link is the same), doctor adds `fail state
directory: the daemon at runtime directory RUNTIME was started with the
state directory OTHER, not STATE, the one this invocation resolves; either
another configuration shares this runtime directory, so give each daemon's
configuration file its own runtime-dir, or this configuration's daemon was
started with another XDG_STATE_HOME, CLAUDE_NOTIFY_STATE_DIR, --state-dir or
working directory than this invocation has, so set state-dir in its
configuration file as an absolute path and leave CLAUDE_NOTIFY_STATE_DIR and
the daemon's --state-dir unset`. When no daemon answered and no socket is in
the runtime directory, but a daemon holds the state directory, it adds `fail
shared directory: a daemon holds the state directory STATE, but not at this
configuration's runtime directory RUNTIME; another configuration shares this
state directory, or its daemon runs with another runtime directory: give
each daemon's configuration file its own state-dir and runtime-dir`. To
tell, it takes a shared lock on the state directory's lock file and lets it
go at once; a daemon opening the directory keeps trying its lock for a tenth
of a second before it counts the directory as held, so that instant cannot
refuse it.

Run inside a session (`CLAUDE_CODE_SESSION_ID` set), doctor asks the daemon
whether its live listing shows that session. When it does not, while
doctor's own listing does, the daemon's live listing
check is `fail daemon's live listing: the daemon this command reached does
not see this session; the usual cause is that it runs under another Claude
configuration directory: this session's hooks and commands reach another
account's daemon (set CLAUDE_NOTIFY_CONFIG to this account's configuration
file), or the daemon runs without this account's CLAUDE_CONFIG_DIR`. It
names no session the daemon does list.

A host other than github.com names where its token came from, `the
variable NAME`, `the file PATH` or `GitLab's default source`, never the
token; when it reports no scopes, its scopes line is `warn token scopes
(HOST): not available: GitLab reported no scopes`. A host the daemon reads
at a pace gets a `pace (HOST)` check, `warn pace (HOST): held back by the
host until TIME` while GitLab holds it back, and a host the daemon reports
unavailable `warn host HOST: the daemon has not read its account since
TIME; its threads are not read`. There is no `budget` check when the daemon,
or with no daemon to ask the configuration, does not read github.com.

A token that cannot be found fails with `fail token: not found (REASON)`, an
account that cannot be read with `fail token: found, but the account could
not be read (REASON)`, REASON in the form [The log](#the-log) gives, and a
live listing that cannot be read with `fail live listing: not read (WORD)`,
WORD one of the listing's reasons there. None gives the error's text, and
the first such
line ends with `; --log-level debug shows the cause`: doctor run with
`--log-level debug` logs each error to standard error.

The hooks check reads that one settings file: its hooks, and whether its
`enabledPlugins` has `"thread-notify@MARKETPLACE": true`, which is how a
user-scope install of the thread-notify plugin is recorded. Any marketplace
name counts, so a fork or a mirror of this one is recognised too. It says:

| The settings file has | Result |
|---|---|
| all four hooks, and not the plugin | `ok`: all four present |
| the three context hooks and not `PostToolUse`, and not the plugin | `warn`: without it, a pull request is bound to the session that created it only when that session's own `gh pr create` printed it, and a merge request never is; add `claude-notify hook post-tool-use >/dev/null 2>&1 || exit 0` under `PostToolUse`, with no matcher and `"async": true` |
| all four hooks, `PostToolUse` under a matcher other than none, empty, `*` or `.*`, and not the plugin | `warn`: it runs only for the tools its matcher names, so a thread another tool creates is missed; remove the matcher |
| the plugin, and none of the hooks | `ok` |
| the plugin and some or all of the hooks | `warn`: those hooks run twice; remove them or the plugin |
| none of the three context hooks, with or without `PostToolUse`, and not the plugin | `warn`: doctor reads only this file, so a plugin enabled elsewhere, or hooks in another settings file, are not seen |
| some of the three context hooks but not all, and not the plugin | `fail` |
| nothing: no file at the default path | `warn`, as for none of the hooks |
| nothing: no file where `--settings` or `CLAUDE_NOTIFY_SETTINGS` points | `fail` |
| a file it cannot read, or that is not a settings file | `fail` |

## Who can wake a session

This section is github.com's; a GitLab host's rules are in
[Who can wake a session on GitLab](#who-can-wake-a-session-on-gitlab).
Whether an author's comment or review on any thread, or their close, merge
or reopen of a thread someone else opened, can wake a session is decided
from what GitHub computes, never from text, the same way in every
repository. The lists are github.com's entry's in the [`hosts`](#hosts)
block; the first rule that fits decides:

1. your own account never can;
2. a login on `wake-logins` always can;
3. a bot, one GitHub marks as a bot or one on `bot-logins`, can only when
   `wake` has `BOT`;
4. anyone else can when `wake` has `ANY`, or has the
   association GitHub reports for their comment or review, or has
   `COLLABORATOR` and GitHub reported them able to push to the repository on
   a review within the last 90 days, unless the item itself reports that
   they cannot.

An association describes the author's standing in the repository: `OWNER`
owns it, `MEMBER` is a member of the organisation that owns it (every
member, whether or not they can write to that repository), `COLLABORATOR`
was added to it, `CONTRIBUTOR` has committed to it before, and
`FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`, `MANNEQUIN` and `NONE` are the
rest. GitHub reports no association for whoever closed, merged or reopened a
thread, so on a thread someone else opened such an action wakes a session
only by rules 2 and 3, `ANY`, or push access.

`ANY` means that anyone on GitHub who can comment on a thread a session is
bound to can wake that session, within the budgets, by commenting or
reviewing; the author of a thread someone else opened can also wake it by
closing or reopening that thread. claude-notify never relays what they
wrote, but a woken session will usually go and read the thread with its own
tools, so their text reaches the session that way.

## What wakes and what is held

A session is woken for:

- on its own threads: the first CI failure on the current head, a later
  change to the failing set, all-green once per head and again after a later
  failure on it (never while GitHub's rollup for the head is failing, or,
  on GitLab, the head pipeline's status), a review decision change it did
  not cause, and close, merge or reopen by anyone, your own account
  included;
- on its own threads in trusted repositories: a head change it did not make;
- on its own threads and others': a review or comment by an author who can
  wake it;
- on others' threads: close, merge or reopen by an actor who can wake it;
- on others' threads in trusted repositories: a review decision change that
  comes with a review by an author who can wake it.

A backport that inference bound, and a pull request inference bound as one
you committed to (see [Owner inference](#owner-inference)), count as the
session's own threads, though you did not open them; a digest calls the
latter `pull request you committed to`.

Everything else is held, and the session reads it at the start of its next
turn; that includes label and draft changes, edits, comments and reviews by
authors who cannot wake it (your own account's included), your account's
close, merge or reopen of someone else's thread, a review decision change it
caused, binding changes, muted threads, and every watcher's copy. A head
change judged the session's own (a force-push by your account, or a push
whose commit the session's repository already has), and your account's own
label and draft changes, are dropped rather than held. The session's
repository is the git repository of its working directory, read with
`safe.bareRepository=explicit`: when that directory is a bare repository,
or inside one, nothing is read there, so a push from it is taken as a head
change the session did not make rather than dropped as its own. This is
what keeps a bare repository a checkout carries as files, whose commits its
author chose, from being taken for the session's repository. Wakes are
limited by the three budgets in [Budgets](#budgets).

### Budgets

These are the `budgets` and `budget-floor` keys of the
[configuration](#configuration), with their defaults:

| Key | Default | Limits |
|---|---|---|
| `budgets.thread-per-hour` | 4 | wakes for one thread in an hour |
| `budgets.session-per-hour` | 12 | wakes for one session in an hour |
| `budgets.session-per-day` | 60 | wakes for one session in a day |
| `budgets.exempt-window` | 6h | first close, merge or reopen per thread skips the hourly budgets |
| `budget-floor` | 2000 | GraphQL points left for the sessions' own use |

Every value under `budgets`, `exempt-window` included, must be more than
zero. When a sweep finds less than `budget-floor` left, it makes no content
or CI reads: `status` shows the last sweep as `budget_floor` and the daemon
logs a warning, but no digest says so. A GitLab host has no such budget: it
is paced instead (see [Pace](#pace)).

## Who is named in a digest

This section is github.com's; a GitLab host's rules are in
[Who is named on GitLab](#who-is-named-on-gitlab).
Who is named in a digest is decided apart from who can wake, so allowing an
author to wake never makes their login appear. A login is shown only for a
`wake-logins` login, a `bot-logins` bot (as a bot), or, in a trusted
repository, an author who is not a bot and whom GitHub reports on the item
as owner, member or collaborator or as able to push, or reported able to
push to it within the last 90 days unless the item itself reports that they
cannot: the naming v0.1.0 had there. In other repositories only those two
lists are named. Everyone else is described by the item's association: "a
maintainer of the repository" (owner, member, collaborator or able to push,
with the standing word), "a contributor", "a first-time contributor",
"another account", or "a bot"; authors described alike are counted together.
Label names, and check names on your own threads, are shown only for trusted
repositories.

A digest's sentences are fixed, and it never relays text anyone wrote on
GitHub or GitLab. From either it carries only numbers, values from closed
vocabularies such as a CI state or a review decision, the first 7 hex digits
of a commit, and names. In a name every character outside `[A-Za-z0-9._/-]`
becomes `-`, and each kind is cut to a length: a login to 39 bytes, a check
name to 40, a label to 50, a session id to 64, a host to 100 and a
repository to 140 (on a GitLab host, a login to 255 and a project's path to
1,024). Logins, labels, check names and session ids also have runs of `-`
collapsed to one and `-` trimmed from both ends. At most 5 check names and
10 labels are listed, and the rest counted.

## Not yet

- Health notifications: a failing wake path, failing sweeps, stranded wake
  facts, and sessions that never registered are not reported to you.
- Control from inside the sandbox: the binding commands need the control
  socket, which a sandboxed session cannot reach.
- Retirement of bindings to closed threads and to sessions that are gone.
- A tool that creates a thread without printing its URL: the `PostToolUse`
  hook finds a thread only by a URL in the tool's result, so such a thread
  is bound only as transcript inference finds it, or with `subscribe`.
- Confirmation for threads in repositories that are not trusted: there is
  no step for a person to confirm such a thread before its foreign activity
  is relayed.
- Reading past the 50 most recent items of each kind on a thread
  (`content-window`); older activity is not compared.
- Growing gaps after a turn that ended without a stop: the daemon sends one
  more socket digest after `retry-gap` and then none until the session
  completes a turn.
- Slowing down near the budget floor: below `budget-floor` content and CI
  reads stop outright, and nothing tells you the budget ran out.
- A "state was rebuilt" notice in a digest: recovery at start is logged and
  shown by `status` only.
- Following a repository rename: a binding keeps the repository name it was
  made under.
- A timed flush: a held fact waits for the session's next turn or its next
  wake.
- Restarting itself: the daemon exits when it can read no host's account at
  start, so a service manager or a person must start it again.
- Picking up where it left off after a restart: after a restart a session
  may get nothing on its socket until its next prompt or the end of its
  turn (see [The daemon](#the-daemon) for when its kept registration spares
  it that). Among what a restarted daemon still forgets: on a host whose
  reads are ordered, which thread it read least recently, and how many
  sweeps in a row each thread's reads failed or were put off, so those
  counts start again; each session's delivery retry counts, so a session
  whose frames went undelivered may be sent one more; the events a
  [monitor](#monitor) replays; and the reads and caps
  [Owner inference](#owner-inference) keeps until the daemon restarts. What
  it keeps is in [The state files](#the-state-files).
- On GitLab:
  - merged-results and merge-train pipelines: CI from them is not reported;
  - force-pushes: a force-push reads as any other head change;
  - "request changes": a reviewer's requested changes are not read;
  - who marked a merge request a draft or ready: system notes are not read,
    so a draft change names nobody;
  - approval resets: on a project whose settings reset approvals on a push,
    each reset reads as each approver withdrawing their approval;
  - more than 1,000 labels on a merge request or an issue, or 1,000
    approvers on a merge request: at most 1,000 of each are read; while it
    has more labels no label change is reported, and while it has more
    approvers no approval is reported withdrawn;
  - a moved issue: its binding stays with the old issue, which reads as
    closed by whoever moved it, and the new issue is not followed;
  - an issue's type: an incident or a task is read as any issue, and its
    type is never reported;
  - owner inference from the transcripts: a merge request a session
    creates is bound to it by itself only through the `PostToolUse` hook;
  - two instances on one DNS name: only one instance per name can be
    configured.
- Mixed versions: a `claude-notify` command from a release before GitLab
  support, talking to a daemon that does not read github.com, prints `github
  budget: not read yet` and `wake-associations: none; only the wake-logins
  can wake a session`, which is false, until both are upgraded.
