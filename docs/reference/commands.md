# Reference: status, monitor and doctor

## Names in the commands' output

A command prints these names reduced as a login or a session id is in a
digest ([Who is named in a digest](waking.md#who-is-named-in-a-digest)),
runs of `-` collapsed and `-` trimmed from both ends included, cut to at
most 200 bytes, and as `unnamed` when nothing is left: a host, an account, a
session's id and a word the daemon answered; a thread's host and path in
`status`, the binding commands and `assign`; the reference a binding command
names in a failure's line; and the paths in `doctor`'s `directories`,
`state directory` and `shared directory` lines. A name inside a digest's
text, as `status --pending` and a monitor's `fact` lines show it, follows a
digest's rules instead, and so does the path of a thread a monitor names
([monitor](#monitor)); a session's listed name follows
[Session names](#session-names), and a session a monitor names before any
listing has follows [monitor](#monitor). An error's text, and `doctor`'s
`config`, `control socket` and `hooks` lines, name the configuration file,
the settings file, the state directory and the control socket as they were
given, and an error's text may quote a configuration key or value as
written: each comes from the command's flags, its environment or the
person's own files, never from GitHub, GitLab, a hook or the daemon.

## status

`claude-notify status` shows the last sweep, the GitHub budget the daemon
last saw when it reads github.com, a line for each host (below), the
interactive sessions the daemon's own live listing holds and the bound
sessions missing from it, and every session that has bindings, waiting or
in-flight facts, an open digest or a delivery held back, with those bindings
and that delivery state, whether it runs inside a session or not; the other
registered sessions are counted, and the ids of up to 20 of them, most
recently registered first, are listed. With `--pending` it also shows the
text of what waits for each session, and with `--session` it shows one
session; both are described below. One line gives github.com's `wake` list,
as `wake (github.com): OWNER, MEMBER, COLLABORATOR`; with `ANY` it says that
any account that can comment on a bound thread can wake its subscribers,
with `BOT` that bots can too, and an empty list reads
`wake (github.com): none; only its wake-logins can wake a session`. That
line leaves out a security advisory, where a collaborator's comment can
still wake a session by the advisory's own rule, in
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory).
Every name from GitHub or GitLab is printed reduced, as
[Names in the commands' output](#names-in-the-commands-output) says.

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
sweep when that was `partial`, `budget_floor` or `detect_failed`, which
[What a sweep reads](daemon.md#what-a-sweep-reads) explains, then its budget
(`budget not read yet` before the first read) or, for a paced host, its pace
and, while GitLab holds it back after a 429, until when. It ends with how
many threads the last sweep skipped due reads of,
`due reads of 1 thread skipped` for one, when there were any.

### Session names

A session the daemon's live listing names, by `/rename` or by the name
Claude Code gave it (the listing does not say which), has that name after
its id, on its own line and among the other registered sessions:

```
session 79950fef-a85e-494f-828d-98ad458cf00b "rook-a2" registered pid 34076 mode auto
```

The name is text claude-notify did not write, so it is reduced as
[Names in the commands' output](#names-in-the-commands-output) says, but cut
to 64 characters, so `my work` shows as `my-work`; a name with nothing left
is no name. It is shown only here and in a [monitor](#monitor)'s lines:
never in a digest, a hook's output, the state files or the log.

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
more than one, is an error that says which. An empty `--session`, as an
unset variable gives, is refused before the daemon is asked, with
`--session must not be empty: name a session, or leave --session out for
every session`. A daemon older than `--session` cannot limit its answer,
and status fails, asking for a restart. Both are flags only: no environment
variable or configuration key sets them.

## monitor

`claude-notify monitor` shows, as it happens, what the daemon generates,
decides, queues and delivers, for every session: one line per event, until
you interrupt it (Ctrl-C ends it with no error). `monitor` is for a person
at a terminal. No hook and no skill gives its output to a session, and the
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
16:44:07 bound    rgw-go                 jhoblitt/rgw-go#744 (own, inferred at creation)
16:44:07 cap      rgw-bug-reproduction   holds 1000 inferred bindings; no more are inferred
```

Each line is the local time of day of the event, its kind, what it is about
(a thread, a session or a host) when it is about one, and what happened. A
sweep's `fact` lines and the decisions on them come first, then its `sweep`
line, then what the deliverer did with the sessions' waiting facts. The
`sweep` line gives the sweep's outcome before its state is written, and
`status` gives it after, which is the final word. A thread on github.com is
named `OWNER/REPO#N`, or `OWNER/REPO#GHSA-ID` for a security advisory, one
on another host after that host, as `gitlab.example.com/group/project!N`. A
session is named by the name the daemon's last live listing gave it, the
listing the deliverer reads to confirm a session before it writes to its
socket, reduced as [status](#session-names) reduces it; until a listing has
named it, by the first eight characters of its id. A monitor never reads the
listing itself.

| kind | what it says |
|---|---|
| `sweep` | a sweep ended, with its outcome before its state is written (`ok`, `partial`, `budget_floor`, `detect_failed`, which [What a sweep reads](daemon.md#what-a-sweep-reads) explains) and how many threads it read |
| `fact` | a fact generated for a bound thread, in the line a digest would print for it beside the facts that came with it; one line for each session bound to the thread. A fact a digest prints no line of its own for, such as a new review its review line already tells, or items counted on an earlier line, has no `fact` line and no line for its decision |
| `queued` | the fact wakes a session and is queued for it, with why it wakes; `(not registered, waiting)` when the session has not run a hook since the daemon started and no registration it had before is confirmed |
| `held` | the fact waits for the session's next digest, whatever starts it, and why; or the wake budget holds back a thread's wake facts |
| `dropped` | the fact is the session's or the account's own action coming back, and is never shown |
| `waiting` | wake facts wait for a session and no frame goes to its socket, and why |
| `sent` | a digest went to a session over its socket, or through its prompt or session-start hook, and how many facts it carried |
| `done` | a session completed a digest: its facts leave the queue |
| `bound` | a thread was bound to a session automatically, or a backport was recorded on its binding, or a private fork on its binding to a security advisory, with how that binding was made in the words `status` marks it with (in [Automatic binding](binding.md#automatic-binding) and [Binding from the private fork](advisories.md#binding-from-the-private-fork)) |
| `cap` | a session holds as many inferred bindings as allowed, and no more are inferred for it |
| `host` | a host is unavailable, its account not read, or available again |
| `monitor` | the command's own lines: the daemon went away or is back, a session it does not know yet, and `missed N events` |

Why a fact wakes is one of: `the account's own thread`; `its author is in
the wake list`; `beside a review by an author in the wake list`; `its
author's standing on the thread always wakes`, which
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory)
explains. Why it is held or dropped is one of: `muted thread`; `watched, not
subscribed`; `its author is not in the wake list`; `no author is recorded
for it`; `no author is recorded for it, and the thread is not the account's
own`; `untrusted repository, and its author is not in the wake list`;
`untrusted repository, and no author is recorded for it`; `by the account
itself`; `a dismissed review`; `the account's own push or review caused it`;
`no review by an author in the wake list beside it`; `not the account's own
thread`; `untrusted repository`; `this kind of change never wakes`; `its
host is not configured`; `the session's own push`; `the account's own change
coming back`.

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
fact in a digest's words under a digest's naming and trust rules, the path
of a thread as a digest names it
([Who is named in a digest](waking.md#who-is-named-in-a-digest)), and other
names reduced as
[Names in the commands' output](#names-in-the-commands-output) says. A
line's subject is cut to 200 bytes; a thread in a line's text, as in a
`bound` line, is not cut further. The kind is colored, and the time dimmed,
only when standard output is a terminal and `NO_COLOR` is not set.

## doctor

`claude-notify doctor` checks the configuration, the token and whether it
can write, the daemon's control socket, the budget, the security advisories
bound on github.com that the daemon could not read or read short, the hooks
or the plugin that supplies them in a Claude Code settings file
(`--settings`, default `settings.json` in `$CLAUDE_CONFIG_DIR` or
`~/.claude`), that `claude agents --json` parses, and that the daemon's own
live listing sees the sessions doctor's does. Each check prints `ok`, `warn`
or `fail`; doctor exits non-zero if any failed. It never edits the settings
file and makes no request that changes anything. A configuration that reads
no host fails the `config` check with the error in
[hosts](configuration.md#hosts), and doctor checks no token but runs the
other checks.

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

The `budget` line gives the budget github.com's last detection read
reported: its GraphQL budget, or its REST budget when
[What is read](advisories.md#what-is-read) says so. It warns while that is
below `budget-floor`.

While the daemon reports security advisories bound on github.com, the
`advisories` line follows the `budget` line, naming no advisory. It is `ok
advisories: N bound, all read`, N the advisories bound, unless the last
sweep that judged one of them left it unreadable or read it short. Then
`warn advisories: M of N bound advisories could not be read (REASON)` counts
those whose own read failed or that were told `The thread could not be
read.`, which [What a sweep reads](daemon.md#what-a-sweep-reads) says when
it is, REASON the reason most of them share, the first bound of those that
tie, in the form [The log](daemon.md#the-log) gives, `other` for one told so
because its reads were put off. When REASON is `not_found`, `status 401`,
`status 403` or `status 404`, which a token or an account that may not read
an advisory gives, the line goes on with what reading one takes: `warn
advisories: M of N bound advisories could not be read (REASON); GitHub
documents that reading them takes a classic token with repo, which can also
write, or repository_advisories:read, or a fine-grained token with read
access to them, and an account that administers the repository, is its
security manager or collaborates on the advisory`. And `warn advisories: M
of N bound advisories show fewer comments than they count; the token may not
see unpublished comments` counts those whose last read held fewer comments
than the advisory counts. Both warnings are printed when both apply, in that
order. The `advisories` line, and whether the token scopes line speaks of
advisories, are as of the daemon's last sweep, which counts the advisories
bound as it began: after the first `subscribe` or `watch` of an advisory,
doctor prints neither until a sweep begun since has ended, and an advisory
unbound is counted until then. A sweep that puts an advisory's reads off, or
whose read of it fails with its batch or its host's whole detection read
before it is told it could not be read, leaves it counted as an earlier
sweep left it. One that reads its detection but makes no content read of it
for the floor leaves it counted unreadable or not as an earlier sweep left
it, but counts it read short only if that detection read is short. The
daemon keeps these counts in memory only, and forgets an advisory's when it
is no longer bound: after the daemon starts, no `advisories` line is printed
until its first sweep, and an advisory counts as read until a sweep has
judged it otherwise since the daemon started.

The `directories` line names the configuration file doctor read, the one
`--config` or `CLAUDE_NOTIFY_CONFIG` names or else the default file, or
`no config file` when there is none (doctor does not run on a file it cannot
read), and the runtime and state directories it uses, or
`no runtime directory`, each path reduced as
[Names in the commands' output](#names-in-the-commands-output) says.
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

The daemon never writes to a forge, so doctor warns of a github.com token
that can write. GitHub gives a token's scopes in a header of its answer to
doctor's read of the account. When that header names any scope but
`user:email`, `repository_advisories:read` and those beginning `read:`, the
scopes line is `warn token scopes: can write (SCOPES); claude-notify only
reads, a read-only token is enough`, SCOPES being those scopes, each reduced
as [Names in the commands' output](#names-in-the-commands-output) says; when
it names none of them, an empty header included, it is `ok token scopes:
read-only`. When the answer has no such header, the line is `warn token
scopes: not available: GitHub reported no scopes (a fine-grained token?)`.
While the daemon reports a security advisory bound on github.com, a header
naming neither `repo` nor a scope beginning `repository_advisories:`, an
empty one included, gives instead `warn token scopes: cannot read
unpublished security advisories: GitHub documents that a classic token needs
repo, which can also write, or repository_advisories:read`, or, when it also
names a scope that can write, `warn token scopes: can write (SCOPES), though
claude-notify only reads, and cannot read unpublished security advisories:
GitHub documents that a classic token needs repo, which can also write, or
repository_advisories:read`; and one naming either and a scope that can
write gives instead `warn token scopes: can write (SCOPES); claude-notify
only reads, but has been tried only with a classic token with repo: GitHub
documents reading unpublished security advisories with
repository_advisories:read or with a fine-grained token's read access to
them, neither of which writes, and that a caller without write access to an
unpublished advisory is shown none of its comments`. A host other than
github.com names where its token came from, `the variable NAME`, `the file
PATH` or `GitLab's default source`, never the token; when it reports no
scopes, its scopes line is `warn token scopes (HOST): not available: GitLab
reported no scopes`. A host the daemon reads at a pace gets a `pace (HOST)`
check, `warn pace (HOST): held back by the host until TIME` while GitLab
holds it back, and a host the daemon reports unavailable `warn host HOST:
the daemon has not read its account since TIME; its threads are not read`.
There is no `budget` check when the daemon, or with no daemon to ask the
configuration, does not read github.com.

A token that cannot be found fails with `fail token: not found (REASON)`, an
account that cannot be read with `fail token: found, but the account could
not be read (REASON)`, REASON in the form [The log](daemon.md#the-log) gives, and a
live listing that cannot be read with `fail live listing: not read (WORD)`,
WORD one of the listing's reasons there. None gives the error's text, and
the first such
line ends with `; --log-level debug shows the cause`: doctor run with
`--log-level debug` logs each error to standard error.

The hooks check reads that one settings file: its hooks, and whether its
`enabledPlugins` has `"notify@claude-notify": true`, which is how a
user-scope install of the plugin, `notify`, is recorded, or
`"thread-notify@MARKETPLACE": true`, the plugin under its old name. The
new name counts only from the marketplace named `claude-notify`, the name
in this repository's marketplace file, which a fork or a mirror that keeps
the file keeps too; the old name counts from any marketplace. A plugin
named `notify` from any other marketplace may be another program's: it is
not the plugin in the table, and when `notify@claude-notify` is not
enabled, it adds, after the hooks line, `warn hooks: a plugin named
"notify" is enabled in PATH from a marketplace other than "claude-notify";
doctor cannot tell whether it is this program's plugin`. No line names
that marketplace. In the table, the plugin is either name,
and its line names the one enabled; PATH is the settings file, and the
section the two lines on the old name point to is
[The plugin's old name](install.md#the-plugins-old-name). It says:

| The settings file has | Result |
|---|---|
| the plugin under both names, with or without the hooks | `warn hooks: the plugin is enabled in PATH under both its names, "notify" and "thread-notify", so every hook runs twice (see "The plugin's old name" in the reference)` |
| all four hooks, and not the plugin | `ok`: all four present |
| the three context hooks and not `PostToolUse`, and not the plugin | `warn`: without it, a pull request is bound to the session that created it only when that session's own `gh pr create` printed it, and a merge request never is; add `claude-notify hook post-tool-use >/dev/null 2>&1 || exit 0` under `PostToolUse`, with no matcher and `"async": true` |
| all four hooks, `PostToolUse` under a matcher other than none, empty, `*` or `.*`, and not the plugin | `warn`: it runs only for the tools its matcher names, so a thread another tool creates is missed; remove the matcher |
| the plugin under its old name alone, and none of the hooks | `warn hooks: the plugin is enabled in PATH under its old name, "thread-notify"; it is now named "notify" (see "The plugin's old name" in the reference)` |
| the plugin under its new name, and none of the hooks | `ok` |
| the plugin and some or all of the hooks | `warn`: those hooks run twice; remove them or the plugin |
| none of the three context hooks, with or without `PostToolUse`, and not the plugin | `warn`: doctor reads only this file, so a plugin enabled elsewhere, or hooks in another settings file, are not seen |
| some of the three context hooks but not all, and not the plugin | `fail` |
| nothing: no file at the default path | `warn`, as for none of the hooks |
| nothing: no file where `--settings` or `CLAUDE_NOTIFY_SETTINGS` points | `fail` |
| a file it cannot read, or that is not a settings file | `fail` |
