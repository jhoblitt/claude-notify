# Reference: configuration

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
budget-floor: 2000              # see waking.md#budgets
budgets:                        # wakes; zero or negative is rejected
  thread-per-hour: 4
  session-per-hour: 12
  session-per-day: 60
  exempt-window: 6h             # first close, merge or reopen per thread and session skips the hourly budgets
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
delivery value must be more than zero. Automatic binding reads `infer`
(default `true`), `infer-every` (default 2m) and `max-inferred-per-session`
(default 1000); the last two must be more than zero; what `infer: false`
switches off is in [Automatic binding](binding.md#automatic-binding).
`register-note` (default `true`): `false` leaves out
[the standing note](install.md#the-standing-note) that the thread-notify
plugin's session-start hook gives. Every command of an earlier release
refuses the key as unknown, but for the hooks, which never fail and ignore
it. `--log-level` and `--log-format` set the log's level and format.

### github.com's wake list

github.com's `wake` (default `[OWNER, MEMBER, COLLABORATOR]`) lists who,
besides its `wake-logins`, may wake a session, in every repository;
[Who can wake a session](waking.md#who-can-wake-a-session) says exactly what each
entry allows. Its entries are
GitHub's author associations, `OWNER`, `MEMBER`, `COLLABORATOR`,
`CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`, `MANNEQUIN` and
`NONE`, and two more: `ANY`, every account that is not a bot and not your
own, and `BOT`, bots. Entries match in any case; any other entry is an
error, and a repeated entry counts once. An empty list, `wake: []`, leaves
only the `wake-logins`, and on a security advisory its collaborators other
than bots
([Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory)),
able to wake a session. The daemon logs the list at start, as
`"github.com":{"wake":[...]}`, and `status` prints it. Three examples, each
under `hosts.github.com`:

- `wake: [OWNER, MEMBER, COLLABORATOR]`, the default: a
  repository's owner, the members of the organisation that owns it, and its
  collaborators wake a session, and so does anyone GitHub reported able to
  push to it; a drive-by commenter and a bot do not.
- `wake: [ANY]`: any account that comments on or reviews a
  bound thread wakes the sessions subscribed to it, but a bot does not,
  unless it is on `wake-logins`.
- `wake: [ANY, BOT]`: a comment or review by any account on a
  bound thread wakes the sessions subscribed to it, bots included; your
  own never does.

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
| `wake` | GitHub: `[OWNER, MEMBER, COLLABORATOR]`; GitLab: `[OWNER, MAINTAINER, DEVELOPER]` | who besides `wake-logins` may wake a session; see [github.com's wake list](#githubcoms-wake-list) and [GitLab](gitlab.md#gitlab) |
| `wake-logins` | none | logins that may wake a session on any path of this host |
| `bot-logins` | none | automation the host does not mark as a bot |
| `trusted` | none | on github.com, owners or owner/name repositories whose threads are trusted; on GitLab, groups or projects whose threads are |

github.com's entry, `provider: github`, takes `provider`, `enabled`, `wake`,
`trusted`, `wake-logins` and `bot-logins`. The other keys do not apply to
it: its token comes from `gh` or `CLAUDE_NOTIFY_GITHUB_TOKEN` (see
[Install details](install.md#install-details)), its address is fixed, and its pace is
GitHub's own budget. Its `trusted` entries are an owner or `owner/name`, and
its `wake-logins` and `bot-logins` entries GitHub logins; the repositories
of your own account are always trusted. GitHub Enterprise is not supported.

`web` and `api` are `https` only: a scheme, a host, an optional port and an
optional path, with no trailing `/`, query or fragment. At most one of
`token-env` and `token-file` may be set; with neither, `glab` is asked, as
[GitLab](gitlab.md#gitlab) says. A list is a YAML list or words separated by spaces.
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
[Naming an issue](gitlab.md#naming-an-issue) describes, and `unsubscribe`, `mute`,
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
other lines giving their [reason](daemon.md#the-log): `reading ca-file PATH: ...`
and `ca-file PATH holds no certificate`; and for the token, `the variable
token-env names is not set` (naming no variable, since a token pasted into
`token-env` would be printed), `token variable NAME is empty` for one set
but blank, `reading token file PATH: ...`, `token file PATH is empty`,
`token from the variable NAME is not a token`, `token from the file PATH is
not a token`, and `no gitlab token: set token-env or token-file in the
host's settings, or log in with glab`, followed by `: running glab: ...`
when `glab` could not be run. At start, any of them makes the host
unavailable, or stops a daemon that reads it alone (see
[The daemon](daemon.md#the-daemon)); later, a token that cannot be found fails that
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
