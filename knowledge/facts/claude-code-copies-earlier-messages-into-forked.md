---
type: Fact
title: Claude Code copies earlier messages into forked or continued transcripts with their original uuid
description: A transcript can start with a verbatim copy of another session's messages; copied lines keep their uuid, so extract's path+offset checkpoint re-reads them
status: stable
resources: [internal/extract/extract.go]
generated: {by: claude-code, at: "2026-11-28T08:40:30Z", commit: 3279f236486e}
verified:
  - by: claude-code
    at: "2026-11-28T08:40:30Z"
    result: confirmed
    rev: 1
    commit: 3279f236486e
    evidence: scanned local Claude Code transcripts on 2026-11-28 (counts only); code.claude.com/docs/en/sessions; extract.go statePath/saveState
stale_after: "2027-02-26T08:40:30Z"
---
Claude Code 2.1.x. The sessions doc says /branch and --fork-session copy the conversation up to the branch point into a new session ID, and /cd relocates a transcript to another project directory. A scan of 653 local transcripts found 63 that begin with lines already present in an earlier transcript (62 as one leading block). Every repeated line kept its message uuid, 98% kept the original sessionId, and repeated lines were 44% of all transcript bytes. extract keys its state by absolute path plus byte offset (statePath, saveState), so a copy at a new path is read from offset 0 and its copied prefix goes to the model again. Tracking covered messages by uuid would skip copies exactly and cannot collide with an unrelated session; the docs call the format internal, so fall back to offsets for lines without a uuid.
