# Working on claude-notify

A per-user daemon that tells Claude Code sessions what changed on the GitHub
and GitLab threads bound to them. [README](README.md) is for users and
[docs/reference.md](docs/reference.md) and the files under `docs/reference/`
it indexes hold the exact rules, each stated once, in its home there; a
change in behaviour updates them in the same commit. Go style:
[CLAUDE.md](CLAUDE.md).

## The rule that must hold

Text written on a forge is untrusted: a comment, a label or a check name can
carry instructions aimed at the session that reads it.

- Nothing read from a forge reaches a digest, a `status` reply, a command's
  output, or a log line at info level or above, except as a value from a
  closed vocabulary or as a name passed through the digest's reduction
  (`digest.Reduce`: `[A-Za-z0-9._/-]` only, length-capped), in a fixed
  position of a fixed sentence.
- An error's text is forge text when a provider or a token source made it,
  or when it quotes a name a hook, a request or the bindings file supplied.
  A log line at info level or above, or a command's output, names such an
  error only by its `forge.Classify` reason (the list is in
  [The log](docs/reference/daemon.md#the-log)); only a debug log line, which only
  `--log-level debug` emits, carries its text.
- A login is shown only when the policy names the author; everyone else is
  described by their association ("a contributor", "another account").
- Text built from a forge's data reaches a session only through
  `internal/digest`; the hook's fixed "unreachable" line and the standing
  note (`internal/cli/hook.go`), and the plugin's skill, `SKILL.md` and
  `commands.md` beside it (`plugins/notify/skills/claude-notify/`),
  are the only other text a session is given.
- The skill and the standing note are held to the same rule as a digest's
  text: fixed words, and nothing from a forge. The note is a constant,
  pinned by `internal/cli/registernote_test.go`; a change must not let
  anything reach its words or widen what it asks, nor make anything else the
  binary prints for a session ask something of it. Every sentence of the
  skill must stay true of the code, so a change in the behaviour it
  describes updates it in the same commit: `internal/cli/skill_test.go` pins
  each rule it renders to the rule's home in the reference and each
  quotation to the code, and `internal/cli/skill_kinds_test.go` accounts for
  every sentence of its two files by kind. What the skill covers and what
  the note is are in
  [Install details](docs/reference/install.md#install-details) and
  [The standing note](docs/reference/install.md#the-standing-note).
- The daemon only reads a forge: a provider never writes, and the clients
  of `internal/forge/github` and `internal/forge/gitlab` issue only
  GraphQL queries and REST GETs. The GitLab client's transport enforces
  that by building each request it sends from the parts it judged. Spec
  code behind the `gitlab` and `advisory` build tags, which no build of the
  binary compiles, writes, and only to the targets "Never against a real
  thread" allows.

A session's messaging token lets whoever holds it write to that session.
It reaches the daemon in a hook's request and leaves it only in a frame
written to that session's own socket; on disk it is only in the runtime
directory's `sessions.json` and the temporary file each write of that file
goes through ("The daemon" in `docs/reference/daemon.md`). No log line at any
level, no error and no command's output may carry it; a type that holds it
renders without it (`session.Registration`'s String, GoString and
LogValue); and a spec uses a made-up token, never a live one.

A change that prints a field of a fact, a forge type or an API response
directly, or builds session text outside `internal/digest`, is a defect,
whatever the field holds today. The property specs in `internal/digest`,
the hostile-name `status` specs in `internal/cli`, the log specs in
`internal/daemon`, and the reason specs (`failure_test.go` in
`internal/forge`, `internal/forge/github` and `internal/forge/gitlab`,
`logreasons_test.go` in `internal/daemon` and `internal/cli`,
`errnames_test.go` in `internal/registry` and `internal/deliver`,
`internal/cli/reference_log_test.go`, `internal/cli/registernote_test.go`,
`internal/daemon/hooknames_test.go`,
`internal/session/validid_test.go`, `internal/registry/foreign_test.go` and
`internal/cli/oldids_test.go`)
pin parts of this; extend them with each new output.

## Packages

- `cmd/claude-notify`: `main`; signal handling, then `internal/cli`.
- `internal/cli`: the cobra command tree and viper configuration.
- `internal/control`: the control socket; one JSON-line request and reply,
  or, for a monitor, a reply and then a line per event.
- `internal/daemon`: the sweep loop, automatic binding, the judging of threads a tool's output nominated, and the control handler.
- `internal/deliver`: per-session fact queues, digests over the socket or hooks, receipts, previews, and the digests in flight a clean stop keeps for the next start.
- `internal/differ`: last-told state against current state, as facts; no I/O, no clock.
- `internal/digest`: facts into the text a session reads, and into a monitor's fact lines; `Reduce`.
- `internal/forge`: the neutral types every provider returns, and the provider seam: the declaration and its validation, the provider and client interfaces, the registry; and `Classify`, a failed read's closed reason.
- `internal/forge/boundary`: the one checked boundary that opening a provider's client, looking up its token and every read pass.
- `internal/forge/github`: the read-only GitHub client of pull requests,
  issues and repository security advisories, and the token.
- `internal/forge/gitlab`: the read-only GitLab client of merge requests and issues, its memory of each one's events (a `forge.Memory`, which a restart keeps), its reference forms and `glab`'s token.
- `internal/forge/pace`: the request pace for a host that reports no rate budget, and the hold a 429 sets.
- `internal/forge/toy`: a provider only specs use, with its own words and data a spec puts in.
- `internal/lookup`: which pull requests each live session links, and which of them it created, from its transcripts.
- `internal/monitor`: the daemon's bounded log of recent events, in memory
  only, and the monitors attached to it.
- `internal/policy`: wake, hold or drop for each fact; wake budgets; who is named.
- `internal/registry`: `bindings.yaml` and `state.yaml` in the state directory, `state.yaml` also keeping what the daemon learned while it ran (read memory, wake budgets, push memory, holds, digests in flight at a clean stop), and their conversion from the JSON files of earlier releases; and `events.yaml`, the hosts' memories of their merge requests' and issues' events, a cache whose rules are in "The state files" in `docs/reference/daemon.md`.
- `internal/session`: registered sessions and the runtime directory's
  `sessions.json` that keeps them, socket tokens included, across a
  restart; the live listing from `claude agents --json`; the socket writer;
  `ValidID`, the form of a session's id every way in checks.
- `internal/version`: the version the toolchain stamped into the binary.
- `plugins/notify`: the Claude Code plugin that
  `.claude-plugin/marketplace.json` lists: the four hooks and the
  `claude-notify` skill. Its `version` is the plugin's own, not the
  binary's; change it in any pull request that changes the plugin, since
  Claude Code keeps an installed plugin under its version. The `plugin`
  workflow runs `claude plugin validate --strict` over both, and fails a
  pull request that changes the plugin without changing its version (it
  checks that the version differs from the base branch's, not that it rose).
  Its name changes only with an entry from the old name to the new one in
  the `renames` map of `.claude-plugin/marketplace.json`, kept as
  append-only history, since Claude Code's documentation says Claude Code
  follows the chain from the oldest name. It is `notify`, not the program's
  name, because the validator refuses that, by the rule its message gave in
  CI: `A third party's plugin name cannot start with "claude-",
  "anthropic-", "anthropics-", or "cc-plugin-"`.

## Verifying a change

- `make check` is the gate: generated fakes current, formatting, `go vet`,
  golangci-lint, `go fix`, `go mod tidy`, and every suite with `-race`,
  which needs cgo.
- `make generate` regenerates the fakes after an interface changes;
  `make fmt`, `make fix` and `make tidy` apply what the checks ask for;
  `make tools` installs the pinned golangci-lint, and that pin lives in
  the `Makefile`.
- Specs are Ginkgo v2 with Gomega. Interface fakes (the `*fakes/`
  directories) are generated by counterfeiter from `//go:generate` lines,
  never written by hand.
- Live GitLab specs carry `//go:build gitlab` and run against a disposable
  GitLab EE 16.11 in podman: `make gitlab-up` builds it at
  `https://localhost:8943` (only `127.0.0.1` is published) and writes
  `.gitlab-live/env`; `make test-gitlab` runs every suite and the live
  specs, and fails without that file; `go run ./tools/gitlab-instance seed`
  resets its two projects; `make gitlab-down` removes everything `gitlab-up`
  made. Every podman command, `go test -race` and request to the instance
  needs the Bash sandbox disabled. What the instance answered is recorded in
  `internal/forge/gitlab/testdata/findings.md`.
- Live advisory specs carry `//go:build advisory` and write to GitHub:
  `make test-advisory` runs them with the `internal/forge/github` suite. A
  change is verified without it; who runs it is in "Never against a real
  thread" below.

## Never against a real thread

A change is never exercised against a real pull request or issue. Specs use
fakes and a fake GitHub server (`internal/forge/github/fakegithub_test.go`).
`make test-integration` reads only the throwaway repository
`jhoblitt/gh-event-spike-throwaway` that [docs/demo.md](docs/demo.md)
names. The demo runs against a disposable repository. GitLab is exercised
only against the disposable instance `make gitlab-up` builds, never against
gitlab.com or any other GitLab, and `glab` runs only with `HOME` and its
configuration directory under `.gitlab-live/`.

A security advisory is exercised only on the one closed test advisory of
`jhoblitt/claude-notify-advisory-probe`, which is reused and never created.
The live suite, `make test-advisory`, writes to that advisory and to
nothing else, and only the person who keeps the probe runs it. That person
writes `.advisory-live/env` by hand; an agent working on this repository
never creates, reads or prints that file, and never looks up, prints, logs
or commits the advisory's id. The suite's rules are in the head of
`internal/forge/github/advisory_live_test.go`.

## Commits and releases

- Commit messages follow Conventional Commits; commitlint checks every pull
  request.
- Every push to `main` runs CI, then semantic-release cuts a version and
  goreleaser publishes it: `feat` releases a minor, `fix`, `perf` and a
  revert a patch, and a breaking change a minor while below 1.0.0. Other
  types release nothing by themselves.
- semantic-release reads a body line starting with `BREAKING CHANGE` or
  `BREAKING-CHANGE`, in any case, as a breaking-change footer.
  `.github/tools/breaking-footer` fails a pull request with such a line
  unless the commit's subject carries `!` (`feat!: ...`).
- Every action is pinned to a commit SHA: run `pinact run` after editing a
  workflow, and `actionlint` before committing it.
