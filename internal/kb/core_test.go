package kb

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xuehaipeng/agent-kb/internal/okf"
)

// coreFixture is a project with more rules than any delivery holds: 45
// project rules, two core global rules that apply everywhere (one added
// core, one marked later), a core global rule restricted to the project, a
// core global rule for another project, and a global rule that is not core.
func coreFixture(t *testing.T) (s *Store, repo string, added, marked, restricted, elsewhere, plain *Node) {
	t.Helper()
	newHub(t)
	repo = newCodeRepo(t, "git@github.com:AtlasCloudTeam/aiproxy.git")
	s = openAt(t, repo)
	for i := 0; i < 45; i++ {
		addRule(t, s, fmt.Sprintf("Project rule %02d about module %02d", i, i), "", "user said so")
	}
	add := func(title string, core bool, projects ...string) *Node {
		t.Helper()
		r, err := s.Add(AddInput{Type: "rule", Title: title, Description: "the user wants it everywhere", Project: GlobalProject, Projects: projects, Evidence: "user said so", Actor: claude, Force: true, Core: core})
		if err != nil {
			t.Fatal(err)
		}
		return r.Node
	}
	added = add("Answer in the language the user writes in", true)
	marked = add("Never push without asking", false)
	if _, changed, err := s.SetCore(marked.ID, true, "the user said so", claude); err != nil || !changed {
		t.Fatalf("SetCore: %v changed=%v", err, changed)
	}
	restricted = add("Only for aiproxy: keep the gateway stateless", true, "aiproxy")
	elsewhere = add("Only for kubedl: use volcano queues", true, "kubedl")
	plain = add("Prefer short commit subjects", false)
	return s, repo, added, marked, restricted, elsewhere, plain
}

func hasID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// Core rules are the last to give way, on every surface: they survive a
// project whose own rules fill the cap, where any other global rule is
// dropped first, as before.
func TestCoreRulesSurviveTheCapOnEverySurface(t *testing.T) {
	s, _, added, marked, restricted, elsewhere, plain := coreFixture(t)
	const applicable = 45 + 4 // the kubedl rule does not apply here
	core := []*Node{added, marked, restricted}

	// kb rules: 40 rules, the core among them; the plain global rule and
	// the last project rules give way.
	rs, err := s.Rules(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	got := ids(append(append([]*Node{}, rs.Scoped...), rs.Global...))
	if len(got) != maxDeliveredRules || rs.Omitted != applicable-maxDeliveredRules || rs.CoreOmitted != 0 || len(rs.Scoped) != maxDeliveredRules-3 {
		t.Fatalf("kb rules: %d rules, omitted %d (core %d), %d project rules", len(got), rs.Omitted, rs.CoreOmitted, len(rs.Scoped))
	}
	for _, n := range core {
		if !hasID(got, n.ID) {
			t.Errorf("kb rules dropped core rule %s", n.ID)
		}
	}
	if hasID(got, plain.ID) || hasID(got, elsewhere.ID) {
		t.Fatalf("kb rules kept a rule that should give way or does not apply: %v", got)
	}
	if rs.Global[0].ID != marked.ID && rs.Global[0].ID != added.ID {
		t.Fatalf("core rules lead the global group: %v", ids(rs.Global))
	}

	// Every push surface plans from the same policy.
	ss, _ := s.SessionStartDelivery(claude)
	sub, _ := s.AgentDelivery(SurfaceSubagentStart)
	md, _ := s.MCPInstructionsDelivery("BASE.")
	for _, d := range []Delivery{ss, sub, md} {
		if d.Applicable != applicable || d.Core != 3 || d.CoreOmitted != 0 || d.Rendered != maxDeliveredRules || d.OmittedByCount != applicable-maxDeliveredRules {
			t.Errorf("%s accounting: %+v", d.Surface, d)
		}
		for _, n := range core {
			if !hasID(d.IDs, n.ID) || !strings.Contains(d.Text, n.Meta().Title) {
				t.Errorf("%s dropped core rule %s", d.Surface, n.ID)
			}
		}
		if strings.Contains(d.Text, plain.Meta().Title) || strings.Contains(d.Text, "(core)") || strings.Contains(d.Text, "core rules the user wants") {
			t.Errorf("%s payload:\n%s", d.Surface, d.Text)
		}
	}
	if !strings.Contains(sub.Text, added.Meta().Title) {
		t.Fatalf("a subagent (Explore, Plan) loads no instruction file: it must get the core in its context:\n%s", sub.Text)
	}

	// The files read in every repository hold the rules that apply
	// everywhere, core first.
	for name, text := range map[string]string{"user-level block": s.GlobalRulesText(), "managed rules file": s.NativeRulesText()} {
		for _, n := range []*Node{added, marked, plain} {
			if !strings.Contains(text, n.Meta().Title) {
				t.Errorf("%s lacks %q:\n%s", name, n.Meta().Title, text)
			}
		}
		if strings.Contains(text, restricted.Meta().Title) || strings.Contains(text, elsewhere.Meta().Title) {
			t.Errorf("%s holds a restricted rule:\n%s", name, text)
		}
		if strings.Index(text, plain.Meta().Title) < strings.Index(text, added.Meta().Title) {
			t.Errorf("%s: core rules come first:\n%s", name, text)
		}
	}

	// Inspection labels the core; status reports it.
	all, _ := s.AllRules(nil, false)
	if out := s.RenderRules(all, false); strings.Count(out, "(core)") != 3 {
		t.Fatalf("kb rules --all-rules should label the 3 core rules:\n%s", out)
	}
	st, _ := s.StatusFor(StatusOptions{Me: claude})
	if st.Rules != applicable || st.Delivery == nil || st.Delivery.Core != 3 || st.Delivery.CoreOmitted != 0 || strings.Contains(RenderStatus(st), "core rule(s) do not fit") {
		t.Fatalf("status: rules=%d delivery=%+v", st.Rules, st.Delivery)
	}
	if out := s.RenderCoreRules(claude); !strings.Contains(out, "here (aiproxy + global): session start delivers 3 of the 3 that apply; each subagent gets 3") || !strings.Contains(out, elsewhere.ID+"] (only for kubedl)") || strings.Contains(out, plain.ID) {
		t.Fatalf("kb rules core:\n%s", out)
	}
}

// Rules the managed rules file delivers never enter the payload, so they
// take none of its rule slots and are reported as delivered by the file,
// not as omitted. Before, the count cap ran first: with 40+ project rules
// it removed the universal rules, and status said they were left out.
func TestManagedFileRulesTakeNoSlots(t *testing.T) {
	s, _, added, marked, restricted, _, plain := coreFixture(t)
	all, err := s.AllRules(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	native := map[string]bool{added.ID: true, marked.ID: true, plain.ID: true}
	d := s.planDelivery(SurfaceSessionStart, SessionStartBudget, "", all, nil, planOpts{native: native})
	if d.Native != 3 || d.Applicable != 49 || d.Core != 3 || d.CoreOmitted != 0 || d.Rendered != maxDeliveredRules || d.OmittedByCount != 46-maxDeliveredRules || d.OmittedBySize != 0 {
		t.Fatalf("plan with the managed file: %+v", d)
	}
	if !hasID(d.IDs, restricted.ID) || hasID(d.IDs, added.ID) || hasID(d.IDs, plain.ID) {
		t.Fatalf("payload: %v", d.IDs)
	}

	// Without core rules the same holds for ordinary global rules: the
	// file's rules are counted as native whatever the project holds.
	newHub(t)
	repo := newCodeRepo(t, "git@github.com:AtlasCloudTeam/aiproxy.git")
	s = openAt(t, repo)
	for i := 0; i < 45; i++ {
		addRule(t, s, fmt.Sprintf("Project rule %02d", i), "", "user said so")
	}
	a := addRule(t, s, "Global rule alpha", GlobalProject, "user said so")
	b := addRule(t, s, "Global rule beta", GlobalProject, "user said so")
	all, _ = s.AllRules(nil, false)
	d = s.planDelivery(SurfaceSessionStart, SessionStartBudget, "", all, nil, planOpts{native: map[string]bool{a.ID: true, b.ID: true}})
	if d.Native != 2 || d.OmittedByCount != 5 || d.Rendered != maxDeliveredRules || d.Core != 0 {
		t.Fatalf("plan: %+v", d)
	}
}

// When the core alone does not fit, nothing pretends it was delivered: the
// payload says core rules were left out and status asks for a choice.
func TestCoreThatDoesNotFitIsReported(t *testing.T) {
	newHub(t)
	repo := newCodeRepo(t, "git@github.com:AtlasCloudTeam/aiproxy.git")
	s := openAt(t, repo)
	addRule(t, s, "Use pnpm, never npm", "", "user said so")
	for i := 0; i < 45; i++ {
		_, err := s.Add(AddInput{Type: "rule", Title: fmt.Sprintf("Core rule %02d: %s", i, strings.Repeat("always keep this user-wide preference in mind ", 4)), Description: "core", Project: GlobalProject, Evidence: "user said so", Actor: claude, Force: true, Core: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 46 rules for 40 slots: the project rule gives way before any core
	// rule, then the last five core rules.
	rs, _ := s.Rules(nil, false)
	if rs.Omitted != 6 || rs.CoreOmitted != 5 || len(rs.Scoped) != 0 || len(rs.Global) != maxDeliveredRules {
		t.Fatalf("count cap: omitted %d (core %d), scoped %d, global %d", rs.Omitted, rs.CoreOmitted, len(rs.Scoped), len(rs.Global))
	}
	if out := s.RenderRules(rs, false); !strings.Contains(out, "(+6 more rule(s) apply here") || !strings.Contains(out, "(5 of them are core rules the user wants applied everywhere") {
		t.Fatalf("kb rules must say core rules were left out:\n%s", out)
	}
	d, _ := s.SessionStartDelivery(claude)
	if d.Size > SessionStartBudget || d.OmittedBySize == 0 || d.Core != 45 || d.CoreOmitted != 45-(d.Rendered) || !strings.Contains(d.Text, fmt.Sprintf("(%d of them are core rules", d.CoreOmitted)) {
		t.Fatalf("session start: %+v\n%s", d, d.Text)
	}
	st, _ := s.StatusFor(StatusOptions{Me: claude})
	if out := RenderStatus(st); !strings.Contains(out, fmt.Sprintf("; %d of the 45 core rule(s) do not fit session start either", d.CoreOmitted)) {
		t.Fatalf("status:\n%s", out)
	}
	if out := s.RenderCoreRules(claude); !strings.Contains(out, "the core alone does not fit") {
		t.Fatalf("kb rules core:\n%s", out)
	}
}

// The core mark is a delivery priority, not content: setting it keeps the
// revision, the trust and the deadline, and only global rules that are
// delivered at session start can carry it.
func TestSetCore(t *testing.T) {
	newHub(t)
	repo := newCodeRepo(t, "git@github.com:AtlasCloudTeam/aiproxy.git")
	s := openAt(t, repo)
	rule := addRule(t, s, "Write commit messages in English", GlobalProject, "user said so")
	before := s.Trust(rule)
	digest := s.RuleDigest()
	n, changed, err := s.SetCore(rule.ID, true, "the user said so", claude)
	if err != nil || !changed {
		t.Fatalf("SetCore: %v changed=%v", err, changed)
	}
	if m := n.Meta(); !m.Core || m.Rev() != 1 || m.StaleAfter != rule.Meta().StaleAfter {
		t.Fatalf("meta after marking: core=%v rev=%d stale_after=%q", m.Core, m.Rev(), m.StaleAfter)
	}
	if after := s.Trust(n); after.State != before.State || !after.Trusted() {
		t.Fatalf("trust changed: %s -> %s", before.State, after.State)
	}
	raw, _ := os.ReadFile(n.Path)
	if !strings.Contains(string(raw), "\ncore: true\n") {
		t.Fatalf("file:\n%s", raw)
	}
	logData, _ := os.ReadFile(s.Dir + "/log.md")
	if !strings.Contains(string(logData), "core "+rule.ID+" by claude-code") || !strings.Contains(string(logData), "marked core: the user said so") {
		t.Fatalf("log:\n%s", logData)
	}
	if s.RuleDigest() == digest {
		t.Fatal("marking a rule core changes what a capped delivery holds: the rule digest must change")
	}
	if !strings.Contains(s.RenderNode(n), "core rule:") {
		t.Fatalf("kb show:\n%s", s.RenderNode(n))
	}
	if _, changed, err := s.SetCore(rule.ID, true, "", claude); err != nil || changed {
		t.Fatalf("marking twice: %v changed=%v", err, changed)
	}
	n, changed, err = s.SetCore(rule.ID, false, "", claude)
	if err != nil || !changed || n.Meta().Core || n.Doc.Has("core") || s.RuleDigest() != digest {
		t.Fatalf("remove: %v changed=%v core=%v", err, changed, n.Meta().Core)
	}

	// What cannot be core, and says why.
	project := addRule(t, s, "Use pnpm, never npm", "", "user said so")
	fact, err := s.Add(AddInput{Type: "fact", Title: "The gateway is stateless", Description: "no session state", Project: GlobalProject, Evidence: "read the code", Actor: claude, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	cond, err := s.Add(AddInput{Type: "rule", Title: "Use strict TypeScript", Description: "no any", Project: GlobalProject, Evidence: "user said so", Actor: claude, Force: true, AppliesTo: &okf.Applicability{Paths: []string{"**/*.ts"}}})
	if err != nil {
		t.Fatal(err)
	}
	gone := addRule(t, s, "Use yarn", GlobalProject, "user said so")
	if _, err := s.Deprecate(gone.ID, "replaced by pnpm", claude); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{project.ID: "only global rules", fact.Node.ID: "only rules", cond.Node.ID: "conditional", gone.ID: "deprecated"} {
		if _, _, err := s.SetCore(id, true, "", claude); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("SetCore(%s): %v, want %q", id, err, want)
		}
	}
	if _, err := s.Add(AddInput{Type: "rule", Title: "Project core", Description: "x", Evidence: "user said so", Actor: claude, Force: true, Core: true}); err == nil || !strings.Contains(err.Error(), "only global rules") {
		t.Fatalf("add a core project rule: %v", err)
	}
	if _, _, err := newRepo(t).SetCore("conventions/x", true, "", claude); err == nil {
		t.Fatal("a repository bundle has no core rules")
	}
	if _, _, err := s.SetCore(rule.ID, true, "", Actor{}); err == nil {
		t.Fatal("SetCore without an actor")
	}

	// A mark written by hand where it means nothing is reported by lint.
	p, _ := s.Get(project.ID)
	p.Doc.SetBool("core", true)
	if err := s.writeNode(p); err != nil {
		t.Fatal(err)
	}
	s.Invalidate()
	issues, err := s.Lint(LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, is := range issues {
		if strings.Contains(is.Msg, "'core' has no effect here") {
			found = true
		}
	}
	if !found {
		t.Fatalf("lint did not report the stray core mark: %+v", issues)
	}
	if rs, _ := s.Rules(nil, false); rs.Scoped[0].ID != project.ID || IsCore(rs.Scoped[0]) {
		t.Fatal("a stray mark on a project rule must not change its delivery")
	}
}
