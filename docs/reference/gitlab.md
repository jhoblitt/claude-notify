# Reference: GitLab

## GitLab

claude-notify reads GitLab merge requests and issues on each GitLab host
the [`hosts`](configuration.md#hosts) block configures, alongside github.com when the block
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
not a thread reference: use https://github.com/OWNER/REPO/pull/N, https://github.com/OWNER/REPO/issues/N or OWNER/REPO#N, or for a security advisory https://github.com/OWNER/REPO/security/advisories/GHSA-ID or OWNER/REPO#GHSA-ID; for a GitLab host, https://HOST/PATH/-/merge_requests/N or https://HOST/PATH/-/issues/N, HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured
```

With github.com alone it ends after `OWNER/REPO#GHSA-ID`, and with GitLab
hosts alone it is `not a thread reference: for a GitLab host, use
https://HOST/PATH/-/merge_requests/N or https://HOST/PATH/-/issues/N,
HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured`.

A JSON release ([The state files](daemon.md#the-state-files) says which they are)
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
files](daemon.md#the-state-files)).

The comments and inline comments of a merge request or an issue are told
as [How comments are told](waking.md#how-comments-are-told) says, with one
difference: each kind's total is the number of its comments read, and
there is none while older notes precede those read, so a deletion is told
only while every note of the merge request or issue is read.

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
list](configuration.md#githubcoms-wake-list). Its default is `[OWNER, MAINTAINER,
DEVELOPER]`. GitHub's associations and lists never apply to a GitLab host:
the rules of [Who can wake a session](waking.md#who-can-wake-a-session) apply with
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
[What wakes and what is held](waking.md#what-wakes-and-what-is-held): an approval
and its withdrawal count as reviews, and there is no review decision change.

### Who is named on GitLab

A login is shown for a `wake-logins` login, a `bot-logins` bot (as a bot),
and, on a trusted path, an author who is not a bot and whose role is owner,
maintainer or developer: `@bob (maintainer)`. Everyone else is described by
role: `a member of the project (reporter)`, with the role's word;
`another account`, for no membership; or `a bot`. Label names, and job names
on your own merge requests, are shown only on trusted paths. A login is cut
to 255 bytes and a path to 1,024, so a digest's link is never cut; outside a
digest's text, `status` and the binding commands cut a login or a path they
print as
[Names in the commands' output](commands.md#names-in-the-commands-output)
says.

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
it is made again at the next sweep, in the order
[What a sweep reads](daemon.md#what-a-sweep-reads) gives. `status` counts
the threads whose reads the last sweep skipped. When a paced host's reads
have been skipped in 5 sweeps in a row, the daemon logs once a run `reads were
skipped for the host's pace or its share of the sweep in 5 sweeps in a row;
raise its requests-per-minute, bind fewer threads, or check that it answers
promptly`.
[What a sweep reads](daemon.md#what-a-sweep-reads) says when a thread whose
reads keep being skipped is told it could not be read.
