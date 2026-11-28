---
type: Fact
title: Codex forks point at the parent rollout instead of copying its items
description: A forked rollout's session_meta has forked_from_id and history_base {thread_id, end_byte_offset, end_ordinal_exclusive}; the parent's items are not repeated in it
status: stable
resources: [internal/extract/extract.go]
generated: {by: claude-code, at: "2026-11-28T08:40:30Z", commit: 3279f236486e}
verified:
  - by: claude-code
    at: "2026-11-28T08:40:30Z"
    result: confirmed
    rev: 1
    commit: 3279f236486e
    evidence: inspected session_meta and item counts of local Codex rollouts on 2026-11-28
stale_after: "2027-02-26T08:40:30Z"
---
Seen in local Codex 0.169.0 forks with history_mode 'paginated': for example forked_from_ordinal_exclusive 67 with only 14 response_items in the fork. Reading a Codex fork from offset 0 therefore does not resend the parent's turns, but the fork's turns arrive without the parent's context unless history_base is followed. One older fork had forked_from_id but no history_base; whether it copied is unknown. Claude Code differs: its forks copy the messages (see the fact on copied transcript messages).
