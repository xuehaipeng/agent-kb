package cli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/extract"
	"github.com/xuehaipeng/agent-kb/internal/install"
	"github.com/xuehaipeng/agent-kb/internal/kb"
)

func doctorJSON(t *testing.T) *doctorReport {
	t.Helper()
	out := must(t, "", "doctor", "--json")
	var r doctorReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("doctor --json: %v\n%s", err, out)
	}
	if r.Version != 1 { // the --json contract: bump it, and this test, together
		t.Fatalf("doctor --json version %d", r.Version)
	}
	return &r
}

func (r *doctorReport) agent(t *testing.T, name string) install.AgentHealth {
	t.Helper()
	for _, a := range r.Agents {
		if a.Agent == name {
			return a
		}
	}
	t.Fatalf("no agent %s in %+v", name, r.Agents)
	return install.AgentHealth{}
}

func (r *doctorReport) source(t *testing.T, agent, kind string) extract.SourceHealth {
	t.Helper()
	for _, s := range r.Sources {
		if s.Agent == agent && s.Kind == kind {
			return s
		}
	}
	t.Fatalf("no %s %s source in %+v", agent, kind, r.Sources)
	return extract.SourceHealth{}
}

// problem finds the problem whose message contains every part.
func (r *doctorReport) problem(parts ...string) *kb.Problem {
	for i, p := range r.Problems {
		ok := true
		for _, s := range parts {
			ok = ok && strings.Contains(p.Message, s)
		}
		if ok {
			return &r.Problems[i]
		}
	}
	return nil
}

func (r *doctorReport) dump() string {
	data, _ := json.MarshalIndent(r, "", "  ")
	return string(data)
}

// treeState records every file and directory under roots (size, mtime,
// mode), to prove a command wrote nothing there.
func treeState(roots ...string) map[string]string {
	m := map[string]string{}
	for _, r := range roots {
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if info, err := d.Info(); err == nil {
				m[p] = fmt.Sprintf("%d %d %v", info.Size(), info.ModTime().UnixNano(), info.Mode())
			}
			return nil
		})
	}
	return m
}

func sameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for p, v := range after {
		if before[p] != v {
			t.Errorf("doctor changed %s (%q -> %q)", p, before[p], v)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			t.Errorf("doctor removed %s", p)
		}
	}
}

func removeHook(t *testing.T, settings, event string) {
	t.Helper()
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	delete(root["hooks"].(map[string]any), event)
	data, _ = json.MarshalIndent(root, "", "  ")
	os.WriteFile(settings, data, 0o644)
}

func addHook(t *testing.T, settings, event string) {
	t.Helper()
	data, _ := os.ReadFile(settings)
	var root map[string]any
	json.Unmarshal(data, &root)
	hooks := root["hooks"].(map[string]any)
	hooks[event] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "kb hook claude"}}}}
	data, _ = json.MarshalIndent(root, "", "  ")
	os.WriteFile(settings, data, 0o644)
}

func TestDoctorHub(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	must(t, "", "install", "claude")
	hubDir := kb.RealPath(filepath.Join(home, ".kb"))
	claude := filepath.Join(home, ".claude")
	settings := filepath.Join(claude, "settings.json")

	r := doctorJSON(t)
	if r.Store.Mode != "hub" || r.Store.Project != "aiproxy" || r.Store.ProjectState != "exists" || r.Store.Dir != hubDir {
		t.Fatalf("store: %+v", r.Store)
	}
	// A hub without a remote is local-only: never "synchronized".
	if r.Sync.Mode != kb.SyncLocalOnly {
		t.Fatalf("sync: %+v", r.Sync)
	}
	if p := r.problem("no git remote", "not synchronized"); p == nil || !strings.Contains(p.Fix, "remote add origin") || !strings.Contains(p.Fix, "kb sync") {
		t.Fatalf("local-only problem: %+v\n%s", p, r.dump())
	}
	cl := r.agent(t, "claude-code")
	if !cl.Installed || cl.Capture != kb.CaptureFull || strings.Join(cl.Hooks, " ") != "PreCompact SessionEnd SessionStart SubagentStart" {
		t.Fatalf("claude: %+v", cl)
	}
	in := cl.Installations[0]
	if in.Scope != "user" || !in.Recorded || !in.ForThisStore || in.RecordedCapture != kb.CaptureFull || len(in.MissingHooks)+len(in.UnexpectedHooks) != 0 {
		t.Fatalf("claude installation: %+v", in)
	}
	for _, tp := range in.Templates {
		if tp.State != install.TemplateCurrent {
			t.Errorf("template %+v after a fresh install", tp)
		}
	}
	if a := r.agent(t, "codex"); a.Installed {
		t.Fatalf("codex was not installed: %+v", a)
	}

	// A hook the install recorded, removed by hand: reported as missing,
	// with what the sessions lose and the command that puts it back.
	removeHook(t, settings, "SessionEnd")
	r = doctorJSON(t)
	in = r.agent(t, "claude-code").Installations[0]
	if strings.Join(in.MissingHooks, ",") != "SessionEnd" || in.Capture != "partial" || r.agent(t, "claude-code").Capture != "partial" {
		t.Fatalf("missing hook: %+v", in)
	}
	p := r.problem("SessionEnd recorded by 'kb install' but missing", "not captured when they end")
	if p == nil || p.Fix != "kb install claude --global (keeps the recorded choices)" {
		t.Fatalf("missing-hook problem: %+v\n%s", p, r.dump())
	}
	must(t, "", "install", "claude", "--global")
	if r = doctorJSON(t); len(r.agent(t, "claude-code").Installations[0].MissingHooks) != 0 {
		t.Fatalf("the fix did not restore the hook: %+v", r.agent(t, "claude-code"))
	}

	// Template drift: the installed skill differs from the embedded one.
	skill := filepath.Join(claude, "skills", "kb", "SKILL.md")
	os.WriteFile(skill, []byte("edited by hand\n"), 0o644)
	r = doctorJSON(t)
	drifted := false
	for _, tp := range r.agent(t, "claude-code").Installations[0].Templates {
		drifted = drifted || (tp.Kind == "skill" && tp.State == install.TemplateDrifted)
	}
	if p := r.problem("skill", "differs from what this kb writes"); !drifted || p == nil || !strings.HasPrefix(p.Fix, "kb install claude --global") {
		t.Fatalf("skill drift: %+v\n%s", p, r.dump())
	}
	must(t, "", "install", "claude")
	if doctorJSON(t).problem("skill", "differs") != nil {
		t.Fatal("drift still reported after the fix")
	}

	// A session transcript of this project. With full capture its hooks
	// will read it; a recent one is not a problem yet.
	pdir := filepath.Join(claude, "projects", "-x-aiproxy")
	os.MkdirAll(pdir, 0o755)
	transcript := filepath.Join(pdir, "s1.jsonl")
	os.WriteFile(transcript, []byte(`{"type":"user","cwd":"`+repo+`","sessionId":"s1","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	r = doctorJSON(t)
	tr := r.source(t, "claude-code", "transcripts")
	if tr.Status != extract.StatusNeverScanned || tr.Capture != extract.CaptureHook || tr.Files != 1 || tr.NeverImported != 1 || r.problem("never read") != nil {
		t.Fatalf("recent transcript with hooks: %+v\n%s", tr, r.dump())
	}
	// Ended two days ago and never read, with no background run ever
	// logged: the hooks are not running.
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(transcript, old, old)
	r = doctorJSON(t)
	if p := r.problem("hooks are installed, but 1 transcript(s) never read", "no background extraction was ever recorded"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan claude --days ") {
		t.Fatalf("idle transcript: %+v\n%s", p, r.dump())
	}

	// Manual capture: the capture hooks go, and the transcripts are a
	// disabled source, not an up-to-date one.
	must(t, "", "install", "claude", "--capture", "manual")
	r = doctorJSON(t)
	cl = r.agent(t, "claude-code")
	if cl.Capture != kb.CaptureManual || cl.Installations[0].RecordedCapture != kb.CaptureManual || strings.Join(cl.Hooks, " ") != "SessionStart SubagentStart" {
		t.Fatalf("manual: %+v", cl)
	}
	tr = r.source(t, "claude-code", "transcripts")
	if tr.Status != extract.StatusDisabled || tr.Capture != extract.CaptureDisabled {
		t.Fatalf("manual transcripts: %+v", tr)
	}
	if p := r.problem("Claude Code sessions in aiproxy are not captured", "no PreCompact or SessionEnd hook"); p == nil || !strings.HasPrefix(p.Fix, "kb install claude --capture full") {
		t.Fatalf("manual problem: %+v\n%s", p, r.dump())
	}
	// A capture hook added back by hand while manual is recorded: sessions
	// are captured after all, and doctor says so.
	addHook(t, settings, "SessionEnd")
	r = doctorJSON(t)
	if in := r.agent(t, "claude-code").Installations[0]; strings.Join(in.UnexpectedHooks, ",") != "SessionEnd" {
		t.Fatalf("unexpected hook: %+v", in)
	}
	if p := r.problem("capture is recorded as manual, but these hooks capture sessions"); p == nil || !strings.Contains(p.Fix, "--capture manual") {
		t.Fatalf("unexpected-hook problem: %+v\n%s", p, r.dump())
	}
	must(t, "", "install", "claude", "--capture", "manual")

	// A source never scanned: Codex memory has no hook, only a scan.
	mem := filepath.Join(home, ".codex", "memories")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(mem, "notes.md"), []byte("- The staging cluster rejects images without a digest pin.\n"), 0o644)
	r = doctorJSON(t)
	cm := r.source(t, "codex", "memory")
	if cm.Status != extract.StatusNeverScanned || cm.Capture != extract.CaptureScheduled || cm.Files != 1 || cm.NeverImported != 1 || cm.Project != kb.GlobalProject {
		t.Fatalf("codex memory: %+v", cm)
	}
	if p := r.problem("never scanned: 1 file(s) never read"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan codex-memory") {
		t.Fatalf("never-scanned problem: %+v\n%s", p, r.dump())
	}
	if ct := r.source(t, "codex", "transcripts"); ct.Status != extract.StatusAbsent {
		t.Fatalf("codex transcripts: %+v", ct)
	}
	cmd, _ := fakeModel(t, base, "m", "[]")
	must(t, "", "extract", "--scan", "codex-memory", "--cmd", cmd)
	r = doctorJSON(t)
	if cm = r.source(t, "codex", "memory"); cm.Status != extract.StatusUpToDate || cm.Imported != 1 || cm.LastImport == "" {
		t.Fatalf("codex memory after the scan: %+v", cm)
	}
	// Once Codex writes session summaries, they are what is read: one unit
	// per session (a copy in the other store is read with it), routed to
	// the project the session ran in. The top-level file is an aggregate of
	// the same sessions, left out on purpose. A summary whose header names
	// no cwd is read by nothing: unsupported, not "up to date".
	summary := func(store, name, thread, cwd, text string) string {
		dir := filepath.Join(home, ".codex", store, "rollout_summaries")
		os.MkdirAll(dir, 0o755)
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("thread_id: "+thread+"\nupdated_at: 2026-11-28T10:00:00Z\nrollout_path: /r/"+thread+".jsonl\ncwd: "+cwd+"\n\n"+text+"\n"), 0o644)
		return p
	}
	ours := summary("memories", "2026-11-28-a.md", "t1", repo, "The aiproxy upstream retries need jitter, or they amplify throttling storms.")
	summary("memories_v2", "2026-11-28-a-v2.md", "t1", repo, "The aiproxy upstream retries need jitter, or they amplify throttling storms.")
	summary("memories", "2026-11-28-b.md", "t2", filepath.Join(base, "not-a-repo"), "A session outside any project.")
	os.WriteFile(filepath.Join(mem, "rollout_summaries", "bad.md"), []byte("thread_id: x\n"), 0o644)
	r = doctorJSON(t)
	cm = r.source(t, "codex", "memory")
	if cm.Adapter != "codex-session-summary" || cm.Status != extract.StatusUnsupported || cm.Unsupported != 1 || cm.Derived != 1 ||
		cm.Files != 1 || cm.NeverImported != 1 || cm.OutOfScope != 1 || cm.Project != "" {
		t.Fatalf("codex session summaries: %+v", cm)
	}
	// What cannot be read does not hide what can.
	if p := r.problem("never scanned: 1 session(s) never read"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan codex-memory") {
		t.Fatalf("unsupported files hid the unread session: %+v\n%s", p, r.dump())
	}
	os.Remove(filepath.Join(mem, "rollout_summaries", "bad.md"))
	r = doctorJSON(t)
	if cm = r.source(t, "codex", "memory"); cm.Status != extract.StatusNeverScanned {
		t.Fatalf("codex session never scanned: %+v", cm)
	}
	if p := r.problem("never scanned: 1 session(s) never read"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan codex-memory") {
		t.Fatalf("never-scanned session problem: %+v\n%s", p, r.dump())
	}
	must(t, "", "extract", "--scan", "codex-memory", "--cmd", cmd)
	if cm = doctorJSON(t).source(t, "codex", "memory"); cm.Status != extract.StatusUpToDate || cm.Imported != 1 {
		t.Fatalf("codex session after the scan: %+v", cm)
	}
	// A changed summary is pending, by its content, until the next scan.
	summary("memories", filepath.Base(ours), "t1", repo, "The aiproxy upstream retries need jitter and a cap.")
	os.Remove(filepath.Join(home, ".codex", "memories_v2", "rollout_summaries", "2026-11-28-a-v2.md"))
	r = doctorJSON(t)
	if cm = r.source(t, "codex", "memory"); cm.Status != extract.StatusPending || cm.Changed != 1 {
		t.Fatalf("changed codex session: %+v", cm)
	}
	if p := r.problem("0 session(s) never read, 1 changed since kb read them"); p == nil || !strings.Contains(p.Fix, "schedule it") {
		t.Fatalf("pending session problem: %+v\n%s", p, r.dump())
	}
	// A summary larger than one import takes is never sent: it stays
	// pending, reported as such.
	summary("memories", filepath.Base(ours), "t1", repo, strings.Repeat("Retry storms need jitter. ", 9000))
	r = doctorJSON(t)
	if cm = r.source(t, "codex", "memory"); cm.Status != extract.StatusUnsupported || cm.TooLarge != 1 {
		t.Fatalf("oversized codex session: %+v", cm)
	}
	if r.problem("larger than the 200 KiB one import takes") == nil {
		t.Fatalf("no too-large problem:\n%s", r.dump())
	}

	// Memory read whole through the model (Hermes): a changed file is
	// pending by its content; an oversized one is reported.
	hermes := filepath.Join(home, ".hermes", "memories")
	os.MkdirAll(hermes, 0o755)
	os.WriteFile(filepath.Join(hermes, "MEMORY.md"), []byte("- Kubedl jobs pend forever unless their volcano queue exists first.\n"), 0o644)
	must(t, "", "extract", "--scan", "hermes-memory", "--cmd", cmd)
	if hm := doctorJSON(t).source(t, "hermes", "memory"); hm.Status != extract.StatusUpToDate || hm.Imported != 1 {
		t.Fatalf("hermes memory after the scan: %+v", hm)
	}
	os.WriteFile(filepath.Join(hermes, "MEMORY.md"), []byte("- Kubedl jobs pend forever unless their volcano queue exists first; create it per team.\n"), 0o644)
	if hm := doctorJSON(t).source(t, "hermes", "memory"); hm.Status != extract.StatusPending || hm.Changed != 1 {
		t.Fatalf("changed hermes memory: %+v", hm)
	}
	os.WriteFile(filepath.Join(hermes, "USER.md"), []byte(strings.Repeat("A long note about the user. ", 9000)), 0o644)
	if hm := doctorJSON(t).source(t, "hermes", "memory"); hm.Status != extract.StatusUnsupported || hm.TooLarge != 1 || hm.Files != 2 {
		t.Fatalf("oversized hermes memory: %+v", hm)
	}
	os.RemoveAll(filepath.Join(home, ".hermes"))

	// A memory directory two projects wrote to: unresolved, with the
	// mapping command.
	kubedl := mkRemoteRepo(t, base, "kubedl")
	shared := filepath.Join(claude, "projects", "work")
	os.MkdirAll(filepath.Join(shared, "memory"), 0o755)
	for i, cwd := range []string{repo, kubedl} {
		os.WriteFile(filepath.Join(shared, fmt.Sprintf("t%d.jsonl", i)), []byte(`{"type":"user","cwd":"`+cwd+`","sessionId":"w","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	}
	os.WriteFile(filepath.Join(shared, "memory", "project_x.md"), []byte("---\nname: x\ndescription: Shared note\ntype: project\n---\n\nA note.\n"), 0o644)
	r = doctorJSON(t)
	var unresolved *extract.SourceHealth
	for i, s := range r.Sources {
		if s.Adapter == extract.AdapterClaudeMemory && strings.HasSuffix(s.Location, filepath.Join("work", "memory")) {
			unresolved = &r.Sources[i]
		}
	}
	if unresolved == nil || unresolved.Status != extract.StatusUnresolved || unresolved.Files != 1 {
		t.Fatalf("unresolved memory: %+v\n%s", unresolved, r.dump())
	}
	if p := r.problem("1 file(s) not imported", "several projects"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --map-root ") {
		t.Fatalf("unresolved problem: %+v", p)
	}

	// Failed background runs, as the jobs a hook starts record them. A
	// SessionEnd starts the extraction and the memory scan together, and
	// their output interleaves in one log, so each job records its own
	// outcome: one job's failure is never taken for the other's.
	must(t, "", "install", "claude", "--capture", "full")
	long := strings.Repeat("We traced the hang to the vitest worker pool on Node 24. ", 40)
	os.WriteFile(transcript, []byte(`{"type":"user","cwd":"`+repo+`","sessionId":"s1","message":{"role":"user","content":"why does pnpm test hang?"}}`+"\n"+
		`{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	memDir := filepath.Join(pdir, "memory") // aiproxy's: its transcript ran there
	os.MkdirAll(memDir, 0o755)
	notes := filepath.Join(memDir, "notes.md") // no frontmatter: read through the model
	os.WriteFile(notes, []byte("Notes without frontmatter: the staging cluster rejects images without a digest pin.\n"), 0o644)
	background := func(label string, args ...string) (string, int) {
		t.Helper()
		t.Setenv(extract.BackgroundEnv, label+"\tSessionEnd\ts1.jsonl")
		defer t.Setenv(extract.BackgroundEnv, "")
		out, errs, code := kbRun(t, "claude-code", "", args...)
		return out + errs, code
	}
	if out, code := background("memory", "extract", "--scan", "claude-memory", "--cmd", cmd); code != 0 || strings.Contains(out, "error") {
		t.Fatalf("memory scan: %d %s", code, out)
	}
	if _, code := background("extract", "extract", "--transcript", transcript, "--source", "claude", "--session", "s1", "--final", "--cmd", "/nonexistent/model"); code == 0 {
		t.Fatal("extraction with a missing model succeeded")
	}
	memorySource := func(r *doctorReport, dir string) extract.SourceHealth {
		t.Helper()
		for _, s := range r.Sources {
			if s.Adapter == extract.AdapterClaudeMemory && s.Location == dir {
				return s
			}
		}
		t.Fatalf("no memory source %s\n%s", dir, r.dump())
		return extract.SourceHealth{}
	}
	r = doctorJSON(t)
	if tr = r.source(t, "claude-code", "transcripts"); tr.Status != extract.StatusFailed || !strings.Contains(tr.Detail, "/nonexistent/model") {
		t.Fatalf("failed extraction: %+v", tr)
	}
	if m := memorySource(r, memDir); m.Status != extract.StatusUpToDate {
		t.Fatalf("the extraction's failure was taken for the memory scan's: %+v", m)
	}
	// A memory scan reports a file it could not import and goes on: it
	// exits 0, and its report is what says it failed.
	os.WriteFile(notes, []byte("Notes without frontmatter, changed: the staging cluster now also rejects latest tags.\n"), 0o644)
	if out, code := background("memory", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model"); code != 0 || !strings.Contains(out, "notes.md: error: ") {
		t.Fatalf("failing memory scan: %d %s", code, out)
	}
	r = doctorJSON(t)
	if m := memorySource(r, memDir); m.Status != extract.StatusFailed || !strings.Contains(m.Detail, "notes.md: error: ") {
		t.Fatalf("failed memory scan: %+v", m)
	}
	if unresolved := memorySource(r, unresolved.Location); unresolved.Status != extract.StatusUnresolved {
		t.Fatalf("a directory the scan skipped is not failed: %+v", unresolved)
	}
	if p := r.problem("the last background memory scan"); p == nil || !strings.HasPrefix(p.Fix, "run 'kb extract --scan claude-memory'") {
		t.Fatalf("memory scan problem: %+v\n%s", p, r.dump())
	}
	// Outside a background job nothing is recorded: a scan run by hand
	// reports to whoever ran it.
	before := treeState(filepath.Join(hubDir, ".kb", "background"))
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	sameTree(t, before, treeState(filepath.Join(hubDir, ".kb", "background")))

	// Strictly read-only, also from a repository the hub has never seen
	// (opening the hub there would normally register the checkout).
	fresh := mkRemoteRepo(t, base, "fresh")
	os.Chdir(fresh)
	before = treeState(hubDir, claude, filepath.Join(home, ".codex"), fresh)
	out := must(t, "", "doctor")
	doctorJSON(t)
	sameTree(t, before, treeState(hubDir, claude, filepath.Join(home, ".codex"), fresh))
	for _, want := range []string{"store: hub ", "project fresh", "new: the first write creates it", "sync: local only", "problems (", "    fix: "} {
		if !strings.Contains(out, want) {
			t.Errorf("text output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "\n  - ") != strings.Count(out, "\n    fix: ") {
		t.Errorf("a problem without a fix:\n%s", out)
	}
}

func TestDoctorRepoMode(t *testing.T) {
	dir := setupRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	must(t, "", "init", "--install", "claude,codex")
	top := kb.RealPath(dir)

	r := doctorJSON(t)
	if r.Store.Mode != "repo" || r.Store.Project != "" || r.Store.ProjectState != "" {
		t.Fatalf("store: %+v", r.Store)
	}
	if r.Sync.Mode != kb.SyncLocalOnly || r.problem("no git remote") == nil {
		t.Fatalf("sync: %+v", r.Sync)
	}
	cl := r.agent(t, "claude-code")
	if len(cl.Installations) != 1 || cl.Installations[0].Scope != top || !cl.Installations[0].Recorded || cl.Capture != kb.CaptureFull {
		t.Fatalf("claude: %+v", cl)
	}
	cx := r.agent(t, "codex")
	if len(cx.Installations) != 1 || cx.Installations[0].Scope != top || !cx.Installations[0].ForThisStore || cx.Capture != kb.CaptureManual {
		t.Fatalf("codex: %+v", cx)
	}
	for _, a := range []install.AgentHealth{cl, cx} {
		for _, tp := range a.Installations[0].Templates {
			if tp.State != install.TemplateCurrent {
				t.Errorf("%s template %+v after a fresh install", a.Agent, tp)
			}
		}
	}

	// The repository's AGENTS.md block edited by hand: drift, fixed by
	// re-installing in the repository.
	agents := filepath.Join(dir, "AGENTS.md")
	data, _ := os.ReadFile(agents)
	os.WriteFile(agents, []byte(strings.Replace(string(data), "## Shared knowledge (kb)", "## Shared knowledge (edited)", 1)), 0o644)
	r = doctorJSON(t)
	p := r.problem("instructions", "AGENTS.md differs from what this kb writes")
	if p == nil || p.Fix != "cd "+top+" && kb install codex --repo (rewrites it)" {
		t.Fatalf("instructions drift: %+v\n%s", p, r.dump())
	}
	must(t, "", "install", "codex")
	if doctorJSON(t).problem("AGENTS.md differs") != nil {
		t.Fatal("drift still reported after the fix")
	}

	// A user-wide Codex block another knowledge base (a hub) wrote is
	// listed, not judged: its fix would have to run against the hub.
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	os.WriteFile(filepath.Join(home, ".codex", "AGENTS.md"), []byte("<!-- kb:begin (managed by 'kb install'; re-run it to update, edits here are overwritten) -->\npointer\n<!-- kb:source /some/hub -->\n<!-- kb:end -->\n"), 0o644)
	r = doctorJSON(t)
	cx = r.agent(t, "codex")
	if len(cx.Installations) != 2 || cx.Installations[0].Scope != "user" || cx.Installations[0].ForThisStore {
		t.Fatalf("hub's codex block: %+v", cx)
	}
	for _, p := range r.Problems {
		if strings.Contains(p.Subject, "codex (user-wide)") {
			t.Fatalf("judged another store's installation: %+v", p)
		}
	}

	// Transcripts: only sessions that ran in this repository count.
	pdir := filepath.Join(home, ".claude", "projects", "-x-repo")
	os.MkdirAll(pdir, 0o755)
	os.WriteFile(filepath.Join(pdir, "in.jsonl"), []byte(`{"type":"user","cwd":"`+filepath.Join(dir, "src")+`","sessionId":"a","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(pdir, "out.jsonl"), []byte(`{"type":"user","cwd":"/elsewhere","sessionId":"b","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	// Another repository's memory directory is none of this bundle's business.
	other := filepath.Join(home, ".claude", "projects", "-x-other")
	os.MkdirAll(filepath.Join(other, "memory"), 0o755)
	os.WriteFile(filepath.Join(other, "o.jsonl"), []byte(`{"type":"user","cwd":"/elsewhere","sessionId":"c","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(other, "memory", "project_o.md"), []byte("---\nname: o\ndescription: Other repo note\ntype: project\n---\n\nNot ours.\n"), 0o644)
	r = doctorJSON(t)
	tr := r.source(t, "claude-code", "transcripts")
	if tr.Files != 1 || tr.OutOfScope != 2 || tr.NeverImported != 1 {
		t.Fatalf("repo transcripts: %+v", tr)
	}
	if r.SourcesElsewhere != 1 {
		t.Fatalf("other repository's memory: elsewhere=%d\n%s", r.SourcesElsewhere, r.dump())
	}
	for _, s := range r.Sources {
		if strings.Contains(s.Location, "-x-other") {
			t.Fatalf("listed another repository's memory: %+v", s)
		}
	}
	// Reading a transcript records it; doctor then sees it as read.
	cmd, _ := fakeModel(t, t.TempDir(), "m", "[]")
	must(t, "claude-code", "extract", "--transcript", filepath.Join(pdir, "in.jsonl"), "--final", "--cmd", cmd)
	if tr = doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Imported != 1 || tr.NeverImported != 0 || tr.Status != extract.StatusUpToDate {
		t.Fatalf("after extraction: %+v", tr)
	}

	before := treeState(dir, home)
	must(t, "", "doctor")
	doctorJSON(t)
	sameTree(t, before, treeState(dir, home))
}

func TestDoctorSyncStates(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	hub := filepath.Join(home, ".kb")

	// A remote, but the branch tracks none of it: not synced yet.
	remote := filepath.Join(t.TempDir(), "hub.git")
	git(t, hub, "init", "-q", "--bare", "-b", "main", remote)
	git(t, hub, "remote", "add", "origin", remote)
	r := doctorJSON(t)
	if r.Sync.Mode != kb.SyncNoUpstream || r.Sync.Remote != "origin" {
		t.Fatalf("no upstream: %+v", r.Sync)
	}
	if p := r.problem("tracks no remote branch"); p == nil || !strings.HasPrefix(p.Fix, "kb sync") {
		t.Fatalf("no-upstream problem: %+v", p)
	}

	// Tracking: ahead and behind come from local refs, as of the last
	// fetch. doctor itself never fetches.
	must(t, "", "sync")
	r = doctorJSON(t)
	if r.Sync.Mode != kb.SyncGit || r.Sync.Upstream != "origin/main" || r.Sync.Ahead != 0 || r.Sync.Behind != 0 || r.problem("not merged") != nil || r.problem("not pushed") != nil {
		t.Fatalf("synced: %+v", r.Sync)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, hub, "clone", "-q", remote, other)
	os.WriteFile(filepath.Join(other, "global", "facts", "x.md"), []byte("---\ntitle: x\n---\n"), 0o644)
	git(t, other, "add", "-A")
	git(t, other, "commit", "-qm", "remote change")
	git(t, other, "push", "-q")
	if r = doctorJSON(t); r.Sync.Behind != 0 {
		t.Fatalf("doctor fetched: %+v", r.Sync)
	}
	git(t, hub, "fetch", "-q")
	os.WriteFile(filepath.Join(hub, "global", "facts", "y.md"), []byte("---\ntitle: y\n---\n"), 0o644)
	git(t, hub, "add", "-A")
	git(t, hub, "commit", "-qm", "local change")
	os.WriteFile(filepath.Join(hub, "global", "facts", "z.md"), []byte("---\ntitle: z\n---\n"), 0o644)
	r = doctorJSON(t)
	if r.Sync.Behind != 1 || r.Sync.Ahead != 1 || r.Sync.Uncommitted != 1 || r.Sync.LastFetch == "" {
		t.Fatalf("ahead/behind: %+v", r.Sync)
	}
	for _, want := range []string{"1 commit(s) in origin/main are not merged here (as of the last fetch", "1 local commit(s) are not pushed", "1 knowledge file(s) are not committed"} {
		if p := r.problem(want); p == nil || !strings.HasPrefix(p.Fix, "kb sync") {
			t.Errorf("problem %q: %+v\n%s", want, p, r.dump())
		}
	}

	// A copy without git history: a snapshot nothing updates.
	os.RemoveAll(filepath.Join(hub, ".git"))
	r = doctorJSON(t)
	if r.Sync.Mode != kb.SyncSnapshot || r.problem("not in a git repository") == nil {
		t.Fatalf("snapshot: %+v\n%s", r.Sync, r.dump())
	}
	// The sync a SessionStart hook starts records its outcome too.
	t.Setenv(extract.BackgroundEnv, "sync\tSessionStart\ts.jsonl")
	if _, _, code := kbRun(t, "", "", "--root", hub, "sync", "--quiet"); code == 0 {
		t.Fatal("sync of a hub outside git succeeded")
	}
	t.Setenv(extract.BackgroundEnv, "")
	r = doctorJSON(t)
	if run := r.Sync.LastBackgroundSync; run == nil || !run.Failed || run.Event != "SessionStart" {
		t.Fatalf("background sync: %+v", run)
	}
	if p := r.problem("the last background sync failed: sync needs"); p == nil || p.Fix != "kb sync" {
		t.Fatalf("failed sync: %+v\n%s", p, r.dump())
	}
}

// A job a hook starts knows what it is, so it records its own outcome.
func TestBackgroundJobEnv(t *testing.T) {
	setupRepo(t)
	must(t, "", "init")
	s, err := kb.Discover("")
	if err != nil {
		t.Fatal(err)
	}
	cmd := backgroundCmd(s, hookInput{HookEventName: "SessionEnd", TranscriptPath: "/x/y/abc.jsonl"}, "kb", []string{"extract"}, "memory")
	env := strings.Join(cmd.Env, "\n")
	for _, want := range []string{"\n" + extract.GuardEnv + "=1\n", "\n" + extract.BackgroundEnv + "=memory\tSessionEnd\tabc.jsonl"} {
		if !strings.Contains(env, want) {
			t.Errorf("background job env lacks %q", want)
		}
	}
}

func TestDoctorKbOnPath(t *testing.T) {
	_, _ = hubEnv(t)
	must(t, "", "hub", "init")
	must(t, "", "install", "claude")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "kb"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+filepath.Dir(gitPath))
	if r := doctorJSON(t); r.Store.Executable != filepath.Join(bin, "kb") || r.problem("'kb' is not on this PATH") != nil {
		t.Fatalf("kb on PATH: %+v", r.Store)
	}
	t.Setenv("PATH", filepath.Dir(gitPath))
	if _, err := exec.LookPath("kb"); err == nil {
		t.Skip("a kb is installed next to git")
	}
	if r := doctorJSON(t); r.Store.Executable != "" || r.problem("'kb' is not on this PATH") == nil {
		t.Fatalf("kb missing from PATH: %+v", r.Store)
	}
}

// What the Claude memory scan holds back is reported as held back: a topic
// that turned private after it was imported keeps its entry and conflicts,
// and a directory imported into one project and then given to another is
// skipped by every scan until someone settles it.
func TestDoctorClaudeMemoryHeldBack(t *testing.T) {
	base, home := hubEnv(t)
	aiproxy := mkRemoteRepo(t, base, "aiproxy")
	kubedl := mkRemoteRepo(t, base, "kubedl")
	must(t, "", "hub", "init")
	for _, repo := range []string{aiproxy, kubedl} {
		os.Chdir(repo)
		must(t, "claude-code", "add", "fact", "Seed fact for "+filepath.Base(repo), "-d", "so the project exists")
	}
	os.Chdir(base)
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(`{"type":"user","cwd":"`+aiproxy+`","sessionId":"s","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)
	topic := filepath.Join(mem, "project_deploy.md")
	os.WriteFile(topic, []byte("---\nname: deploy\ndescription: Aiproxy deploys on Tuesdays\ntype: project\n---\n\nReleases go out every Tuesday.\n"), 0o644)
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	source := func(r *doctorReport) extract.SourceHealth {
		t.Helper()
		for _, s := range r.Sources {
			if s.Location == mem {
				return s
			}
		}
		t.Fatalf("no source %s\n%s", mem, r.dump())
		return extract.SourceHealth{}
	}
	if m := source(doctorJSON(t)); m.Status != extract.StatusUpToDate || m.Imported != 1 || m.Project != "aiproxy" {
		t.Fatalf("imported: %+v", m)
	}

	// The topic is now a note about the user: its entry stays, so it is
	// not left out of the count like a user memory that was never shared.
	os.WriteFile(topic, []byte("---\nname: deploy\ndescription: The user deploys on Tuesdays\ntype: user\n---\n\nThe user deploys every Tuesday.\n"), 0o644)
	// What the scan will decide for it, before it runs: a conflict.
	if m := source(doctorJSON(t)); m.Files != 1 || m.Conflicts != 1 || m.Status == extract.StatusEmpty {
		t.Fatalf("tracked topic turned private, before the scan: %+v", m)
	}
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	r := doctorJSON(t)
	if m := source(r); m.Conflicts != 1 {
		t.Fatalf("tracked topic turned private, after the scan: %+v", m)
	}
	if p := r.problem("1 source(s) in conflict"); p == nil || !strings.Contains(p.Fix, "--accept-conflicts") {
		t.Fatalf("conflict problem: %+v\n%s", p, r.dump())
	}

	// The directory now belongs to kubedl: blocked, not "up to date".
	must(t, "", "extract", "--map-root", mem+"=kubedl")
	r = doctorJSON(t)
	if m := source(r); m.Status != extract.StatusBlocked || m.Project != "kubedl" || !strings.Contains(m.Detail, "imported into aiproxy") {
		t.Fatalf("remapped directory: %+v", m)
	}
	p := r.problem("imported into aiproxy, and the directory now belongs to kubedl")
	if p == nil || !strings.Contains(p.Fix, "--accept-conflicts") || !strings.Contains(p.Fix, "--map-root "+displayDir(mem)+"=aiproxy") {
		t.Fatalf("blocked problem: %+v\n%s", p, r.dump())
	}
	if out := must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model"); !strings.Contains(out, "skipped") {
		t.Fatalf("the scan was not blocked: %s", out)
	}
	must(t, "", "extract", "--scan", "claude-memory", "--accept-conflicts", mem, "--cmd", "/nonexistent/model")
	if m := source(doctorJSON(t)); m.Status == extract.StatusBlocked {
		t.Fatalf("still blocked after the fix: %+v", m)
	}
}
