---
type: Fact
title: Codex records each thread's memory eligibility in state_5.sqlite threads.memory_mode
description: Per-thread memory_mode (default 'enabled'; 'polluted' for chats with external context) lives in an internal SQLite table, not in hook input or the rollout
status: stable
resources: [internal/extract/import.go]
generated: {by: claude-code, at: "2026-11-28T08:40:30Z", commit: 3279f236486e}
verified:
  - by: claude-code
    at: "2026-11-28T08:40:30Z"
    result: confirmed
    rev: 1
    commit: 3279f236486e
    evidence: sqlite3 schema of state_5.sqlite and strings of the codex 0.169.0 binary on 2026-11-28; learn.chatgpt.com/docs/hooks and /docs/customization/memories
stale_after: "2027-02-26T08:40:30Z"
---
Codex CLI 0.169.0. Documented hook stdin carries session_id, transcript_path, cwd, hook_event_name and model, but no memory field, and rollout session_meta has no memory key. CODEX_HOME/state_5.sqlite has table threads with memory_mode TEXT NOT NULL DEFAULT 'enabled', keyed by thread id (the hook's session_id). The binary's SQL also sets and filters 'polluted', which matches memories.disable_on_external_context. The value a per-chat /memories opt-out writes was not observed (every local thread was 'enabled'). Undocumented and versioned by file name, so a reader must fail closed when the file, table, column or value is unknown.
