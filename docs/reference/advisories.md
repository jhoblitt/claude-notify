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
