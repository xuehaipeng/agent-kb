---
type: Fact
title: 'Codex memory stores: dual-written session summaries share only thread_id; top-level aggregates exceed 200 KiB'
description: In Codex 0.169.0 a session summarised in both memory stores gets another file name and other text; only thread_id pairs the copies
status: stable
resources: [internal/extract/codexmemory.go]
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
  - by: claude-code
    at: "2026-11-28T15:54:26Z"
    result: confirmed
    rev: 3
    commit: 9f01da34de71
    evidence: header-only scan of the local ~/.codex stores on 2026-11-28 (thread_id/updated_at per file, cmp of same-name pairs) and a dry run of kb extract --scan codex-memory against them
stale_after: "2027-02-26T15:54:26Z"
revision: 3
updated: {by: claude-code, at: "2026-11-28T15:54:26Z", rev: 3, commit: 9f01da34de71, evidence: 'kb now imports the per-session summaries (codexmemory.go); the old note that MemorySources reads only memories/*.md no longer holds, and the import design is in the architecture doc'}
---
Observed with Codex CLI 0.169.0 on 2026-11-28 (undocumented generated state; vendor docs name only memories/ vs memories_v2/ and memories.version / memories.dual_write). Local counts: 244 summaries in memories/rollout_summaries and 92 in memories_v2/rollout_summaries, for 253 threads; sizes 0.5-21 KB; 48 of 336 omit git_branch. Under dual write 83 threads have a summary in both stores, but only 10 of those share a file name and none is byte-identical: v2 writes a shorter text under its own slug, while updated_at matched in 80 of the 83 pairs. So neither file name nor content hash pairs the copies; thread_id does. v1's top level also holds MEMORY.md (~450 KB), raw_memories.md (~1.1 MB) and memory_summary.md; v2's top level only memory_summary.md. Both stores contain their own .git directory (Codex internal). 44 of the 253 threads ran in directories kb cannot tie to a project: 21 directories were removed worktrees under <repo>/.claude/worktrees, 3 were directories outside any repository. How kb imports the stores is in docs/ARCHITECTURE.md §2.10.
