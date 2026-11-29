# agent-kb

**One knowledge base shared by Claude Code, Codex, Hermes, Cursor and
Antigravity, across all your projects.**

Every coding agent now has private memory (`~/.claude/projects/*/memory`,
`~/.codex/memories`, Antigravity Knowledge Items), and none of it is shared
between tools, machines or repos. `agent-kb` gives them one git-backed
knowledge base they all read and write through a small CLI, `kb`:

- **Grouped by project.** One hub (`~/.kb`) holds `projects/<id>/` for each
  project plus `global/` for knowledge that spans projects. `kb` works out the
  project from the current repo's git remote, so agents see the current project
  plus relevant global entries by default and can search `--all`.
- **Evolving, not append-only.** When an agent finds an entry stale or wrong,
  it fixes it in place (`kb update`, a new revision with history in git),
  re-confirms it, or retires it.
- **Trust you can read.** Each entry records who wrote it, what evidence backs
  it, which code it depends on and when it goes stale. One agent with evidence
  is enough (`verified`); a second model family (`cross-checked`) or a human
  (`reviewed`) is a stronger signal, not a gate.
- **Staleness from git.** If the files an entry depends on change after it was
  last confirmed, it's flagged `stale` automatically, even when you search
  from another project. When the code can't be compared on this machine, the
  entry says `unknown-freshness` instead of passing as fresh.
- **Rules reach every agent.** Conventions are always-on rules: Claude Code
  gets them at session start, Codex and Antigravity in their user-level
  instructions, MCP clients in the server instructions, and any agent with
  `kb rules`. Each session gets only the rules of its own project plus the
  global ones that apply to it. Rules you wrote for one agent (`~/.claude/CLAUDE.md`,
  `.cursor/rules/`, ...) are shared with `kb rules import`.
- **Agents' memories are shared.** What each agent saved in its private
  memory (Claude Code auto memory, Codex memories, Hermes `MEMORY.md`,
  Antigravity knowledge items) is imported into the shared base,
  `kb extract --scan memories`, automatically for Claude Code.
- **Docs stay the source of truth.** `kb search` also returns matching
  sections of the repo's own docs (`doc docs/design.md:42 (§ Retry policy)`),
  read live from the checkout. `kb add` refuses entries that just restate a
  doc section, so the knowledge base holds only what the docs don't: gotchas,
  cross-repo facts, environment quirks, undocumented decisions.
- **Thin.** A ~20-line pointer in each agent's user-level instructions; the
  rest is pulled on demand with `kb search` (≈20 tokens per hit). No daemon,
  no database, no network listener. One static Go binary.
- **Optional cross-review.** `kb review submit` turns a commit range into a
  review packet another agent can check.

Design reasoning: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Install

```bash
git clone https://github.com/xuehaipeng/agent-kb && cd agent-kb && make install   # installs kb into $(go env GOPATH)/bin
```

Requires Go 1.22+ and git. For the Hermes host: `GOOS=linux GOARCH=amd64 go build -o kb ./cmd/kb`.

## Quick start (multi-project hub)

```bash
kb hub init --remote git@github.com:<you>/kb-hub.git   # private repo for sharing; optional
kb install claude codex                                # user-wide: every repo, no files added to repos
```

That's all. `kb hub init` creates `~/.kb` (override with `KB_HOME`) as a git
repo, and `kb install` adds:

| Agent | What gets written |
|---|---|
| Claude Code | `~/.claude/CLAUDE.md` imports `~/.kb/POINTER.md`; `~/.claude/skills/kb/`; hooks in `~/.claude/settings.json` |
| Codex | pointer block in `~/.codex/AGENTS.md`; `~/.codex/skills/kb/` |
| Antigravity | pointer block in `~/.gemini/GEMINI.md` (`kb install antigravity`) |
| Cursor | paste `kb pointer` into Settings › Rules (no file to write) |

Tell Codex who it is (Claude Code is detected automatically):

```toml
# ~/.codex/config.toml
[shell_environment_policy]
set = { KB_ACTOR = "codex" }
```

Then work as usual in any repo, e.g. `~/GolandProjects/aiproxy`:

```bash
kb project                       # project: aiproxy (github.com/atlascloudteam/aiproxy)
kb search "retry idempotency"    # aiproxy + global
kb search "volcano scheduler" --all
kb project list                  # every project, entry counts, local checkouts
```

```
~/.kb/
  kb.yaml                  types, TTLs, model families, autocommit
  global/                  facts/ learnings/ decisions/ conventions/  (shared by every project)
  projects/
    aiproxy/   project.yaml (repos: [github.com/atlascloudteam/aiproxy])  facts/ learnings/ ...
    kubedl/    ...
    skyfable/  project.yaml (repos: [.../skyfable-backend, .../skyfable-web])
  index.md, log.md         generated / append-only
  .kb/                     machine-local (checkout registry and preferences, lock): gitignored
```

- A project spanning several repos, or a fork: `kb project link <id>` inside
  the repo.
- Every write is committed to the hub automatically. `kb sync` pulls and
  pushes, and the Claude Code hooks do it in the background at session
  start/end.
- A repo with its own `knowledge/kb.yaml` (repo mode: `kb init`) uses that
  bundle instead, for teams that want knowledge versioned with the code.
  `kb hub import <repo>/knowledge` moves it into the hub.

## How agents use it

```bash
# before working on unfamiliar code
kb search "stream timeout" --file internal/gateway/stream.go
#  aiproxy/learnings/stream-timeout-must-forward-cancel [verified] Stream timeout must forward cancel - ... (anchored: internal/gateway/stream.go)
kb show stream-timeout

#  doc docs/gateway.md:88 (§ Cancellation) - Client cancel is forwarded to the upstream stream.

# record something durable that the docs don't say, with how you know it
kb add learning "Vitest deadlocks on Node 24 without --no-isolate" \
  -d "Worker pool deadlocks on Node 24.1 unless isolation is disabled." \
  -r "vitest.config.ts" -e "reproduced: pnpm test hangs; --no-isolate fixes it" \
  -b "Repro: pnpm test hangs at RUN. Fix: --no-isolate or pin Node 22."
kb add convention "Wrap errors with %w" -d "All Go services." --global
kb add fact "aiproxy calls kubedl's job API with X-Tenant" -d "..." --global --for aiproxy,kubedl

# keep it current
kb update stream-timeout -b "Cancel is forwarded by forwardCancel() since v2.3." -m "refactor moved it" -e "stream.go:40"
kb verify stream-timeout --confirm -e "still true at HEAD: go test ./internal/gateway passes"
kb deprecate stream-timeout -m "gateway replaced by envoy"
```

### Rules and agents' memories

```bash
kb rules                                        # rules for this project + global; proposed ones awaiting confirmation
kb rules -p kubedl                              # a named project's rules (+ the global ones that apply to it)
kb rules --all                                  # every project's rules, for inspection
kb rules --all-rules                            # include rules a delivery cap left out, and conditional ones
kb rules -f src/api/users.ts                    # rules that apply only to this file
kb add rule "Migrations are forward-only" -d "no down migrations" -e "user said so" --when "db/migrations/**"
kb add rule "Use pnpm, never npm" -d "lockfile is pnpm-lock.yaml" -e "user said so"
kb add rule "Write commit messages in English" -d "team convention" -e "user said so" --global
kb rules core global/conventions/write-commit-messages-in-english   # a core rule: left out last when rules don't all fit
kb rules core                                   # list the core rules and how many reach a session and a subagent here
kb rules import                                 # ~/.claude/CLAUDE.md, ~/.codex/AGENTS.md, ~/.gemini/GEMINI.md (global)
                                                # + CLAUDE.md, GEMINI.md, .claude/rules, .cursor/rules, .agents/rules (this project)
kb extract --scan memories                      # Claude Code, Codex, Hermes and Antigravity memory files (changed ones only)
kb extract --scan claude-memory --dry-run       # what Claude Code's memory would add, update or flag; writes nothing
kb extract --scan memories -p aiproxy -p kubedl # ... only what belongs to these projects
```

Claude Code's memory is one typed file per memory, so it is imported without a
model and tracked: editing a memory updates the same entry, renaming keeps it,
and deleting it flags the entry for review instead of leaving it as if still
backed. `feedback` memories become project rules, `project` and `reference`
memories become facts, and `user` memories are never imported. If an entry was
edited by hand and its memory changes too, the scan reports a conflict instead
of overwriting; after merging, `--accept-conflicts <entry id>` settles that
conflict (or `--accept-conflicts <memory directory>`, everything in that
directory). Nothing that is not named is settled.

Imported entries record no commit and no import-time deadline: they were read,
not checked against the code. Their deadline counts from the source's own
date, so an old note is due for a look at once, and `kb show` says what the
date is based on.

A memory directory is imported only when its project is established: from
the project its transcripts ran in, from a repository's own settings, or from
a subagent memory under a checkout. A shared directory (a user-level
`autoMemoryDirectory`, user-level subagent memory, a directory several
projects wrote to) is listed and skipped until you say whose it is:

```bash
kb extract --sources                                  # directories found, whose they are, transcript retention
kb extract --map-root ~/shared-memory=aiproxy         # recorded on this machine only
```

Codex's memory is read one session at a time, from Codex's summary of each
session in `memories/rollout_summaries/` and `memories_v2/rollout_summaries/`
under `CODEX_HOME` (default `~/.codex`). A session goes to the project of the
directory it ran in, like `kb extract --scan codex` sessions, and everything it
gives stays in that project. One that ran
outside any project (a removed worktree, a plain directory) is listed and not
imported; it never becomes global knowledge. A session summarised in both
stores is read once, and a new copy of a session already imported is not sent
again. While summaries exist, v1's `MEMORY.md`, `raw_memories.md` and
`memory_summary.md` are not read: Codex derives them from the same sessions.
With `-p`, sessions are picked by the project they ran in.

Every memory file is hashed and sent whole. One larger than an import takes
(200 KiB) is never cut: it is reported as too large on every scan, with whether
it changed, and nothing of it is sent.

An agent can also seed what it remembers about particular projects itself, in
one call. Each item goes through the usual duplicate, doc-overlap and
project-name checks, and is reported individually:

```bash
kb add --from - -e "from my claude-code memory" <<'JSON'
[{"type":"learning","project":"aiproxy","title":"Upstream 429 storms need jittered backoff",
  "description":"Retries without jitter amplify throttling.","resources":["pkg/retry/**"]},
 {"type":"rule","project":"kubedl","title":"Create the volcano queue before submitting jobs","description":"Jobs pend forever otherwise."},
 {"type":"rule","global":true,"title":"Keep PR descriptions short","description":"User preference."}]
JSON
```

Writing to a project that has no entries yet needs `--new-project`, so a typo
like `-p kubdl` is refused with "did you mean kubedl?" instead of creating a
stray project.

| Agent | How rules arrive |
|---|---|
| Claude Code | global rules in `~/.claude/rules/kb.md`, which Claude Code loads itself (also after compaction); the `SessionStart` hook prints the session's project rules; `SubagentStart` gives every subagent the rules that apply (within the same cap and budget) |
| Codex, Antigravity | global rules inside the managed block of `~/.codex/AGENTS.md` / `~/.gemini/GEMINI.md` (refreshed on every rule change); project rules via `kb rules`, as the pointer says |
| MCP clients (Cursor, Hermes) | the server's `instructions` |
| Hermes | the skill runs `kb rules -p <project>` |

`kb rules --delivery` shows how rules reach Claude Code on this machine and
which recent sessions or subagents still hold an older rule set. Installation
choices are remembered per machine: `kb install claude --capture manual`
installs rule delivery without any capture hooks, and a later bare
`kb install claude` keeps that; `--native-rules off` makes the hook deliver
every rule itself; `--rule-refresh on` re-delivers rules that change during
a session, at the cost of running kb before every tool call.

`--file-context post` (off by default) hands Claude the headers of entries
anchored to a file after it reads or edits that file, once per agent; `pre`
also does so before an edit. Measure it first on your own cases with
`kb bench file-context --cases cases.json`: it reports precision, recall,
context cost and lookup time, and injects nothing.

`--summary-capture on` (off by default, Claude Code 2.1.323 or later) captures
from the summary Claude Code writes when it compacts, instead of from the
part of the transcript before it. If a summary does not arrive or cannot be
extracted, the transcript is read at session end as before. `--summary-steering
on` additionally asks Claude Code to keep a list of durable learnings in its
summaries, which changes them.

Rules are instructions, so their scope is narrower than search. All of these
surfaces select rules the same way:

| Where | Rules delivered |
|---|---|
| Inside a project's repo (hook, MCP, `kb rules`) | that project's rules + global rules that apply to it |
| Outside any project (hook, MCP, `kb rules`) | only global rules with no `--for` restriction |
| User-level blocks (`~/.codex/AGENTS.md`, `~/.gemini/GEMINI.md`) | only global rules with no `--for` restriction |
| `kb rules -p <project>` | that project's rules + global rules that apply to it |
| `kb rules --all` | every project's rules, for inspection |

Search, status and review lists keep their wider default (every project when
run outside one). `kb status` reports both: entry counts for its `scope`, and
`rules that apply` for the narrower `rules_scope`.

Pushed output has a size budget. Claude Code replaces a hook's output with a
short preview once it passes 10,000 characters, so the session-start payload
(rules, ids, headings and the health brief together) is fitted to 9,000, and
the MCP `instructions` to the same figure. When it doesn't fit, health lines
give way first, then global rules, then project rules, then core rules; a
notice says how many were left out, `kb rules --all-rules` lists them, and
`kb status` shows what session start delivered (`rules_delivery` in
`--json`). The same order applies to the 40-rule cap, which counts only the
rules a payload carries: those Claude Code loads from its managed rules file
take no slot.

**Core rules.** A project with many rules of its own would otherwise crowd
out your user-wide preferences, above all for subagents such as Explore,
which load no instruction file and get rules only from the hook. Mark the few
global rules that must reach every session as core (`kb add rule ...
--global --core`, or `kb rules core <id>...`; `--remove` clears it). Nothing
marks a rule core on its own, imports included, and marking is not an edit:
the rule keeps its revision and its verification. If the core alone does not
fit, the payload and `kb status` say so instead of claiming every rule
arrived: shorten those rules or mark fewer.

A rule can be conditional: it applies only when matching files are worked on
(`--when <glob>`, or imported from a path-scoped rule file). Conditional rules
are never delivered as always-on rules. They show up for a matching file in
`kb rules -f <path>` and `kb search -f <path>`. `kb rules import` reads rule
files the way their own agent loads them, so a path-scoped Claude rule or a
subdirectory's `CLAUDE.md` stays conditional, and anything whose condition kb
cannot reproduce exactly is listed as not imported rather than widened.

Only evidence-backed rules are delivered (`-e "user said so"`, an imported
rule file, a memory the agent saved). A rule an agent inferred on its own waits
as *proposed* until confirmed, so one agent's guess never steers all of them.
`AGENTS.md` itself is not imported because Codex, Cursor and Antigravity read
it natively.

### Trust states

| State | Meaning |
|---|---|
| `verified` | its author (or any agent of that model family) checked it and gave evidence |
| `cross-checked` | confirmed with evidence by a *different* model family |
| `reviewed` | confirmed by a human (`--as human:<you>`) |
| `unverified` | recorded without evidence: a lead to check |
| `disputed` | the latest check on this revision says it's wrong |
| `deprecated` | retracted, or superseded by a newer decision |
| `+stale` | past `stale_after`, or its `resources` changed in git since it was last confirmed |

### Code freshness

Trust says who confirmed a claim. Code freshness says whether the code it
depends on still matches what was checked. It is shown next to the trust
state (`[verified,code-unchanged]`) and is computed live on each machine,
never stored.

| Badge | Meaning | Search weight |
|---|---|---:|
| `code-unchanged` | compared: no file in `resources` changed since the recorded commit | 1.00 |
| `code-changed` (+`stale`) | compared: a file in `resources` changed | 0.80 |
| `unknown-freshness` | could not be compared on this machine; not a pass, not stale | 0.90 |
| `code-not-applicable` | no `resources`, or a global entry | 1.00 |

An entry past `stale_after` is `stale` (0.80, applied once) whatever its code
freshness. The weights are starting values, not tuned ones.

`kb show <id>` and `--json` give the reason and the baseline: which repository
and checkout the code was compared with, at which commit, and why that
checkout was chosen. kb picks the baseline per repository in this order:

1. `--checkout <work tree>` and/or `--ref <ref>` on `kb search`, `kb show` or
   `kb status` (the answer then doesn't depend on where you run kb);
2. the checkout you are in, when it is that repository;
3. the checkout you chose with `kb project checkout set`;
4. the primary worktree, when the repository has one clone on this machine.

Otherwise the entry is `unknown-freshness` with the reason. kb never falls
back to whichever checkout was registered last.

```bash
kb project checkout list [project]                       # repositories, checkouts and the baseline each resolves to
kb project checkout set  [project] --repo <id> --path <checkout>
kb project checkout clear [project] --repo <id>
```

The choice is stored in the gitignored `.kb/checkouts.json` and stays on this
machine. In `--json`, the `stale` and `stale_reason` fields keep their old
meaning; `unknown-freshness` alone does not set `stale`, so read
`code_freshness` rather than inferring freshness from a missing `stale`.

In a project with several repositories, an entry doesn't record which one it
belongs to yet. kb infers it from the entry's recorded commit when exactly
one repository contains it and every repository of the project is checked
out here. A fork that shares history, or a repository that is not on this
machine and so can't be ruled out, is settled by the checkout you are in or
by `--checkout`; anything else is `unknown-freshness`.

States are **derived** from the append-only `verified` list on every read and
never stored. Every check records the content revision it looked at, so after
`kb update` the new content starts fresh and the old checks stay as history.
Families come from the actor string: `cursor/claude-sonnet-4.5` is
`anthropic`, `codex/gpt-5.2` is `openai` (see `families` in `kb.yaml`).

### Entry format

```markdown
---
type: Learning
title: Stream timeout must forward ctx cancel upstream
description: SGLang worker stream keeps running unless the client ctx cancel is forwarded.
tags: [gateway, grpc]
status: stable
resources: [internal/gateway/**]
revision: 2
generated: {by: claude-code, at: "2026-11-08T05:34:10Z", commit: 0e17780f6e0a}
updated: {by: codex/gpt-5.2, at: "2026-11-20T09:12:00Z", rev: 2, commit: 9c1d2e3f4a5b, evidence: refactor moved it}
verified:
  - by: claude-code
    at: "2026-11-08T05:34:10Z"
    result: confirmed
    rev: 1
    evidence: reproduced leaked GPU slots
  - by: codex/gpt-5.2
    at: "2026-11-20T09:12:00Z"
    result: confirmed
    rev: 2
    commit: 9c1d2e3f4a5b
    evidence: stream.go:40
stale_after: "2027-01-19T09:12:00Z"
---
Cancel is forwarded by forwardCancel() since v2.3.
```

These are [Open Knowledge Format v0.2](https://github.com/GoogleCloudPlatform/open-knowledge-format)
files with a few extension keys (`resources`, `revision`, `updated`,
`projects`, `verified[].rev/result/commit/evidence`). Agents never edit them by
hand. Decisions change by superseding (`kb add decision ... --supersedes <id>`)
so the history of a decision stays readable; everything else evolves with
`kb update`.

## Capture without relying on the agent to remember

| Agent | Read path | Write path |
|---|---|---|
| Claude Code | user-level `CLAUDE.md` imports the pointer; `kb` skill; rules at `SessionStart` | `PreCompact`/`SessionEnd` hooks run `kb extract` in the background, then `kb sync`; `SessionEnd` also imports Claude's own memory files; `SessionStart` prints the session's rules and at most three lines of reviews, disputes, proposed rules and stale or unknown-freshness counts (outside a project: global scope only), and pulls the hub |
| Codex | `~/.codex/AGENTS.md` pointer + global rules; `kb` skill | `kb add` per the pointer; nightly `kb extract --scan codex` (sessions, routed to their projects) and `kb extract --scan memories` |
| Hermes (remote) | `kb` skill + `kb hub clone` | `kb add -p <project>`; `kb extract --scan hermes-memory`; `kb sync` on cron |
| Cursor, Antigravity, GrokBot | pointer | `kb add` optional |

`kb extract` condenses the new part of a transcript and pipes it to a cheap
model (`extract.commands` in `kb.yaml`, default `claude -p --model haiku`),
which returns at most five entries. They land as `unverified` with the session
as their cited source. Offsets make repeated runs incremental, and a recursion
guard stops the extractor's own session from re-triggering the hook.

### Is capture working here? `kb doctor`

```bash
kb doctor          # short report; every problem names the command that fixes it
kb doctor --json   # the same, versioned ("version": 1)
```

`kb doctor` answers from local state alone whether capture and sharing work on
this machine:

- **Store:** the hub or repo bundle in use, and the current repository's
  project (or none).
- **Sync:** `local_only` (no git remote, so nothing leaves this machine),
  `git_no_upstream`, `git_synced`, or `snapshot` (not in git, so nothing
  updates it). For `git_synced`, commits ahead and behind are counted from
  local refs as of the last fetch. No remote is never reported as
  synchronized.
- **Agents** (Claude Code, Codex, Antigravity, Hermes): the report covers four
  things.
  - The kb hooks a Claude Code session started here actually runs: from every
    settings file it reads, after Claude Code's precedence (`disableAllHooks`,
    managed `allowManagedHooksOnly`), not from what the install recorded.
  - The capture mode they amount to: `full`, `partial` or `manual`.
  - Hooks the install recorded that are gone.
  - Whether the skill, pointer, AGENTS.md block or managed rules file still
    match what this kb writes.
- **Sources** (Claude Code transcripts and memory, Codex sessions and memory,
  Hermes and Antigravity memory): for each one, the report gives:
  - where it was found (every root, for a source with several), and the
    adapter that reads it;
  - for Claude Code transcripts, whether a hook is confirmed to read each one
    for this knowledge base (from the settings of the directory its session
    started in, and only when kb there uses this store; a subagent's own
    transcript is read by a scan only), `mixed` when some are and others not;
  - for Claude Code memory, what a scan would decide for each file, from the
    scan itself run as a plan (nothing written, no model called);
  - when content was last taken from it;
  - files never read, files it cannot read, and imported notes that were
    deleted while their entries still stand;
  - memory directories whose project is not established;
  - a status: `up_to_date`, `empty`, `absent`, `pending`, `never_scanned`,
    `disabled` (capture is manual here), `unsupported` (files no adapter reads,
    or too large for one import), `unresolved`, `blocked` (imported into
    another project before, so scans skip it until that is settled),
    `conflict` (a change kb will not apply over an entry until it is merged)
    or
    `failed` (the last background job of its kind recorded a failure).

It is read-only: it does not register the checkout, takes no lock, does not
fetch and calls no model. Its exit code is 0 whatever it finds: read
`problems` in the JSON.

### Hermes host

```bash
kb hub clone git@github.com:<you>/kb-hub.git      # into ~/.kb
kb install hermes                                  # writes ~/.hermes/skills/kb/SKILL.md
export KB_ACTOR=hermes/<model>                     # family follows the model, e.g. hermes/claude-sonnet-4.5
crontab -e   # */15 * * * * KB_ACTOR=hermes kb sync >> ~/.kb/.kb/sync.log 2>&1
```

From Hermes: `kb search "..." --all`, `kb status --all`, `kb review list --all`,
`kb add learning "..." -d "..." -p kubedl`.

## MCP (optional)

The CLI is the primary interface because it costs no context until it's used.
For clients that prefer tools:

```bash
claude mcp add kb -- kb mcp --as claude-code
```

```toml
# ~/.codex/config.toml
[mcp_servers.kb]
command = "kb"
args = ["mcp", "--as", "codex"]
```

Six tools over stdio only: `kb_search`, `kb_show`, `kb_add`, `kb_update`,
`kb_verify`, `kb_review`.

## Cross-review (optional)

```bash
kb review submit "Refactor stream timeout propagation" -a "client cancel aborts upstream" --base main
KB_ACTOR=codex kb review list --for-me
KB_ACTOR=codex kb review show <id>          # packet, diffstat, knowledge anchored to the touched files
KB_ACTOR=codex kb review verdict <id> --changes -f "no test asserts upstream abort"
kb review revise <id> -m "added abort assertion"      # after committing the fix
```

Reviews by the author's own model family are allowed and labelled as such.

## Maintenance

```bash
kb status [--all]  # scope, counts, disputes, stale and unknown-freshness entries, open reviews, unsynced changes
kb status --access # what was never or least recently retrieved on this machine (a hint, not a verdict)
kb doctor          # is capture and sharing working here: hooks, capture mode, sources, sync (read-only)
kb lint            # schema, timestamps, links, footnotes, secrets, retired terms, index drift
kb lint --staged   # + immutability of decisions (used by the pre-commit hook)
kb maintain        # index + pointer refresh + lint + status; safe for cron
```

## Development

```bash
make test      # go vet + go test ./...
make build     # ./bin/kb
```

Layout: `internal/okf` (frontmatter round-trip), `internal/kb` (store, hub and
projects, trust, search, reviews, lint, index), `internal/cli`,
`internal/mcp`, `internal/extract`, `internal/install` (pointer, skill, hooks
templates).

## Status

v0.2. The core (format, trust model, revisions, hub and projects, search,
reviews, lint, index, sync, MCP) is covered by tests, including a two-machine
hub sync. The integration points listed in
[ARCHITECTURE.md §6](docs/ARCHITECTURE.md#6-unverified-integration-details)
(Codex skills path and env vars, Hermes paths, Claude Code hook payload and
`@~/` imports) come from vendor docs and need checking against the versions
you run.
