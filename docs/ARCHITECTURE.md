# AgentKB architecture

This document reviews the input designs, records the architecture that was
built, and explains every deviation. Revision 2 (2026-11-08) folds in the
user's clarified priorities; the decisions it changed are marked. Revision 3
(2026-11-15) adds §2.11: rule scope per delivery surface, baseline checkout
selection and explicit unknown code freshness.

Inputs:

- **Doc A**: *Build a git-backed knowledge bundle agents push into*, plus its
  addendum (Claude Code and Codex primary, Hermes remote, thin retrieval).
- **Doc B**: *Technical Design & Implementation Plan: AgentKB* (single binary,
  `kb_search`/`kb_fetch`/`kb_propose`/`kb_verify`/`kb_review`, code-anchored
  staleness, review packets).
- **Doc C**: *Cross-Agent Knowledge and Review System* (the ChatGPT plan):
  evidence model, exact-artifact reviews, publication guarantees, evaluation.
- **User priorities (rev 2):**
  1. Knowledge sharing is the main goal; cross-checking is one function among others.
  2. A confident agent's knowledge should count without a second agent; keeping entries current matters more than gating them.
  3. Knowledge must be grouped by project/repo across many repositories (personal and organisation repos).

## 1. What all inputs agree on (kept as-is)

| Decision | Where it comes from |
|---|---|
| Canonical store is Markdown + YAML frontmatter in git | A, B, C |
| One small claim per file | A (Zettelkasten), B (atomic concepts) |
| Retrieval is index-first and on demand, not injected | A addendum, B, C §7 |
| Writes go through a tool, never raw edits | A, B, C §9 |
| `generated` and `verified` are separate events | A (OKF), C §3.3 |
| Reviews bind to exact commits; a new head invalidates old verdicts | B, C §8.3 |
| Changed dependencies trigger revalidation, not falsification | B (git staleness), C §9.2 |
| Hermes reaches the knowledge over git, not a shared home dir | A, C §10 |
| Deterministic lint and generated indexes | A, B |

## 2. Decisions and deviations

### 2.1 Schema: OKF vocabulary + code anchors

OKF v0.2 fields (`type`, `title`, `description`, `generated`, `verified`,
`status`, `stale_after`, `sources`) plus extension keys: `resources` (code
globs), `revision`/`updated` (rev 2), `projects` (global entries, rev 2),
`supersedes`, `review`, and per-event `result`, `rev`, `commit`, `evidence`.

Dropped from Doc B: a stored `id` (OKF IDs are paths) and a stored
`trust_state` (a second source of truth that drifts). OKF `status` is kept
for compatibility, written only by the tool, and checked by lint.

### 2.2 Trust model *(changed in rev 2)*

Rev 1 required a different model family before an entry counted
(`unverified` until cross-checked; same-family verification rejected). The
user rejected this as too strict: most simple-to-medium tasks are done by one
agent, and gating knowledge behind a second agent starves sharing. Rev 2:

| State | Rule (computed from events on the **current revision**) |
|---|---|
| `deprecated` | `status: deprecated`, or superseded |
| `disputed` | the latest event is a dispute |
| `reviewed` | a human confirmed it after the latest dispute |
| `cross-checked` | a family other than the content author's confirmed it |
| `verified` | the author's family confirmed it with evidence, including at write time (`kb add -e`) |
| `unverified` | no evidence yet: a lead |

`stale` stays an orthogonal flag (past `stale_after`, or `resources` changed
in git since the last confirmation). Nothing stores the state.

The latest event wins, so agents can settle a dispute themselves by
re-checking or by fixing the entry; `kb resolve` remains for explicit human
calls. Following Doc C ("repetition is not corroboration"; "different brands
are not statistical independence"), cross-family confirmation is shown as a
stronger signal and ranked higher, not counted as proof.

### 2.3 Evolving entries *(new in rev 2)*

`kb update` rewrites an entry's content as a new revision: `revision: N`,
`updated: {by, at, commit, evidence: <reason>}`. Each verification event
carries the revision it checked (Doc C's `record_revision`), so the new
content starts fresh, the old checks stay visible as history, and git keeps
every prior version (hub autocommit gives one commit per change). Any agent
may update or deprecate with a reason.

Rewrite drift (Doc A's ~25% corruption after 20 LLM edits) is bounded by
keeping entries small, requiring a reason per revision, keeping git history,
and showing which revision each check covered. Decisions remain immutable and
change by superseding, because the sequence of decisions is itself knowledge.
Learnings are mutable in rev 2 (they were immutable in rev 1).

### 2.4 Multi-project hub *(new in rev 2)*

Rev 1 put a `knowledge/` bundle inside each repo. For a user working across
many repos, including organisation repos shared with teammates, that:
1. needs the team's buy-in to commit agent files into shared repos;
2. leaves no home for knowledge that spans projects;
3. makes Hermes clone every code repo to read knowledge.

Rev 2 makes a hub the default:

- `~/.kb` (or `$KB_HOME`) is one git repo, ideally with a private remote. It
  holds `global/` and `projects/<id>/`, each with the usual typed directories.
- **Project detection:** the current repo's `origin` URL is normalised
  (`git@github.com:Org/Repo.git` becomes `github.com/org/repo`) and looked up
  in each `projects/<id>/project.yaml` `repos:` list. Otherwise the id is the
  repo name, or `owner-name` if another repo already claimed that name.
  `kb project link <id>` maps forks, renames and multi-repo projects (backend
  + frontend).
- **Scope:** default search, status and review lists cover the current
  project plus global entries whose `projects:` list is empty or includes it.
  Outside any repo (e.g. on Hermes) the default is every project. `-p` and
  `--all` widen it. This is the *discovery* scope. Rules use a narrower
  *applicable* scope (§2.11).
- **Staleness across projects:** a gitignored registry (`.kb/registry.json`)
  records local checkouts as `kb` runs in them, so an entry from another
  project is still checked against its own repo when that repo is on this
  machine. Which checkout is used, and what happens when none can be, is in
  §2.11.
- **Sharing:** every write autocommits to the hub. `kb sync` does pull,
  rebase, reindex and push. Claude Code hooks pull at session start and push
  after extraction at session end, both in the background.
- **Installs are user-wide:** `~/.claude/CLAUDE.md` imports
  `~/.kb/POINTER.md`; `~/.codex/AGENTS.md` carries the pointer; skills live in
  `~/.claude/skills` and `~/.codex/skills`. Nothing is written into code
  repos.
- **Repo mode stays:** a repo with `knowledge/kb.yaml` uses its own bundle
  (this repository does), and `kb hub import` moves such a bundle into the
  hub.

### 2.5 Index: in-process BM25, no SQLite cache

Docs A and B proposed a gitignored SQLite FTS5 index. At hundreds of entries
per project, parsing everything and ranking with BM25 in-process takes
milliseconds and can't disagree with disk. Search sits behind one function,
so a persistent or embedding index can be added later. Han, Kana and Hangul
text are tokenised as unigrams and bigrams.

### 2.6 Write path: no inbox

Entries land directly in their typed directory, verified or unverified
depending on evidence (rev 2). A Doc A-style `.inbox/` plus consolidator would
hide new knowledge from the agents who need it. Duplicates are caught at write
time (Jaccard ≥ 0.85 within the project), and related entries (0.4–0.85) are
pointed out so agents update them instead of adding variants.

### 2.7 CLI first, MCP second

Shell commands cost no context until used, and every MCP tool schema is paid
for in every session. `kb mcp` serves six tools over stdio for clients that
prefer tools. There is no HTTP listener, since that would be an
unauthenticated write path.

### 2.8 Capture

- **Claude Code:**
  - `SessionStart` prints at most a few lines (reviews waiting, disputes, stale entries) and pulls the hub.
  - `PreCompact`/`SessionEnd` run `kb extract` detached, then sync.
  - Per-transcript offsets, a per-project record of the turns the model has seen (§2.20) and a recursion guard make it safe.
- **Codex:** no hooks, so `kb extract --scan codex` reads `~/.codex/sessions` and routes each session to the project of its `cwd`.
- **Hermes:** the skill, `kb add -p <project>`, and `kb sync` on cron.

Per Doc C, hooks are not the only capture path: the pointer tells agents to
record durable findings at the moment they're established.

### 2.9 The repo's own docs are the source of truth *(new in rev 2)*

When a project already has detailed, current documentation (README, `docs/`,
ADRs, `AGENTS.md`), copying it into the knowledge base adds a second source of
truth that drifts as soon as the doc changes. It also costs tokens, since
agents can read the doc directly. The first dogfooding round showed the risk
is real: 7 of this repository's 8 entries restated `docs/ARCHITECTURE.md` or
`AGENTS.md`, because nothing told the agent the docs existed. Now:

- **Search reads the docs live.** `kb search` also returns matching sections
  of the docs tracked in the current project's checkout, as
  `doc path:line (§ heading) - first sentence`. Nothing is copied; sections
  are split by Markdown headings, and dependency, hidden and boilerplate files
  are skipped. Agents find documented knowledge through the same command.
- **`kb add` refuses restatements.** It measures how much of the new entry's
  claim (title + description) a single doc section already states, weighting
  rare terms higher. At coverage ≥ 0.65 it refuses and names the section
  (`--force` overrides); from 0.45 it warns. Calibrated on real data: new
  knowledge scored 0.17–0.27, partly documented claims 0.41–0.56, restated
  sections 0.65–1.0.
- **Extraction is stricter.** It drops claims at ≥ 0.45, and the prompt lists
  the doc headings the model must not restate.
- **`kb lint` warns** on existing entries that restate a doc section.
- **The pointer and skill say it.** Record only what the docs don't say; if a
  doc is wrong, fix the doc.

So the knowledge base holds what docs typically don't: gotchas found while
working, cross-repo facts, environment quirks and undocumented decisions.
Coverage is lexical, so a heavy paraphrase can slip under the threshold; the
guidance covers that case.

### 2.10 Agents' memories, rules and conventions *(new in rev 2)*

Knowledge reaches the base in three ways:
1. **Recorded deliberately:** `kb add`.
2. **Extracted from transcripts:** `kb extract` on transcripts.
3. **Saved by an agent in its private memory, or written by the user for one
   agent:** Claude Code auto memory, Codex memories, Hermes
   `MEMORY.md`/`USER.md` and Antigravity knowledge items; or
   `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, `.cursor/rules/`. These sources
   are already distilled but stay invisible to the other agents.

Rev 2 shares all three.

- **Rules are pushed, not pulled.** A rule that has to be searched for is not
  followed, so always-on types (`convention`, alias `rule`; `always_on` in
  `kb.yaml`) are delivered:
  - Claude Code: the `SessionStart` hook prints the rules for the session's
    project plus global.
  - Codex and Antigravity: global rules live inside the managed block of
    `~/.codex/AGENTS.md` / `~/.gemini/GEMINI.md`, refreshed on every rule
    change through a change hook. Project rules come from `kb rules`.
  - MCP clients: the server's `instructions`.

  Output is capped at 40 rules, one line each, and push surfaces also fit
  their whole payload to a size budget (§2.12). Every surface selects rules
  through one function with the applicable-rule scope of §2.11.
- **Only evidence-backed rules are delivered.** A rule recorded with evidence
  (the user said so, an imported rule file, a saved memory) is applied. One an
  agent inferred on its own is listed as *proposed* in `kb rules`, `kb status`
  and the session brief until confirmed. This is the one place stricter than
  the general "one agent with evidence is enough" rule, because a bad rule
  steers every session of every agent (Doc A's finding that LLM-written
  context files lower success).
- **Memory import:** `kb extract --scan memories` (or
  `claude-memory|codex-memory|hermes-memory|antigravity-memory`).
  - It reads a file only when its content hash changed.
  - Claude Code's per-project memory is mapped to its project through a
    transcript's `cwd` or a registered checkout. Cross-project memories go to
    `global`, and the model may route single entries to a known project.
  - Entries are recorded as verified by the source agent, with the memory file
    as evidence, and pass the duplicate and doc-overlap checks.
  - Claude Code's memory is imported automatically at `SessionEnd`.
  - Claude Code's typed memory files are imported without a model and keep
    their identity; all imports are source-only (§2.13).
  - Codex's memory is imported one session at a time, from Codex's
    per-session summaries in `memories/rollout_summaries/` (store v1) and
    `memories_v2/rollout_summaries/` (store v2) under `CODEX_HOME` (default
    `~/.codex`). A summary opens with plain `key: value` lines, not YAML:
    `thread_id`, `updated_at`, `rollout_path`, `cwd`, and `git_branch` only
    when the session had one. A file without `thread_id` and `cwd` is
    reported, not imported.
  - Each session goes to the project of its `cwd`, found the way
    `--scan codex` finds it (in a repo bundle: only sessions that ran inside
    the repository). It is imported through a store attached to that
    repository, so a project the import creates records it. Every entry from
    the session goes to that project: unlike other memory files, the model is
    not offered `global` or another project. A session whose `cwd` belongs to
    no project, such as a removed worktree or a directory outside any
    repository, is listed by directory and not imported. It is never sent to
    `global`.
  - While Codex dual-writes, a session has a copy in each store, under
    another file name and with other text. The import is recorded under the
    `thread_id`, not the path: the copy with the latest `updated_at` is
    read; among equal ones, the copy whose content was imported already,
    then v2, then the first path. So a session is sent once, and a new copy
    of the same state in the other store does not send it again. A newer
    `updated_at` does.
  - v1's top-level `MEMORY.md`, `raw_memories.md` and `memory_summary.md` are
    aggregates of the same sessions (450 KB and 1.1 MB seen). While any
    summary exists they are not read, so the sessions are not imported again
    as independent evidence; entries and records from earlier imports stay.
    Without summaries (an older Codex) they are read as before.
  - Codex publishes a summary only for a chat it let into memory, so the
    import needs no eligibility check of its own and does not read Codex's
    SQLite state.
  - `-p` picks Codex sessions by the project they ran in. A picked session
    is imported whole and recorded, so a later full scan does not send it
    again.
  - Every memory or rule file is hashed whole and sent whole or not at all.
    One larger than an import takes (200 KiB) is never cut. It is reported
    as too large on every scan, with whether it changed since the last scan,
    and nothing of it is sent.
- **Rule-file import:** `kb rules import` splits rule files written for one
  agent into atomic, agent-neutral rules. Files are read the way their own
  agent loads them, and a path-scoped rule stays conditional (§2.14).
  - User-level files become global rules; a repo's `CLAUDE.md`, `GEMINI.md`,
    `.claude/rules`, `.cursor/rules`, `.agents/rules`, `.windsurfrules` and
    Copilot instructions become project rules.
  - `AGENTS.md` is skipped (Codex, Cursor and Antigravity read it natively),
    as are kb's own managed blocks (no feedback loop).
  - Imported rules skip the doc-overlap check, because they are delivered
    rather than searched.
- **Ownership marker:** user-level managed blocks carry a marker naming the
  hub that wrote them, and refreshes only touch blocks they own.
- **Agent-driven seeding:** an agent that already knows things about some
  projects writes them itself with `kb add --from` (a JSON array or JSON
  lines; per-item `project` or `global`). That's the cheap path inside a
  session: no extra model call, and the agent judges what is durable. The
  importer can also be limited with `kb extract --scan memories -p <id>`; a
  filtered run never records the file as imported, so a later full run still
  takes the rest.
- **Project-name guard:** writing to a project that doesn't exist (other than
  the current repo's) needs `--new-project`; otherwise kb refuses with a
  did-you-mean suggestion, so seeding into named projects can't silently
  create stray ones.

### 2.11 Reviews

Reviews are OKF Markdown packets (`type: Review`) bound to `base..head`. Files
come from git, with knowledge anchored to the touched files attached. Verdicts
are events scoped to the head; `kb review revise` moves the head and reopens
the review. Rev 2 allows same-family reviews but labels them (a fresh session
is a useful reviewer), keeping cross-family review as the stronger option.

### 2.11 Rule scope, baselines and code freshness *(rev 3, issue #1 items 1 and 2A)*

**Two scopes.** §2.4's all-project default is right for discovery: Hermes
must be able to find anything. It is wrong for rules, because a rule is an
instruction and one project's rule must not steer a session elsewhere. Rules
therefore have their own selection (`Store.Rules`), used by every surface:

| Surface | No recognized project | Recognized project |
|---|---|---|
| `SessionStart` rules, MCP `instructions`, plain `kb rules` | global rules with no `projects:` restriction | the project's rules + global rules that apply to it |
| User-level Codex/Antigravity blocks | global rules with no `projects:` restriction | the same (the files are user-wide) |
| `kb rules -p <project>` | that project's rules + global rules that apply to it | the same |
| `kb rules --all` | every project's rules, labelled as inspection | the same |
| search / status / review lists | every project (§2.4, unchanged) | project + applicable global (unchanged) |

- A global rule restricted with `--for` is delivered only where it applies.
  It used to leak into the user-level blocks.
- `kb status` mixes the scopes on purpose and says so: entry counts follow
  `scope`, `rules_delivered` follows `rules_scope`. `rules_delivered` still
  counts applicable rules before any cap; `rules_omitted_by_cap` is what
  session start leaves out (§2.12).
- The health brief injected at session start follows the session: project
  plus the global entries that apply to it, or outside a project only global
  entries with no `projects:` restriction (not the whole global bundle,
  which discovery would select). It is at most three lines,
  in priority order (reviews, disputes, proposed rules, stale entries, one
  aggregate unknown-freshness line). Interactive `kb status` keeps its
  default.

**Code freshness is separate from trust and from the deadline.** Derived
trust gains a live `code_freshness`: `unchanged`, `changed`, `unknown` or
`not_applicable`. Before, a comparison that could not be made (anchor commit
missing, no checkout) left `stale: false`, which read as fresh.

- `stale` keeps its meaning (code changed, or past `stale_after`) and its
  JSON name and type. `unknown` alone does not set it. Both can hold at once.
- Ranking: one multiplier on the existing score: 0.80 when stale, 0.90 when
  unknown, else 1.00; never both. These are initial values to revise against
  a benchmark.
- Unknown entries stay searchable and eligible for `--trusted`; nothing is
  demoted or re-verified automatically.
- It is live output only. Indexes stay deterministic (static trust).

**Baseline selection.** The registry now records each checkout's repository
identity (normalized remote) and git common directory. These and the
preferences live in `.kb/checkouts.json`; `.kb/registry.json` keeps its
original project-to-paths format, so an older binary on the same machine
keeps working and cannot drop a preference when it rewrites the file. Paths
recorded by older versions are inspected once. Updates reread, change and
write both files under a dedicated cross-process lock (`.kb/registry.lock`);
`checkout set`/`clear` fail when the change cannot be saved, while automatic
registration stays best effort. For the repository an entry belongs to, the baseline is,
in order:

1. an explicit `--checkout` (and `--ref` instead of HEAD);
2. the current checkout, when it is that repository;
3. the checkout set with `kb project checkout set` (local, validated);
4. the primary worktree from git's metadata, when the repository has a single
   clone here.

Anything else is `unknown` with a reason. Registration order never decides.
The selected repository, path, commit and rule are exposed in `kb show` and
`--json`.

**Owning repository (legacy entries).** Entries don't record their repository
yet (structured anchors are stage 2B). In a multi-repository project it is
inferred from the anchor commit when exactly one repository contains it and
every repository of the project could be looked in. Containment is a hint,
not proof: forks share commits, a missing object proves nothing, a
repository that is not checked out here may contain the commit too, and a
commit stamped by a memory or rule import (a source id `memory-*`/`rules-*`
whose anchor is the import event) is not used. Several matches, or a match
with candidates that could not be checked, are settled only by `--checkout`
or the repository kb runs in; otherwise the entry is unknown. A write from outside a multi-repository
project records no commit.

**Not done here:** structured multi-repository anchors and branch
applicability (2B), source-only import anchors and deadlines (4A). Until 4A,
an import into a single-repository project still records the checkout's HEAD.
Global entries are `not_applicable`: nothing ties them to one repository.

### 2.12 Delivery budgets *(issue #3 item 1)*

A count cap does not bound size. Claude Code caps a hook's stdout at 10,000
characters; past that, Claude gets a file path and a 2,000-character preview
and is not asked to read the file. Forty rules of full length came to about
12,000 characters, so most of them would have gone missing without an error.

- Each push surface declares a budget for its **complete payload**: rule
  lines, ids, headings, the omission notice and the health brief.
  SessionStart: 9,000. MCP `instructions`: 9,000, a context-cost choice of
  our own, since no host limit is documented for that field.
- One pure planner (`planDelivery`) fits the payload. Whole lines only. When
  it is too big, brief lines go first (replaced by a one-line notice), then
  rules from the end in the count cap's order: global rules that are not
  core, then project rules, then core rules (§2.19). The 40-rule cap stays
  as a second bound; the planner applies it after removing what the managed
  rules file delivers (§2.19).
- Sizes are counted in **UTF-16 code units**, which is how a JavaScript host
  measures string length and is never less than the number of characters.
  Issue #3 proposed 9,000 UTF-8 bytes; that is safe too, but it would cut
  Chinese text to a third of what the documented limit allows.
- `kb status` runs the same planner with the same inputs as the hook and
  reports it under `rules_delivery` (surface, scope, unit, budget, size,
  applicable, rendered, omitted by count and by size, brief lines kept and
  left out). `rules_delivered` is unchanged: applicable rules before any
  cap. `rules_omitted_by_cap` is now the rules session start leaves out for
  either reason.
- `kb rules --all-rules` lists what a cap left out. Plain `kb rules` keeps
  the 40-rule cap and no size budget: it is pulled on request.
- Not budgeted here: the user-level Codex/Antigravity blocks, which are
  files, not hook output, and keep the count cap only.

### 2.13 Source-only ingestion and the Claude memory adapter *(issue #3 item 2, issue #1 stage 4A for imports)*

**Source-only writes.** A memory or rule file that is imported was not
checked against the code at import time. `Store.Add` and `Store.Update` take
an explicit `SourceOnly` origin instead of inferring it from the evidence
text:

- No commit is recorded, neither on the generation event nor on the
  confirmation the evidence creates. The HEAD of whatever checkout the import
  ran near says nothing about the claim. An entry with `resources` and no
  anchor has unknown code freshness (§2.11), not a pass.
- Evidence still makes the entry `verified`: source-backed trust is unchanged
  (§2.10). Trust, the deadline and code freshness stay independent.
- For types that expire, `stale_after` is `min(source date, import time) +
  TTL`, never later than an import-time deadline. `stale_basis` says what the
  date was: `source_updated_at` (a revision date the source records about
  itself), `source_mtime` (the file's modification time) or
  `undated_review_schedule` (no usable date, or a future one: import time
  plus at most seven days). None of them is an observation date. An old note
  is therefore due at once, and its stale reason names the basis.
- Refreshing an entry from a changed source never moves its deadline later.
  A real check (`kb verify --confirm`, an ordinary `kb update`) records a
  commit, restarts the deadline from now and drops the basis.
- `sources[]` keeps `last_modified` (the source's own date), `ingested_at`
  and, when the source names one, `origin_session` (lineage only: it does not
  say the session was fully captured).

This covers imports. Transcript extraction still records the session
checkout's HEAD; that part of issue #1 stage 4A is not done here.

**Claude Code auto memory.** Each memory is one file with YAML frontmatter
(`name`, `description`, `type`, often `modified` and `originSessionId`) next
to a `MEMORY.md` index. That layout is what Claude Code writes today, not a
documented contract, so the adapter takes only what it recognises and sends
the rest to the model-based import, visibly:

| File | Outcome |
|---|---|
| `type: feedback` | convention in the directory's project, in the source's wording; never promoted to global |
| `type: project`, `type: reference` | fact with the type's normal expiry; a memory type alone never makes a decision |
| `type: user` | skipped and counted: notes about the person stay private |
| `MEMORY.md` with only links and headings | skipped: it restates the topic files |
| `MEMORY.md` with other lines | model fallback on those lines only (its links are left out) |
| no frontmatter, unknown type, several headings, or over 6,000 bytes | model fallback, reported with the reason |

**Identity.** A versioned, gitignored ledger (`.kb/extract/import-ledger.json`)
records for each source file its directory, content hash, the entry it became
and the revision the import last wrote.

- Unchanged file: nothing happens.
- Edited file: the same entry gets a new revision through a conditional
  `Store.Update`. If the entry was edited since the last import, that is a
  conflict: nothing is overwritten, and it is reported on every scan until it
  is merged by hand and settled with `--accept-conflicts <entry id>`.
  Acceptance covers what it names (an entry id, or a memory directory and
  everything in it) and nothing else, because one scan reads every
  project's memory. A bare `--accept-conflicts` is refused. It also covers
  only the version of the note the conflict was recorded for: a note edited
  again since keeps its conflict, and that new version is reported for
  merging. Otherwise the newer edit would be marked as handled without
  anyone having merged it.
- Renamed file: recognised when exactly one new file carries a vanished
  source's content (or name). Several identical candidates are reported as
  ambiguous; nothing is imported or flagged for them.
- Memory whose type changes to one that maps to another knowledge type: a
  conflict on every scan, decided on the entry's actual type. An update
  cannot change an entry's type, so the source is never applied to it, and
  accepting the conflict does not lift that. Deprecating the entry frees the
  memory to import as a new entry.
- Tracked file that stops being a single typed note (several sections, too
  long, now `user` or empty): also a conflict. The model path only adds
  entries, so it must not take a file that already owns one.
- Deleted file: the entry is kept and reported for review until it is
  confirmed again (a check recorded after the deletion was found), rewritten
  or deprecated. Deletions are reported only when the whole
  directory was read: an unreadable file or directory is not a deletion.
- A directory with no project to attach to is reported and skipped.

Importing a source that overlaps a transcript of the same session
automatically stays out until session coverage exists (issue #1 stage 3B).

### 2.14 Conditional rules and rule-file fidelity *(issue #3 item 6A)*

**Applicability is not anchoring.** `resources` says which code a claim
depends on, for search and staleness. It never limited when a rule is
delivered, so copying a path-scoped rule's patterns into `resources` would
have made it an always-on rule. A rule that applies only to some files now
carries `applies_to`:

```yaml
applies_to:
  paths: ["src/api/**/*.ts"]
  base: packages/web        # directory the patterns are relative to
  origin: claude-rules      # whose pattern syntax
```

- A conditional rule is trusted and in scope but is left out of every
  always-on surface: `kb rules`, SessionStart, MCP `instructions`, the
  user-level blocks, and `rules_delivered`. Those surfaces carry one line
  saying how many such rules exist. `kb status` counts them separately
  (`rules_conditional`).
- It surfaces for a matching file: `kb rules -f <path>` and `kb search -f
  <path>` (which the pointer already tells agents to run before touching
  unfamiliar code). Asked about several files at once, each rule names the
  files it governs, so a rule for one package is never presented as a rule
  for another. `kb search -f <path> --json` lists the same rules (`kind:
  "rule"`) with `applies_to` and, in `rule_for`, the files asked about that
  each one governs. `kb rules --all-rules` lists them with their condition.
  Nothing pushes them yet; a file-access hook is issue #3 item 4.
- Only rules can be conditional (`kb add rule ... --when <glob>`). `--when`
  repeats or takes a comma-separated list; a comma inside `{a,b}` belongs to
  its pattern. With `--from` it limits every seeded rule, and an item that
  is not a rule is refused instead of being added without the condition.
- Patterns follow Claude Code's documented rule syntax: `**` crosses
  directories; a bare name matches at any depth; a leading `/` anchors to the
  base; `{a,b}` expands (bounded at 1,000); `[...]` and `\` escapes work,
  and a bracket expression, negated or not, stays within one path segment
  (one whose range takes in `/`, such as `[.-0]`, is refused), and `\`
  inside brackets makes the next character literal (`[a\-z]`). A
  pattern that cannot be matched exactly is an error and matches nothing. It
  is never widened.

**Reading rule files as their agent does.** `kb rules import` now:

| Found | Outcome |
|---|---|
| Claude rule with `paths:` | imported as conditional, base = the directory holding its `.claude` |
| `CLAUDE.md` or rules in a subdirectory | conditional on that directory (they load only for files there) |
| frontmatter that does not parse | not imported: Claude Code would load it unconditionally, kb must not guess |
| a pattern kb cannot match exactly | not imported |
| Cursor rule that is not `alwaysApply: true`, other agents' `globs`/`trigger` | not imported: kb cannot reproduce that condition |
| `CLAUDE.local.md` | not imported: personal, uncommitted instructions stay private |
| an `@path` import of `CLAUDE.local.md`, or of a file git ignores | not followed, for the same reason |
| a link or `@path` import leaving the repository (or `~/.claude` for user files) | not followed |
| a repository instruction file that is itself a link to somewhere outside it (a nested `CLAUDE.md` included) | not imported |
| `@AGENTS.md` | not followed: other agents read it natively |
| kb's own blocks and pointer | never re-imported |

Rules directories are walked recursively, each directory once whatever leads
to it (a link back to the directory or an ancestor ends there). `@path`
imports are followed up to
four hops, once each (cycles end), only to existing files, and never inside
code spans or fences. Block-level HTML comments are dropped, except inside
code blocks. Inline code is delimited as Markdown does it, by backtick runs
of equal length. A fenced block ends only at a fence of the same character that
is at least as long, so a block that shows Markdown with its own fences
stays one block. Everything left out is listed as a `note:` line.

**The condition is part of what was imported.** A file's condition lives in
frontmatter (or in where the file is), not in the text sent to the model, so
the import's change detection covers both. When the condition changes, the
rules the file gave earlier (found by their `sources`) are named in the
prompt, and each one the file still states takes the new condition as a new
revision; a rule that was in force stays in force. A rule the file no longer
states keeps the condition it has: a file that drops its `paths` and
replaces its text does not make its old, narrower rule apply everywhere.
Two cases never widen a rule. A file that was emptied states no condition,
so the rules it gave keep theirs. A file whose condition becomes one kb
cannot reproduce (an always-on Cursor rule given `globs`, a pattern that
cannot be matched exactly) is no longer imported, and the rules it gave
earlier are retired, with the reason, instead of staying in force more
widely than the file now says. Fixing the file and importing again adds
them back.

**A rule two files state belongs to both.** When a file adds nothing because
an existing rule already says it, the import remembers which rule it relied
on. If that rule is later narrowed or retired for its own file's sake, the
files that relied on it are read again (in the same run), so the rule stays
in force wherever another file still states it.

**A rule repeats another only where that one is already delivered.** The
same instruction in `packages/web/CLAUDE.md` and `packages/api/CLAUDE.md` is
two rules, one per directory. A proposal is a duplicate when an existing rule
with the same text is unconditional, or has the same base and syntax and all
of the proposal's patterns. Conditions are never merged or widened. The
import prompt lists existing rules with their condition and says which files
the file's own rules are for.

### 2.15 Rule delivery to Claude Code: managed file, hooks, subagents *(issue #3 item 3)*

SessionStart output reaches the main agent only, and compaction summarizes
it away. Claude Code's own instruction files are reloaded after compaction
and are read by most subagents. So delivery is split by what each mechanism
can be trusted with.

| Rules | Main agent | Subagent |
|---|---|---|
| Global, no `projects:` restriction | managed rules file `<claude config>/rules/kb.md`, loaded by Claude Code itself | `SubagentStart` context |
| Project rules, global rules restricted to the project | `SessionStart` hook | `SubagentStart` context |
| Conditional rules | one line saying they exist (§2.14) | the same |

- **The managed file** holds only what applies in every repository, between
  kb's markers (HTML comments, which Claude Code drops), with its own
  declared budget. It is written by `kb install claude` in a hub and
  rewritten on every rule change, `kb maintain` and `kb sync`. A file this
  hub did not write is left alone. `kb rules import` never reads it back.
- **Fallback.** The hook checks the file before relying on it: recorded by an
  installation, in the Claude configuration directory the session reads
  (`CLAUDE_CONFIG_DIR`), present, and holding exactly what would be written
  now. If not, SessionStart delivers the universal rules itself.
- **Only what the file holds is left to it.** The file has its own budget.
  A rule cut from it to fit stays SessionStart's to deliver, and the
  diagnostics count as "from the managed file" only the rules that are in it.
- **One place.** The record keeps the choice to use the file, not a path to
  reuse: an install under another configuration directory writes the file
  there and removes the one it wrote before.
- **Nothing is suppressed by session.** SessionStart delivers on every
  startup, resume, clear, compaction and fork: a session seen before may
  hold rules that have since changed.
- **The hook limit is on what a hook prints.** `SubagentStart` and the rule
  refresh hand over context as JSON, so their budget covers the serialized
  output: the envelope, the escaping of the text, and the refresh's opening
  notice. HTML characters are not escaped.
- **Subagents get every rule that applies** through `SubagentStart`, within
  the cap and budget of §2.12 (core rules give way last, §2.19), whatever the
  main agent received and whatever the subagent's type. Explore, Plan and
  agents with `omitClaudeMd` load no instruction files, and which other
  agents do has not been verified on a live session, so nothing is assumed.
  The cost is that an agent which does load the managed file sees the
  universal rules twice. A subagent's own SessionStart after it compacts
  (it carries `agent_id`, Claude Code 2.1.323 or later) is handled the same
  way.
- **Rule refresh (opt-in).** A subagent keeps what `SubagentStart` gave it,
  and a running main session gets rules again only at its next start. With
  `kb install claude --rule-refresh on`, a `PreToolUse` hook hands an agent
  the current rules once when they changed since it last received them.
  When no rule applies any more, an agent that held some is told so, once.
  It is off by default because it runs kb before every tool call.
- **Diagnostics.** Each delivery is recorded per session and per agent
  (`.kb/sessions/`, local, pruned after 30 days): how it was delivered, the
  rule digest, compactions seen. `kb rules --delivery` shows the managed
  file's state, the fallback, the installation choices and, for recent
  sessions, which agents still hold an older rule set. An agent stays listed
  as stale until something actually delivers to it again.

**Capture mode is a separate, recorded choice** (issue #1 item 5, the part
this needs). `.kb/install.json` (local) records per installation: capture
`full` or `manual`, whether the managed file and the refresh hook are used,
and the settings file. An explicit flag overrides the record; the record
overrides the default (full, as before). `--capture manual` installs pointer,
skill and delivery hooks, and removes only kb's own `PreCompact` and
`SessionEnd` hooks; other tools' hooks in the same events stay. A later bare
`kb install claude` keeps the recorded mode.

**Not established here.** Everything above is tested with synthetic hook
input through the CLI. Whether Claude Code loads `rules/kb.md` into a given
agent type, and how `SubagentStart` and `PreToolUse` context behave across a
real resume or compaction, was not tested on a live session.

### 2.16 Memory discovery, retention and local access statistics *(issue #3 item 6B)*

**Whose a memory directory is.** A directory is imported only when its
project is established, never guessed from a name alone:

| Directory | Owner |
|---|---|
| default `<config>/projects/<dir>/memory` | the one project its transcripts ran in (every transcript is read, not a sample); failing transcripts, the one project with a registered checkout whose encoded path is `<dir>` |
| the same, with transcripts from several projects, or from one project and from somewhere this store does not know (another repository, in a repo bundle) | none: needs a mapping |
| `autoMemoryDirectory` in a repository's `.claude/settings*.json` | that repository's project |
| `autoMemoryDirectory` in user settings, or in a file given with `--settings` | none: shared by every project that runs with it |
| subagent memory under a checkout (`.claude/agent-memory[-local]/<agent>/`) | that checkout's project |
| user-level subagent memory (`<config>/agent-memory/<agent>/`) | none: it spans projects and is not turned into global knowledge on its own |

A directory can be reached several of these ways. Everything said about it
is collected first and weighed together: a mapping made by hand settles it;
otherwise anything that makes it shared keeps it out, however firmly
something else names one project (a repository's directory that user
settings also name is shared); otherwise the projects named must agree.

**An owner change is not applied silently.** Sources are known by path. If
files of a directory were imported into one project and the directory now
belongs to another (a new mapping, or different evidence), the scan skips it
and says so. `-p <new owner> --accept-conflicts <that directory>` settles it,
for that directory only, and only while it still belongs to the project
named (a mapping changed in between leaves it blocked): the files are
imported anew
for the new owner, and the earlier entries stay where they are, listed, for
someone to retire. Mapping it back is the other way out.

`kb extract --map-root <dir>=<project>` records an owner for a shared
directory in local state (`.kb/extract/roots.json`); `<dir>=` removes it.
The config directory is the effective one (`CLAUDE_CONFIG_DIR`), for
transcripts too. A settings file a session received through `--settings`
is invisible to an offline scan and has to be named. `kb extract --sources`
lists every directory found, its owner and how that was established, or why
it is not imported.

**Retention.** The same report gives the transcript retention it can read
(`cleanupPeriodDays`, 30 by default, and the separate desktop limit) and the
age of the oldest transcript on disk, which bounds any backfill. No fixed
30-day window is assumed.

**Access statistics.** `.kb/access.json` (local) counts, per entry, how
often it was *listed* (a search result line), *shown* (content returned by
`kb show` or `kb_show`) and *delivered* (a rule handed to an agent: by a
hook, by `kb rules` or `kb rules -f`, or in the MCP server's instructions;
`kb rules --all` is an inspection and does not count). They are
kept apart because a result line is not evidence that content reached a
model. `kb status` reports how many entries in scope were never retrieved
here, and `kb status --access` lists them and the least recently retrieved.
This is a maintenance signal only: it never changes trust, never expires or
deletes anything, and says nothing about use on other machines.
`KB_NO_ACCESS_LOG=1` turns it off.

### 2.17 File context: anchored knowledge at the point of use *(issue #3 item 4, opt-in)*

Entries with `resources` and conditional rules are found only if an agent
searches by file. Claude Code's path-scoped rules solve the same problem for
instructions by loading when a matching file is touched. File context is the
hook-side equivalent, without writing anything into a repository.

- **Off by default.** `kb install claude --file-context post|pre|off`,
  recorded per machine. Nothing is injected, and no hook is installed,
  unless it is turned on. It adds context to every first touch of an
  anchored file, and that cost has to be measured before it is recommended.
- **`post`:** a `PostToolUse` hook on Read, Edit and Write hands the agent
  the headers of the entries anchored to the file and the rules that apply
  only to it. It informs the work that follows. It is not a precondition of
  the tool call that triggered it.
- **`pre`:** additionally a `PreToolUse` hook on Edit and Write gives the
  same context before the change. It runs kb before every edit.
- **Context only.** Neither hook returns a permission decision.
- **Once per agent, revision and compaction.** What an agent was given is
  recorded with its delivery state. A second touch adds nothing; a rewritten
  entry is given again; after the agent compacts it starts over, because its
  summary may have dropped the headers. Another agent of the same session is
  independent in both directions.
- **Bounded.** One injection is at most 2,000 units, whole lines only, with a
  count of what was left out; the next touch brings those. The lookup takes
  every entry anchored to the file and removes what was already given
  before the budget is applied, so repeated touches reach all of them. It
  runs synchronously under a 1.5 s limit, after which the hook says nothing.
  A header is a pointer, not the entry: a long title is cut, and a line that
  does not fit is left for a later touch while the ones after it are still
  tried, so no entry can hold back the rest. A rule that is limited to the
  file and also anchored to it is listed once, as a rule.
- **Recorded only once handed over.** The timed lookup records nothing.
  What was given is recorded after it has been printed, so a lookup dropped
  for taking too long leaves no trace and the next touch tries again. The
  price is that two hooks racing on the same file can both give an entry.
  Headers carry the usual badges, so stale and unknown-freshness entries are
  labelled. Scope is the session's project plus applicable global entries.
- **Not covered:** files reached through shell commands (`cat`, `sed`), other
  tools, and files outside the repository. There is no asynchronous mode:
  such context can arrive a turn late or be lost when the process ends.
- **Benchmark first.** `kb bench file-context --cases <file>` takes judged
  cases (`[{"file": ..., "relevant": [ids]}]`) and reports precision,
  recall, context per injection and lookup time, without injecting or
  recording anything. It scores what the hook would do: a file the hook
  does not cover, or a lookup slower than the hook waits, counts as nothing
  injected while its judged entries stay in the recall denominator. No
  judged data set ships with kb, so no claim is made here that file context
  helps.

### 2.18 Compaction summaries as a capture source *(issue #3 item 5, opt-in)*

When Claude Code compacts, it has the whole conversation in context and
writes a summary. Extracting from that summary avoids the problem of the
transcript path, which keeps only a tail window of a long session. But a
summary is a lossy, derived representation: it never replaces the
transcript, and the same range must not reach the model twice.

- **Off by default**, and two separate choices recorded per machine:
  `--summary-capture on|off` (take summaries as a source) and
  `--summary-steering on|off` (ask Claude Code to keep durable learnings in
  its summaries). Steering changes the user's summaries, so it is never
  implied by capture, and it requires capture. With both off, `PreCompact`
  prints nothing and extracts from the transcript, exactly as before.
- **Flow (main session).** `PreCompact` records how far the transcript goes
  and extracts nothing. `PostCompact` stores the summary and starts
  `kb extract --summary`. Only if that extraction succeeds is the
  transcript's read position moved to the recorded point, with a `covered`
  range saying a compaction summary stands for it. The entries name the
  summary as their source and say it is a summary of part of the session.
- **Nothing is lost, nothing is read twice.** A summary that never arrives,
  is too short, or fails to extract moves nothing: the transcript's own
  extraction (at session end) reads the range. A summary whose range the
  transcript already covered is skipped. A summary already extracted is
  skipped by its hash. Extractions of one source take a lock, so a summary
  run and a transcript run cannot overlap; a run that cannot take the lock
  stops without reading anything, and the next run picks the range up. A session that never compacts is
  captured as before.
- **Whole or not at all.** A summary is given to the model complete. It is
  not shortened in the middle the way a long transcript message is, because
  it stands for a range the transcript extraction will then skip. One too
  long for a single prompt (60,000 characters) is not taken: the transcript
  covers the range.
- **One record per session, changed under a lock.** The next compaction can
  begin while a summary is still with the model. Every change to the
  session's record starts from what is on disk, so finishing a summary
  never puts back an older compaction number or boundary.
- **Subagents are not captured.** A subagent's summary belongs to another
  conversation than the session's transcript. Telling the two apart needs
  the agent id on compaction hooks, which Claude Code sends from 2.1.323.
  Turning summary capture on is refused below that version, or when the
  version cannot be determined (`KB_CLAUDE_VERSION` overrides detection).
  A summary without a recorded `PreCompact` for its session is not taken
  either. Both cases are logged.
- **Not done here.** Issue #1 stage 3A (chunked transcript capture, a retry
  journal) does not exist yet, so a failed summary is not retried by
  itself: the transcript covers its range instead. Stage 3B's general
  coverage model is not built; what is recorded is the relations this
  needs (a summary standing for a transcript range, and the turns in that
  range counting as seen, §2.20). None of this was tested against a live
  compaction.

### 2.19 Core rules and the cap order *(issue #11 item 3)*

§2.12 left global rules out before project rules everywhere, because a
project's rules are more specific. Use showed the cost. One project with 85
applicable rules filled the count cap with its own, and the user-wide
preferences disappeared from `kb rules`, MCP `instructions` and
`SubagentStart`. Claude Code's main agent still had them from the managed
rules file, but Explore and Plan subagents, which load no instruction file,
had none. Status misreported it as well: the count cap ran before the
planner removed what the managed file delivers, so those rules were counted
in `omitted_by_count` with `native: 0`. This section revises the policy; a
larger cap would only move the problem.

- **Core is an explicit mark.** `core: true` on a global rule, set with `kb
  add rule ... --global --core` or `kb rules core <id>...` (`--remove`
  clears it). Only an unconditional global rule in a hub can be core: a
  project's rules already outrank global ones, and a conditional rule is
  never always-on. Nothing sets it on its own: imports, extraction and
  `--from` seeding never do, so imported feedback is not promoted to a
  universal rule. A mark that means nothing (written by hand on another
  entry) is a lint warning and changes no delivery.
- **The mark is not content.** It makes no revision, so trust, verification
  history and the deadline stay as they were. It does change the rule
  digest, because a capped delivery then holds a different set, so the rule
  refresh hook (§2.15) hands agents the new set. The change is logged and
  autocommitted like any write.
- **One order on every surface.** What gives way, from the end of each group:
  brief lines (push surfaces only), global rules that are not core, project
  rules, core rules. `capRules` applies it to the count and `planDelivery`
  to the size, for `kb rules`, SessionStart, SubagentStart, the rule
  refresh, MCP `instructions`, the managed rules file and the user-level
  Codex/Antigravity blocks. Core rules lead the global group wherever rules
  are rendered. Without core rules every surface renders what it did before,
  so a managed file written by an earlier version stays current.
- **The managed file's rules take no slots.** Push surfaces plan from the
  uncapped set: the planner removes the rules the managed file holds, then
  applies the 40-rule cap, then the budget. Those rules count as `native`,
  never as omitted. `kb rules`, which any agent may pull, keeps the capped set.
- **A core that does not fit is reported.** When core rules themselves are
  cut, the payload says how many and how to read them; `kb status` says how
  many of the core rules do not fit session start and asks for shorter rules
  or fewer core ones; `kb rules core` lists the core rules with how many
  reach session start and each subagent here. `rules_delivery` gains `core`
  and `core_omitted`. `rules_delivered` stays the count before any cap.
- **Diagnostics say what subagents get.** `kb rules --delivery` used to say
  every subagent receives the complete set; when a cap applies it now says
  how many of the applicable rules `SubagentStart` holds.

**Not done here:** workflow applicability and moving long procedures into
skills (the rest of issue #11 item 3). Codex has no hook here, so its
project rules still arrive only through `kb rules`. Live clients were not
tested; the hooks ran with synthetic input, as in §2.15.

### 2.20 Turns copied between transcripts *(issue #11 item 1, Claude Code)*

Claude Code copies a session's earlier turns into a new transcript when the
session is branched (`/branch`, `--fork-session`), and moves the transcript
when the session changes directory (`/cd`). Read positions are kept per
path, so the new file used to be read from its start and the copied turns
went to the model again. In a scan of 653 local transcripts, 63 started with
lines from an earlier one, and copied lines were 44% of the bytes. Duplicate
claims were already refused, so the cost was model tokens, copied turns
crowding new ones out of the condensed prompt, and entries naming the wrong
session.

- **Read once per turn, not per file.** A copied line keeps its `uuid`.
  Each project keeps a record of the turns the model has seen
  (`.kb/extract/turns/<project>.json`, gitignored). A turn counts as seen
  only when it was in a prompt the model answered (whole, or shortened in
  the middle). A turn the read position moved past without sending it
  (shortened out of a long prompt, or in a session too short to extract at
  its end) is not recorded, so a copy of it in another transcript is still
  read. Reading a transcript leaves out the turns already seen before
  condensing. The path and offset still track progress within one file.
- **Entries name the session each turn belongs to.** A branch's copied
  lines keep the session they came from. The turns of each session in the
  new part of a transcript go to the model in a prompt of their own, and
  its entries name that session, so the order files are read in does not
  change provenance. When the session a branch came from was read first,
  as usual, its turns are left out and there is one prompt, as before. A
  transcript's own session is the one on its latest line (in local data it
  matched the file name in all 59 branched transcripts checked); lines
  without a session id belong to it.
- **The same text is not the same turn.** Only the `uuid` counts. Another
  session that says the same things is read in full under its own session.
- **Compaction summaries.** When a summary is recorded as standing for a
  transcript range (§2.18), the turns in that range count as seen too, as
  `compaction-summary` in the record, so a branch's copy of them is not sent
  next to the summary. A branch's own summary is still taken whole, even
  where it restates turns read elsewhere.
- **Runs at the same time.** Before it calls the model, a run reserves the
  turns it is about to send, in the same record and under its lock; a run
  reading a copy of them meanwhile leaves them out (a session and its
  branch read by two processes send the shared turns once). A run gives
  its reservation back when its model fails, and the turns are read again
  from its own file, whose position did not move. A reservation lapses
  when its process is gone (on the same machine) or after the extractor's
  timeout for each part plus ten minutes.
- **Per project, bounded, local.** A turn seen for one project is not seen
  for another; the record's file name is the project id's slug and a hash
  of the exact id, so ids with the same slug (`api_v2`, `api-v2`) keep
  apart. The record keeps the latest 50,000 turns of a project and drops
  the oldest run's first; a copy of a dropped turn is read again, as
  before. It is changed under its own lock from what is on disk, inside the
  source's lock, and replaced atomically. A record that cannot be written
  is reported and the run goes on. A new part of a transcript too short to
  extract even before anything is left out (a rescan of unchanged files)
  does not read the record.
- **Not covered.** Lines without a `uuid` (other formats; Claude Code calls
  its JSONL format internal) keep the offset behaviour. That includes
  Codex: a fork whose rollout carries `history_base` points at its parent
  instead of copying it, but forks without it (seen with Codex
  0.171.0-alpha) can copy the parent's history, and their turns are read
  again, since Codex lines have no per-message id. Turns read before the
  record existed are read once more in their copies. The fixtures follow
  the documented behaviour and the local transcripts above; nothing was
  tested against a live `/branch` or `/cd`.

### 2.21 Health and source diagnostics *(issue #11 item 2)*

Whether capture and sharing work on a machine was spread over `kb status`,
`kb rules --delivery`, install notes and files under `.kb/`, and parts of it
were reported nowhere. On one machine capture had been manual all along and
kb had never read a transcript; finding that took a manual dig. `kb doctor`
answers it in one report.

- **Read-only.** The store is opened without registering the current
  checkout (`kb.DiscoverReadOnly`: registry updates stay in memory). Git
  runs with `--no-optional-locks`, so `status` does not rewrite the index.
  No kb lock is taken: a running extraction is not held up, and the files it
  replaces atomically are read as they are. Nothing is fetched: ahead and
  behind count commits touching the knowledge directory between local refs,
  as of the last fetch, whose time is reported. No model runs.
- **Doctor asks the code that does the work.** Two earlier review rounds
  kept finding doctor's own copies of import and scan rules drifting from
  the real ones. So the Claude memory scan has a plan mode
  (`PlanClaudeMemory`): the same scan, file by file, with nothing written,
  no model called and no lock taken. It records each decision:
  - unchanged, import, update;
  - a one-to-one rename;
  - the model path, with `ImportFile`'s own first decision (`planFile`);
  - skipped on purpose;
  - conflict, ambiguous;
  - deleted, recorded or not yet;
  - deletion check deferred because the directory was not read completely.

  Doctor reports those decisions. Transcripts are found and routed by the
  code the scan uses (`DiscoverTranscripts`, the scoper), and extraction's
  resume rule is shared (`ReadFrom`).
- **What runs, not what was recorded.** A Claude Code session's kb hooks
  come from the settings files it reads, found from its start directory as
  Claude Code's settings documentation describes:
  - the shared `.claude/settings.json` from the start directory only (no
    search of parent directories);
  - `.claude/settings.local.json` at the repository root, or the main
    checkout's root in a linked worktree, with an older local file left in
    the start directory read below it;
  - the local file stays in the start directory outside a git repository,
    when the root is the home directory, on Windows, or when the root, its
    `.git` or its `.claude` is not the user's own;
  - user settings, managed settings, and the `managed-settings.d/` drop-ins
    (`*.json`, hidden files ignored, merged in alphabetical order).

  Then Claude Code's precedence applies:
  - hooks merge across levels;
  - `disableAllHooks` takes the value of the highest-precedence file that
    sets it (a project's `false` overrides a user's `true`);
  - set below managed settings it cannot turn off managed hooks;
  - managed `allowManagedHooksOnly` turns off every other hook.

  Settings no file holds (an MDM profile, the Windows registry,
  server-managed settings, `--settings`) are not seen. When configured kb
  hooks are turned off, the warning names what those hooks would have done,
  not more (a managed SessionEnd still captures under a user-level
  `disableAllHooks`).

  A consequence for `kb install claude --repo`: it writes the hooks to the
  repository root's `.claude/settings.json`, so a session started in a
  subdirectory does not get them. Doctor shows this when run from that
  subdirectory. The installer is unchanged. The install record
  says what should be there, and differences are reported both ways: a
  recorded hook removed by hand, and a capture hook present although manual
  capture was recorded. Capture mode follows the hooks that run: `full`
  (PreCompact and SessionEnd), `partial`, `manual`. The other agents are
  always manual, because kb installs no hooks for them.
- **Only this store's installations are judged.** Template drift compares
  what kb wrote (skill, CLAUDE.md pointer and the POINTER.md it imports,
  AGENTS.md/GEMINI.md block, managed rules file) with what this kb would
  write now. A user-wide pointer
  seen from a repo bundle was written for the hub. It is listed as another
  knowledge base's and not checked, because its fix would have to run against
  the hub. kb's hooks count whoever installed them: they find the store from
  the session's directory.
- **One status per source**, the first that holds: `failed`, `unresolved`,
  `blocked`, `conflict`, `disabled`, `unsupported`, `never_scanned`, `pending`,
  `up_to_date`, `empty`, `absent`. Read state comes from the record each
  adapter keeps, compared the way the adapter compares it:
  - Transcripts are found the way a scan finds them, in every directory
    below the session store (a Claude Code subagent's included). A path that
    cannot be read makes the source `failed`, never empty or out of scope.
  - A transcript counts as read when its state record exists, and as complete
    when extraction would resume at its end: a file now shorter than the
    recorded offset is read again from its start (one rule, `ReadFrom`,
    shared with extraction).
  - A Claude Code transcript is hook-captured only when doctor can confirm
    a hook reads it for this store. Store discovery runs git, so it is
    asked once per directory for a report, however many sessions started
    there. It is keyed by the path as given, because discovery walks up that
    path, so a symbolic link and its target can select different stores. A capture hook (PreCompact, SessionEnd)
    must run for a session started in that session's directory. The hook
    must feed this store: store discovery from that directory selects it (a
    repository with its own bundle feeds that bundle). And the transcript
    must be the session's main one: hooks read `transcript_path`, so a
    subagent's own transcript under `subagents/` is read by a scan only.
    Anything else is reported as needing a scan or as disabled, and a source
    with some of each is `mixed`.
  - Memory is captured when a SessionEnd hook that feeds this store runs
    somewhere the store's sessions start, because that hook scans every
    memory directory.
  - A failed compaction-summary job records the transcript it stood for
    and the compaction boundary. It is reported with whether that
    transcript has been read past the boundary since.
  - Claude memory comes from the scan plan. A plan follows a rename the
    way the scan does (the record moves to the new name in memory), so what
    the scan decides next for the file (an update, a conflict) is in the
    plan too. A deletion the scan has not
    recorded yet is advised as "scan first, then verify or deprecate". A
    check made before the scan records the deletion would not count as one
    made after it, so it would be asked for again. A directory that is gone
    is still reported, from the ledger.
  - A Codex session (§2.10) is one unit, read from its newest summary in
    either store and compared with the hash recorded for the session. A
    session that ran outside every project here is counted, not imported.
    The top-level files of the stores are aggregates of the same sessions,
    left out on purpose while there are summaries.
  - Any other file the model imports (Hermes, Antigravity, Codex before
    summaries) is compared with the hash an import records for its whole
    content.
  - A transcript or Codex session counts only when a scan would route it to
    this store.
  - In a repo bundle, other repositories' memory directories are counted, not
    listed.
  - `unsupported`: files under a source's roots that no adapter reads, or
    that are larger than one import takes (they stay pending until smaller).
  - `blocked`: a Claude memory directory imported into one project now
    belongs to another. Every scan skips it until `--accept-conflicts <that
    directory>` or a mapping back settles it.
  - `conflict`: a source changed in a way the scan will not apply over its
    entry. This includes an entry edited since its import, which the plan
    sees by comparing the entry's revision with the one the import recorded,
    as the update would. It is not up to date until the conflict is merged
    and accepted by entry id.
  - `failed` means the last background job of that kind recorded a failure.
    A hook passes each job it starts its kind (`KB_BACKGROUND_RUN`), and
    the job records its own outcome in `.kb/background/<kind>.json` (local).
    The log can't be used: SessionEnd starts the extraction and the memory
    scan together, and their output interleaves in `.kb/extract.log`. A
    memory scan reports a file or directory it could not import and still
    exits 0, so its `error:` lines are its failures, and each is attributed
    to the directory it names.
- **Recent is not missing.** A transcript the hooks have not read yet is a
  problem only after a day without writes. Until then its session may still
  be running.
- **No remote is not synchronized.** The sync mode is `local_only` (git, no
  remote), `git_no_upstream`, `git_synced` or `snapshot`. `git_synced` needs
  a configured remote and a remote-tracking upstream. A branch tracking
  another local branch shares nothing, and is repaired with an explicit
  `git push -u` (`kb sync` follows the local upstream). The last fetch is
  the upstream's. FETCH_HEAD's last line for the upstream branch from the
  upstream's remote is the latest look at it (`git fetch --append` adds
  lines at the end). Its time counts only when that line is the tracking
  ref's own commit. A fetch by URL (`git fetch <url> main`) writes the same
  line without moving the tracking ref, and two cases are reported:
  - a commit the tracking ref lacks: ahead and behind are counted without
    it;
  - an older commit than the tracking ref's, seen after the ref last moved
    or in an order that cannot be told: the remote's branch may have been
    rewound. Otherwise the
  remote-tracking ref's own history says when it last moved, and
  when neither does, doctor says the fetch time is not known. The repair for
  a missing upstream names the remote found (`kb sync` sets the upstream on
  `origin` only). `snapshot` means the knowledge directory is not in a git
  work tree, so nothing can update it or share from it. A snapshot exchange with a manifest (issue #11 item 4) should
  be reported here once it exists.
- **Every problem names its fix**, a command where one exists. A path in a
  printed command is written for the shell (`kb.ShellPath`): under the home
  directory as `~/…` with the tilde outside the quotes, and quoted when the
  shell would split or expand it. `kb extract` refuses stray arguments, so
  a path split by the shell is never half acted on. Unsupported
  content has none yet, and the report says so. `--json` carries
  `version: 1`: fields may be added, and removing or redefining one bumps the
  version. The exit code is 0 whatever is found.

## 3. Doc C (ChatGPT plan) review

**Adopted in rev 2** (also: §2.9, repo docs as the source of truth):
- Verification events scoped to a content revision.
- Search reports truncation ("N more") and the scope searched, so a miss isn't presented as absence.
- `kb show` fences entry content as data, not instructions.
- `kb status` shows knowledge not yet shared (uncommitted files, unpushed commits).
- Global entries can name the projects they apply to.

**Not adopted:**
- A central always-on record service with queues, leases, caches and an outbox. A git hub already gives an authority (the remote), offline pending writes (unpushed commits) and history, with nothing to operate.
- Re-platforming on Basic Memory or Notion Lore. Neither has evidence-scoped verification, code-anchored staleness or commit-bound reviews. Basic Memory is AGPL with no built-in local sync; Lore keeps the authority in Notion.

**Backlog, in priority order:**
1. An `incomplete` verdict plus coverage fields (criteria checked, tests run or unavailable) and acceptance criteria in review packets.
2. `kb review run`, which dispatches the other agent non-interactively.
3. Decision authority (who decided) kept separate from verification of the implementation.
4. A verification `method` (inspected vs reproduced) and `derived_from` lineage.
5. Branch applicability via `git merge-base --is-ancestor`.
6. Verification events as separate files, so two machines checking the same entry between syncs never conflict.
7. Doc C's four-condition evaluation (baseline / memory only / review only / both).

## 4. Resulting architecture

```
 agent ──(pointer, ~20 lines, user-wide)──> kb search ──> kb show
   │                                          │ BM25 + path boost, scope = project + global
   │                                          │ trust derived per revision, staleness from git
   └── kb add / update / verify / deprecate ──┴─> flock ─> atomic write ─> log.md + reindex
                                                                         └─> hub autocommit
 ~/.kb (git) <── kb sync ──> private remote <── kb sync ── Hermes host (~/.kb clone)
```

| Command | Purpose |
|---|---|
| `kb hub init / clone / import` | create, copy, or migrate into the multi-project hub |
| `kb project [list / link <id>]` | show/list projects; map a repo to a project |
| `kb project checkout [list / set / clear]` | this machine's checkouts; choose the baseline code is compared with |
| `kb install claude / codex / cursor / antigravity / hermes / git-hooks [--global / --repo]` | pointer, skill, hooks (user-wide with a hub); for claude also `--capture`, `--native-rules`, `--rule-refresh` (§2.15) |
| `kb search [query] [-f path] [-p project] [--all]` | compact ranked headers with trust badges |
| `kb show <id>` | entry with trust trail, revisions, resources, fenced body |
| `kb add <type> <title> -d ... [-e evidence] [--global [--for ...]]` | record knowledge (`rule` = convention) |
| `kb rules [-p project / --all] [-f path] [import] [core]` | the rules that apply here (§2.11), or only to a file (§2.14); share rule files written for one agent; mark core rules (§2.19) |
| `kb update <id> -m <why> [...] [-e evidence]` | new revision of an entry |
| `kb verify <id> --confirm / --dispute -e ...` | record a check (any agent) |
| `kb deprecate <id> -m ...`, `kb resolve` (human) | retire or decide |
| `kb review submit / list / show / verdict / revise / close` | optional cross-review |
| `kb status [--all]`, `kb lint`, `kb index`, `kb maintain` | health and upkeep |
| `kb sync` | pull/rebase, reindex, commit, push |
| `kb doctor [--json]` | read-only health report: store and project, sync mode, each agent's actual hooks, capture mode and template drift, each memory/transcript source's status; every problem names its fix (§2.21) |
| `kb extract [--scan codex/claude/memories]`, `kb hook claude` | capture from transcripts and agents' memory files |
| `kb mcp` | stdio MCP server (6 tools) |

## 5. Phasing

1. **Done:**
   - Format, CLI, trust model, evolving revisions.
   - Hub with projects, user-wide installers, sync, reviews, lint and index.
   - MCP, Claude Code capture, and the Codex scanner with project routing.
2. **Next:**
   - Run it across the real repos for two weeks.
   - Watch `kb status --all --json`: stale and unverified counts, entries per producer, updates per entry.
   - Then take the top backlog items in §3.
3. **Conditional:**
   - Embeddings once a project passes ~200 entries.
   - Obsidian as a viewer of `~/.kb`.
   - HTTP MCP only behind authentication.

## 6. Unverified integration details

These should be checked against current vendor docs and installed versions:

- **Claude Code:**
  - hook input fields (`transcript_path`, `session_id`, `hook_event_name`, `cwd`);
  - whether `SessionStart` stdout is added to context;
  - `@~/...` imports in `~/.claude/CLAUDE.md`;
  - `CLAUDECODE=1` in tool shells.
- **Codex:**
  - rollout location `~/.codex/sessions/**/rollout-*.jsonl` and `session_meta.cwd`;
  - the memory stores' layout (`memories/` and `memories_v2/`, their
    `rollout_summaries/` and the summary header), seen with 0.169.0 and
    undocumented;
  - whether `~/.codex/AGENTS.md` is read globally;
  - the skills directory;
  - `shell_environment_policy.set`.
- **Hermes:** skills directory and MCP config keys.
- **Antigravity:** reads `~/.gemini/GEMINI.md`.
