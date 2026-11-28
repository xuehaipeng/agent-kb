---
type: Fact
title: Rule count cap runs before the managed-file split, so subagents lose global rules
description: With >=40 project rules, Store.rules trims globals first; SubagentStart/MCP get none and SessionStart diagnostics report native 0
status: deprecated
resources:
  - internal/kb/rules.go
  - internal/kb/delivery.go
  - internal/kb/localstate.go
generated: {by: claude-code, at: "2026-11-28T05:07:23Z", commit: 697c7243712b}
verified:
  - by: claude-code
    at: "2026-11-28T05:07:23Z"
    result: confirmed
    rev: 1
    commit: 697c7243712b
    evidence: 'Reproduced with a temp hub and synthetic SubagentStart hook input at commit 697c724 (issue #11 analysis)'
stale_after: "2027-02-26T05:07:23Z"
---
Store.rules applies maxDeliveredRules (40) and drops global rules before project rules (rules.go cap block). planDeliveryRules only then removes rules the managed rules file holds (o.native), so when the cap already removed the globals, Delivery.Native is 0 and the globals are counted in omitted_by_count even though <claude config>/rules/kb.md (built separately from universalRules) still holds them. AgentDelivery (SubagentStart, rule refresh) and MCPInstructionsDelivery use the same capped Rules() with no native file, so Explore/Plan subagents and MCP clients receive no user-wide rules once a project has 40+ applicable rules. Reproduced in a temp hub at 697c724: 45 project rules + 2 unrestricted global rules -> SubagentStart context had 0 global lines, managed file had 2, status rules_delivery native=0 omitted_by_count=7.
