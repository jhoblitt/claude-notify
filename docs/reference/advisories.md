# Reference: GitHub security advisories

## GitHub security advisories

claude-notify reads a GitHub repository security advisory as a thread, as it
reads a pull request or an issue, but not the global advisories GitHub keeps
apart from any repository. A session is bound to an advisory only by a
command, `subscribe` or `watch` as
[Binding threads](binding.md#binding-threads) says. An advisory is read as
anything else on GitHub is, as [Install details](install.md#install-details)
says.

### Naming an advisory

When the [`hosts`](configuration.md#hosts) block has an entry for
github.com, an advisory is named by:

- its URL, `https://github.com/OWNER/REPO/security/advisories/GHSA-ID`, with
  or without a page, query or fragment after the id;
- `OWNER/REPO#GHSA-ID`, told from `OWNER/REPO#N` because an advisory's id
  begins with a letter and a number never does.

GHSA-ID is the advisory's id: `GHSA` and three groups of four characters of
`23456789cfghjmpqrvwx`, joined by `-`, in upper or lower case. It is written
as GitHub writes it, `GHSA-` and the rest in lower case, so `ghsa-…` copied
from elsewhere names the same advisory. `status`, the commands and a digest
name an advisory `OWNER/REPO#GHSA-ID`, as
`subscribed github.com/OWNER/REPO#GHSA-ID for session S`. These are not
references, and a command refuses them with the forms above: an id alone; an
id outside that alphabet or of another length; an organisation's security
page, under `https://github.com/orgs/`; the global advisory page,
`https://github.com/advisories/GHSA-ID`, which names no repository; and an
advisory's private fork, `OWNER/REPO-ghsa-…`, which is a repository.

A command that binds an advisory reads it once first: one GraphQL query for
its repository and one REST GET of the advisory. One the token cannot see is
refused with `daemon refused the request: GitHub does not show that thread
(not_found)`, as a missing pull request is.

### What is read

Each sweep reads every bound advisory inside github.com's detection read
([What a sweep reads](daemon.md#what-a-sweep-reads)), with REST GETs: one of
the advisory, and one for each page of its comments, 100 to a page, as many
pages as the advisory's count of comments spans, oldest comment first. When
those pages hold fewer comments than that count, the advisory is read with
the comments they hold, and nothing yet tells you that some were missing.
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
sweep; when it failed, as unreadable for the same reason; and when it was
never read since the daemon started, put off until a sweep reaches it. When
github.com's reads in a sweep end during the advisory reads, the advisories
already read are reported and the rest are put off, to be read first at the
next sweep. An advisory with more than 9,900 comments has only its own GET
made, and its sessions are told `The thread could not be read.`, as for any
thread that cannot be read.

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
open)`, with a watcher's and a muted thread's additions as on any thread,
over a link to its page,
`https://github.com/OWNER/REPO/security/advisories/GHSA-ID`. An advisory's
state is one of five, each with its words for a change into it: `TRIAGE`,
`Returned to triage.`; `DRAFT`, `Moved to draft.`; `PUBLISHED`,
`Published.`; `CLOSED`, `Closed.`; and `WITHDRAWN`, `Withdrawn.`. A change
names no one who made it. A digest gives an
advisory's state when it is bound as it does a thread's, as
`Current level: DRAFT.`, with any of the five.

An advisory's comments are told as
[How comments are told](waking.md#how-comments-are-told) says, with one
difference: their total is the number of comments read, not the count the
advisory gives, so a comment is told deleted when it is gone from GitHub's
list of comments. Whether a comment deleted by hand leaves that list has
not been tried: until it has, such a deletion may go untold.

A comment on an advisory and a change of its state wake a session as they do
on any thread, by
[What wakes and what is held](waking.md#what-wakes-and-what-is-held), which
says what a change of an advisory's state counts as. The association GitHub
reports for an advisory's reporter, which
[Who can wake a session](waking.md#who-can-wake-a-session) weighs, is often
`NONE`.

### The token

Reading an advisory before it is published takes an account that may see it
and a token that may read repository security advisories. The account must
administer the repository, be its security manager, or collaborate on the
advisory. A classic token reads advisories with `repo`, which can also
write; GitHub's classic scopes have none for advisories alone. GitHub
documents that a fine-grained token reads them with the repository
permission "Repository security advisories" at read, which cannot write;
whether that is enough has not yet been tried. GitHub reports no scopes for
a fine-grained token, so `doctor` cannot check one before it is used, and
gives the warning [doctor](commands.md#doctor) states for a github.com token
with no scopes. GitHub documents that a caller without write access to an
advisory is shown only the comments made after it was published, so none on
one not yet published; which tokens it counts as such a caller is not yet
known.

`doctor`'s `token scopes` line, which [doctor](commands.md#doctor) states,
does not yet weigh advisories: its advice to a classic token with `repo`,
that a read-only token is enough, does not hold for a token that reads
advisories with `repo`; and the `read-only` it gives a classic token without
`repo` does not say that the token reads them.
