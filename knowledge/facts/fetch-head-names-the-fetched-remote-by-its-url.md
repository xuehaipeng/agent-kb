---
type: Fact
title: FETCH_HEAD names the fetched remote by its URL with credentials, trailing slashes and .git removed
description: To tell which remote a FETCH_HEAD came from, normalize the configured URL the same way before comparing; FETCH_HEAD is rewritten by a fetch of any remote.
tags: [git, sync]
status: stable
resources: [internal/kb/doctor.go]
generated: {by: claude-code/claude-opus-5-5, at: "2026-11-29T02:42:09Z", commit: 5eeb506f65bc}
verified:
  - by: claude-code/claude-opus-5-5
    at: "2026-11-29T02:42:09Z"
    result: confirmed
    rev: 1
    commit: 5eeb506f65bc
    evidence: 'Observed with git 2.x: a bare remote hub.git fetched into FETCH_HEAD as ''.../hub''; TestDoctorReviewSync fails when the .git suffix is not stripped (mutation-checked 2026-11-29)'
stale_after: "2027-02-27T02:42:09Z"
---
Each FETCH_HEAD line ends "... branch 'main' of <url>". git writes <url> anonymized (no user:password@), without trailing slashes and without a trailing .git, so a remote configured as /x/hub.git appears as /x/hub. Every fetch rewrites the file, whichever remote it fetched, so its mtime alone is not the upstream's last fetch time. kb doctor counts it only when a line matches the upstream remote's normalized URL (fetchHeadURL), else falls back to the remote-tracking ref's reflog.
