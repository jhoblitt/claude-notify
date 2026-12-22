# Reference: the daemon

## The daemon

The daemon sweeps the threads sessions are bound to, works out what changed,
and delivers a digest to each session bound to a thread that changed: over
the session's messaging socket when the session has registered through its
hooks and is not in bypass-permissions mode, otherwise through its hooks at
its next turn. It holds its control socket at
`$XDG_RUNTIME_DIR/claude-notify/control.sock` (it refuses to start without
`XDG_RUNTIME_DIR`; one daemon runs per runtime directory, and a second exits
with `another claude-notify daemon holds the control socket`), keeps
bindings and state in `$XDG_STATE_HOME/claude-notify` (default
`~/.local/state/claude-notify`; one daemon runs per state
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
session's next hook registers it as before, whatever the file held. A file
that is not a regular file of yours with mode 0600, in a directory of yours
that no one else may enter, or that does not read as this version's, is
removed with the warning `session registrations file did not load; removed`,
and the daemon starts with no registrations.

A `/clear` gives a session a new id, and the session-start hook it then runs
registers that id. When the hook names the session's messaging socket, whose
name gives the session's process id, and the daemon holds a registration of
that process under another id, it moves that id's records to the new one:
its bindings and opt-outs, what it was last told about each thread, the
facts waiting for it or in a digest it had not completed, which all wait
again, and the wakes it spent on each thread and its last exempt wake on
each, as [Budgets](waking.md#budgets) counts them; its wakes counted against
`budgets.session-per-hour` and `budgets.session-per-day` stay with the old
id. The move is refused when both ids hold bindings, and the daemon logs
`moving session records refused; their bindings can be moved with assign`; a
move that could not be written is tried again at each sweep. When the daemon
holds no such registration, as after a `/clear` made while the daemon is
down or before the session's kept registration is confirmed, nothing moves:
`status` shows the old id as
`not registered (bindings can be moved with assign)`, and
`claude-notify assign REF NEW --from OLD` moves each binding to the new id.
Since an `assign` ends no opt-out (see
[Binding threads](binding.md#binding-threads)), an opt-out recorded for the
old id stays with it: the new session can be bound to that opt-out's thread
again without a command.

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
[A second account](../../README.md#a-second-account) gives the steps. Every
command and hook reaches the socket in the runtime directory
`--runtime-dir` names, else `CLAUDE_NOTIFY_RUNTIME_DIR`, else the
`runtime-dir` its configuration file sets, else `$XDG_RUNTIME_DIR`; its
configuration file is the one `--config` names, else the one
`CLAUDE_NOTIFY_CONFIG` names, else the default file when it exists. So a
session whose environment sets `CLAUDE_NOTIFY_CONFIG` reaches that file's
daemon through the plugin's hooks as they are. Two units run the daemon
under systemd:
[`contrib/systemd/claude-notify.service`](../../contrib/systemd/claude-notify.service)
runs `claude-notify daemon` on the default file, and the template
[`contrib/systemd/claude-notify@.service`](../../contrib/systemd/claude-notify@.service)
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
another configuration directory it binds nothing from the transcripts,
though it still binds a pull request or merge request at creation through
the `PostToolUse` hook (see [Automatic binding](binding.md#automatic-binding)).

### What a sweep reads

A sweep reads each host's bound threads in two steps. The first, the
detection read, reads every bound thread: on a GitHub host, one GraphQL
query for each batch of at most 50 pull requests, issues and repositories of
bound advisories, which also gives the host's GraphQL budget, and then, on
github.com, each bound security advisory's REST reads, as
[What is read](advisories.md#what-is-read) says. The second makes the
content and CI reads that are due: first the CI read, of every thread due
one at once, and then the content reads, the threads whose content was read
longest ago first and one not read since the daemon started first of all,
so a sweep that ends among them leaves the threads it reached read in full,
and the next sweep begins with those it did not reach.

Once the sweep's deadline has passed, on every host of the daemon, a read
it cut short after the host's detection read was made is skipped, not
failed, and so is every read of the host still due that sweep, as a read a
host's pace refuses is ([Pace](gitlab.md#pace)): a content or CI read, a
member lookup, and the detection of a thread the host's detection read
reports cut short, as a GitLab host's does for the threads after the cut. A
read the provider puts off stays put off, as
[What is read](advisories.md#what-is-read) says of an advisory. A thread
whose content read the deadline cut goes behind the threads that sweep did
not reach, so a thread that cannot be read within a sweep holds no other
back, and is itself told `The thread could not be read.` once its reads have
been skipped as many sweeps in a row as below. A detection read the deadline
cuts as a whole fails the host's detection read. A detection, content or CI
read cut because the daemon is stopping fails; a member lookup whose context
has ended is skipped, whatever ended it. A host's count of the threads
skipped is on its line in [status](commands.md#status); where `status`
prints no line for github.com, its user sees the last sweep `partial`, as
the monitor's `sweep` line shows it, and when the reads of a host that is
not paced, github.com among them, have been skipped in 5 sweeps in a row,
the daemon logs once a run `reads were skipped when the sweep's time for
the host ran out in 5 sweeps in a row; bind fewer threads, raise
sweep-timeout, or check that the host answers promptly`.

Against `budget-floor`: the detection read's GraphQL queries are made
whatever budget is left, and the content and CI reads are not made in a
sweep whose detection read reports less budget left than the floor, an
advisory's content, served from what its detection read decoded, included.
The budget a github.com detection read reports is its GraphQL budget, or the
REST budget when [What is read](advisories.md#what-is-read) says so. The
detection read's advisory requests are not made while github.com's REST
budget is below the floor and its reset is ahead. A sweep then makes no
request that could give a new REST budget, so the advisory requests it puts
off for the floor are made again only once that reset has passed, or once a
command's read of an advisory has given a REST budget that is not below the
floor. Until that reset passes, the REST budget a sweep last saw keeps
counting in the budget github.com reports, and so against the floor, even
after the last advisory is unbound.

A thread whose own detection fails, one GitHub does not show for instance,
is told `The thread could not be read.` at once. One whose reads fail in
another way, its detection batch failing while its host's other batches are
read, its host unavailable, not configured or failing to prepare, or a
content read that is due or the CI read a new binding needs failing, is told
so after 5 sweeps in a row without a usable read: a usable read ends the
run, and a sweep that puts its reads off, or one below the floor, leaves it
as it was. A thread whose reads are skipped or put off 10 sweeps in a row is
told `The thread could not be read.` too: a sweep that reads it, or fails to
read it, ends that run, but for a sweep whose host's detection read is made
and fails as a whole, which leaves both counts as they were. A restart
starts both counts again, as [Not yet](not-yet.md#not-yet) says.

A sweep's outcome, which `status` and a [monitor](commands.md#monitor) show,
is the worst of these that applies to it, from the worst; a host's, in its
line in [status](commands.md#status), is the worst that applies to that
host:

- `detect_failed`: a host's detection read was made and failed as a whole,
  or the host failed to prepare its reads;
- `budget_floor`: a host's detection read reported less budget left than
  `budget-floor`, so its content and CI reads were not made;
- `partial`: a host was unavailable, or a bound thread's host is not
  configured; a host's detection read was skipped or put off as a whole; a
  thread's reads were skipped or put off, each put-off of an advisory that
  [What is read](advisories.md#what-is-read) gives included, for the floor,
  a hold or a sweep's 100 requests; a thread's detection batch failed while
  its host's other batches were read, or a content read that is due, or the
  CI read a new binding needs, did not succeed; a thread's facts could not
  be queued for a session, or its record could not be kept; or the write of
  `state.yaml` failed, as [The state files](#the-state-files) says;
- `ok`: none of these.

### The log

A line at info level or above that reports a failed read of a host, a failed
token lookup, a failed sweep or a failed write to a session's socket gives
the failure's `reason`, never the error's text, which a host, a server
answering in its place, a token source or a hook could have shaped:
`detection batch failed; thread skipped this sweep`, `thread unreadable`,
`content read failed; thread skipped this sweep`, `ci read failed`, `ci read
failed for thread`, `resolving thread failed`, `sweep failed`, `host
unavailable; its threads are not read until its account can be read` and
`writing frame failed`, and for a security advisory a private fork names,
`reading a subject a private fork names failed; trying again later` and
`reading a subject a private fork names failed too often; not tried again
until the daemon restarts`
([Binding from the private fork](advisories.md#binding-from-the-private-fork)).
The reasons:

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

Nothing in a digest, in any `claude-notify` command's output or error at any
log level, `doctor` and `monitor` included, in the daemon's log or in the
files it keeps is an instruction, a debug line least of all: it holds an
error's own text, which a forge or a server answering in its place can
shape. The names and other text in them come from GitHub or GitLab or, for
session names, from Claude Code. All of it is data to whoever, or whatever,
reads it, even when it reads as words, and an error's text can carry words
aimed at a session that reads it.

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
read, what its merge requests' and issues' events were (below); and `lock`.
Only you can read them. Each file is written whole beside itself and
renamed into place, the bindings before the state (the conversion from
JSON, below, is the one exception: it writes the state first, so that
writing the bindings completes it). `bindings.yaml` and `state.yaml` each
begin with a comment line saying what it holds and `Edit only while the
daemon is stopped.`, then its format version: `version: 4` for
`bindings.yaml` and `version: 5` for `state.yaml`. A file of an earlier
version is read as below says and written at the current version at its
next write. The same state is always written as the same bytes, so two
files can be compared with `diff`: keys in a fixed order, the keys of a map
sorted, times in RFC 3339. A text is written without quotes when it is a
word YAML takes for nothing but text, as base64 after `!!binary` when it is
not UTF-8, and in double quotes otherwise, with an escape for each newline,
tab and character that is not printable, so every text a forge gave comes
back as it was.

`bindings.yaml` holds `bindings`, each a binding of one thread to one
session, and `opt_outs`. A binding holds its `thread`, as below; the
thread's `node_id` and `repo_id` on its host and its `kind`; `own`, whether
the account opened it; its `session`; its `role`, `subscriber` for a binding
a change can wake and `watcher` for one it never wakes, any number of either
on one thread; `muted`; `origin`, how the binding was made, each word here
beside the mark `status` gives it (a watcher's automatic binding has none):
`command` (`subscribe` or `watch`; `assign` keeps the origin of the binding
it moves), marked `explicit`; or, for an automatic binding, the way that
made it, as [Automatic binding](binding.md#automatic-binding) names them:
`creation` (`inferred at creation`), `transcript`
(`inferred from the transcript`), `committed` (`inferred from commits`),
`backport` (`inferred as a backport`) or `fork`
(`inferred from a private fork`); left out, and marked `inferred`, when the
binding was made automatically by a path an
earlier version did not record; and, only when set, `backport_of`, the
number of the pull request a backport derives from, `committed`, whether the
account committed to it, and `basis`, what a subscriber binding rests on (on
a backport, `committed` or `assigned`, and none when the account opened the
original; `fork` on a security advisory's binding that
[Binding from the private fork](advisories.md#binding-from-the-private-fork)
made or marked). A thread, here and wherever the files hold one, is its
`host`, its `repo`, its `space` when it has one, and its `number`, or in its
place an `ident` for a subject its host names by an identifier, as GitHub
names a security advisory. An opt-out is a thread's keys and the `session`
it is for, which one an earlier version wrote leaves out; what records an
opt-out, whom it holds for, and how a rename of the thread's repository ends
it, are in [Automatic binding](binding.md#automatic-binding).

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
is lost but one: the binding change an `assign` tells the session it moved
from is made by nothing that is read again, so it is written before
`assign` answers, and a crash between the `assign`'s move and that write
loses it. When it cannot be written, the binding still moves and `assign`
prints `assigned REF to session SESSION; the session it moved from could not
be told`.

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
- `wakes`: the wakes each session was allowed, and each session's wakes
  and last exempt wake on each thread, so a restart neither refills the
  [budgets](waking.md#budgets) nor reopens an `exempt-window`. Each entry of
  a thread's wakes or exemption names its `thread` and the `session` that
  spent them. At start the daemon drops what no window covers any longer
  and any time later than the start, an entry whose `session` is not a
  session id, and an entry whose session is no longer bound to that thread
  in the role a change wakes, as a running daemon forgets it.
- `pushes`: each author a host reported able to push to a repository, with
  when it last did (see [Who can wake a session](waking.md#who-can-wake-a-session)).
  At start the daemon drops an entry older than its host remembers (90 days
  on GitHub), later than the start, or of a host that is not configured or
  reports no push access.
- `holds`: when the hold a GitLab host's 429 set ends (see [Pace](gitlab.md#pace)).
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
again (see [What is read](gitlab.md#what-is-read)). Its comment line says what it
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
never read (see [Pace](gitlab.md#pace)). A file deleted while the daemon runs
is written again from memory at the next write; to have the events read
afresh, delete it while the daemon is stopped. Releases before v0.16.0
never read it; v0.16.0 and later read it at version 1, as this release
writes it, and remove it as above when it does not load, so going back to
any of them needs nothing for it.

When a write of `state.yaml` fails, the daemon logs `storing record failed`
at error level as writes start to fail and once a sweep while they go on
failing (the repeats between sweeps at debug level), goes on from what it
holds in memory, and tries again at the next write; every sweep is
`partial` until a write succeeds, which it logs as `storing records
succeeded again`.

Most of the text in these files, and in the `.migrated` JSON files below,
came from a forge: logins, labels, check and job names, paths, commit ids,
written by other people. [The log](#the-log) says what all of it is to
whoever, or whatever, reads it: a Claude Code session you ask to fix a line
reads it as it reads any text it is given, and text on a forge can carry
instructions aimed at a session.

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
behind your back. Under the systemd unit, stop the unit before you edit the
file (`systemctl --user stop claude-notify`): the unit starts the daemon
again every 30 seconds, so the first save that loads would start it in the
middle of your edit, and a start that reads `digests` rewrites the file at
once. A file does not load when it is not YAML, holds a second document or
an alias, has a key the file does not have at its version or the same key
twice, a value of the wrong type, no version, an empty one or one below 3, a
binding that breaks a rule every binding keeps (an empty session, a role
other than `subscriber` or `watcher`, an `origin` other than the six above,
a thread with no host or repo, or without exactly one of a number above zero
and an identifier of 1 to 64 letters, digits and `-`, an empty `node_id` or
`repo_id`, a `basis` that is not 1 to 32 lowercase letters and `_`,
`backport_of`, `basis` or `committed` where they cannot be, or a session
bound to a thread twice; a binding under a session id that is not one is
dropped instead, as below), or an opt-out whose `session` is not a session
id or whose thread has both a number and an identifier, or an identifier of
another form. The error names the file, the line the parser or the check
reports, what is wrong, and what to do; it never quotes the file:

```text
opening the registry in DIR: DIR/bindings.yaml does not load: line 12: unknown key; fix that line, or copy bindings.yaml.bak over the file
opening the registry in DIR: DIR/state.yaml does not load: line 40: wrong type: want an RFC 3339 time; fix that line, or delete the file, after which every bound thread is read afresh and nothing already pending is delivered
```

Without a backup the first ends at `fix that line`; when the parser names
no line, the line is left out and it says `fix the file`. When the line
named is in one of the sections of what the daemon learned (`threads`,
`wakes`, `pushes`, `holds` or `digests`), deleting that section is
enough, and costs only what losing it costs (above). A `bindings.yaml`
whose version is above 4, or a `state.yaml` whose version is above 5, is
refused as `file written by a newer version`, before any other line is
judged. A
missing `bindings.yaml` is restored from `bindings.yaml.bak`, which the
daemon logs and `status` shows. A missing `state.yaml` opens as empty; when
`bindings.yaml` or its backup is there, the daemon also logs that the
observed state and pending facts were lost, `status` shows it, and every
binding is read afresh. On a first start, with neither, nothing is logged.

A binding under a session id that is not one, as
[Binding threads](binding.md#binding-threads) says, does not stop the start:
releases up to v0.16.0 took any id as given, and no session can hold such
a binding. It is dropped, from `bindings.yaml` as from the `bindings.json`
of a directory being converted, and at each start that drops any the
daemon warns `bindings under a session id no Claude Code session has were
dropped; an earlier release took the id as given`, with their count as
`bindings` and none of the ids. The next write of `bindings.yaml`, at the
next change to a binding, no longer holds them; `bindings.yaml.bak` then
keeps the file as it was read, and a converted `bindings.json` is kept as
`bindings.json.migrated`.

The releases that write YAML but read no GitLab issue, v0.13.0 to v0.17.1,
refuse to start on this state directory, as below. Once the steps there take
the files back for one, such as v0.16.1, it cannot read a bound issue: its
sessions are told `The thread could not be read.`, and the issue is read
again once this release runs again. While the earlier release runs, its own
commands cannot name an issue, and so cannot remove an issue's binding.
After an upgrade, until the daemon is restarted on the new release, the old
daemon refuses a new command binding an issue, `subscribe` or `watch`, with
`daemon refused the request: the daemon could not read the request
(bad_body)`, while `unsubscribe`, `mute`, `unmute` and `assign` act on an
issue binding it already holds.

An earlier release that starts on this state directory but reads no
security advisory, such as v0.19.0, loads an advisory's binding, but its
sessions are told `The thread could not be read.`, and the advisory is read
again once this release runs again. While the earlier release runs, its own
commands cannot name an advisory, and so cannot remove an advisory's
binding: stop the daemon and delete the binding from `bindings.yaml`, or
return to this release and `unsubscribe`. After an upgrade, until the
daemon is restarted on the new release, the old daemon refuses every
command naming an advisory with `daemon refused the request: the daemon
could not read the request (bad_body)`. A release that reads advisories but
completes no advisory's id alone, as
[Naming an advisory](advisories.md#naming-an-advisory) says this one does,
refuses a command naming an advisory by its id alone in those words too.
An earlier release that reads no security advisory, and one that reads
advisories but binds none from a private fork, count toward
`max-inferred-per-session` every automatic subscriber binding but a
backport's: there an advisory's binding made from its private fork
(`origin: fork`) counts, so a session may be given one fewer pull request
automatically for each such binding it holds while that release runs.

An earlier release describes the author of a waiting fact who collaborates
on an advisory as it describes an author with no association, `another
account`. A release that reads advisories without the rules of
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory)
holds a change of state of an advisory the account did not create.

Until the daemon is restarted on this release, an earlier release's daemon
still allows one subscriber a thread. This release's `claude-notify` run
against it prints, where that daemon refuses
a `subscribe` because another session is subscribed to the thread, and
where it refuses an `assign` because no binding of the thread is one a
change wakes, `daemon refused the request: the daemon is still an earlier
release, which allows one subscriber a thread; restart it on this release`,
and nothing changes. That daemon refuses `assign --from` with `daemon
refused the request: the daemon does not know the request (unknown_op)`,
and moves nothing; `assign` without `--from` moves the binding that daemon
holds as the one a change wakes, as that release did, and a watcher's
binding moves once the daemon is restarted on this release. `status` shows
that daemon's subscriber binding as `subscriber`, marked `explicit` or
`inferred` as before; `watch`, `unsubscribe`, `mute`, `unmute`, `status
--pending`, `monitor` and the hooks work as with that release.

An earlier release's `claude-notify` run against this release's daemon works
as with that release, with these differences: its `subscribe` is never
refused because another session is subscribed to the thread; its `status`
shows a subscriber binding as `subscriber THREAD`, marked `explicit` when a
command made it and, when none did, neither `explicit` nor `inferred`; its
`monitor` prints the lines this daemon composes as they are, the marks a
`bound` line gives included; it has no `--from`, and its `assign` of a
thread several sessions are bound to prints
`daemon refused the request: several_bound`, and of a thread no session is
bound to, `daemon refused the request: no_binding`.

A `bindings.yaml` at version 3, as earlier releases wrote it, is read with
the keys and rules version 3 had: `role: owner` is the role this version
writes as `role: subscriber`; `explicit: true` is `origin: command` and
`explicit: false` an origin not recorded; `backport_basis` is `basis`; and
an opt-out names no session, as
[Automatic binding](binding.md#automatic-binding) says of one an earlier
release recorded. A key version 4 added (`origin`, `basis`, a thread's
`ident`, an opt-out's `session`) does not load there, as an unknown key, nor
does a role other than `owner` or `watcher`
(`the role is not one this version of the file holds`), a second `owner` of
a thread, or a `backport_basis` other than `committed` or `assigned` or
without `backport_of`. A `state.yaml` at version 4 recorded a thread's wakes
and exemption without the session that spent them: each goes to every
session bound to that thread then in the role a change wakes, and is dropped
when there is none (the thread is no longer bound, or bound only by
watchers); a `session` or an `ident` does not load there. A `state.yaml` at
version 3, as v0.13.0 to v0.14.0 wrote it, is read as one with nothing
learned. Neither file is rewritten at open for its version alone:
`bindings.yaml` is written at version 4 at the next binding change, and
`state.yaml` at version 5 at its next write.

The releases that write YAML before v0.19.0, v0.13.0 to v0.18.0, refuse to
start, before judging any line, on a `bindings.yaml` at version 4, with
`format version 4, this build reads 3: file written by a newer version`,
and on a `state.yaml` at version 5, with `format version 5, this build reads
4: file written by a newer version` (`this build reads 3` for v0.13.0 to
v0.14.0); under the systemd unit such a release keeps restarting and
failing. It never falls back to `bindings.yaml.bak`. To go back to one, stop
the daemon (under the systemd unit, `systemctl --user stop claude-notify`),
then:

- In `bindings.yaml`, change `version: 4` to `version: 3`. On each thread,
  keep at most one binding with `role: subscriber` and change it to
  `role: owner`; change each other one to `role: watcher` and remove its
  `backport_of:`, `basis:` and `committed:` lines, or remove that binding,
  since version 3 allows one subscriber a thread and none of those lines on
  a watcher. Change each `origin: command` to `explicit: true` and remove
  every other `origin:` line; on a binding with a `backport_of:` line rename
  `basis:` to `backport_basis:`, and remove a `basis:` line from any other;
  and remove the `session:` line of each opt-out, which makes it an opt-out
  of every session (see [Automatic binding](binding.md#automatic-binding)).
  An `origin: fork` or `basis: fork` line is only on an advisory's binding,
  which the next step removes.
- In both files, remove every binding and opt-out, and every delivered
  record and pending fact, whose thread has an `ident:` line, since versions
  3 and 4 refuse the key; and in `state.yaml` remove each entry of the
  top-level `threads` list whose `node_id` ends in `/` and an advisory's id,
  which holds what the daemon last read of that advisory. That loses the
  bindings of
  [security advisories](advisories.md#github-security-advisories), and
  nothing else, and leaves nothing of an advisory in either file; the
  daemon's log names an advisory wherever it names a thread, and the step
  does not remove it from a log already written. Left in place, such a
  `threads` entry is not used by the older release, since no binding holds
  its node, and is gone from `state.yaml` the next time that release writes
  the file. `bindings.yaml.bak` can still hold an advisory's bindings until
  the older release's first binding change replaces it; delete it to leave
  none there.
- In `state.yaml`, change `version: 5` to `version: 4` and remove the
  `threads` and `exempt` lists under `wakes`, which costs each thread's
  wake budget and exemption: they start afresh.

`bindings.yaml.bak` holds the file as it was before the last binding
change, at version 3 only when that change was the first this release
made. Then start the older release; for v0.13.0 to v0.14.0, first take
`state.yaml` back to version 3 as follows.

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
only the steps above. Then start the older release.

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
