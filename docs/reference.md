# claude-notify reference

The exact rules behind the [README](../README.md): every setting, every
rule for who can wake a session and who is named, and what `status` and
`doctor` print. [demo.md](demo.md) walks through one session and one pull
request, from binding the thread to waking the session.

- [Install details](#install-details)
- [The daemon](#the-daemon)
- [Delivery and receipts](#delivery-and-receipts)
- [Configuration](#configuration)
- [Binding threads](#binding-threads)
- [status](#status)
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

claude-notify reads GitHub with the token in `CLAUDE_NOTIFY_GITHUB_TOKEN`, or
else the one `gh auth token` prints; with neither, log in with
`gh auth login` or set the variable. It only reads, so a read-only token is
enough.

The hook commands always exit 0 and finish within 2 seconds. When the daemon
cannot be reached, or answers with a failure or with an answer the hook
cannot read, `session-start` and `user-prompt-submit` give the session the
line "claude-notify is unreachable; the state of bound threads is unknown.";
`stop` never prints anything. Releases v0.1.0 to v0.6.0 word that line
"claude-notify is unreachable; GitHub thread state is unknown." instead.

The thread-notify plugin, in
[`plugins/thread-notify`](../plugins/thread-notify) and listed by the
marketplace in
[`.claude-plugin/marketplace.json`](../.claude-plugin/marketplace.json),
declares the same three hook commands in
[`hooks/hooks.json`](../plugins/thread-notify/hooks/hooks.json), each with a
10-second timeout, run from the `PATH`. When `claude-notify` is not on that
`PATH`, each of them exits 0 and prints nothing. Its skill,
[`claude-notify`](../plugins/thread-notify/skills/claude-notify/SKILL.md),
renders this reference's rules for a session that receives a digest: what
a digest is and which commands exist.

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
(it refuses to start without `XDG_RUNTIME_DIR`; only one daemon runs at a
time), keeps bindings and state in `$XDG_STATE_HOME/claude-notify` (default
`~/.local/state/claude-notify`; a second daemon cannot open a state
directory one already holds), and stops cleanly on SIGINT or SIGTERM. It
reads the token's account once at start and exits if it cannot.

Run the daemon with the `CLAUDE_CONFIG_DIR` your sessions use and with
`claude` on its `PATH`. Before every socket digest it confirms the session
in `claude agents --json`, run in its own environment, as an `interactive`
entry; with another configuration directory, or no `claude`, it sees none of
your sessions and writes no socket digest, and everything waits for each
session's next turn. `claude-notify status` shows what the daemon's listing
holds, and `claude-notify doctor` fails when the daemon sees no session
while doctor's own listing sees some.

The daemon also finds the pull requests your sessions created or link from
that configuration directory (`~/.claude` with no `CLAUDE_CONFIG_DIR`): it must
be able to read both its `projects` directory, where the transcripts are,
and its `sessions` directory, and must see the sessions' processes, which it
needs to tell a running session from one that has exited. The directories
are found when the daemon starts; with another configuration directory it
infers no owners (see [Owner inference](#owner-inference)).

## Delivery and receipts

Each session has a durable queue of facts. A fact leaves it when a digest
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

## Configuration

Values come from flags, then `CLAUDE_NOTIFY_*` environment variables, then
`$XDG_CONFIG_HOME/claude-notify/config.yaml` (default
`~/.config/claude-notify/config.yaml`, or the file `--config` names), then the
defaults below. An environment variable is the key in upper case with `-` and
`.` as `_`: `budgets.thread-per-hour` is
`CLAUDE_NOTIFY_BUDGETS_THREAD_PER_HOUR`; lists there are space-separated.
A key the file has that no setting reads, a value of the wrong kind, and a
listed repository or login GitHub could never name are errors.

```yaml
interval: 1m                    # between sweeps
trusted-repos: [jhoblitt, rook/rook]   # owners or owner/name; your own are always trusted
wake-logins: [alice]            # may wake a session in any repository
wake-associations: [OWNER, MEMBER, COLLABORATOR]   # who else may wake a session; see below
bot-logins: [renovate-bot]      # automation GitHub does not mark as a bot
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
`resolve-timeout` (how long a binding command may wait on GitHub; default
8s, at most 9s, below the control connection's own 10s limit), `tick-interval`, `grace`, `fewer-checks-wait`, `fast-ci-window`,
`running-bound`, `slow-ci`, `content-window`, and under `delivery`,
`idle-deadline`, `end-confirm` (more than 2s), `start-grace`,
`ack-deadline`, `status-interval`, `send-timeout` and `list-timeout`; every
delivery value must be more than zero. Owner inference reads `infer`
(default `true`), `infer-every` (default 2m) and `max-inferred-per-session`
(default 20); the last two must be more than zero. `--log-level` and
`--log-format` set the log's level and format.

### wake-associations

`wake-associations` (default `[OWNER, MEMBER, COLLABORATOR]`) lists who,
besides the `wake-logins`, may wake a session, in every repository;
[Who can wake a session](#who-can-wake-a-session) says exactly what each
entry allows. Its entries are
GitHub's author associations, `OWNER`, `MEMBER`, `COLLABORATOR`,
`CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`, `MANNEQUIN` and
`NONE`, and two more: `ANY`, every account that is not a bot and not your
own, and `BOT`, bots. Entries match in any case; any other entry is an
error, and a repeated entry counts once. An empty list leaves only the
`wake-logins` able to wake a session; set it in the file as
`wake-associations: []`, since an empty `CLAUDE_NOTIFY_WAKE_ASSOCIATIONS`
is ignored and the file or the default applies. The daemon logs the list at start and `status` prints it. Three
examples:

- `wake-associations: [OWNER, MEMBER, COLLABORATOR]`, the default: a
  repository's owner, the members of the organisation that owns it, and its
  collaborators wake a session, and so does anyone GitHub reported able to
  push to it; a drive-by commenter and a bot do not.
- `wake-associations: [ANY]`: any account that comments on or reviews a
  bound thread wakes its session, but a bot does not, unless it is on
  `wake-logins`.
- `wake-associations: [ANY, BOT]`: a comment or review by any account on a
  bound thread wakes its session, bots included; your own never does.

## Binding threads

A thread is named by its URL, `https://github.com/OWNER/REPO/pull/N` or
`https://github.com/OWNER/REPO/issues/N`, or as `OWNER/REPO#N`.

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

A binding for a session id the daemon has not seen since it started is
made, with a note: it takes effect when that session next runs a hook, or
never, if the id is wrong.

### Owner inference

A session is also bound, as owner and with no command, to the pull requests
it creates with `gh pr create`. Every `infer-every`, and at the next sweep
after a session first registers or starts, the daemon reads which pull
requests the running sessions created and binds each one that is open, that
GitHub reports your account authored, that no session owns, and that no
`unsubscribe` opted out, to the session that created it, once that session
has registered through its hooks; when several did, the one that registered
most recently gets it. Only running sessions claim: a session that created a
pull request and exited is bound to it when it is resumed.

Inference never moves or removes a binding: `unsubscribe` and `assign` treat
an inferred binding like any other. After an `unsubscribe`, the pull request
is not inferred again while the session's transcript or GitHub still names
it as it was named then; after a rename of its repository it can be. Like
any new binding, an inferred one starts at the pull request's current state.
Closed and merged pull requests and issues are not inferred, a pull request
a session only links is inferred only by the rule below, and `status` marks
an inferred binding `inferred`.

The daemon asks GitHub about each pull request once a run; a pull request
that was closed when it first asked is not looked at again until the daemon
restarts, so `subscribe` binds one that was reopened. A read that fails is
tried again after 1, 2, 4 and 8 rounds, then not until the daemon restarts.
A round makes at most 20 reads, shared in turn among the sessions, and none
below `budget-floor`; one session's pull requests take at most four times
`max-inferred-per-session` reads a run. A session is given at most
`max-inferred-per-session` inferred bindings (explicit ones do not count);
at that cap it is given no more, and a pull request it is the most recent
claimant of is not offered to another session. `infer: false` turns
inference off.

Inference also binds a pull request someone else opened that you committed
to from a session. It is bound, as owner and inferred, to a running,
registered session when all of these hold: the session's transcript links
it, whether or not the session created it; it is open, and your account did
not open it; GitHub lists, among its 30 most recent commits, one whose
committer is your account; and that commit was made in the session's own
working directory. Made there means that the directory's HEAD reflog, among
its newest 5000 entries, has an entry for the commit whose message git wrote
as one of these:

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

Inference also binds the backports the Mergify app opens. Each round, once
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

A v0.4.0 binary reading a state directory this version wrote ignores the
records of a pull request you committed to and of how a backport's original
is yours: it shows such a pull request as one you did not open and every
recorded backport as `backport of your pull request #N`, and its next write
of the bindings drops the records, so a downgrade followed by an upgrade
loses them.

## status

`claude-notify status` shows the last sweep, the GitHub budget the daemon
last saw, the interactive sessions the daemon's own live listing holds and
the bound sessions missing from it, and each session that has bindings,
waiting or in-flight facts, an open digest or a delivery held back, with
those bindings and that delivery state; the other registered sessions are
counted, and the ids of up to 20 of them, most recently registered first,
are listed. With `--pending` it also shows the text of what waits for each
session, and with `--session` it shows one session; both are described
below. One line always gives the `wake-associations` list; with `ANY`
it says that any account that can comment on a bound thread can wake its
session, and with `BOT` that bots can too. Every name from GitHub is printed
reduced to `[A-Za-z0-9._/-]`.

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
nothing left is no name. It is shown nowhere but here: not in a digest, a
hook's output, the state files or the log.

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

## doctor

`claude-notify doctor` checks the configuration, the token and whether it
can write, the daemon's control socket, the budget, the three hooks or the
plugin that supplies them in a Claude Code settings file (`--settings`,
default `settings.json` in `$CLAUDE_CONFIG_DIR` or `~/.claude`), that
`claude agents --json` parses, and that the daemon's own live listing sees
the sessions doctor's does. Each check prints `ok`, `warn` or `fail`; doctor
exits non-zero if any failed. It never edits the settings file and makes no
request that changes anything.

The hooks check reads that one settings file: its hooks, and whether its
`enabledPlugins` has `"thread-notify@MARKETPLACE": true`, which is how a
user-scope install of the thread-notify plugin is recorded. Any marketplace
name counts, so a fork or a mirror of this one is recognised too. It says:

| The settings file has | Result |
|---|---|
| all three hooks, and not the plugin | `ok` |
| the plugin, and none of the hooks | `ok` |
| the plugin and some or all of the hooks | `warn`: those hooks run twice; remove them or the plugin |
| neither | `warn`: doctor reads only this file, so a plugin enabled elsewhere, or hooks in another settings file, are not seen |
| some of the hooks but not all, and not the plugin | `fail` |
| nothing: no file at the default path | `warn`, as for neither |
| nothing: no file where `--settings` or `CLAUDE_NOTIFY_SETTINGS` points | `fail` |
| a file it cannot read, or that is not a settings file | `fail` |

## Who can wake a session

Whether an author's comment or review on any thread, or their close, merge
or reopen of a thread someone else opened, can wake a session is decided
from what GitHub computes, never from text, the same way in every
repository; the first rule that fits decides:

1. your own account never can;
2. a login on `wake-logins` always can;
3. a bot, one GitHub marks as a bot or one on `bot-logins`, can only when
   `wake-associations` has `BOT`;
4. anyone else can when `wake-associations` has `ANY`, or has the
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
  failure on it (never while GitHub's rollup for the head is failing), a
  review decision change it did not cause, and close, merge or reopen by
  anyone, your own account included;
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
logs a warning, but no digest says so.

## Who is named in a digest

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
GitHub. From GitHub it carries only numbers, values from closed
vocabularies such as a CI state or a review decision, the first 7 hex
digits of a commit, and names. In a name every character outside
`[A-Za-z0-9._/-]` becomes `-`, and each kind is cut to a length: a login to
39 bytes, a check name to 40, a label to 50, a session id to 64, a host to
100 and a repository to 140. Logins, labels, check names and session ids
also have runs of `-` collapsed to one and `-` trimmed from both ends. At
most 5 check names and 10 labels are listed, and the rest counted.

## Not yet

- Health notifications: a failing wake path, failing sweeps, stranded wake
  facts, and sessions that never registered are not reported to you.
- Control from inside the sandbox: the binding commands need the control
  socket, which a sandboxed session cannot reach.
- Retirement of bindings to closed threads and to sessions that are gone.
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
- Restarting itself: the daemon exits when it cannot read GitHub at start,
  so a service manager or a person must start it again.
- Keeping state in memory across a restart: a restarted daemon forgets which
  digests were in flight, so their facts are sent again, and each session's
  permission mode until that session's next turn. Wake budgets start again
  and remembered push access is forgotten, so an author whose push access
  GitHub reports only with a review wakes nothing until their next review.
  It also forgets which sessions registered, so a bound session gets nothing
  on its socket until one of its hooks runs again (its next prompt or the
  end of its turn); what waited is delivered then. A `/clear` in a session
  before then, or while the daemon is down, leaves the old session's
  bindings under its old id: the daemon logs a warning, `status` shows that
  id as `not registered (bindings can be moved with assign)`, and
  `claude-notify assign` moves each thread to the new id.
