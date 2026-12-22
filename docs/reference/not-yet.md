# Reference: not yet

## Not yet

- Health notifications: a failing wake path, failing sweeps, stranded wake
  facts, and sessions that never registered are not reported to you.
- Control from inside the sandbox: see
  [Binding threads](binding.md#binding-threads) for why the commands run
  outside it.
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
- Slowing down near the budget floor: the daemon reads as usual until the
  floor and then stops the reads
  [What a sweep reads](daemon.md#what-a-sweep-reads) names.
- A "state was rebuilt" notice in a digest: recovery at start is logged and
  shown by `status` only.
- Following a repository rename: a binding keeps the repository name it was
  made under.
- A timed flush: a held fact waits for the session's next turn or its next
  wake.
- Restarting itself: the daemon exits when it can read no host's account at
  start, so a service manager or a person must start it again.
- Picking up where it left off after a restart: after a restart a session
  may get nothing on its socket until its next prompt or the end of its turn
  (see [The daemon](daemon.md#the-daemon) for when its kept registration
  spares it that). Among what a restarted daemon still forgets: on a host
  whose reads are ordered, which thread it read least recently, and how many
  sweeps in a row each thread's reads failed or were put off, so those
  counts start again; each session's delivery retry counts, so a session
  whose frames went undelivered may be sent one more; the events a
  [monitor](commands.md#monitor) replays; what it remembers of each security
  advisory between sweeps, as [What is read](advisories.md#what-is-read)
  says; and the reads and caps
  [Automatic binding](binding.md#automatic-binding) keeps until the daemon
  restarts. What it keeps is in
  [The state files](daemon.md#the-state-files).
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
  - automatic binding from the transcripts: a merge request a session
    creates is bound to it by itself only through the `PostToolUse` hook;
  - two instances on one DNS name: only one instance per name can be
    configured.
- On GitHub security advisories:
  - an advisory with more comments than one sweep reads cannot be read
    (see [What is read](advisories.md#what-is-read));
  - a comment deleted by hand may go untold (see
    [What a session is told](advisories.md#what-a-session-is-told));
  - a comment deleted while a sweep reads an advisory's pages of comments
    can keep the next page's first comment from that sweep, which counts
    it deleted when it was told before, one deletion too many; the next
    sweep reads it again and tells
    `1 more item arrived than was examined.`;
  - changes to an advisory's severity, CVE id, CWEs, credits, collaborators
    or vulnerable packages: none is reported;
  - more bound advisories than one sweep's requests reach: a change to one
    a sweep does not reach is told at a later sweep (see
    [What is read](advisories.md#what-is-read));
  - whether a comment is internal: nothing the daemon reads says so, and
    every comment the token sees is told alike;
  - fewer comments read than an advisory counts: nothing yet tells you so
    (see [What is read](advisories.md#what-is-read));
  - `doctor`'s advice on the token: its `token scopes` line does not yet
    weigh advisories (see [The token](advisories.md#the-token)).
- Mixed versions: a `claude-notify` command from a release before GitLab
  support, talking to a daemon that does not read github.com, prints `github
  budget: not read yet` and `wake-associations: none; only the wake-logins
  can wake a session`, which is false, until both are upgraded.
