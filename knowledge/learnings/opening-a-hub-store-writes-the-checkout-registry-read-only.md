---
type: Learning
title: Opening a hub store writes the checkout registry; read-only commands must use DiscoverReadOnly
description: 'kb.Discover in hub mode registers the current checkout (attachProject -> registerCheckout), and Store.Checkouts caches learned identities: both write .kb/registry files under a lock.'
tags: [read-only, registry]
status: stable
resources: [internal/kb/hub.go, internal/kb/store.go, internal/kb/baseline.go]
generated: {by: claude-code/claude-opus-5-5, at: "2026-11-28T16:03:46Z", commit: 9f01da34de71}
verified:
  - by: claude-code/claude-opus-5-5
    at: "2026-11-28T16:03:46Z"
    result: confirmed
    rev: 1
    commit: 9f01da34de71
    evidence: TestDoctorHub's read-only check from a never-seen repository fails when updateRegistry ignores readOnly (mutation-checked on 2026-11-29)
stale_after: "2026-12-28T16:03:46Z"
---
Any kb command that opens a hub from inside a repository it has not seen records that checkout in .kb/registry.json and checkouts.json (registerCheckout via updateRegistry), and Store.Checkouts saves identities it had to inspect. ForDir(dir) does the same for each directory it attaches. A command that must change nothing (kb doctor) opens the store with kb.DiscoverReadOnly: updateRegistry then applies the change to the in-memory registry only, and ForDir propagates the flag. Git calls that may refresh the index (git status) need --no-optional-locks for the same reason.
