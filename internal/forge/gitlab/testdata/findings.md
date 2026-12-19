# What the disposable GitLab answered

Instance: GitLab EE 16.11.10 (`docker.io/gitlab/gitlab-ee:16.11.10-ee.0`,
unlicensed, so Free) and `docker.io/gitlab/gitlab-runner:v16.11.4` with a
shell executor, built by `tools/gitlab-instance up` (`make gitlab-up`).
Every answer below came from requests to that instance only (item 12 ran
`glab` with no network at all). Evidence files sit beside this one; in them
every token is `TOKEN_PLACEHOLDER` (or, in `12-glab.json` and
`15-glab-mr-create.json`, `TOKEN_OF_<USER>` and `FAKE_TOKEN_...`, where
telling tokens apart is the point), and the worktree's path is `/WORKTREE`.

One rule for hosts, in every evidence file: the instance's name `localhost`
is written `gitlab.instance.invalid` and its port stays, so
`localhost:8943` reads `gitlab.instance.invalid:8943` (a name lookup of
`localhost` alone reads `gitlab.instance.invalid`); loopback addresses
(`127.0.0.1`, `127.0.0.1:8943`) stay as they were; any other host stays
exactly as it was run, so the one host that was genuinely not the instance,
item 12's `--host gitlab.example.invalid`, never reads like it. In this
file `localhost:8943` is the instance as it really was. Users
beyond D31's (`olivia`, `gary`, `adam`, `sharon`, `gone`), the group
`partners` and the projects `grp/bulk-a`, `grp/bulk-b`, `grp/bulk-c` and
`grp/ci-probe` were made by the probes for these items, not by the tool.

## The instance's isolation

Evidence: `isolation.json`.

- `--internal` did not hold: on a podman network created with `--internal`,
  a pod's port published on `127.0.0.1` timed out from the host while the
  listener answered inside the pod. The tool instead puts the pod on a
  network created with `--disable-dns --opt no_default_route=1`; the
  published `127.0.0.1:8943` answers there.
- The GitLab container's routing table holds only its own `/24`, with no
  default route; `curl https://1.1.1.1` from inside it fails at once
  (`(7) Couldn't connect to server`), and `curl
  https://version.gitlab.com/check.json` fails resolving the name (`(6)`).
  The pod publishes only `127.0.0.1:8943`.
- Also switched off, in case a route ever appeared: Let's Encrypt (the tool
  supplies its own certificate), service ping and seat link in
  `GITLAB_OMNIBUS_CONFIG`; in the application settings, read back after
  `up`: `version_check_enabled`, `usage_ping_enabled`, `gravatar_enabled`,
  `snowplow_enabled`, `update_runner_versions_enabled` and `signup_enabled`
  all `false` (`include_optional_metrics_in_service_ping` and
  `sentry_enabled` were already `false`). KAS and the bundled Prometheus are
  off.
- The seed's CI jobs run on a shell executor with `GIT_STRATEGY: none` and
  only echo and exit.
- Only image pulls left the machine, from Docker Hub by fully qualified
  name. The runner image is `v16.11.4`, the newest 16.11 tag
  (`v16.11.5` does not exist).

## 1. maxAccessLevelOfAuthor

Evidence: `01-max-access-level.json`. One note each on a merge request of
`grp/sub/app`, and two on one of `notify/own`, read through
`notes { maxAccessLevelOfAuthor }` as root and as `notify` (same answers).
The values are title-case strings, not the `AccessLevelEnum` names:

| Author | `maxAccessLevelOfAuthor` |
|---|---|
| owner of the parent group `grp` (inherited) | `"Owner"` |
| maintainer | `"Maintainer"` |
| developer | `"Developer"` |
| reporter | `"Reporter"` |
| guest | `"Guest"` |
| developer through a group the project is shared with | `"Developer"` |
| no membership | `null` |
| administrator with no membership | `null` |
| administrator who created `grp` (so its owner) | `"Owner"` |
| project access token's bot (maintainer) | `"Maintainer"`, `author.bot` `true` |
| owner of the personal namespace `notify`, in `notify/own` | `"Owner"` |
| no membership, in `notify/own` | `null` |

Being an administrator adds nothing: the value is the membership's role only.
No string for "no access" or "none" appears; a non-member is `null`.

## 2. What moves updatedAt

Evidence: `02-updated-at.json`: `steps` (one pass, each action watched for
45 s), `repeats` (three passes on another merge request, actions about 35 s
apart), `throttle_test` (each action over 65 s after `updatedAt` last
moved, then again seconds later) and `slow_pipeline` (a 100 s job, nothing
else done). Project `grp/bulk-a` (no CI) unless named. `updatedAt` has
one-second resolution.

The first two passes contradicted each other until read with one rule, which
the throttle test then confirmed: actions that do not change the merge
request's own columns move `updatedAt` at most once a minute. Whether they
move it depends on how long ago it last moved, not on the action.

- Always moved, within a second: a description edit, and every draft toggle
  (title prefix or `mergeRequestSetDraft`, both ways). These change the
  merge request's own columns.
- Moved only when `updatedAt` was over a minute old, and then within a
  second; not moved when the same action came seconds after: a new note, a
  note edit, an approval, an unapproval, a label added, a label removed, a
  push to the source branch. In the repeats, the same action moved it in one
  pass and not in another, by that rule alone.
- A pipeline's status change never moved it: a 100 s job went `RUNNING` to
  `SUCCESS` 103 s after the last move and `updatedAt` stayed put for 20 s
  more. Neither did `PENDING` to `RUNNING` to `FAILED` in item 2's first
  pass. The head pipeline first appearing did move it (16:24:07, one second
  after the merge request was created at 16:24:06, under the minute).

So `updatedAt` does not show every note, approval, label change or push: one
that comes within a minute of the last move leaves `updatedAt` where it was,
and nothing moved it later on that action's account (no delayed move in the
30 to 90 s each such action was watched). A pipeline status change shows not at all.

## 3. queryComplexity.score

Evidence: `03-query-complexity.json` (each query's text is in it). The score
is static: it depends on the query's shape, never on how many merge requests
a `mergeRequests(iids:)` list names or returns. `queryComplexity` itself
adds 3. The limit is 250 for a user (`notify`) and 300 for an administrator.

| Read (D28's aliased form unless named) | Score |
|---|---|
| snapshot, one project alias, 1, 10, 20, 30, 40 or 50 merge requests | 73 |
| snapshot, two project aliases (2 or 50 merge requests) | 143 |
| snapshot, three project aliases (3, 10 or 50 merge requests) | 213 |
| snapshot, four project aliases, as `notify` | refused: "Query has complexity of 283, which exceeds max complexity of 250" |
| content of one merge request, `notes(last: 50)` and `approvedBy(first: 100)` | 109 |
| the same, `notes(last: 100)` | 137 |
| checks, one project alias, 1 or 10 merge requests, `jobs(retried: false, first: 100)` | 67 |
| checks, two project aliases (20 merge requests) | 131 |
| checks, three project aliases (30 merge requests) | 195 |
| member lookup: `projectMembers(search:, relations:, first: 20)` and `user(username:) { bot }` | 28 |
| `user(username:) { bot }` alone | 7 |

So the snapshot costs 70 per project alias, the checks read 64: at most 200
fits two projects' snapshot (143) or three projects' checks (195) in one
query, each with up to 50 merge requests (the most measured; all 50 came
back in one page).

## 4. The notes connection

Evidence: `04-notes.json`. On one merge request: a comment starting a
thread, a plain comment, a diff note, a reply to each thread, a label added,
a draft toggle, a plain comment and a push, a second or more apart.

- Order: `MergeRequest.notes` is oldest first, by `createdAt` then id (its
  cursors encode `created_at` and `id`). `first: 100` gives the oldest;
  `last: 3` gives the newest three, still oldest first, with
  `pageInfo.hasPreviousPage: true`. REST `GET .../notes` is newest first.
- A diff note has a non-null `position` (`positionType: "text"`, `newPath`,
  `newLine`); a comment's `position` is `null`. Both have `system: false`.
  A reply to a diff note carries the same `position`. REST calls them
  `DiffNote` and `DiscussionNote` (`type`), a plain comment `null`.
- Threaded replies appear in `notes` as notes of their own, in time order,
  sharing their thread's `discussion { id }`; every note, a plain comment
  included, has a discussion id. `resolvable` is `true` for a thread's notes
  and diff notes, `false` for a plain comment and system notes.
- `notes(filter:)` exists, enum `NotesFilterType` `ALL_NOTES`,
  `ONLY_COMMENTS`, `ONLY_ACTIVITY`. `ONLY_COMMENTS` returned exactly the six
  non-system notes (diff notes and replies included); `ONLY_ACTIVITY`
  exactly the three system notes (`added 1 commit` twice, `marked this merge
  request as **draft**`).
- A label change makes no note at all, system or otherwise: it is only a
  resource label event (item 6). The push made an `added 1 commit` system
  note (`systemNoteMetadata.action: "commit"`).

## 5. systemNoteMetadata.action of a draft toggle

Evidence: `05-draft-actions.json`. Six toggles: the title prefix `Draft:`
added and removed, `mergeRequestSetDraft` true and false, the prefix
`[Draft]` added and removed; then an ordinary title edit.

Every toggle, both ways and by either route, made one system note whose
`systemNoteMetadata.action` is `"title"`. The direction is only in the
note's text: `marked this merge request as **draft**` or `marked this merge
request as **ready**`. The ordinary title edit's note has the same action,
`"title"` (`changed title from **item 5** to **item 5{+ renamed+}**`). So
no action names a draft toggle: `"title"` tells neither draft from ready nor
a toggle from a rename. The note's author is the actor (`root` for the
mutation, `alice` for her title edits).

## 6. State and label events

Evidence: `06-events.json`. On one merge request, by `bob`: close, reopen,
add `bug`, add `feature`, remove `bug`, close, reopen, then `docs` and `bug`
added in one request; and a second merge request merged.

- `GET .../merge_requests/:iid/resource_state_events`: a JSON array of
  `{id, user{id, username, name, state, locked, avatar_url, web_url},
  created_at, resource_type: "MergeRequest", resource_id, state}`, `state`
  one of `closed`, `reopened`, `merged`. The merge made one event, `merged`.
- `GET .../resource_label_events`: the same with `label{id, name,
  description, description_html, text_color, color}` and `action` `add` or
  `remove`. Adding two labels in one request made two events with one
  `created_at`.
- Order: oldest first (ascending id). `sort=desc` was ignored: the same
  oldest-first page came back.
- Paging: offset pages with `per_page` and `page`; headers `X-Page`,
  `X-Per-Page`, `X-Total`, `X-Total-Pages`, `X-Next-Page` (absent on the
  last page), `X-Prev-Page` (absent on the first) and `Link`. With
  `per_page=2`: 4 state events in 2 pages, 5 label events in 3.

## 7. The lag of headPipeline.sha; mergeRequestEventType

Evidence: `07-head-pipeline-lag.json`. Five commits pushed to a merge
request's source branch in `grp/sub/app` within 1.1 s (through the commits
API), then `diffHeadSha` and `headPipeline { sha status
mergeRequestEventType }` read every second.

- Lag: `headPipeline.sha` equalled the fifth push 2.1 s after it. Before
  that, `headPipeline` was `null` (never the previous head's pipeline) while
  `diffHeadSha` already named a newer commit. On a quiet instance; an
  earlier pipeline's creation took up to 60 s while the instance was busy
  creating 70 merge requests (item 2's first run), so the lag follows
  Sidekiq's queue.
- The pipelines of the superseded pushes were `canceled` (GitLab's
  auto-cancel of redundant pipelines, on by default); two pipelines were
  made for the last commit.
- `mergeRequestEventType` was `DETACHED` for every merge-request pipeline.
  The enum `PipelineMergeRequestEventType` has `MERGED_RESULT`, `DETACHED`
  and `MERGE_TRAIN`; the other two need paid features this unlicensed
  instance does not have, so neither was seen.

## 8. Pipeline jobs

Evidence: `08-jobs.json`. The seed's merge-request pipeline in
`grp/sub/app`, read through `headPipeline { jobs(...) { count nodes { name
status allowFailure manualJob retried active stage { name } } } }`; then its
`failing` job retried and the pipeline read again; and in `grp/ci-probe` a
pipeline with a blocking manual job.

- `Pipeline.jobs` works in GraphQL on 16.11 and takes `retried`,
  `statuses`, `whenExecuted`, `jobKind`, `securityReportTypes` and the paging
  arguments. Job statuses are `CiJobStatus`, the same 13 values as
  `PipelineStatusEnum`.
- The seed's pipeline: status `FAILED`, `DETACHED`; jobs `passing`
  `SUCCESS`, `failing` `FAILED` (`allowFailure: false`), `allowed-to-fail`
  `FAILED` with `allowFailure: true` (a job allowed to fail keeps the status
  `FAILED`; only the flag tells it apart), `manual` `MANUAL`, `on-failure`
  `SUCCESS` (it ran, since `failing` failed).
- A default `when: manual` job (no `allow_failure` given) reports
  `status: MANUAL`, `allowFailure: true`, `manualJob: true`. A manual job
  with `allow_failure: false` reports `MANUAL`, `allowFailure: false`,
  `manualJob: true`, and its pipeline's status becomes `MANUAL` (from
  `RUNNING`) once the other job passed.
- After retrying `failing`: `jobs(retried: false)` gave five jobs, the new
  attempt of `failing` only; `jobs(retried: true)` gave the one superseded
  attempt (`retried: true`); `jobs` with no argument gave all six, both
  attempts. REST `GET .../pipelines/:id/jobs?include_retried=true` gave six
  too. Nodes came newest job first.
- `count` on the jobs connection answers (5, 1, 6 above).

## 9. Member reads

Evidence: `09-members.json`, all as `notify` (`read_api`) on `grp/sub/app`.
Members: `alice` (direct developer), `olivia` (owner of `grp`, so
inherited), `sharon` (developer of the group `partners`, which the project
is shared with at developer), `adam` (an administrator, no member), `dave`
(no member), the project bot, and `gone` (deleted after writing a note).

- `ProjectMemberRelation` on 16.11: `DIRECT`, `INHERITED`, `DESCENDANTS`,
  `INVITED_GROUPS`, `SHARED_INTO_ANCESTORS`. With all five,
  `projectMembers(search:)` answered: `alice` a `ProjectMember` with
  `accessLevel { integerValue: 30, stringValue: "DEVELOPER" }`; `olivia` a
  `GroupMember`, `OWNER`; `sharon` a `GroupMember`, `DEVELOPER`; the bot a
  `ProjectMember`, `MAINTAINER`, `user.bot: true`; `adam`, `dave` and
  `gone` nothing (`nodes: []`, no error).
- Invited-group members are returned on 16.11: `relations: [INVITED_GROUPS]`
  alone gave `sharon` (`DEVELOPER`), and also the parent group's owners
  `olivia` and `root`. `[DIRECT]` gave only the project's own members;
  `[INHERITED]`, `[DESCENDANTS]` and `[SHARED_INTO_ANCESTORS]` each gave
  `olivia` and `root`. (`maxAccessLevelOfAuthor` of `sharon`'s note was
  `"Developer"`, item 1.)
- `search` matches substrings and ignores case: `ali`, `lic`, `ALICE` and
  `Alice` all found `alice`. It did not match her e-mail address.
- Paging: `first: 3` with `after:` walked nine members in three pages,
  `pageInfo { hasNextPage endCursor }` as usual.
- `user(username:) { bot }`: `alice` and `adam` `bot: false`, the project
  bot `bot: true`; a deleted user and a name that never existed both
  `user: null`, no error.
- REST `GET /projects/:id/members/all/:user_id`: `200` with `access_level`
  for `alice` (30), `olivia` (50) and `sharon` (30); `404 {"message":"404
  Not found"}` for a non-member (`dave`), an administrator who is no member
  (`adam`) and a deleted user.
- A deleted user's note stays, its author becomes GitLab's ghost user:
  `author { username: "ghost", bot: false }` and
  `maxAccessLevelOfAuthor: null`.

## 10. One query over several namespaces; a project by id

Evidence: `10-aliased-projects.json`, all as `notify` (`read_api`).

- D28's form works across namespaces: one query with
  `a: projects(ids: ["gid://gitlab/Project/1"]) { nodes { mergeRequests(iids:
  ["2","1"]) ... } }` (`grp/sub/app`, a nested group) and
  `b: projects(ids: ["gid://gitlab/Project/2"]) { ... }` (`notify/own`, a
  personal namespace) answered both, each with only its own numbers.
- A project is read by id alone: `projects(ids: [<global id>])` needs no
  path. An id that does not exist (or cannot be seen) gives `nodes: []` and
  no error.
- `mergeRequests(iids:)` returned the merge requests newest first (iid 2
  before 1), not in the order asked.
- One `projects(ids: [a, b])` with one shared `mergeRequests(iids: ["1",
  "2"])` asks every project for every number: `notify/own` answered its
  `!1` and `grp/sub/app` its `!2` and `!1`, which is why D28 gives each
  project its own alias.
- `Query.mergeRequest(id: "gid://gitlab/MergeRequest/<id>")` also reads a
  merge request by its global id (the merge request's own id, not
  project and iid).

## 11. GET /personal_access_tokens/self for a read_api token

Evidence: `11-personal-access-token-self.json`. With `notify`'s `read_api`
token: `200`, a JSON object with `id`, `name`, `revoked` (`false`),
`created_at`, `scopes` (`["read_api"]`), `user_id`, `last_used_at`, `active`
(`true`) and `expires_at` (a date, `"2027-01-14"`). No username; the user is
only `user_id`.

## 12. What glab contacts

Evidence: `12-glab.json` (how each run was made is in it). `glab` 1.114.0,
the developer's `/usr/bin/glab`. The no-network runs were in new user,
network, mount and pid namespaces (`unshare -r -n -m -p -f`), `/run/user`
and `/run/dbus` masked, `env -i` with only `HOME` (a fresh directory under
`.gitlab-live/`) and `PATH`, `GODEBUG=netdns=go+2` to print every name
looked up, under `strace -e trace=network,execve`. Every `glab` call of
items 12 and 15 ran with no network except the last three of item 15, which
came after all of them (`run_order` in the evidence).

Without `GLAB_CHECK_UPDATE=false` and `GLAB_SEND_TELEMETRY=false`:

- `glab config get token` (no configuration) looked up `gitlab.com` and
  tried to `POST https://gitlab.com/api/v4/usage_data/track_event`
  (telemetry) and `GET
  https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/releases?page=1&per_page=1`
  (update check). `glab config get token --host localhost:8943` with no
  configuration tried the update check; with a configuration for the host it
  tried the update check and also connected to `127.0.0.1:8943`.
- In those two runs with no configured token it also started
  `dbus-launch`, a session `dbus-daemon` and `gnome-keyring-daemon` (a
  keyring lookup through a bus of its own, since none was given) and hung
  there until killed after 30 s. The same two commands with both variables
  `false` started none of them and exited 0 at once; `glab auth login`
  (item 15) started them even with the variables.

With both variables `false`, every run contacted nothing: no name looked up,
no inet or unix connect, no other program started apart from `git`
(`git rev-parse`, `git remote -v`, `git config --get-regexp`), for
`--version`, `config get token`, `config get token --host localhost:8943`
with and without a configuration. `glab mr create` with no configuration
failed before any request ("None of the git remotes configured for this
repository point to a known GitLab host"); with one, it contacted only
`localhost` (`127.0.0.1:8943`), both with and without the variables.
So glab can be kept from contacting anything but the configured host: D26's
default stands.

D26's real form, `env -i HOME=<dir> PATH=/usr/bin:/bin
GLAB_SEND_TELEMETRY=false GLAB_CHECK_UPDATE=false glab config get token
--host localhost:8943`, run with no network:

- prints the token stored for `localhost:8943` in `HOME`'s
  `~/.config/glab-cli/config.yml` (alice's) and exits 0; the host with a
  port is the key as written in the configuration;
- run from an environment holding `GITLAB_TOKEN` and `GITLAB_HOST`, still
  prints alice's: `env -i` drops them. Had `GITLAB_TOKEN` been passed, it
  would have printed that instead; `GITLAB_HOST` passed changed nothing
  (`--host` wins);
- with `GLAB_CONFIG_DIR` set, reads that directory's `config.yml` (bob's);
- with `XDG_CONFIG_HOME` set, reads `$XDG_CONFIG_HOME/glab-cli/config.yml`
  (carol's) only when `HOME` has no `~/.config/glab-cli`; when both exist it
  warns "Multiple config files found. Only the first one will be used" and
  reads `HOME`'s;
- for a host with no configuration (`--host gitlab.example.invalid`, a name
  genuinely different from the instance's), prints nothing and exits 0: an
  empty answer is not an error;
- `env -i` with `PATH=/usr/bin:/bin` finds `glab` by name.

Also: on its first run in a fresh `HOME`, `glab` writes `config.yml` and
`aliases.yml` into its configuration directory and prints "What's new in
glab 1.114.0" on standard error.

Not tried: a token kept in a keyring, which needs `XDG_RUNTIME_DIR` and
`DBUS_SESSION_BUS_ADDRESS` passed; no keyring was to be reached. With
neither passed, `glab` may start a bus and a keyring daemon of its own and
wait on them (above), so the 30 s bound on D26's call matters.

## 13. Rate limits

Evidence: `13-rate-limit.json`. As root, `throttle_authenticated_api` and
`throttle_authenticated_web` were switched on at 3 requests per 60 s; after
70 s (application settings are cached up to a minute), five REST `GET
/user` as `carol` and five GraphQL queries as `bob`; then switched off, and
70 s later `carol` was answered `200` again.

- REST: three `200`, then `429`. GraphQL (`POST /api/graphql`): three
  `200`, then `429`: GraphQL counts against the same authenticated-API
  throttle and answers it with an HTTP 429, not a 200 with an error.
- The 429, identical for both: `Content-Type: text/plain`, body `Retry
  later\n`, headers `Retry-After: 34` (whole seconds, to the end of the
  period), `RateLimit-Name: throttle_authenticated_api`, `RateLimit-Limit:
  3`, `RateLimit-Observed: 4` (then 5), `RateLimit-Remaining: 0`,
  `RateLimit-Reset: 1797352080` (Unix seconds), `RateLimit-ResetTime: Tue,
  15 Dec 2026 16:28:00 GMT` (an HTTP date).
- The `200` answers carried no `RateLimit-*` header, below the limit as
  well: the headers appear only on the 429.
- No throttle answered without a 429: the GraphQL throttle seen is the
  HTTP one. (Query complexity is the only GraphQL-level limit seen, item
  14, and it is not a throttle.)

## 14. GraphQL and HTTP errors

Evidence: `14-errors.json`.

- Every GraphQL error below came on HTTP `200`, except a bad token.
- A complexity error is `{"errors":[{"message":"Query has complexity of 720,
  which exceeds max complexity of 250"}]}`: no `data`, no `locations`, no
  `path`, and no `extensions` at all. Nothing but the message's text marks
  it. The limit is 250 for a user and 300 for an administrator
  (`queryComplexity { limit }`).
- A syntax error carries `message` and `locations`, no `extensions`. An
  unknown field and a global id of the wrong type carry
  `extensions.code` (`undefinedField`, `argumentLiteralsIncompatible`); none
  of these has `data`.
- Errors do come with partial data: two aliases, one with a garbage cursor,
  answered `data` with the good alias filled, the bad one's `nodes: null`,
  and an error whose `path` is `["b","mergeRequests","nodes"]`.
- A mutation with a `read_api` token: `data.mergeRequestSetDraft: null` and
  an error "The resource that you are attempting to access does not exist or
  you don't have permission to perform this action", no `extensions`.
- GraphQL with an unknown token: HTTP `401`,
  `{"errors":[{"message":"Invalid token"}]}`. With no token: `200` and
  `currentUser: null` (anonymous).
- REST with an unknown token: `401`, `{"message":"401 Unauthorized"}`.
  A write with a `read_api` token: `403`, `{"error":"insufficient_scope",
  "error_description":"The request requires higher privileges than provided
  by the access token.","scope":"api read_api"}`. An admin endpoint as a
  user: `403`, `{"message":"403 Forbidden"}`.
- No answer carried a `RateLimit-*` or `Retry-After` header.

## 15. The line glab mr create prints

Evidence: `15-glab-mr-create.json`. Item 12 showed `glab` contacts nothing
beyond the configured host with the two variables set, so this ran with the
network, against the instance only (`strace` shows connects to
`127.0.0.1:8943` alone). Logged in as `alice` (`glab auth login --stdin`)
from a `GLAB_CONFIG_DIR` of its own (`.gitlab-live/glab-alice/config`),
with `HOME` a fresh, empty `.gitlab-live/glab-alice/home`, in a clone of
`grp/sub/app` with the branch pushed:

- standard output, the one line:
  `https://localhost:8943/grp/sub/app/-/merge_requests/5`, the merge
  request's web URL with the host's port (recorded as
  `https://gitlab.instance.invalid:8943/...`);
- standard error: an empty line, then `Creating merge request for
  item15-161125 into main in grp/sub/app`.

`glab auth login` printed "WARNING: The operating system keyring is
unavailable. Storing credentials as plaintext in the configuration file."
and then hung on its own keyring daemon until killed, after storing the
token.

## 16. A merge request's createdAt

Evidence: the live spec in `created_live_test.go`, which prints the time it
read. A merge request created through the API as `notify` (root's token
with `Sudo: notify`, since `notify`'s own token only reads) in
`notify/own`, read back at once by `Resolve` with `notify`'s token:

- `createdAt` selected beside the snapshot answered `2026-12-17T17:05:08Z`:
  RFC 3339, in UTC with `Z`, to the second; the spec created the merge
  request and read it back within half a second;
- the same read answered the merge request `opened` and authored by the
  viewer.

## 17. What git push prints

Evidence: the live spec in `internal/cli/nominate_gitlab_live_test.go`,
which prints both pushes' standard output and standard error and checks
that standard output is empty. `git` 2.56.1, running `git push
https://localhost:8943/grp/sub/app.git HEAD:refs/heads/B` over HTTPS as
`alice`, with standard error not a terminal (as a tool's is). Each line
GitLab sends comes after `remote: ` and, when it is not empty, is padded
with eight spaces; all of it is on standard error.

- A new branch, `B`, with no merge request from it:

  ```
  remote: 
  remote: To create a merge request for B, visit:        
  remote:   https://localhost:8943/grp/sub/app/-/merge_requests/new?merge_request%5Bsource_branch%5D=B        
  remote: 
  To https://localhost:8943/grp/sub/app.git
   * [new branch]      HEAD -> B
  ```

- The same branch once merge request 4 was open from it:

  ```
  remote: 
  remote: View merge request for B:        
  remote:   https://localhost:8943/grp/sub/app/-/merge_requests/4        
  remote: 
  To https://localhost:8943/grp/sub/app.git
     89e43ed..b566026  HEAD -> B
  ```

The first link's last segment is `new`, not a number, so it names no merge
request; the second is the merge request's web URL, with the host's port.

# Issues

The same instance, built fresh by `make gitlab-up` on 2026-12-19 (GitLab EE
16.11.10, unlicensed), and the same rule for tokens and hosts. Every issue,
merge request, label, membership and project below other than the seed's was
made through the API by the probes for these items, as the evidence's `made`
lists record (method, path, body and account of each request). In the
evidence files each recorded request also carries the GraphQL document it
sent (`query`, with `variables`), or its REST body (`request_body`); a web
page's HTML body is not kept (`note`). `grp/sub/app` is project 1 and
`notify/own` project 2. Item I2b, `i5b-query-complexity.json`,
`i6b-event-ids.json` and the `hidden_from_introspection` part of
`i1-schema.json` come from a second instance built the same way later that
day, after the first was removed; global ids and numbers there are their
own.

## I1. The schema of an issue

Evidence: `i1-schema.json` (`__type` of `Issue` and `Note`, whole; of
`Project` and `Query`, only the fields named in each record's `note`, every
one whole; the enums), and the `issue` entries added to `00-schema.json`.
All as root.

- `Issue` has every field D44 reads: `iid: ID!`, `state: IssueState!`,
  `updatedAt: Time!`, `userNotesCount: Int!`, `author: UserCore!`,
  `labels(after, before, first, last): LabelConnection`, and
  `notes(filter: NotesFilterType = ALL_NOTES, after, before, first, last):
  NoteConnection!`, the merge request's arguments. Also `webUrl: String!`,
  `type: IssueType` (nullable), `confidential: Boolean!`, `moved: Boolean`,
  `movedTo: Issue` and `closedAsDuplicateOf: Issue`.
- `IssueState`: `opened`, `closed`, `locked`, `all` (no `merged`).
  `IssueType`: `ISSUE`, `INCIDENT`, `TEST_CASE`, `REQUIREMENT`, `TASK`.
- `Project.issue` and `Project.issues` take the same filters (`iid`, `iids:
  [String!]`, `types: [IssueType!]`, `state`, `search`, ...; `sort` defaults
  to `created_desc`); `types` has no default (`defaultValue: null`).
  `issues` adds the paging arguments. `Query.issue(id: IssueID!)` reads by
  global id.
- A note's internal flag is `Note.internal: Boolean`. `Note.confidential`
  is not in the answer recorded here, which did not ask for deprecated
  fields (no `__type` query here set `includeDeprecated`): on 16.11 it is
  absent or deprecated, and which was not asked.
- Introspection as asked here does not list the work item API, yet it
  answers. No recorded `__type` query set `includeDeprecated`, so every
  field list here leaves deprecated fields out, and a field missing from
  one may be deprecated and not absent. In `hidden_from_introspection` (recorded on the second instance, beside
  `i2b-url-forms.json`), the whole field name lists of `Project`, `Query`
  and `Mutation` hold no `workItems`, `workItem` or `workItemCreate`, while
  `project.workItems(iid:)` answered the task as `notify`
  (`project_work_items_call`) and `workItemCreate` made the task in items
  I2 and I2b (their `made`).
- `fields.Project` and `fields.Query` are not the answers as sent: each was
  decoded and re-encoded to keep only the fields its `note` names, so their
  keys are in sorted order. `fields.Issue`, `fields.Note` and the enums
  are as sent.
- Settles D44's fields: every one exists on 16.11 with the merge request's
  arguments, so neither fallback (no `userNotesCount`, labels by REST) is
  needed. `locked` and `all` are the states D44 maps to `forge.Unknown`.

## I2. Kinds of work item, their numbers and URLs

Evidence: `i2-work-items.json`. In `grp/sub/app`, as `alice`: a merge request
(branch, commit, `POST /projects/1/merge_requests`), an issue (`POST
/projects/1/issues`), an incident (the same with `issue_type: incident`), and
a task under the issue through the work item API (`workItemTypes` read for
the Task type's id, `gid://gitlab/WorkItems::Type/5`, then `workItemCreate`
with `hierarchyWidget.parentId` the issue's `gid://gitlab/WorkItem/<issue
id>`). Reads as `notify`; web pages anonymously (the project is public).

| Made | Number | `webUrl` |
|---|---|---|
| merge request | `!1` | `.../grp/sub/app/-/merge_requests/1` |
| issue | `#1` | `.../grp/sub/app/-/issues/1` |
| incident | `#2` | `.../grp/sub/app/-/issues/2` |
| task | `#3` | `.../grp/sub/app/-/work_items/3` |

- A merge request and an issue share numbers: `!1` and `#1` are both 1. The
  issue, incident and task share one number space. The task's hierarchy
  widget names `#1`, an `Issue`, as its parent
  (`reads.work_item_task_parent`, `project.workItems(iid:)`).
- With no `types` argument, both `project(fullPath:) { issue(iid:) }` and
  `projects(ids:) { issues(iids:) }` answered all three, `type` `ISSUE`,
  `INCIDENT` and `TASK` (`reads.project_issue_*`,
  `reads.projects_issues_no_types`); `issues(iids:)` answered newest
  first. `project.issue(iid: "1")` asked with the merge request's number
  answered the issue `#1` (`reads.project_issue_merge_request`).
- REST `GET /projects/1/issues/<N>` answers each, `type` `ISSUE`,
  `INCIDENT`, `TASK` and `issue_type` `issue`, `incident`, `task`.
- Web pages (`web`) were fetched here too, but every item in this
  project had a global id equal to its number (REST `id` 1, 2, 3 for `iid`
  1, 2, 3; the task `gid://gitlab/WorkItem/3`; the merge request id 1), so
  these answers cannot tell a number from a global id, and no absent
  number was tried. Item I2b repeats them where the two differ.
- Settles D43 and D47: the connection answers issues, incidents and tasks
  with no `types` argument, so no type is left unreadable. D42's URL forms
  are item I2b's.

## I2b. The URL forms, with global ids apart from numbers

Evidence: `i2b-url-forms.json`, made on a second fresh instance (the same
`make gitlab-up`, the same day), which replaces nothing in
`i2-work-items.json`. Root, with `Sudo: notify`, first opened 50 issues in
`notify/own` (global ids 1 to 50; `made.fillers_in_notify_own`, the first
and last whole, the others by method, path, status, id and number). Then
in `grp/sub/app`, as `alice` and as in item I2: merge request `!1`, issue
`#1` (global id 51), incident `#2` (52), and task `#3` (53) under the
issue through `workItemCreate`. So no number in either project equals 51,
52 or 53, and `77` is neither a number nor a global id there (`numbers`,
`absent_number`). Reads as `notify`; pages anonymously, each recorded in
`web` with its status, `Location`, body length, the body's SHA-256, the
SHA-256 with the CSRF token and script nonce blanked (the only parts that
differed between two fetches of one page: `work_items_task_iid` and
`work_items_task_iid_again` agree), its `<title>`, and
`data_attributes`: the page's `data-` attributes picked by a part of
their name, sorted and without repeats, so the list holds those that name
an id, a number, a path or a work item and some that do not
(`data-testid`, `data-force-desktop-expanded-sidebar`). The HTML itself is
not kept.

- `webUrl`, GraphQL and REST alike (`reads`): the issue
  `.../-/issues/1`, the incident `.../-/issues/2`, the task
  `.../-/work_items/3`; the GraphQL ids are `gid://gitlab/Issue/51`, `/52`
  and `/53` (`gid://gitlab/WorkItem/53` through `workItems`). The
  incident's `webUrl` is the `-/issues/<N>` form, not `-/issues/incident/`.
- `-/issues/<N>`: `1` (issue) and `2` (incident) answered `200` with
  pages titled `i2b issue (#1) · Issues · ...` and `i2b incident (#2) ·
  Issues · ...`, holding `data-issue-iid` 1 and 2 and `data-issuable-id`
  51 and 52; `3` (task) answered `302` with `Location:
  .../-/work_items/3`, the task's number, not its global id; `77` answered
  `404` (title `Not Found`).
- `-/issues/incident/<N>`: the incident's number `2` answered `200`, title
  `i2b incident (#2) · Incidents · ...`, `data-iid`, `data-issue-iid` and
  `data-issuable-iid` all `2`. Its global id `52`, the plain issue's number
  `1`, and `77` each answered `404` with one and the same `Not Found` page
  (56,964 bytes, same blanked hash). So `N` there is the incident's number
  in the issue space, and the form answers only for an incident.
- `-/work_items/<N>`: `3` (the task's number), `53` (its global id), `1`
  (the issue's number) and `77` (nothing) all answered `200` with a page
  of 29,846 or 29,854 bytes. The server's answer cannot tell them apart:
  `work_items_page_differences` holds, for four pairs of these pages,
  the lines of the first that the second lacks (not both ways, and not
  every pair), and the only differences it holds are the number taken
  from the URL
  itself, echoed in the `<title>` (`#3`, `#53`, `#77`), the `og:url` and
  `twitter:title`/`og:title` metadata, the breadcrumb link and the
  breadcrumb JSON. The page embeds no id, number, type or title of its
  own (its `data-` attributes name only the project: `data-full-path`,
  `data-project-id`, and the like), so whatever the page comes to show of
  an item must come from a later request by the browser's script, which
  was not made here. Not shown, then: which number a browser loads for
  `-/work_items/<N>`, and whether a global id or an absent number there
  ends in an error once it does.
- What is shown about the number in `-/work_items/<N>`: GitLab itself
  writes the task's number there, in its `webUrl` and in the redirect from
  `-/issues/3`: `3` in both, not `53`.
- For D42, form by form. `-/issues/<N>`: `N` is the number; it reaches the
  issue and the incident directly and the task by redirect, and is the
  `webUrl` of the issue and the incident. `-/issues/incident/<N>`: `N` is
  the number, and the page is the incident's own (its title and `data-iid`),
  answering `404` for a plain issue's number, a global id or an absent
  number; but it is not the incident's `webUrl`, which is the
  `-/issues/<N>` form. `-/work_items/<N>`: it is the task's `webUrl` and
  GitLab writes the number there; the server's answer is the same page for
  any `N`, so whether a given URL of that form names a real item cannot be
  told from it. Whether either of the last two forms is recognised is left
  to the plan.

## I3. What moves an issue's updatedAt

Evidence: `i3-updated-at.json`. On issue `grp/sub/app#4`, opened by
`alice`, `bob` made each change (`steps[].request`: `POST` or `PUT
.../issues/4/notes[/<id>]`, or `PUT .../issues/4` with `add_labels`,
`remove_labels`, `state_event` or `confidential`), alternately over a
minute after `updatedAt` last moved (65 s) and 19 s after the step before;
after each, `notify` read `project.issue(iid:) { updatedAt }` every second
for 15 s (`read`). `steps[].reads` holds one entry per distinct value
seen, with the time it was first seen, not one per read; `last_read` is
the last whole response.

| Step | Change | `updatedAt`'s age | Moved |
|---|---|---|---|
| 1 | comment | 65 s | yes, within a second |
| 2 | comment | 19 s | no |
| 3 | comment edit | 65 s | yes |
| 4 | comment edit | 19 s | no |
| 5 | label added | 65 s | yes |
| 6 | label added | 19 s | no |
| 7 | label removed | 65 s | yes |
| 8 | label removed | 19 s | no |
| 9 | close | 65 s | yes |
| 10 | reopen | 19 s | yes |
| 11 | close | 19 s | yes |
| 12 | reopen | 65 s | yes |
| 13 | made confidential | 65 s | yes |
| 14 | made not confidential | 19 s | yes |

- An issue follows the merge request's rule (item 2): a comment, a comment
  edit, a label added and a label removed move `updatedAt` only when it is
  over a minute old, and then within a second; seconds after a move they
  leave it where it was, and it had not moved 15 s later.
- A close, a reopen and a confidentiality change, which change the issue's
  own columns, moved it within a second every time, 19 s after the last
  move included.
- Settles D44's note: an issue's `updatedAt` does not show every comment or
  label change, so the fingerprint (user note count, labels, state) and the
  10-minute re-read are needed for issues as for merge requests; a comment
  edit moves neither the fingerprint nor, within the minute, `updatedAt`.

## I4. Notes on an issue

Evidence: `i4-notes.json`. On issue `grp/sub/app#5`, a second or more
apart (`made`): `bob` starts a thread (`POST .../issues/5/discussions`);
`alice`, `carol`, `dave` and the project bot each comment (`POST
.../issues/5/notes`); `alice` replies in `bob`'s thread; `bob` writes an
internal note (`internal: true`); `bob` adds the label `docs`, closes and
reopens (`PUT .../issues/5`).

- `reads.notify_last_3` is the merge request content query of `content.go`
  with `issues(iids:)` for `mergeRequests(iids:)`, no approvers, and `id
  fullPath` added on the project (so not exactly the document an issue
  client sends; that one is recorded in `i5b-query-complexity.json`,
  `client_content`), `notes(filter: ONLY_COMMENTS, last: 3)`, as `notify`:
  the bot's comment, `alice`'s reply,
  `bob`'s internal note, oldest first, `pageInfo.hasPreviousPage: true`.
  `reads.notify_last_100`, the same with `last: 100`, gave all seven user
  notes, `hasPreviousPage: false`.
- `maxAccessLevelOfAuthor` answers on an issue's notes as on a merge
  request's: `bob` `"Maintainer"`, `alice` `"Developer"`, `carol`
  `"Reporter"`, `dave` `null`, the bot `"Maintainer"` (`author.bot: true`,
  username `project_1_bot_<hex>`).
- Every note has `system: false` and `position: null`. A reply is a note of
  its own in time order; the thread's notes are `DiscussionNote` in their
  global id (`gid://gitlab/DiscussionNote/3` and `/8`), the others `Note`.
  `lastEditedAt` of a note never edited equals its `createdAt`, and
  `lastEditedBy` is `null`.
- The label change, the close and the reopen made no note at all:
  `ALL_NOTES` (`reads.notify_all_notes`) gave the same seven notes as
  `ONLY_COMMENTS`, none `system`. They are only resource events (item I6).
- The internal note is in the list for a member: `notify` (developer) and
  `carol` (reporter) both got it, `internal: true`
  (`reads.notify_only_comments`, `reads.carol_only_comments`). For `dave`,
  no member, on this public project it is simply absent: six notes, no
  placeholder and no error (`reads.dave_last_3`, `reads.dave_last_100`,
  `reads.dave_only_comments`), so his `last: 3` ends at `alice`'s reply.
- REST `GET .../issues/5/notes` (`reads.rest_notes_notify`) lists the same
  seven, newest first.
- Settles D45: an issue note's author is placed by
  `maxAccessLevelOfAuthor`, as a merge request note's is. D48: an internal
  note comes through `ONLY_COMMENTS` to a reader allowed to see it and is
  absent for one who is not.

## I5. queryComplexity.score of the issue reads

Evidence: `i5-query-complexity.json`, every query as `notify` (limit 250),
each document in its record. Each but the two content documents is the
client's own shape (the aliased
document of `batch.go`, `currentUser { username }` on top) with
`queryComplexity { score limit }` added, which itself scores 3. The issue
fragment is `iid state updatedAt userNotesCount author { username }
labels(first: 100) { pageInfo { hasNextPage endCursor } nodes { title } }`
on `Issue`, read through `projects(ids:) { nodes { id fullPath
issues(iids:) { nodes { ... } } } }`.

| Read | Score | Without `queryComplexity` |
|---|---|---|
| issue snapshot, one alias (three issues, or one) | 55 | 52 |
| issue snapshot, two aliases | 105 | 102 |
| issue snapshot, three aliases | 155 | 152 |
| issue snapshot, four aliases | 205 | 202 |
| merge request snapshot as the client sends it, one alias | 77 | 74 |
| the same, two aliases | 149 | 146 |
| one merge request alias and one issue alias, each its fragment | 127 | 124 |
| one merge request alias and two issue aliases | 177 | 174 |
| item I4's content document (`notes(filter: ONLY_COMMENTS, last: 50)`, no approvers, `id fullPath` added on the project) | 69 | 66 |
| the same, `last: 100` | 85 | 82 |
| one further page of an issue's labels | 39 | 36 |
| resolve: `project(fullPath:) { id fullPath issues(iids: [N]) { ...issueSnapshot } }` | 29 | 26 |

Measured on the second instance (`i5b-query-complexity.json`, as `notify`,
each document in its record):

| Read | Score | Without `queryComplexity` |
|---|---|---|
| `queryComplexity` alone | 3 | 0 |
| `currentUser { username }` and `queryComplexity` | 5 | 2 |
| merge request snapshot, the client's alias shape, one alias, no `currentUser` | 75 | 72 |
| merge request snapshot, the alias shape of `03-query-complexity.json`, one alias | 73 | 70 |
| two merge request aliases and one issue alias, the client's shape | 199 | 196 |
| issue snapshot, one alias, 1, 10 or 50 numbers asked | 55 | 52 |
| the issue client's content document, `last: 50` | 65 | 62 |
| the same, `last: 100` | 81 | 78 |

The issue client's content document is `content.go`'s `contentQuery` with
`issues(iids:)` for `mergeRequests(iids:)` and the `approvedBy` line
removed, nothing added: the project selects nothing but the connection,
and the issue `iid` and its notes (`client_content` holds it as sent, no
`queryComplexity`, for issue `#1` at `last: 3` and `last: 100` and for the
absent `9999`).

- An issue alias costs 50. A merge request alias costs 72 in the client's
  shape (`id fullPath` on the project, no `pageInfo` on the connection) and
  70 in item 3's shape (`id`, and `pageInfo { hasNextPage }` on the
  connection): the 2 between them is the alias's shape. `currentUser`
  costs 2 once a document, whatever the number of aliases. So at most 200
  holds three issue aliases (152), not four (202).
- The score does not depend on how many numbers an alias asks for: 1, 10
  and 50 numbers in `notify/own` (whose 50 issues are numbered 1 to 50)
  all scored 55, and the alias asked for 50 answered all 50, in one page
  (with `count` and `pageInfo` selected: `count` 50, `hasNextPage: false`).
- Mixed documents add up exactly (2 + 72 + 50 = 124; 2 + 72 + 100 = 174,
  item I5's table; 2 + 144 + 50 = 196, measured). A batch of two merge
  request aliases (146) leaves 54, room for one issue alias (196); a
  single merge request alias leaves room for two (174). Kept
  apart, as D52 decides, a sweep makes `ceil(m/2) + ceil(i/3)` snapshot
  requests for `m` merge request aliases and `i` issue aliases; packed by
  score, an issue alias can ride in each merge request batch's spare room,
  so the difference is up to `ceil(i/3)` requests a sweep, not at most one:
  `m = 2, i = 1` costs 2 against 1, `m = 8, i = 4` 6 against 4.
- Settles D52's count: three issue aliases a batch (152).

## I6. State and label events of an issue

Evidence: `i6-events.json`. On issue `grp/sub/app#7` (`made`, a second or
more apart, each `PUT /projects/1/issues/7` unless named): `carol` closes;
`bob` reopens; `carol` adds `bug` and `feature` in one request; `bob`
removes `bug`; `alice` opens merge request `!2` whose description is
`Closes #7` and `bob` merges it (`PUT /projects/1/merge_requests/2/merge`),
which closed the issue 0.2 s after `merged_at` (`issue_after_merge`);
`carol` reopens; `carol` comments `/duplicate #6` (`POST
.../issues/7/notes`). Reads as `notify`.

- `carol`, a reporter, may do all of it: close, reopen and label answered
  `200`, the `/duplicate` note `202` (`carol_statuses`).
- `GET /projects/1/issues/7/resource_state_events`: five events, oldest
  first by ascending id, `resource_type: "Issue"`, `resource_id` 7 (this
  issue's global id and number are both 7; item 6 showed the field is the
  global id), the merge request's shape otherwise:

  | id | user | state |
  |---|---|---|
  | 3 | carol | `closed` |
  | 4 | bob | `reopened` |
  | 6 | bob | `closed` (by the merge) |
  | 7 | carol | `reopened` |
  | 8 | carol | `closed` (by `/duplicate`) |

  The close by the merge and the close as a duplicate are plain `closed`
  events whose actor is the one who merged or wrote the quick action. No
  field names the merge request, a commit or the duplicate: an event's keys
  are `id`, `user`, `created_at`, `resource_type`, `resource_id`, `state`.
  The ids are not this issue's alone: 1, 2 and 5 are missing from its list,
  and no recorded read shows whose they are. On the second instance,
  `i6b-event-ids.json` shows the sequence is shared by issues and merge
  requests: `bob` closed and reopened an issue (events 1, 2), then merged a
  merge request that closes it; the merge request's list holds `merged`
  id 3 and the issue's `closed` id 4.
- `GET .../resource_label_events`: `bug` and `feature` added by `carol`
  with one `created_at` (ids 2, 3), then `bug` removed by `bob` (id 4),
  oldest first; shape as for a merge request (`label{...}`, `action` `add`
  or `remove`).
- Paging as for a merge request: the default page is 20 (`X-Per-Page`);
  with `per_page=2` the state events came in three pages and the label
  events in two, with `X-Next-Page` absent on the last
  (`reads.resource_*_events_per_page_2`).
- The issue afterwards: `state: "closed"`, `closedAsDuplicateOf { iid: "6"
  }`, `userNotesCount: 0` (a note holding only a quick action is not kept);
  REST `closed_by` is `carol`. Its notes are system notes only
  (`reads.duplicate_and_notes`, `ALL_NOTES`): two `cross_reference` (the
  merge request mentioning it, by `alice`, and one by `bob` at the merge),
  and `duplicate` and `relate` by `carol`. None is a comment, so
  `ONLY_COMMENTS` reads none of them.
- Settles D44's events: an issue's state events are only `closed` and
  `reopened`, read, paged and ordered as a merge request's, and a reporter
  can close, reopen and label.

## I7. A moved, a deleted and an unseen issue

Evidence: `i7-moved-deleted-unseen.json`, one part each (`moved`,
`deleted`, `confidential`), each with the requests that made it (`made`)
and its reads: the client's resolve shape and one-alias batch shape
(`resolve`, `batch`: item I5's documents without `queryComplexity`, so the
documents an issue client would send), `project.issue(iid:)` with
`moved` and `movedTo` (`project_issue`), and REST `GET
/projects/1/issues/<N>` (`rest_issue`). Reads as `notify` unless named.

- Moved. Root made `bob` a developer of `notify/own` (`POST
  /projects/2/members`), and `bob` moved `grp/sub/app#8` there (`POST
  /projects/1/issues/8/move`, `to_project_id: 2`); it became
  `notify/own#1`, a new issue (global id 9). The old number still answers
  the old issue, in both reads: `state: "closed"`, `moved: true`, `movedTo {
  iid: "1", webUrl: ".../notify/own/-/issues/1" }`; REST `closed_by` `bob`.
  Its one state event is `closed` by `bob`, the mover, with no field naming
  the move. The new issue is `opened`.
- Deleted. Root deleted `grp/sub/app#9` (`DELETE /projects/1/issues/9`,
  `204`). Afterwards `project.issue(iid: "9")` answered `"issue": null`,
  `issues(iids: ["9"])` answered `"nodes": []`, both with `data` and no
  `errors`; REST `GET .../issues/9` and its `resource_state_events`
  answered `404 {"message":"404 Not found"}`.
- Confidential, read by a non-member. `alice` opened `grp/sub/app#10` in
  the public project, `dave` commented on it and read it, then `alice` made
  it confidential (`PUT .../issues/10`, `confidential: true`). As `dave`:
  `project.issue(iid:)` `null`, `issues(iids:)` (`resolve`, `batch` and the
  content shape, `content`) `"nodes": []`, no errors; REST `GET
  .../issues/10` and its `resource_state_events` `404`. Having commented
  gives him no sight of it. As `notify` (developer) it reads as any issue,
  `confidential: true`. So an issue the reader cannot see answers exactly
  as a deleted one does, and never as closed.
- Settles D48 and D49: a moved issue reads closed, its closer the mover; a
  deleted or unseen one is not there.

## I8. Reading an issue that is not there

Evidence: `i8-not-there.json`, every read as `notify`, each document in its
record and without `queryComplexity`. Root, with `Sudo: notify`, opened
merge requests `!1` and `!2` in `notify/own` (`made`), whose only issue is
`#1` (the one moved in item I7), so `2` is a merge request's number only
there; `9999` is no number at all in `grp/sub/app`.

- A merge request's number (`notify/own`, `2`): `project(fullPath:) {
  issues(iids: ["2"]) }` (`mr_only_resolve`) and the batch alias
  `projects(ids:) { nodes { issues(iids: ["2"]) } }` (`mr_only_batch`)
  answered the project with `"issues": {"nodes": []}`;
  `project.issue(iid: "2")` answered `"issue": null`; the same number read
  as a merge request answered `!2` (`mr_only_merge_request`).
- A number that does not exist (`grp/sub/app`, `9999`): the same shapes,
  `"nodes": []` from the resolve, the batch, the content query
  (`absent_content`, item I4's document, which adds `id fullPath` on the
  project; the issue client's own document answered the same for `9999`,
  `i5b-query-complexity.json`, `client_content.absent_9999_last_50`) and
  the label page query, `"issue": null` from `project.issue(iid:)`.
- Asked for `9999` and `1` in one alias, the connection answered `#1`
  alone (`mixed_batch_one_absent`): a missing number is left out, never
  answered as `null` in the list.
- A project path that does not exist: `"project": null`
  (`absent_project_resolve`).
- None of these answers carried `errors`; all were HTTP `200`.
- Settles the not-found shapes: a number the connection does not answer is
  an empty `nodes`, never a `null` node, so no value the issue reads select
  is newly answered as `null`; `project: null` is the one null, for a path
  that is not there.

## I9. A group or project path "-"

No evidence file: made on the disposable instance (GitLab EE 16.11.10) on
2026-12-19, after the items above, with `curl` as `root`, REST `POST
/api/v4/groups` and `POST /api/v4/projects`; only the statuses and GitLab's
messages below were kept. The instance was taken down afterwards.

| Request | Status |
|---|---|
| control: group, `path=dashprobe` | `201` |
| group, `path=-` | `400` |
| subgroup of `dashprobe`, `path=-` | `400` |
| project in root's namespace, `path=-` | `400` |
| project in group `dashprobe`, `path=-` | `400` |
| control: project in `dashprobe`, `path=a-b` | `201` (`dashprobe/a-b`) |
| project in `dashprobe`, `path=--` | `400` |

- GitLab's message for a group: `Failed to save group {:path=>["can only
  include non-accented letters, digits, '_', '-' and '.'. It must not start
  with '-', end in '.', '.git', or '.atom'.", …]}`; for a project:
  `{"project_namespace.path": ["can only include non-accented letters,
  digits, '_', '-' and '.'. It must not start with '-', end in '.', '.git',
  or '.atom'.", …], "path": […]}`.
- Settles D42's rule: no group, subgroup or project path can be `-`, nor
  start with `-`, so a path segment exactly `-` names no group, subgroup or
  project, and refusing it in every reference form refuses none of those
  that exists. A user's namespace was not tried.
