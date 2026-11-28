---
type: Fact
title: Codex forks with history_base point at the parent rollout; forks without it copy the parent's messages
description: A fork whose session_meta has history_base {thread_id, end_byte_offset, end_ordinal_exclusive} does not repeat the parent's items; a fork without history_base can start with a verbatim copy of them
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
  - by: claude-code
    at: "2026-11-28T13:11:46Z"
    result: confirmed
    rev: 2
    commit: 5cf8fd121dd6
    evidence: 'compared the leading user/assistant messages of each local Codex fork with its parent rollout on 2026-11-28: 16 identical for the fork without history_base, 0 for one with it; the Codex review of PR #14 reported the same 16-message match'
  - by: claude-code
    at: "2026-11-28T15:54:38Z"
    result: confirmed
    rev: 2
    commit: 9f01da34de71
    evidence: 'rechecked session_meta of the 4 local Codex fork rollouts on 2026-11-28: the 0.169.0-alpha.11.1 and two 0.171.0-alpha.13 forks carry history_base, the 0.171.0-alpha.13.2 fork does not; the extract.go changes since (PR #13, Codex memory import) do not touch Codex fork handling'
stale_after: "2027-02-26T15:54:38Z"
revision: 2
updated: {by: claude-code, at: "2026-11-28T13:11:46Z", rev: 2, commit: 5cf8fd121dd6, evidence: 'forks without history_base copy the parent''s messages (Codex review of PR #14)'}
---
Local Codex rollouts, 2026-11-28. Forks with history_mode 'paginated' and a history_base (0.169 and 0.171 alphas) do not repeat the parent: one had forked_from_ordinal_exclusive 67 and only 14 response_items, and another shared no leading messages with its parent. A 0.171.0-alpha.13.2 fork with forked_from_id but no history_base began with its parent's first 16 user/assistant messages, identical in role and text (16 of its 18). So reading a Codex fork from offset 0 resends the parent's turns unless history_base is present. Codex message lines carry no per-message uuid, so de-duplicating copied Codex turns needs another key, such as forked_from_id with the copied count, or content hashes. Claude Code forks always copy (see the fact on copied transcript messages).
