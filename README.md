# Zenith

[![CI](https://github.com/divmora/zenith/actions/workflows/ci.yml/badge.svg)](https://github.com/divmora/zenith/actions/workflows/ci.yml)
[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Website](https://img.shields.io/badge/site-divmora.github.io%2Fzenith-7c6cff)](https://divmora.github.io/zenith/)

**Zenith is an autonomous coding agent.** Give it a task and a repository: it plans the change, waits for
your approval if you ask it to, edits the code, runs the project's tests and linters, and hands back a branch
ready for a pull request.

- **One task per process**, built to run inside a sandbox (Docker or Kubernetes).
- **Any model provider**: OpenAI and compatible servers, Anthropic, Google Gemini, AWS Bedrock.
- **Plan first**: an optional read-only planning phase you approve before any file changes.
- **Safe by design**: the model's tools never see your API keys or git credentials; pushing is a separate step.

> **Status: early development.** `run`, `resume`, `revise`, `scan` and `publish` work; the CLI contract may still change
> before 1.0. The roadmap and design are in [docs/DESIGN.md](docs/DESIGN.md).

## Usage

```bash
export ZENITH_MODEL=bedrock:qwen.qwen3-coder-next   # or anthropic:<model>, openai:<model>, gemini:<model>, ...

# Do a task: zenith creates a branch, works, tests, and commits there.
zenith run --workspace ./repo --task "Fix the off-by-one in pagination and add a test"

# Same, but in a new git worktree: your checkout (branch, uncommitted changes) is never touched.
zenith run --worktree --workspace ./repo --task "..."

# Or let a built-in specialist pick and do one focused improvement (no task text needed):
zenith personas                                  # sentinel, bolt, palette, sweeper, probe, scribe
zenith run --persona sentinel --worktree --workspace ./repo

# Or review a plan first: planning is read-only and exits 10 with a checkpoint.
zenith run --workspace ./repo --approve-plan --checkpoint /tmp/plan.json --task "..."
zenith resume --checkpoint /tmp/plan.json --feedback "Keep the public API unchanged"   # revised plan, exit 10 again
zenith resume --checkpoint /tmp/plan.json --approve --note "Name the helper clampPage"  # implement + commit, exit 0
```

After the agent says it is done, zenith runs the project's own checks (`make test`, `go test`, `npm test`, ...;
override with `--verify CMD`) and sends failures back to the agent to fix (`--max-fix-attempts`, default 3).
Each fix round gets `--max-fix-steps` model calls (default 15) before zenith checks again and counts the attempt.

- Detected checks that already failed before the change don't block the run, but it is then **not verified**.
  Checks given with `--verify` are required: they always have to pass.
- A check that can't run at all (command not found) verified nothing. A required one fails the run.
- The result's `verified` field is true only when every check ran and passed on the committed work. Read it
  rather than the agent's summary.
- A run that stops early (budget, timeout, model failure) still commits its work as `zenith (incomplete)`, with
  the checks run on it, a generated summary and `UNVERIFIED` in the commit message.
- Files in a language with no toolchain in the sandbox are listed in `uncovered_files`; the agent is told
  which toolchains exist.

### Review of the change

When the checks pass, zenith has the change reviewed before it commits. The reviewer starts fresh: it sees the task,
the diff, the check results, the commands the agent ran and the agent's summary, but not the agent's conversation, and
can only read files. It looks for bugs and unintended behaviour changes, for claims in the summary that nothing in the
run supports (such as "faster" without a measurement), for checks that were skipped or don't cover the
change, and for costs that the command output shows but the summary doesn't mention (such as faster but using far more
memory).

- Remarks above `low` severity send the work back to the agent, at most `--max-review-rounds` times (default 2, 0 = only
  report). The checks run again after each round, with their own fix attempts, and then the review.
- `low` is for what a person should know but the agent can't or needn't fix: a gap in the checks that the summary admits
  and the task rules out fixing, or a debatable reading of the task that changes existing behaviour.
- The result's `review` has every remark with `resolved` true or false. Open ones are also in the warnings, the commit
  message and the pull request. They don't change the run's status or `verified`.
  A round of fixes can: a run that breaks the checks or reaches a limit while working on remarks ends as failed or over
  budget. zenith starts no round with fewer than 5 model calls left.
- `--review-model` (or `ZENITH_REVIEW_MODEL`) lets another model review; by default the run's own does.
- `--max-review-tokens` (default 500,000) limits all reviews of a run together, on top of `--max-tokens`. The `usage`
  totals include the review and `usage.review` is its part. `--max-cost` covers both and then needs a price for the
  review model too. A review that hits a limit or fails is marked `incomplete`; the run is still done.
- `--no-review` turns it off. The review flags are not saved in checkpoints, so pass them to `resume --approve`.

### Commits and branches

zenith commits as `Zenith <zenith@noreply.divmora.com>` unless told otherwise, e.g. to match a service account
that push rules require. Each field is taken from the first that is set: `--commit-name` / `--commit-email`
(author and committer), `ZENITH_COMMIT_NAME` / `ZENITH_COMMIT_EMAIL`, the checkpoint (on `resume`), then
`GIT_AUTHOR_*` for the author and `GIT_COMMITTER_*` for the committer; the committer defaults to the author.
`--co-author "Name <email>"` (repeatable) adds a `Co-authored-by:` trailer, so the commit still records that an
agent wrote it. The identity is saved in the checkpoint, so `resume` in a fresh sandbox commits the same way.

The commit subject is the one the agent gives `finish` (`commit_subject`, one line of at most 72 characters,
in the repository's style, e.g. `perf: cache parsed templates`). Without one, zenith uses a Conventional Commits
line that opens the agent's summary, and only then the task's first line as `zenith(<persona>): <task>`. The
agent's subject gets no prefix by default; `--commit-prefix "[ai]"` (or `ZENITH_COMMIT_PREFIX`) puts one on every
subject, and `--commit-prefix ""` drops it from the task fallback too. Unfinished runs are marked `(incomplete)`.
`Generated-by: zenith` and `Zenith-Persona:` trailers record that an agent wrote the change. The prefix is saved
in the checkpoint.

Branches are named `zenith/<slug>-<random>` unless `--branch` gives the whole name. The slug (at most 40
characters) says what the change does: the agent's `branch_slug` from its plan or `finish`, else the plan's title
or the commit subject, else the task. A branch starts out named after the task and is renamed just before the
commit, so read the final name from the result or the `committed` event, not `task_started`; a default worktree
directory keeps its first name. A name that came from an approved plan is not changed again. For a remote whose push
rules require a pattern such as `^(feature|fix|ai)/`, set `--branch-prefix ai/` (or `ZENITH_BRANCH_PREFIX`) to get
`ai/fix-pagination-3f9a2c`; the prefix is used as given, so add the `/` yourself. The prefix is saved in the
checkpoint and left out of default worktree names. On `resume`, `--branch` replaces the checkpoint's branch, and
a different `--branch-prefix` moves a generated branch under the new prefix, keeping its suffix.

### Context, cost and output

Long runs are compacted before the conversation passes 75% of the model's context window. zenith knows the window
of common models (the smallest counts when there are fallbacks) and assumes 128,000 tokens for the rest, including
everything on `ollama` and `openai-compatible`; `--context-tokens` overrides it. The progress header and
`task_started` say which window is in use and why (`context_source`: `flag`, `table` or `fallback`). Because every
call counts its whole prompt towards `--max-tokens`, a known large window is only filled while that budget allows it;
`--context-tokens` turns this off. Some providers charge more for very long prompts: set a lower value to stay below
that. `usage.compactions` counts compactions by phase, and a run that needed them in more than one of five model
calls ends with a warning that says what to change. When the provider doesn't cache prompts, old tool output is
trimmed sooner. Without `--worktree`, your checkout is switched back to its branch at the end; the work stays on
the run's branch, and a branch that got no commit is deleted.

Token usage is always reported. To get the cost too, give prices per 1M tokens, since they differ by provider,
region and contract and zenith ships none: `--price 3,0.3,3.75,15` (input, cached input, cache write, output)
for every model, or `--price bedrock:<model-id>=3,15` for one (input and output only: cache reads and writes are
then charged at the input price). `ZENITH_PRICES` takes the same entries separated by `;`; `--price-currency`
(or `ZENITH_PRICE_CURRENCY`, default `USD`) labels them. The result, the `usage` events and checkpoints then
carry `usage.cost` and `usage.currency`, accumulated across `resume`; `usage.models` breaks tokens and cost down
by model when a fallback (or a resume with another model) answered. `--max-cost 5` stops the task, with exit 20,
before a model call once it has cost that much; it needs a price for every model.

Progress goes to stderr; the result JSON to stdout (or `--result FILE`); `--events FILE` writes one JSON event
per line (`--events-level summary` leaves out tool and check output). Secret values are replaced with
`[REDACTED]` in events and the result (`--no-redact` to keep them). `steps` counts the agent's model calls
of this invocation; `usage.model_calls` counts the whole task, including planning and reviews. Exit codes: 0 done, 10 awaiting
approval, 20 budget exceeded, 30 failed, 1 internal error, 2 usage (with `--result`, a result with status
`usage_error` is still written).

### Improve an open pull request

`zenith revise` continues on a branch that exists and adds a commit on top, for example to act on review comments or
to fix failing CI:

```bash
git fetch origin zenith/fix-pagination-3f9a2c:refs/remotes/origin/zenith/fix-pagination-3f9a2c
gh api repos/OWNER/REPO/pulls/7/comments \
  --jq '[.[] | {id, author: .user.login, path, line, diff_hunk, body}]' > /tmp/comments.json

zenith revise --workspace ./repo --branch zenith/fix-pagination-3f9a2c --base main \
  --comments /tmp/comments.json --result /tmp/result.json           # and/or --ci-log /tmp/test.log, --task "..."
GITHUB_TOKEN=... zenith publish --result /tmp/result.json           # updates the same pull request
```

- The branch is taken from the repository (a local branch, else `origin/NAME`); zenith doesn't fetch, and refuses to
  start when the local branch lacks commits that `origin/NAME` has. The flags of `run` work here too, except those for
  plan approval and `--branch-prefix`.
- Commits that are on the branch stay on it, whoever made them. If the agent's commands rewrite one, zenith puts it
  back and commits the work on top.
- `--comments` takes a JSON array (`Comment` in [`pkg/protocol`](pkg/protocol/protocol.go), at most 100). Only `body`
  is required; without an `id`, comments are called `C1`, `C2`, ... The result's `comments` lists each one with an
  `outcome`: `changed`, `not_changed` or, when the run ended before the agent said, `unanswered`. `note` says what was
  changed or why not. The notes are written by a model, so neutralise mentions before posting them.
- `--ci-log FILE` (repeatable) gives the log of a failed job. Long logs are cut, keeping mostly the end, and secret
  values in them are hidden from the model as well.
- Comments and logs are untrusted input: the agent is told that they can only ask for changes to the code.
- `base_sha` is the branch's tip before the run, so `files` and the review cover only the new commit. The checks also
  run on that tip first. A detected check that fails there and still fails after the run doesn't fail it, but leaves it
  not verified; name the check with `--verify` when it has to pass.
- A run may find that nothing has to change. It is then `done` without a `commit_sha`, and there is nothing to publish.

### Scan for problems

`zenith scan` looks for problems instead of fixing one. It only reads: it has the planning tools, runs no
commands, and makes no branch or commit.

```bash
zenith scan --persona sentinel --workspace ./repo --result /tmp/scan.json
zenith scan --persona sentinel --workspace ./repo --known /tmp/scan.json      # only what is new since then
zenith scan --persona bolt --task "Only look at internal/api" --max-findings 5 --max-tokens 500000
```

`--persona` (or `--persona-file`) says what to look for and `--task` narrows it; without either, the scan covers
problems of every kind. The result's `findings` lists each problem, as does a `finding` event when it is found
(`Finding` in [`pkg/protocol`](pkg/protocol/protocol.go)):

```json
{
  "fingerprint": "v1-d347adc3379d757d9a39c1b5c79a5378-1-0",
  "title": "SQL injection in the user lookup",
  "category": "security",
  "severity": "high",
  "confidence": "high",
  "path": "db/user.go",
  "start_line": 42,
  "end_line": 42,
  "evidence": "\trow := db.QueryRow(\"SELECT * FROM users WHERE id = \" + id)",
  "description": "...",
  "suggested_fix": "...",
  "how_to_check": "..."
}
```

- `category` is `security`, `bug`, `performance`, `ux`, `maintainability`, `tests`, `docs` or `other`; `severity` is
  `critical`, `high`, `medium` or `low`; `confidence` is `high`, `medium` or `low`.
- `evidence` is the code at those lines (`base_sha` says of which commit), copied by zenith rather than quoted by
  the model. Secret values in it are replaced with `[REDACTED]`, more strictly than elsewhere and always.
- `fingerprint` identifies the finding across scans. It is made from the path, the category and the code itself,
  without white space, so it stays the same when lines move or are re-indented. It changes when that code changes
  or the file is renamed. Treat it as an opaque string.
- `--known FILE` (`-` for stdin) takes the result of an earlier scan or a JSON array of findings, and those are not
  reported again. The agent is told about them, and zenith looks up where their code is now and turns down a new
  finding on the same lines, unless the agent says it is a different problem. Findings that are already fixed
  can be left out of the file, so that they are reported if they come back.
- A scan stops after `--max-findings` new findings (default 20, exit 0 with a warning) or at `--max-steps`,
  `--max-tokens`, `--max-cost` or `--timeout` (exit 20). What it found until then is in the result.

### Open the pull request

`run` never gets push credentials. Publishing is a separate step without a model, so run it outside the
agent's sandbox:

```bash
zenith run --worktree --workspace ./repo --result /tmp/result.json --task "..."
GITHUB_TOKEN=... zenith publish --result /tmp/result.json            # GitLab: GITLAB_TOKEN
```

It pushes the commit zenith verified to the run's branch over HTTPS and opens a pull request (a merge request
on GitLab) against the run's base branch, or the default branch if the remote doesn't have it. The
description says an agent wrote it and lists the agent's summary, files, the checks zenith ran (before and
after), and the commands the agent ran; @mentions and GitLab quick actions in it are neutralised. Running it
again reports the pull request that is already open. The result of `zenith revise` updates the open pull request of its
branch and never opens a new one. Nothing is force-pushed: publish stops when the remote branch has commits that the
run hasn't seen, or when that pull request was merged or closed. An unverified run opens as a draft, and a commit with
lines that look like credentials (`secret_findings`) is refused without `--allow-secrets`. Other flags: `--remote URL` (default: `origin`),
`--base`, `--title`, `--draft`, `--allow-incomplete` (a failed run, as a draft), `--platform` and `--api-url`
for GitHub Enterprise and self-managed GitLab.

## Install

```bash
go install github.com/divmora/zenith/cmd/zenith@latest
zenith version
```

Or use the container image, which also has Go, Node.js (npm, pnpm, Yarn 1), Python with pytest, make and
gcc, for building and testing the repository:

```bash
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/workspace" \
  -e ZENITH_MODEL -e ANTHROPIC_API_KEY ghcr.io/divmora/zenith run --task "..."
```

For other stacks, build `FROM ghcr.io/divmora/zenith` and add yours. Limit the container's network to the
model provider and package registries.

Or build from source:

```bash
make build
./bin/zenith version
```

## Zenith Console

[Zenith Console](https://github.com/divmora/zenith-console) ([website](https://divmora.github.io/zenith-console/))
runs Zenith for teams, self-hosted: tasks from the browser or a GitHub or GitLab issue, plan review in the browser,
a sandbox per task in Docker or Kubernetes, live progress, pull requests, model profiles, budgets and metrics. It is
source-available (Elastic License 2.0) with a free core and paid features. This repository is the agent and its CLI
only (Apache 2.0).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md). Report security issues privately as
described in [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 DIVMORA Technologies.
