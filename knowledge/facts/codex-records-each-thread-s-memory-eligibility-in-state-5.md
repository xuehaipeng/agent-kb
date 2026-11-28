---
type: Fact
title: Codex keeps a thread's current memory eligibility in state_5.sqlite; the rollout header holds only its initial value
description: threads.memory_mode in state_5.sqlite is the current, mutable value; session_meta.memory_mode in the rollout is an optional initial value, absent when generation was on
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
  - by: claude-code
    at: "2026-11-28T13:11:46Z"
    result: confirmed
    rev: 2
    commit: 5cf8fd121dd6
    evidence: 'Codex review of PR #14 reproduced it in an isolated 0.169.0 profile (header ''disabled'' with generation off, absent with it on; thread/memoryMode/set changed SQLite, not the header); confirmed here that the 0.169.0 binary lists memory_mode among the session_meta fields and exposes thread/memoryMode/set'
stale_after: "2027-02-26T13:11:46Z"
revision: 2
updated: {by: claude-code, at: "2026-11-28T13:11:46Z", rev: 2, commit: 5cf8fd121dd6, evidence: 'the rollout header can carry an initial memory_mode; SQLite holds the current one (Codex review of PR #14)'}
---
Codex CLI 0.169.0. Documented hook stdin (session_id, transcript_path, cwd, hook_event_name, model) has no memory field. Eligibility is recorded in two undocumented places. (1) The rollout's session_meta.payload.memory_mode, written when the thread starts: 'disabled' in a profile with memory generation off, and absent when generation is on (no local rollout here has it). Changing the thread later through the app-server call thread/memoryMode/set does not rewrite that header, so it is only the initial value, and an absent header does not show that capture is allowed. (2) CODEX_HOME/state_5.sqlite, table threads, column memory_mode TEXT NOT NULL DEFAULT 'enabled', keyed by thread id (the hook's session_id): the current value, which thread/memoryMode/set updates. The binary's SQL also sets and filters 'polluted' for chats with external context (memories.disable_on_external_context). A reader should take the SQLite value, use a 'disabled' header only as a fallback refusal, and fail closed when the file, table, column or value is unknown; the file name is versioned.
