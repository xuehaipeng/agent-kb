package kb

import (
	"fmt"
	"sort"
	"strings"

	"github.com/xuehaipeng/agent-kb/internal/okf"
)

// Rules are always-on entries (conventions by default): unlike facts and
// learnings, which agents pull with kb search, rules are pushed into every
// session, because a rule that must be searched for is not followed.
// Only evidence-backed rules are delivered; unverified ones wait as pending
// so one agent's guess does not steer every other agent.

const maxDeliveredRules = 40

// RuleSet is what applies in a scope.
type RuleSet struct {
	Project string
	Scope   string  // human description of the scope the rules were selected for
	All     bool    // all-project inspection rather than what applies here
	Scoped  []*Node // project rules (repo mode: all rules), grouped by project
	Global  []*Node // global rules that apply here, core rules first
	Pending []*Node // unverified or disputed rules in scope, not delivered
	Omitted int     // trusted rules left out by the size cap
	// CoreOmitted counts the core rules among Omitted: the core alone did
	// not fit, which every rendering says rather than hiding it.
	CoreOmitted int
	// Conditional rules apply only when matching files are worked on. They
	// are trusted and in scope, but never part of always-on delivery.
	Conditional     []*Node
	ShowConditional bool // list them (inspection) instead of counting them
}

// Applicable counts the trusted rules in scope, including those the size cap
// left out of the rendered list.
func (r RuleSet) Applicable() int { return len(r.Scoped) + len(r.Global) + r.Omitted }

// Empty reports whether there is nothing to deliver or confirm.
func (r RuleSet) Empty() bool { return len(r.Scoped)+len(r.Global)+len(r.Pending) == 0 }

// IsCore reports whether n is a core rule: a global rule marked `core`.
// Core rules are the user-wide rules that give way last when a delivery has
// to leave rules out (see capRules and planDelivery). The mark means
// nothing on any other entry.
func IsCore(n *Node) bool { return n.Project == GlobalProject && n.Meta().Core }

// splitCore splits rules ordered core first into the core rules and the rest.
func splitCore(xs []*Node) (core, rest []*Node) {
	i := 0
	for i < len(xs) && IsCore(xs[i]) {
		i++
	}
	return xs[:i:i], xs[i:]
}

// capRules keeps at most limit rules. What gives way, from the end of each
// group: global rules that are not core, then project rules, then core
// rules, which are left out only when the core alone does not fit.
func capRules(rs RuleSet, limit int) RuleSet {
	over := len(rs.Scoped) + len(rs.Global) - limit
	if limit <= 0 || over <= 0 {
		return rs
	}
	rs.Omitted += over
	cut := func(xs []*Node) []*Node {
		n := min(over, len(xs))
		over -= n
		return xs[:len(xs)-n]
	}
	core, rest := splitCore(rs.Global)
	rest = cut(rest)
	rs.Scoped = cut(rs.Scoped)
	kept := cut(core)
	rs.CoreOmitted += len(core) - len(kept)
	rs.Global = append(append(make([]*Node, 0, len(kept)+len(rest)), kept...), rest...)
	return rs
}

// RenderCoreRules lists the core rules and says how many of those that
// apply here reach a session and a subagent, so a core that no longer fits
// is visible to the user instead of being trimmed in silence.
func (s *Store) RenderCoreRules(me Actor) string {
	if !s.Hub {
		return "core rules are global rules, and a repository bundle has no global scope\n"
	}
	nodes, err := s.Nodes()
	if err != nil {
		return ""
	}
	sup := s.supersededIndex()
	var core []*Node
	for _, n := range nodes {
		if IsCore(n) && s.Cfg.AlwaysOn(n.TypeKey) && !Conditional(n.Meta()) && s.TrustStatic(n, sup).State != StateDeprecated {
			core = append(core, n)
		}
	}
	if len(core) == 0 {
		return "no core rules. Mark the user-wide rules every session must keep, even when a project has many rules of its own: kb rules core <id>... ('kb rules -p global' lists the global rules)\n"
	}
	sort.Slice(core, func(i, j int) bool { return core[i].ID < core[j].ID })
	var b strings.Builder
	b.WriteString("Core rules (the last to be left out when a delivery cannot hold every rule that applies):\n")
	isCore := map[string]bool{}
	for _, n := range core {
		isCore[n.ID] = true
		fmt.Fprintf(&b, "- %s [%s]", ruleText(n), n.ID)
		if ps := n.Meta().Projects; len(ps) > 0 {
			fmt.Fprintf(&b, " (only for %s)", strings.Join(ps, ", "))
		}
		if t := s.TrustStatic(n, sup); !t.Trusted() {
			fmt.Fprintf(&b, " (%s: not delivered until confirmed)", t.State)
		}
		b.WriteString("\n")
	}
	ss, err := s.SessionStartDelivery(me)
	if err != nil || ss.Core == 0 {
		fmt.Fprintf(&b, "none of them applies here (%s)\n", ss.Scope)
		return b.String()
	}
	native := 0
	for _, id := range ss.NativeIDs {
		if isCore[id] {
			native++
		}
	}
	fmt.Fprintf(&b, "here (%s): session start delivers %d of the %d that apply", ss.Scope, ss.Core-ss.CoreOmitted, ss.Core)
	if native > 0 {
		fmt.Fprintf(&b, " (%d through Claude Code's managed rules file)", native)
	}
	if sub, err := s.AgentDelivery(SurfaceSubagentStart); err == nil {
		fmt.Fprintf(&b, "; each subagent gets %d", sub.Core-sub.CoreOmitted)
		if sub.CoreOmitted > ss.CoreOmitted {
			ss.CoreOmitted = sub.CoreOmitted
		}
	}
	b.WriteString("\n")
	if ss.CoreOmitted > 0 {
		b.WriteString("the core alone does not fit: shorten these rules or mark fewer as core (kb rules core --remove <id>)\n")
	}
	return b.String()
}

// ChangeHook, when set, runs after a rule (always-on entry) changes, so
// installers can refresh the rule blocks in agents' instruction files.
var ChangeHook func(s *Store)

// ruleScope selects the rules that apply, which is narrower than the
// discovery scope of search/status/review: a rule is an instruction, so one
// project's rule must never reach a session working elsewhere.
//
//   - repo mode: every rule of the bundle;
//   - all: every rule of every project (inspection, not delivery);
//   - projects given: those projects' rules plus the global rules that apply
//     to them ("global" itself selects the rules that apply everywhere);
//   - otherwise the current project, or outside any project only the global
//     rules without a `projects:` restriction.
func (s *Store) ruleScope(projects []string, all bool) (func(*Node) bool, string) {
	if !s.Hub {
		return func(*Node) bool { return true }, "repository"
	}
	if all {
		return func(*Node) bool { return true }, "all projects"
	}
	want := map[string]bool{}
	var named []string
	for _, p := range projects {
		if !want[p] {
			want[p] = true
			if p != GlobalProject {
				named = append(named, p)
			}
		}
	}
	if len(want) == 0 && s.Project != "" {
		want[s.Project] = true
		named = []string{s.Project}
	}
	scope := "global only"
	if len(named) > 0 {
		scope = strings.Join(named, ", ") + " + global"
	}
	return func(n *Node) bool {
		if n.Project != GlobalProject {
			return want[n.Project]
		}
		ps := n.Meta().Projects
		if len(ps) == 0 {
			return true
		}
		for _, p := range ps {
			if want[p] {
				return true
			}
		}
		return false
	}, scope
}

// Rules collects the rules that apply in the current scope (or to the given
// projects), capped at maxDeliveredRules: what 'kb rules' prints and the
// user-level Codex/Antigravity blocks hold. Push surfaces (hooks, MCP
// instructions, the managed rules file) start from AllRules instead and let
// planDelivery apply the same cap, after leaving out what the managed rules
// file already delivers.
func (s *Store) Rules(projects []string, all bool) (RuleSet, error) {
	return s.rules(projects, all, maxDeliveredRules)
}

// AllRules is Rules without the count cap, for listing what a cap left out.
func (s *Store) AllRules(projects []string, all bool) (RuleSet, error) {
	return s.rules(projects, all, 0)
}

func (s *Store) rules(projects []string, all bool, limit int) (RuleSet, error) {
	nodes, err := s.Nodes()
	if err != nil {
		return RuleSet{}, err
	}
	inScope, scope := s.ruleScope(projects, all)
	rs := RuleSet{Project: s.Project, Scope: scope, All: s.Hub && all}
	sup := s.supersededIndex()
	type ranked struct {
		n *Node
		w float64
	}
	var scoped, global []ranked
	for _, n := range nodes {
		if !s.Cfg.AlwaysOn(n.TypeKey) || !inScope(n) {
			continue
		}
		t := s.trust(n, sup, false)
		switch {
		case t.State == StateDeprecated:
			continue
		case !t.Trusted():
			rs.Pending = append(rs.Pending, n)
			continue
		}
		if Conditional(n.Meta()) {
			rs.Conditional = append(rs.Conditional, n)
			continue
		}
		r := ranked{n, trustWeight(t)}
		if n.Project == GlobalProject {
			global = append(global, r)
		} else {
			scoped = append(scoped, r)
		}
	}
	order := func(xs []ranked) []*Node {
		sort.SliceStable(xs, func(i, j int) bool {
			// Keep each project's rules together, the current project first.
			if pi, pj := xs[i].n.Project, xs[j].n.Project; pi != pj {
				if pi == s.Project || pj == s.Project {
					return pi == s.Project
				}
				return pi < pj
			}
			// Core rules lead the global group, so whatever trims from
			// the end reaches them last.
			if ci, cj := IsCore(xs[i].n), IsCore(xs[j].n); ci != cj {
				return ci
			}
			if xs[i].w != xs[j].w {
				return xs[i].w > xs[j].w
			}
			return strings.ToLower(xs[i].n.Meta().Title) < strings.ToLower(xs[j].n.Meta().Title)
		})
		out := make([]*Node, len(xs))
		for i, x := range xs {
			out[i] = x.n
		}
		return out
	}
	rs.Scoped, rs.Global = order(scoped), order(global)
	// Cap the total so always-on context stays small. Project rules outrank
	// global ones, except the core.
	rs = capRules(rs, limit)
	sort.Slice(rs.Pending, func(i, j int) bool { return rs.Pending[i].ID < rs.Pending[j].ID })
	sort.Slice(rs.Conditional, func(i, j int) bool { return rs.Conditional[i].ID < rs.Conditional[j].ID })
	rs.ShowConditional = limit == 0
	return rs, nil
}

// RulesForFiles returns the conditional rules in scope that apply to any of
// the given files (paths relative to the repository root).
func (s *Store) RulesForFiles(files []string, projects []string, all bool) ([]*Node, error) {
	rs, err := s.rules(projects, all, 0)
	if err != nil {
		return nil, err
	}
	var out []*Node
	for _, n := range rs.Conditional {
		for _, f := range files {
			if AppliesToFile(n.Meta().AppliesTo, f) {
				out = append(out, n)
				break
			}
		}
	}
	return out, nil
}

// RenderFileRules prints the conditional rules that apply to files. With
// several files, a rule may govern only some of them: each line then names
// the files it is for, so asking about two files at once never stretches a
// rule over both.
func (s *Store) RenderFileRules(rules []*Node, files []string) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	if len(files) > 1 {
		b.WriteString("Rules from kb for these files; each applies only to the files named after it (follow them for work on those files unless the user says otherwise):\n")
	} else {
		fmt.Fprintf(&b, "Rules from kb that apply to %s (follow them for this work unless the user says otherwise):\n", strings.Join(files, ", "))
	}
	for _, n := range rules {
		fmt.Fprintf(&b, "- %s [%s]", ruleText(n), n.ID)
		if len(files) > 1 {
			fmt.Fprintf(&b, " (only for %s)", strings.Join(FilesGoverned(n, files), ", "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// FilesGoverned returns the files, of those given, a conditional rule
// applies to.
func FilesGoverned(n *Node, files []string) []string {
	var out []string
	for _, f := range files {
		if AppliesToFile(n.Meta().AppliesTo, f) {
			out = append(out, f)
		}
	}
	return out
}

func ruleText(n *Node) string {
	m := n.Meta()
	text := m.Title
	if d := strings.TrimSpace(m.Description); d != "" && !strings.EqualFold(strings.TrimRight(d, "."), strings.TrimRight(text, ".")) {
		text += " - " + d
	}
	return oneLine(text, 220)
}

func appliesNote(a *okf.Applicability) string {
	note := "when working on " + strings.Join(a.Paths, ", ")
	if a.Base != "" {
		note += " under " + a.Base + "/"
	}
	return note
}

// RenderRules prints rules compactly for an agent's context. Each line is
// the rule (title, plus description when it adds something) and its id.
func (s *Store) RenderRules(rs RuleSet, withPending bool) string {
	var b strings.Builder
	if len(rs.Scoped)+len(rs.Global) > 0 {
		b.WriteString("Rules from kb (shared by the user and other agents; follow them unless the user says otherwise):\n")
	}
	// Inspection ('kb rules --all', '--all-rules') says which rules are
	// core; what agents are handed does not need the label.
	inspect := rs.All || rs.ShowConditional
	line := func(n *Node) {
		m := n.Meta()
		text := ruleText(n)
		only := ""
		if rs.All && n.Project == GlobalProject && len(m.Projects) > 0 {
			only = " (only for " + strings.Join(m.Projects, ", ") + ")"
		}
		if inspect && IsCore(n) {
			only += " (core)"
		}
		fmt.Fprintf(&b, "- %s [%s]%s\n", text, n.ID, only)
	}
	prev := ""
	for _, n := range rs.Scoped {
		if s.Hub && n.Project != prev {
			fmt.Fprintf(&b, "%s:\n", n.Project)
			prev = n.Project
		}
		line(n)
	}
	if len(rs.Global) > 0 {
		if s.Hub {
			b.WriteString("global:\n")
		}
		for _, n := range rs.Global {
			line(n)
		}
	}
	if rs.Omitted > 0 {
		fmt.Fprintf(&b, "(+%d more rule(s) apply here but were left out to keep this short: kb rules --all-rules)\n", rs.Omitted)
	}
	if rs.CoreOmitted > 0 {
		fmt.Fprintf(&b, "(%d of them are core rules the user wants applied everywhere: read them with kb rules --all-rules and follow them too)\n", rs.CoreOmitted)
	}
	// Conditional rules are named, not delivered: they apply only to
	// matching files and would otherwise act as always-on rules.
	if n := len(rs.Conditional); n > 0 {
		if rs.ShowConditional {
			b.WriteString("Conditional rules (not delivered at session start; they apply only to matching files):\n")
			for _, c := range rs.Conditional {
				fmt.Fprintf(&b, "- %s [%s] (%s)\n", ruleText(c), c.ID, appliesNote(c.Meta().AppliesTo))
			}
		} else {
			fmt.Fprintf(&b, "(+%d rule(s) apply only to particular files: kb rules -f <path> before working on a file)\n", n)
		}
	}
	if withPending && len(rs.Pending) > 0 {
		b.WriteString("Proposed rules awaiting confirmation (not applied; confirm with 'kb verify <id> --confirm -e \"<why>\"' or retire with 'kb deprecate'):\n")
		for _, n := range rs.Pending {
			fmt.Fprintf(&b, "- %s [%s]\n", oneLine(n.Meta().Title, 160), n.ID)
		}
	}
	return b.String()
}

// GlobalRulesText renders the rules that apply everywhere (for user-level
// instruction files that cannot run commands, such as ~/.codex/AGENTS.md).
// Those files are read in every repository, so project rules and global rules
// restricted to some projects (--for) stay out. Repo mode returns the
// bundle's rules.
func (s *Store) GlobalRulesText() string {
	var rs RuleSet
	var err error
	if s.Hub {
		rs, err = s.Rules([]string{GlobalProject}, false)
		rs.Scoped, rs.Project = nil, ""
	} else {
		rs, err = s.Rules(nil, false)
	}
	if err != nil {
		return ""
	}
	rs.Pending = nil
	return s.RenderRules(rs, false)
}
