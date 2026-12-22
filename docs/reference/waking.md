# Reference: what wakes a session

## Who can wake a session

This section is github.com's; a GitLab host's rules are in
[Who can wake a session on GitLab](gitlab.md#who-can-wake-a-session-on-gitlab).
Whether an author's comment or review on any thread, or their close, merge
or reopen of a thread someone else opened, can wake a session is decided
from what GitHub computes, never from text, the same way in every
repository. The lists are github.com's entry's in the [`hosts`](configuration.md#hosts)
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

On a security advisory a rule of its own comes before rule 4, as
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory)
says.

An association describes the author's standing in the repository: `OWNER`
owns it, `MEMBER` is a member of the organisation that owns it (every
member, whether or not they can write to that repository), `COLLABORATOR`
was added to it, `CONTRIBUTOR` has committed to it before, and
`FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`, `MANNEQUIN` and `NONE` are the
rest. GitHub reports no association for whoever closed, merged or reopened a
thread, so on a thread someone else opened that does not count as the
session's own ([What wakes and what is held](#what-wakes-and-what-is-held))
such an action wakes a session only by rules 2 and 3, `ANY`, or push access.

`ANY` means that anyone on GitHub who can comment on a thread a session is
subscribed to can wake that session, within the budgets, by commenting or
reviewing; the author of a thread someone else opened can also wake it by
closing or reopening that thread. claude-notify never relays what they
wrote, but a woken session will usually go and read the thread with its own
tools, so their text reaches the session that way.

## What wakes and what is held

A session subscribed to a thread is woken for:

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

A change of a
[security advisory](advisories.md#github-security-advisories)'s state,
whichever of its five states it moves to, counts as a close, merge or reopen
does, here and for `exempt-window` in [Budgets](#budgets).

A backport that inference bound, and a pull request inference bound as one
you committed to (see [Automatic binding](binding.md#automatic-binding)),
count as the session's own threads, though you did not open them; a digest
calls the latter `pull request you committed to`. A security advisory a
session is subscribed to counts as its own thread too, whoever created it,
though it has no head, CI or review decision, as
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory)
says.

Each session subscribed to a thread is decided apart, through its own
binding and under its own [budgets](#budgets): one change can wake every
one of them, and two of them can be decided differently, since a pull
request one session's binding holds as a backport or as one you committed
to counts as that session's own thread only. A watcher is never woken. Its
copy is held, as `watched, not subscribed`, and so is a muted subscriber's,
as `muted thread`.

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

### How comments are told

A session is told of a GitHub thread's comments from the newest
`content-window` of them the content read returns, against what the
session was last told: the new comments, as `2 new comments from ...`; the
comments edited since the session was last told, as `1 comment edited by
...`; and the comments deleted, as `1 comment deleted.`, which names no
one. New and edited comments are told with their authors, as
[Who is named in a digest](#who-is-named-in-a-digest) says. Comments are
counted deleted when the thread's total of comments, as GitHub gives it,
falls below the total the session was last told plus the new ones, so a
comment deleted and another added in one sweep are both told; a total
above that is told as `N more items arrived than were examined.`
(`1 more item arrived than was examined.` for one). A pull request's
reviews and inline comments are counted the same way, each kind against
its own total. A new comment wakes a session as the list above says; an
edit and a deletion are held.

### Budgets

These are the `budgets` and `budget-floor` keys of the
[configuration](configuration.md#configuration), with their defaults:

| Key | Default | Limits |
|---|---|---|
| `budgets.thread-per-hour` | 4 | wakes for one session on one thread in an hour |
| `budgets.session-per-hour` | 12 | wakes for one session in an hour |
| `budgets.session-per-day` | 60 | wakes for one session in a day |
| `budgets.exempt-window` | 6h | first close, merge or reopen per thread and session skips the hourly budgets |
| `budget-floor` | 2000 | points left in github.com's GraphQL budget, or requests left in its REST budget, for the sessions' own use |

Every value under `budgets`, `exempt-window` included, must be more than
zero. Which reads a sweep still makes when it finds less than
`budget-floor` left, and the outcome `status` gives that sweep, are in
[What a sweep reads](daemon.md#what-a-sweep-reads); the daemon logs a
warning, but no digest says so. A GitLab host has no such budget: it is
paced instead (see [Pace](gitlab.md#pace)).

## Who is named in a digest

This section is github.com's; a GitLab host's rules are in
[Who is named on GitLab](gitlab.md#who-is-named-on-gitlab). Who is named in
a digest is decided apart from who can wake, so allowing an author to wake
never makes their login appear. A login is shown only for a `wake-logins`
login, a `bot-logins` bot (as a bot), or, in a trusted repository, an author
who is not a bot and whom GitHub reports on the item as owner, member or
collaborator or as able to push, or reported able to push to it within the
last 90 days unless the item itself reports that they cannot: the naming
v0.1.0 had there. In other repositories only those two lists are named.
Everyone else is described by the item's association: "a maintainer of the
repository" (owner, member, collaborator or able to push, with the standing
word), "a contributor", "a first-time contributor", "another account", or "a
bot"; authors described alike are counted together. How a digest names or
describes a collaborator on a security advisory is in
[Who can wake a session on an advisory](advisories.md#who-can-wake-a-session-on-an-advisory).
Label names, and check names on your own threads, are shown only for trusted
repositories.

A digest's sentences are fixed, and it never relays text anyone wrote on
GitHub or GitLab. From either it carries only numbers, values from closed
vocabularies such as a CI state or a review decision, the first 7 hex digits
of a commit, and names. In a name every character outside `[A-Za-z0-9._/-]`
becomes `-`, and each kind is cut to a length. A login is cut to 39 bytes,
a check name to 40, a label to 50, a session id to 64, a host to 100 and a
repository to 140 (on a GitLab host, a login to 255 and a project's path to
1,024). Logins, labels, check names and session ids also have runs of `-`
collapsed to one and `-` trimmed from both ends. At most 5 check names and
10 labels are listed, and the rest counted.
