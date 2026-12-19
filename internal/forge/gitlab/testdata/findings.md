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
