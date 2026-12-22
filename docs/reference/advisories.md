# Reference: GitHub security advisories

## GitHub security advisories

claude-notify reads a GitHub repository security advisory as a thread, as it
reads a pull request or an issue, but not the global advisories GitHub keeps
apart from any repository. A session is bound to an advisory by a command,
`subscribe` or `watch` as [Binding threads](binding.md#binding-threads)
says, or, while it is subscribed to a pull request in the advisory's private
fork, without one, as
[Binding from the private fork](#binding-from-the-private-fork) says. An
advisory is read as anything else on GitHub is, as
[Install details](install.md#install-details) says.

### Naming an advisory

When the [`hosts`](configuration.md#hosts) block has an entry for
github.com, an advisory is named by:

- its URL, `https://github.com/OWNER/REPO/security/advisories/GHSA-ID`, with
  or without a page, query or fragment after the id;
- `OWNER/REPO#GHSA-ID`, told from `OWNER/REPO#N` because an advisory's id
  begins with a letter and a number never does;
- `GHSA-ID` alone, when a thread bound on github.com is in the advisory's
  private fork, as below.

GHSA-ID is the advisory's id: `GHSA` and three groups of four characters of
`23456789cfghjmpqrvwx`, joined by `-`, in upper or lower case. It is written
as GitHub writes it, `GHSA-` and the rest in lower case, so `ghsa-…` copied
from elsewhere names the same advisory. `status`, the commands and a digest
name an advisory `OWNER/REPO#GHSA-ID`, as
`subscribed github.com/OWNER/REPO#GHSA-ID for session S`. These are not
references, and a command refuses them with an error that names, for an
advisory, the two forms above that give its repository: an id outside that
alphabet or of another length; an organisation's security page, under
`https://github.com/orgs/`; the global advisory page,
`https://github.com/advisories/GHSA-ID`, which names no repository; and an
advisory's private fork, `OWNER/REPO-ghsa-…`, which is a repository.

An id alone names no repository, so the daemon completes it from the
threads bound on github.com, by any session and in either role, and from
nothing else: it reads no list of advisories and makes no search. GitHub
names an advisory's private fork `OWNER/REPO-ghsa-…`, the repository's name
followed by `-ghsa-` and the advisory's id. A bound thread in a repository
named so for this id, compared without regard to case, is taken to be in the
advisory's private fork, and the advisory to be `OWNER/REPO#GHSA-ID`. The
command then reads the advisory as it reads one named in that form, and acts
only when the advisory, as read, names the repository of one of those
threads as its private fork; it then binds the same advisory, under the same
name, as `OWNER/REPO#GHSA-ID` would, and prints that name, as
`subscribed github.com/OWNER/REPO#GHSA-ID for session S`. An
`unsubscribe`, `mute`, `unmute` or `assign` whose completed name is one an
advisory is already bound under acts on that binding without reading the
advisory, as it does for any name. When no thread bound on github.com is in
a repository named as the advisory's private fork, when the advisory names
none of their repositories as its private fork, or when GitHub does not show
the advisory under the completed name, the command is refused with
`daemon refused the request: no thread bound on github.com is in this
advisory's private fork, so its repository is not known; name it as
https://github.com/OWNER/REPO/security/advisories/GHSA-xxxx-xxxx-xxxx or
OWNER/REPO#GHSA-xxxx-xxxx-xxxx (no_repository)`, and when bound threads are
in repositories named as the advisory's private fork for more than one
repository, with `daemon refused the request: threads bound on github.com in
more than one repository are named as this advisory's private fork, so its
repository is not known; name it as
https://github.com/OWNER/REPO/security/advisories/GHSA-xxxx-xxxx-xxxx or
OWNER/REPO#GHSA-xxxx-xxxx-xxxx (ambiguous_repository)`. Neither names a
repository or a thread. A command completes `GHSA-ID` alone only from the
threads bound when it reaches that reference, so in one `subscribe` or
`watch` give the reference of a thread in the advisory's private fork
before it, in one `unsubscribe` after it, or name the advisory with its
repository. What the `PostToolUse` hook passes over is in
[Automatic binding](binding.md#automatic-binding).

A command that binds an advisory reads it once first: one GraphQL query for
its repository and one REST GET of the advisory. One named with its
repository that the token cannot see is refused with `daemon refused the
request: GitHub does not show that thread (not_found)`, as a missing pull
request is.

### What is read

Each sweep reads every bound advisory inside github.com's detection read
([What a sweep reads](daemon.md#what-a-sweep-reads)), with REST GETs: one of
the advisory, and one for each page of its comments, 100 to a page, as many
pages as the advisory's count of comments spans, oldest comment first. When
those pages hold fewer comments than that count, the advisory is read with
the comments they hold, and [doctor](commands.md#doctor) counts it as read
short.
Its repository is read by its node id in the GraphQL query that reads the
pull requests and issues bound on github.com, so the advisory is read under
the repository's current name; with nothing else bound there, that query is
one more request. Each GET asks GitHub to answer `304 Not Modified` when
nothing changed since the last answer it gave the daemon, which does not
count against the token's rate limit, so an advisory on which nothing
happened costs one such answer for the advisory and one for each page of its
comments a sweep. What each GET sees:

| What changed | The advisory | Its comments |
|---|---|---|
| a comment added | read again, through its count of comments | read again |
| a comment edited | not read again | read again |
| its state | read again | not read again |
| nothing | not read again | not read again |

A sweep makes at most 100 advisory requests on github.com, and reads the
advisories least recently read first, a read that failed counting as a read.
One a sweep does not reach is reported as its last read left it: when that
read succeeded, with what it read, so a change to it is told at a later
sweep; when it failed, with the same failure, which was told when that read
failed; and when it was never read since the daemon started, put off until a
sweep reaches it. When github.com's reads in a sweep end during the advisory
reads, the advisories already read are reported and the rest are put off, to
be read first at the next sweep. Each of these put-offs, and each for the
budget or a rate limit below, counts toward the sweeps in a row of put-off
reads after which a thread is told it could not be read, as
[What a sweep reads](daemon.md#what-a-sweep-reads) says. An advisory with
more than 9,900 comments has only its own GET made, and its sessions are
told `The thread could not be read.`, as for any thread that cannot be read.

The advisory requests spend the token's REST budget, which the daemon takes
from the rate-limit headers of every answer to an advisory request, `304`
included, and to a command's read of an advisory, a reset more than an hour
after the answer being taken as an hour after it. While that budget's reset
is ahead and it is lower than the GraphQL budget, it is the budget
github.com's detection read reports, and so the one `status` and `doctor`
show. How `budget-floor` judges it, and when the advisory requests stop for
the floor and are made again, is in
[What a sweep reads](daemon.md#what-a-sweep-reads). A sweep that makes no
advisory request for the floor puts every advisory off. A command naming an
advisory reads it whatever the budget.

An answer of `429`, or of `403` with `retry-after` or with
`x-ratelimit-remaining: 0`, is a rate limit. That advisory and every one
after it in the sweep are put off, and advisory reads are held: neither a
sweep, a command nor an inference round starts an advisory's read until the
time `retry-after` gives, as a number of seconds or as a date; without one
that can be read, when no requests remain, until `x-ratelimit-reset`;
otherwise for a minute, doubled for each rate-limited answer in a row, a run
that a `200` or `304` ends; never for more than an hour. A later answer
never ends a hold sooner. An advisory's read already started when a hold
begins still asks for the rest of its comments. A sweep puts every advisory
off while they are held, a command naming an advisory is refused with
`daemon refused the request: the thread could not be read from GitHub
(unresolved)`, and an inference round puts its read of an advisory from its
private fork off to the next round and reads no other advisory from a
private fork that round
([Binding from the private fork](#binding-from-the-private-fork)). The hold
itself stops only the advisory requests: the same sweep's other reads are
made as they would be without it, and `status` shows no hold for the host.
An answer whose rate-limit headers show the REST budget spent, though, also
sets that budget to 0, which `budget-floor` judges as
[What a sweep reads](daemon.md#what-a-sweep-reads) says. The REST budget and
the hold are kept in memory only.

Any other answer than `200` or `304` to the advisory or a page of its
comments, `404` and a `403` without those signs included, fails the
advisory's read, which is reported by its reason (`not_found`, `status`) and
told as [What a sweep reads](daemon.md#what-a-sweep-reads) says a thread
whose own detection fails is.

What the daemon decodes of an advisory is its id, state, times, count of
comments, creator's and collaborators' logins and private fork, and each
comment's id, times, author's login, whether that author is a bot, and their
association; no summary, description or comment's text is read into it. The
answers' ETags and what each answer decoded are kept in memory only, so the
first read of each advisory after the daemon starts asks for every answer
whole. The state files keep of an advisory what they keep of any thread, as
[The state files](daemon.md#the-state-files) says, and never its text; since
the daemon compares the comments it read, not the answers, nothing already
told is told again.

### What a session is told

A digest heads an advisory's block `OWNER/REPO#GHSA-ID (security advisory
you opened)` for one the account created, or `(security advisory you did not
open)`, or, for a subscriber binding that records its private fork, the
words [Binding from the private fork](#binding-from-the-private-fork) gives,
over a link to its page,
`https://github.com/OWNER/REPO/security/advisories/GHSA-ID`. A muted
thread's addition joins any of the three, and a watcher's either of the
first two, as on any thread: a watcher's binding never records the private
fork. An advisory's state is one of five, each with its words for a change
into it: `TRIAGE`, `Returned to triage.`; `DRAFT`, `Moved to draft.`;
`PUBLISHED`, `Published.`; `CLOSED`, `Closed.`; and `WITHDRAWN`,
`Withdrawn.`. A change names no one who made it. A digest gives an
advisory's state when it is bound as it does a thread's, as
`Current level: DRAFT.`, with any of the five.

An advisory's comments are told as
[How comments are told](waking.md#how-comments-are-told) says, with one
difference: their total is the number of comments read, not the count the
advisory gives, so a comment is told deleted when it is gone from GitHub's
list of comments. Whether a comment deleted by hand leaves that list has
not been tried: until it has, such a deletion may go untold.

### Who can wake a session on an advisory

Every state change of a security advisory, publication and withdrawal
included, can wake a session subscribed to it, and so can a comment by one
of the advisory's collaborators, its creator included.

A comment on an advisory is judged by the rules of
[Who can wake a session](waking.md#who-can-wake-a-session), with one more,
which comes before rule 4 there: a collaborator on the advisory always can.
A collaborator on an advisory is an author whose login, compared without
regard to case, is that of the account that created the advisory or of a
user the advisory lists as collaborating on it, as the advisory's last read
gave them. It is a standing on the advisory alone, and gives the author none
in the repository: the creator is often a reporter from outside it, whose
association GitHub reports as `NONE`, so that without this rule their
comment would wake nobody on the default `wake`. The rule holds whatever
`wake` holds: it is not an entry `wake` takes, and no list turns it off.
Rules 1 to 3 come first, so your own account's comment never wakes, and a
bot's only when `wake` has `BOT`.

An advisory can also list teams as its collaborators; the daemon does not
read a team's members, so a member of such a team is a collaborator on the
advisory only when the advisory also lists them as a user. Otherwise their
comment falls to rule 4 of
[Who can wake a session](waking.md#who-can-wake-a-session), where a member
of the organisation that owns the repository has the association `MEMBER`,
which the default `wake` has.

The rule gives an advisory's reporter the reach that `ANY` gives anyone, as
[Who can wake a session](waking.md#who-can-wake-a-session) describes it.

[Who is named in a digest](waking.md#who-is-named-in-a-digest) says whom a
digest names, and it names a collaborator on the advisory as it names an
owner, member or collaborator, by login in a trusted repository. A
collaborator it does not name, other than a bot, it describes as `a
collaborator on the advisory`, or `collaborators on the advisory` when it
counts several. A comment's author is judged by the advisory's collaborators
as the sweep that tells the comment read them, and a comment whose author
alone gained or lost that standing since is not told again.

Every session subscribed to an advisory is decided as its own thread,
whoever created the advisory, by every rule that asks, so each change of the
advisory's state wakes it as a close, merge or reopen of its own thread does
([What wakes and what is held](waking.md#what-wakes-and-what-is-held)). The
header still says `you opened` only for an advisory the account created.
`monitor` gives a wake by the advisory's rule as `its author's standing on
the thread always wakes`, and one for a state change as `the account's own
thread`.

### Binding from the private fork

When the daemon reads github.com, each inference round (see
[Automatic binding](binding.md#automatic-binding)) also binds a security
advisory, with no command, to the sessions subscribed to a pull request in
its private fork. A session's subscriber binding to a pull request on
github.com in a repository named as an advisory's private fork, as
[Naming an advisory](#naming-an-advisory) says GitHub names one, makes that
advisory a candidate. The name proves nothing, since anyone can name a
repository so: the daemon reads the advisory as a command does, and binds it
only when its state is `TRIAGE` or `DRAFT` and it names as its private fork
the repository, by GitHub's id, of a pull request a session is subscribed to
there. An advisory that is published, closed or withdrawn, that GitHub does
not show, or that names another repository or none as its private fork is
bound to no session; the daemon logs why at debug level only, as
`subject from a private fork not bound` with a `reason`, and
[The log](daemon.md#the-log) says how to see such lines.

The advisory is then bound, as a subscriber, to every session subscribed to
a pull request in the repository it names as its private fork, a session
that has exited included, whose binding serves it when it is resumed. A
session that only watches such a pull request is not given it. A session
whose binding to such a pull request is muted is given the advisory unmuted,
since a session mutes thread by thread and can mute the advisory too. A
session is passed over when it already has a binding to the advisory that is
a watcher's or records its private fork, or, when it has no subscriber
binding to the advisory, while its opt-out of the advisory holds, under the
advisory's name or the one its fork's name gives
([Automatic binding](binding.md#automatic-binding) says what records and
ends an opt-out and whom it holds for). A session's own subscriber binding
to the advisory that records no private fork, one `subscribe` made included,
is marked as resting on the private fork even while its opt-out of the
advisory holds, and keeps its origin, its mute and its other flags. The
advisory is bound to none of them while a session not among them holds a
subscriber binding to it made without a command that does not record the
private fork; a binding to it another session made by command, a watcher's,
and one that records the private fork, which a session keeps after it leaves
the fork, refuse nothing. `infer: false` keeps the rule off with the rest of
[Automatic binding](binding.md#automatic-binding), and a session's
`unsubscribe` of the advisory keeps it from that session by the opt-out that
section gives.

`status` marks a binding made this way `inferred from a private fork`, and
`bindings.yaml` records it with `origin: fork` and `basis: fork`, as
[The state files](daemon.md#the-state-files) says. It is a subscription like
one `subscribe` makes, and wakes its session as
[Who can wake a session on an advisory](#who-can-wake-a-session-on-an-advisory)
says; how it counts toward `max-inferred-per-session` is in
[Automatic binding](binding.md#automatic-binding). A digest heads an
advisory whose subscriber binding records the private fork, whoever created
the advisory or opened the pull request and however the binding was made,
`OWNER/REPO#GHSA-ID (security advisory; its private fork held a pull request
this session subscribed to)`, with a muted thread's addition as on any
thread. The header gives why the binding was made or marked, and stays as it
is when that pull request is later unbound, merged or moved, and when
`assign` moves the binding to another session.

These reads of advisories are among inference's reads, whose bound
[Automatic binding](binding.md#automatic-binding) gives; a read that fails
is tried again as a created pull request's is there, and the lines the
daemon logs when one fails and when it gives one up are in
[The log](daemon.md#the-log). A read the hold puts off, as
[What is read](#what-is-read) says, is neither one of those reads nor a
failure. The advisory is judged again whenever a session it has not been
judged for is subscribed to a pull request in its fork: it is read and
proved afresh, since it may have been published or closed since, and bound
by the rules above, so a session that comes to work in the fork later in the
run is given it while it is open. Within one run of the daemon, a session
already bound or passed over, or subscribed there when a read found the
advisory not to be bound, costs no read; nor, in any run, does one passed
over before a read for its opt-out or its other binding under the name the
fork's name gives. An advisory given up after failed reads is not read
again until the daemon restarts, and a binding that could not be stored is
tried again the next round. A pull request a session's tool creates in the
fork
([Automatic binding](binding.md#automatic-binding)) makes the next round
due. A bound advisory stays bound when the fork's pull requests are unbound,
merged or moved.

### The token

Reading an advisory before it is published takes an account that may see it
and a token that may read repository security advisories. The account must
administer the repository, be its security manager, or collaborate on the
advisory. A classic token reads advisories with `repo`, which can also
write. GitHub's REST reference names a second scope that reads them,
`repository_advisories:read`, while GitHub's list of OAuth scopes names no
such scope. GitHub documents that a fine-grained token reads them with the
repository permission "Repository security advisories" at read, which cannot
write; whether that is enough has not yet been tried. Of these, only a
classic token with `repo` has been tried here. GitHub reports no scopes for
a fine-grained token, so `doctor` cannot check one before it is used, and
gives the warning [doctor](commands.md#doctor) states for an answer without
a scopes header. GitHub documents that a caller without write access to an
advisory is shown only the comments made after it was published, so none on
one not yet published; which tokens it counts as such a caller is not yet
known.

What `doctor` says of bound advisories and of the token is in
[doctor](commands.md#doctor).
