# Knowledge log

Append-only record of changes made through `kb`. Newest last. Do not edit.

- [2026-11-08T05:42:13Z] add decisions/trust-state-is-derived-on-every-read-never-stored by claude-code - Trust state is derived on every read, never stored
- [2026-11-08T05:42:13Z] add decisions/search-scans-the-bundle-in-process-with-bm25-instead by claude-code - Search scans the bundle in-process with BM25 instead of a SQLite FTS5 cache
- [2026-11-08T05:42:13Z] add decisions/the-unverified-trust-state-replaces-an-inbox-staging-area by claude-code - The unverified trust state replaces an inbox staging area
- [2026-11-08T05:42:13Z] add decisions/cli-is-the-primary-agent-interface-mcp-is-stdio-only by claude-code - CLI is the primary agent interface; MCP is stdio-only and optional
- [2026-11-08T05:42:13Z] add conventions/bundle-writes-go-through-store-methods-that-hold-store-lock by claude-code - Bundle writes go through Store methods that hold Store.Lock()
- [2026-11-08T05:42:13Z] add facts/generated-index-files-do-not-depend-on-the-clock-or-git-head by claude-code - Generated index files do not depend on the clock or git HEAD
- [2026-11-08T10:33:19Z] add learnings/resolve-symlinks-before-comparing-paths-with-git-s-toplevel by claude-code - Resolve symlinks before comparing paths with git's toplevel
- [2026-11-08T13:56:16Z] add decisions/trust-is-derived-per-revision-an-author-s-evidence-makes by claude-code - Trust is derived per revision; an author's evidence makes an entry verified (supersedes decisions/trust-state-is-derived-on-every-read-never-stored)
- [2026-11-08T13:56:16Z] add decisions/writes-land-directly-in-the-typed-directory-evidence by claude-code - Writes land directly in the typed directory; evidence decides verified vs unverified (supersedes decisions/the-unverified-trust-state-replaces-an-inbox-staging…
- [2026-11-08T13:56:17Z] add decisions/knowledge-is-grouped-by-project-in-one-git-backed-hub by claude-code - Knowledge is grouped by project in one git-backed hub
- [2026-11-08T13:56:17Z] update conventions/bundle-writes-go-through-store-methods-that-hold-store-lock by claude-code - rev 2: Update/LinkProject added; recordChange now reindexes and autocommits
- [2026-11-08T13:56:17Z] verify facts/generated-index-files-do-not-depend-on-the-clock-or-git-head by claude-code - confirmed: IndexFiles uses TrustStatic; TestIndexDeterministic passes
- [2026-11-08T13:56:17Z] verify learnings/resolve-symlinks-before-comparing-paths-with-git-s-toplevel by claude-code - confirmed: Open() still resolves via realPath; kb tests open repos through a symlink
- [2026-11-08T13:56:17Z] verify decisions/search-scans-the-bundle-in-process-with-bm25-instead by claude-code - confirmed: internal/kb/search.go Search() scans Nodes() in-process, no cache
- [2026-11-08T13:56:17Z] verify decisions/cli-is-the-primary-agent-interface-mcp-is-stdio-only by claude-code - confirmed: internal/mcp is stdio-only (Serve on stdin/stdout); no listener
- [2026-11-08T15:28:51Z] deprecate decisions/trust-is-derived-per-revision-an-author-s-evidence-makes by claude-code - restates docs/ARCHITECTURE.md §2.2 Trust model; the doc is the source of truth
- [2026-11-08T15:28:51Z] deprecate decisions/knowledge-is-grouped-by-project-in-one-git-backed-hub by claude-code - restates docs/ARCHITECTURE.md §2.4 Multi-project hub
- [2026-11-08T15:28:51Z] deprecate decisions/search-scans-the-bundle-in-process-with-bm25-instead by claude-code - restates docs/ARCHITECTURE.md §2.5 Index
- [2026-11-08T15:28:51Z] deprecate decisions/writes-land-directly-in-the-typed-directory-evidence by claude-code - restates docs/ARCHITECTURE.md §2.6 Write path
- [2026-11-08T15:28:51Z] deprecate decisions/cli-is-the-primary-agent-interface-mcp-is-stdio-only by claude-code - restates docs/ARCHITECTURE.md §2.7 and README MCP section
- [2026-11-08T15:28:51Z] deprecate conventions/bundle-writes-go-through-store-methods-that-hold-store-lock by claude-code - restates AGENTS.md (always loaded): every mutation goes through a Store method holding Store.Lock()
- [2026-11-08T15:28:51Z] deprecate facts/generated-index-files-do-not-depend-on-the-clock-or-git-head by claude-code - restates AGENTS.md (always loaded): generated outputs must be deterministic, use TrustStatic
- [2026-11-08T15:29:29Z] verify learnings/resolve-symlinks-before-comparing-paths-with-git-s-toplevel by claude-code - confirmed: store.go Open() and gitFor() still resolve via realPath at HEAD; kb tests open repos through a symlink
- [2026-11-28T05:07:23Z] add facts/rule-count-cap-runs-before-the-managed-file-split-so by claude-code - Rule count cap runs before the managed-file split, so subagents lose global rules
- [2026-11-28T05:07:23Z] add facts/codex-memory-stores-per-session-rollout-summaries-carry by claude-code - Codex memory stores: per-session rollout_summaries carry thread_id/cwd; top-level aggregates exceed 200 KiB
- [2026-11-28T05:25:22Z] deprecate facts/rule-count-cap-runs-before-the-managed-file-split-so by claude-code - fixed: planDelivery now removes managed-file rules before the 40-rule cap, and core global rules give way last on every surface; documented in docs/ARCHITECTUR…
- [2026-11-28T08:40:30Z] add facts/claude-code-copies-earlier-messages-into-forked by claude-code - Claude Code copies earlier messages into forked or continued transcripts with their original uuid
- [2026-11-28T08:40:30Z] add facts/codex-records-each-thread-s-memory-eligibility-in-state-5 by claude-code - Codex records each thread's memory eligibility in state_5.sqlite threads.memory_mode
- [2026-11-28T08:40:30Z] add facts/codex-forks-point-at-the-parent-rollout-instead-of-copying by claude-code - Codex forks point at the parent rollout instead of copying its items
- [2026-11-28T13:11:46Z] update facts/codex-memory-stores-per-session-rollout-summaries-carry by claude-code - rev 2: header is plain key: value lines, and git_branch is optional (Codex review of PR #12)
- [2026-11-28T13:11:46Z] update facts/codex-records-each-thread-s-memory-eligibility-in-state-5 by claude-code - rev 2: the rollout header can carry an initial memory_mode; SQLite holds the current one (Codex review of PR #14)
- [2026-11-28T13:11:46Z] update facts/codex-forks-point-at-the-parent-rollout-instead-of-copying by claude-code - rev 2: forks without history_base copy the parent's messages (Codex review of PR #14)
- [2026-11-28T16:03:46Z] add learnings/opening-a-hub-store-writes-the-checkout-registry-read-only by claude-code/claude-opus-5-5 - Opening a hub store writes the checkout registry; read-only commands must use DiscoverReadOnly
- [2026-11-28T15:54:26Z] update facts/codex-memory-stores-per-session-rollout-summaries-carry by claude-code - rev 3: kb now imports the per-session summaries (codexmemory.go); the old note that MemorySources reads only memories/*.md no longer holds, and the import desi…
- [2026-11-28T15:54:38Z] verify facts/codex-forks-point-at-the-parent-rollout-instead-of-copying by claude-code - confirmed: rechecked session_meta of the 4 local Codex fork rollouts on 2026-11-28: the 0.169.0-alpha.11.1 and two 0.171.0-alpha.13 forks carry history_base, t…
- [2026-11-29T02:42:09Z] add facts/fetch-head-names-the-fetched-remote-by-its-url by claude-code/claude-opus-5-5 - FETCH_HEAD names the fetched remote by its URL with credentials, trailing slashes and .git removed
