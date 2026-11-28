---
type: Fact
title: 'Codex memory stores: per-session rollout_summaries carry thread_id/cwd; top-level aggregates exceed 200 KiB'
description: 'Both memories/ and memories_v2/ hold rollout_summaries/*.md opening with plain key: value lines (thread_id, updated_at, rollout_path, cwd, optional git_branch); v1 MEMORY.md/raw_memories.md are aggregates'
status: stable
resources: [internal/extract/import.go]
generated: {by: claude-code, at: "2026-11-28T05:07:23Z", commit: 697c7243712b}
verified:
  - by: claude-code
    at: "2026-11-28T05:07:23Z"
    result: confirmed
    rev: 1
    commit: 697c7243712b
    evidence: 'Inspected file names, sizes and frontmatter keys of the local Codex memory stores on 2026-11-28 (issue #11 analysis); vendor doc learn.chatgpt.com/docs/customization/memories'
  - by: claude-code
    at: "2026-11-28T13:11:46Z"
    result: confirmed
    rev: 2
    commit: 5cf8fd121dd6
    evidence: 'scanned 336 local rollout summaries on 2026-11-28: all open with key: value lines and no --- delimiter; 288 have git_branch, 48 do not'
stale_after: "2027-02-26T13:11:46Z"
revision: 2
updated: {by: claude-code, at: "2026-11-28T13:11:46Z", rev: 2, commit: 5cf8fd121dd6, evidence: 'header is plain key: value lines, and git_branch is optional (Codex review of PR #12)'}
---
Observed with Codex CLI 0.169.0 (layout is undocumented generated state; vendor docs name only memories/ vs memories_v2/ and memories.version / memories.dual_write). Each rollout_summaries/<timestamp>-<slug>.md opens with plain 'key: value' lines, not YAML frontmatter (no --- delimiters): thread_id, updated_at, rollout_path and cwd always, then git_branch when the session had one (48 of 336 local summaries omit it). A reader must parse that leading block and treat git_branch as optional. Observed sizes 0.5-21 KB, so per-session units fit the import cap and can be routed by cwd and deduplicated by thread_id (the same thread as the raw rollout that 'kb extract --scan codex' reads, and the same file name can appear in both v1 and v2 during dual write). v1's top level also has MEMORY.md (~450 KB), raw_memories.md (~1.1 MB) and memory_summary.md: aggregates derived from the same rollouts, above maxImportBytes (200 KiB), which import.go truncates before hashing. v2's top level had only memory_summary.md. Both stores contain their own .git directory (Codex internal). MemorySources only globs memories/*.md, so it reads the aggregates and never the per-session summaries or memories_v2.
