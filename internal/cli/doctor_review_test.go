package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/extract"
	"github.com/xuehaipeng/agent-kb/internal/install"
	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// Tests for the findings of the review of PR #16, one per finding. The
// machine's own managed Claude Code settings never take part.
func init() {
	install.ManagedSettingsDir = func() string { return filepath.Join(os.TempDir(), "kb-test-no-managed-settings") }
}

func managedSettings(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	old := install.ManagedSettingsDir
	install.ManagedSettingsDir = func() string { return dir }
	t.Cleanup(func() { install.ManagedSettingsDir = old })
}

func setJSON(t *testing.T, path, key string, value any) {
	t.Helper()
	root := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &root)
	}
	if value == nil {
		delete(root, key)
	} else {
		root[key] = value
	}
	data, _ := json.MarshalIndent(root, "", "  ")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, data, 0o644)
}

func transcriptLine(cwd, session, text string) string {
	return `{"type":"user","cwd":"` + cwd + `","sessionId":"` + session + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
}

// Finding: disabled Claude hooks still reported full capture. Claude Code
// applies its settings precedence to disableAllHooks, and managed settings
// can allow managed hooks only.
func TestDoctorReviewDisabledHooks(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "", "install", "claude")
	claude := func() install.AgentHealth { t.Helper(); return doctorJSON(t).agent(t, "claude-code") }
	if a := claude(); a.Capture != kb.CaptureFull || len(a.Hooks) != 4 {
		t.Fatalf("installed: %+v", a)
	}
	local := filepath.Join(repo, ".claude", "settings.local.json")
	setJSON(t, local, "disableAllHooks", true)
	r := doctorJSON(t)
	if a := r.agent(t, "claude-code"); a.Capture != kb.CaptureManual || len(a.Hooks) != 0 || !strings.Contains(a.HooksOff, "settings.local.json") {
		t.Fatalf("disableAllHooks in local settings: %+v", a)
	}
	if p := r.problem("configured, but disableAllHooks is true in", "sessions start without kb's rules"); p == nil || !strings.Contains(p.Fix, "remove disableAllHooks from") {
		t.Fatalf("disabled-hooks problem: %+v\n%s", p, r.dump())
	}
	// The value left after precedence counts: project settings override
	// user settings; local settings override project settings.
	os.Remove(local)
	user := filepath.Join(home, ".claude", "settings.json")
	setJSON(t, user, "disableAllHooks", true)
	if a := claude(); a.Capture != kb.CaptureManual {
		t.Fatalf("disableAllHooks in user settings: %+v", a)
	}
	setJSON(t, filepath.Join(repo, ".claude", "settings.json"), "disableAllHooks", false)
	if a := claude(); a.Capture != kb.CaptureFull {
		t.Fatalf("project false over user true: %+v", a)
	}
	setJSON(t, local, "disableAllHooks", true)
	if a := claude(); a.Capture != kb.CaptureManual {
		t.Fatalf("local true over project false: %+v", a)
	}
	// Managed settings outrank them all.
	managedSettings(t, map[string]string{"managed-settings.json": `{"disableAllHooks": false}`})
	if a := claude(); a.Capture != kb.CaptureFull {
		t.Fatalf("managed false over local true: %+v", a)
	}
	os.Remove(local)
	setJSON(t, user, "disableAllHooks", nil)
	managedSettings(t, map[string]string{"managed-settings.json": `{}`, "managed-settings.d/50-only.json": `{"allowManagedHooksOnly": true}`})
	if a := claude(); a.Capture != kb.CaptureManual || !strings.Contains(a.HooksOff, "allowManagedHooksOnly") {
		t.Fatalf("allowManagedHooksOnly: %+v", a)
	}
	// A later managed file's false replaces an earlier true.
	managedSettings(t, map[string]string{"managed-settings.json": `{"allowManagedHooksOnly": true}`, "managed-settings.d/50-team.json": `{"allowManagedHooksOnly": false}`})
	if a := claude(); a.Capture != kb.CaptureFull || a.HooksOff != "" {
		t.Fatalf("allowManagedHooksOnly turned off again by a drop-in: %+v", a)
	}
	// Managed hooks run even when user settings disable all hooks.
	managedSettings(t, map[string]string{"managed-settings.json": `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"kb hook claude"}]}]}}`})
	setJSON(t, filepath.Join(repo, ".claude", "settings.json"), "disableAllHooks", nil)
	setJSON(t, user, "disableAllHooks", true)
	if a := claude(); strings.Join(a.Hooks, " ") != "SessionEnd" {
		t.Fatalf("managed hooks under a user-level disableAllHooks: %+v", a)
	}
}

// Finding: in a hub, the hooks of the checkout doctor ran in were applied
// to every project's transcripts.
func TestDoctorReviewHooksPerProject(t *testing.T) {
	base, home := hubEnv(t)
	full := mkRemoteRepo(t, base, "aiproxy")
	manual := mkRemoteRepo(t, base, "kubedl")
	must(t, "", "hub", "init")
	must(t, "", "install", "claude", "--capture", "manual") // user-wide: no capture
	os.Chdir(full)
	must(t, "", "install", "claude", "--repo", "--capture", "full")
	pdir := filepath.Join(home, ".claude", "projects", "-x-kubedl")
	os.MkdirAll(pdir, 0o755)
	os.WriteFile(filepath.Join(pdir, "b.jsonl"), []byte(transcriptLine(manual, "b", "hi")), 0o644)
	for _, dir := range []string{full, manual} {
		os.Chdir(dir)
		r := doctorJSON(t)
		tr := r.source(t, "claude-code", "transcripts")
		if tr.Status != extract.StatusDisabled || tr.Capture != extract.CaptureDisabled {
			t.Fatalf("from %s: kubedl's transcript: %+v", filepath.Base(dir), tr)
		}
		if p := r.problem("Claude Code sessions in kubedl are not captured"); p == nil {
			t.Fatalf("from %s: no problem for kubedl's sessions\n%s", filepath.Base(dir), r.dump())
		}
	}
	// A transcript of the project whose hooks capture it: some captured,
	// some not.
	adir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	os.MkdirAll(adir, 0o755)
	os.WriteFile(filepath.Join(adir, "a.jsonl"), []byte(transcriptLine(full, "a", "hi")), 0o644)
	r := doctorJSON(t)
	if tr := r.source(t, "claude-code", "transcripts"); tr.Capture != extract.CaptureMixed || tr.Status != extract.StatusDisabled {
		t.Fatalf("mixed capture: %+v", tr)
	}
	if p := r.problem("Claude Code sessions in kubedl are not captured", ": 1 of their transcript(s)"); p == nil {
		t.Fatalf("mixed capture problem\n%s", r.dump())
	}
	// Memory is another matter: the SessionEnd hook of any session runs a
	// scan of every memory directory of the hub, so kubedl's memory is
	// captured when aiproxy's sessions end, wherever doctor runs.
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(mem, "project_q.md"), []byte("---\nname: q\ndescription: Kubedl queues are per team\ntype: project\n---\n\nEach team has its own queue.\n"), 0o644)
	os.Chdir(manual)
	for _, s := range doctorJSON(t).Sources {
		if s.Adapter == extract.AdapterClaudeMemory && s.Capture != extract.CaptureHook {
			t.Fatalf("memory captured by aiproxy's SessionEnd: %+v", s)
		}
	}
}

// Finding: a failed compaction-summary job was not reported.
func TestDoctorReviewFailedSummary(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "", "install", "claude")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	os.MkdirAll(pdir, 0o755)
	transcript := filepath.Join(pdir, "s1.jsonl")
	long := strings.Repeat("We traced the hang to the vitest worker pool on Node 24. ", 40)
	os.WriteFile(transcript, []byte(transcriptLine(repo, "s1", "why does pnpm test hang?")+
		`{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	info, _ := os.Stat(transcript)
	summary := filepath.Join(base, "summary.md")
	os.WriteFile(summary, []byte(strings.Repeat("The vitest worker pool deadlocks on Node 24; use --no-isolate. ", 10)), 0o644)
	t.Setenv(extract.BackgroundEnv, "summary\tPostCompact\ts1.jsonl")
	_, _, code := kbRun(t, "claude-code", "", "extract", "--summary", summary, "--session", "s1", "--covers", transcript, "--upto", strconv.FormatInt(info.Size(), 10), "--compaction", "1", "--cmd", "/nonexistent/model")
	t.Setenv(extract.BackgroundEnv, "")
	if code == 0 {
		t.Fatal("summary extraction with a missing model succeeded")
	}
	r := doctorJSON(t)
	tr := r.source(t, "claude-code", "transcripts")
	if tr.Status != extract.StatusFailed || !strings.Contains(tr.Detail, "compaction-summary extraction") || !strings.Contains(tr.Detail, "still awaits capture") {
		t.Fatalf("failed summary: %+v", tr)
	}
	if r.problem("compaction-summary extraction", "failed") == nil {
		t.Fatalf("no problem for the failed summary\n%s", r.dump())
	}
	cmd, _ := fakeModel(t, base, "m", "[]")
	must(t, "claude-code", "extract", "--transcript", transcript, "--final", "--cmd", cmd)
	if tr = doctorJSON(t).source(t, "claude-code", "transcripts"); !strings.Contains(tr.Detail, "has been read past the compaction since") {
		t.Fatalf("after the transcript was read: %+v", tr)
	}
}

// Finding: a Claude Code subagent's transcript, nested in its session's
// directory, was missing; doctor and the scan now find the same files.
func TestDoctorReviewSubagentTranscripts(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	nested := filepath.Join(home, ".claude", "projects", "-x-aiproxy", "sess", "subagents")
	os.MkdirAll(nested, 0o755)
	long := strings.Repeat("The subagent found the cache key collides across tenants. ", 40)
	os.WriteFile(filepath.Join(nested, "agent-one.jsonl"), []byte(transcriptLine(repo, "sess", "check the cache")+
		`{"type":"assistant","sessionId":"sess","message":{"role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Files != 1 || tr.NeverImported != 1 {
		t.Fatalf("subagent transcript: %+v", tr)
	}
	if out := must(t, "claude-code", "extract", "--scan", "claude", "--dry-run"); !strings.Contains(out, "agent-one.jsonl: would extract") {
		t.Fatalf("scan: %s", out)
	}
}

// Finding: unreadable Codex transcripts looked empty or out of scope.
func TestDoctorReviewUnreadableTranscripts(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("file modes do not stop this user from reading")
	}
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	day := filepath.Join(home, ".codex", "sessions", "2026", "11", "28")
	os.MkdirAll(day, 0o755)
	rollout := filepath.Join(day, "rollout-a.jsonl")
	os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"a","cwd":"`+repo+`"}}`+"\n"), 0o644)
	if ct := doctorJSON(t).source(t, "codex", "transcripts"); ct.Status != extract.StatusNeverScanned || ct.Files != 1 {
		t.Fatalf("readable rollout: %+v", ct)
	}
	os.Chmod(rollout, 0o000)
	t.Cleanup(func() { os.Chmod(rollout, 0o644) })
	r := doctorJSON(t)
	ct := r.source(t, "codex", "transcripts")
	if ct.Status != extract.StatusFailed || ct.Unreadable != 1 || ct.OutOfScope != 0 || !strings.Contains(ct.Detail, "rollout-a.jsonl") {
		t.Fatalf("unreadable rollout: %+v", ct)
	}
	if p := r.problem("cannot be read", "rollout-a.jsonl"); p == nil || !strings.HasPrefix(p.Fix, "make them readable") {
		t.Fatalf("unreadable problem: %+v\n%s", p, r.dump())
	}
	os.Chmod(rollout, 0o644)
	os.Chmod(day, 0o000)
	t.Cleanup(func() { os.Chmod(day, 0o755) })
	if ct = doctorJSON(t).source(t, "codex", "transcripts"); ct.Status != extract.StatusFailed || ct.Unreadable != 1 || !strings.Contains(ct.Detail, "28") {
		t.Fatalf("unreadable directory: %+v", ct)
	}
}

// Finding: a deleted Claude note left its entry standing without a word,
// and a deleted memory directory vanished from the report.
func TestDoctorReviewDeletedNotes(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(transcriptLine(repo, "s", "hi")), 0o644)
	note := func(name, desc string) string {
		p := filepath.Join(mem, name)
		os.WriteFile(p, []byte("---\nname: "+strings.TrimSuffix(name, ".md")+"\ndescription: "+desc+"\ntype: project\n---\n\n"+desc+".\n"), 0o644)
		return p
	}
	deploy := note("project_deploy.md", "Aiproxy deploys on Tuesdays")
	note("project_queue.md", "Kubedl queues are created per team")
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	realMem := kb.RealPath(mem) // the ledger's name for it, while it exists
	source := func(r *doctorReport) *extract.SourceHealth {
		for i, s := range r.Sources {
			if s.Location == mem || s.Location == realMem {
				return &r.Sources[i]
			}
		}
		return nil
	}
	if m := source(doctorJSON(t)); m == nil || m.Status != extract.StatusUpToDate || m.Imported != 2 {
		t.Fatalf("imported: %+v", m)
	}
	// A note renamed is followed by the scan: not a deletion.
	os.Rename(deploy, filepath.Join(mem, "project_deploy_days.md"))
	if m := source(doctorJSON(t)); m.Deleted != 0 {
		t.Fatalf("a renamed note counted as deleted: %+v", m)
	}
	os.Rename(filepath.Join(mem, "project_deploy_days.md"), deploy)
	os.Remove(deploy)
	r := doctorJSON(t)
	m := source(r)
	if m.Deleted != 1 || m.Status != extract.StatusPending {
		t.Fatalf("deleted note: %+v", m)
	}
	p := r.problem("1 imported note(s) were deleted, but their entries still stand")
	if p == nil || !strings.Contains(p.Fix, "kb verify aiproxy/") || !strings.Contains(p.Fix, "kb deprecate aiproxy/") {
		t.Fatalf("deleted-note problem: %+v\n%s", p, r.dump())
	}
	// The whole directory gone: still reported, from the import ledger.
	os.RemoveAll(pdir)
	r = doctorJSON(t)
	if m = source(r); m == nil || m.Deleted != 2 || m.DiscoveredBy != "the import ledger (imported before)" || m.Project != "aiproxy" {
		t.Fatalf("deleted directory: %+v\n%s", m, r.dump())
	}
	if r.problem("2 imported note(s) were deleted") == nil {
		t.Fatalf("no problem for the deleted directory\n%s", r.dump())
	}
}

// Finding: two freshness checks disagreed with extraction: a transcript
// replaced by a shorter one, and a model-imported note edited with an
// older modification time.
func TestDoctorReviewFreshness(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	cmd, _ := fakeModel(t, base, "m", "[]")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	os.MkdirAll(filepath.Join(pdir, "memory"), 0o755)
	transcript := filepath.Join(pdir, "s.jsonl")
	long := strings.Repeat("We traced the hang to the vitest worker pool on Node 24. ", 40)
	os.WriteFile(transcript, []byte(transcriptLine(repo, "s", "hi")+
		`{"type":"assistant","sessionId":"s","message":{"role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	must(t, "claude-code", "extract", "--transcript", transcript, "--final", "--cmd", cmd)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Changed != 0 || tr.Imported != 1 {
		t.Fatalf("read transcript: %+v", tr)
	}
	os.WriteFile(transcript, []byte(transcriptLine(repo, "s", "a new, shorter session")), 0o644)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Changed != 1 {
		t.Fatalf("a transcript rewritten shorter is read again from its start: %+v", tr)
	}

	notes := filepath.Join(pdir, "memory", "notes.md") // no frontmatter: read through the model
	os.WriteFile(notes, []byte("Notes without frontmatter: the staging cluster rejects images without a digest pin.\n"), 0o644)
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", cmd)
	memory := func() extract.SourceHealth {
		for _, s := range doctorJSON(t).Sources {
			if s.Adapter == extract.AdapterClaudeMemory && strings.HasSuffix(s.Location, filepath.Join("-x-aiproxy", "memory")) {
				return s
			}
		}
		t.Fatal("no memory source")
		return extract.SourceHealth{}
	}
	if m := memory(); m.Imported != 1 || m.Changed != 0 {
		t.Fatalf("imported note: %+v", m)
	}
	old := time.Now().Add(-72 * time.Hour)
	os.WriteFile(notes, []byte("Notes without frontmatter: the staging cluster also rejects latest tags.\n"), 0o644)
	os.Chtimes(notes, old, old)
	if m := memory(); m.Changed != 1 {
		t.Fatalf("an edited note with an older mtime: %+v", m)
	}
}

// Findings: a branch tracking a local branch reported git_synced; a fetch
// of an unrelated remote cleared the upstream's stale-fetch warning; the
// sync repair assumed a remote named origin.
func TestDoctorReviewSync(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	hub := filepath.Join(home, ".kb")
	git(t, hub, "branch", "other")
	git(t, hub, "branch", "--set-upstream-to=other", "main")
	if r := doctorJSON(t); r.Sync.Mode != kb.SyncLocalOnly || r.problem("no git remote") == nil {
		t.Fatalf("tracking a local branch: %+v", r.Sync)
	}
	git(t, hub, "branch", "--unset-upstream")

	// A sole remote that is not called origin: the repair names it.
	upstream := filepath.Join(t.TempDir(), "up.git")
	git(t, hub, "init", "-q", "--bare", "-b", "main", upstream)
	git(t, hub, "remote", "add", "upstream", upstream)
	r := doctorJSON(t)
	p := r.problem("remote 'upstream' is set, but main tracks no remote branch")
	if r.Sync.Mode != kb.SyncNoUpstream || p == nil || !strings.Contains(p.Fix, "push -u upstream main") {
		t.Fatalf("non-origin remote: %+v %+v", r.Sync, p)
	}
	git(t, hub, "push", "-q", "-u", "upstream", "main")
	if r = doctorJSON(t); r.Sync.Mode != kb.SyncGit || r.Sync.Remote != "upstream" {
		t.Fatalf("after the repair: %+v", r.Sync)
	}

	// The upstream fetched a month ago; then an unrelated remote fetched
	// now. The fetch time is the upstream's, not the other remote's.
	git(t, hub, "fetch", "-q", "upstream")
	git(t, hub, "reflog", "expire", "--expire=now", "--all")
	month := time.Now().Add(-30 * 24 * time.Hour)
	fh := filepath.Join(hub, ".git", "FETCH_HEAD")
	os.Chtimes(fh, month, month)
	if r = doctorJSON(t); r.problem("upstream/main was last fetched 30 day(s) ago") == nil {
		t.Fatalf("stale fetch: %+v\n%s", r.Sync, r.dump())
	}
	mirror := filepath.Join(t.TempDir(), "mirror.git")
	git(t, hub, "clone", "-q", "--bare", upstream, mirror)
	git(t, hub, "remote", "add", "mirror", mirror)
	git(t, hub, "fetch", "-q", "mirror")
	r = doctorJSON(t)
	if r.Sync.LastFetch != "" && time.Since(mustTime(t, r.Sync.LastFetch)) < time.Hour {
		t.Fatalf("a fetch of another remote was taken for the upstream's: %+v", r.Sync)
	}
	if r.problem("upstream/main") == nil {
		t.Fatalf("the upstream's fetch age is no longer questioned\n%s", r.dump())
	}
}

func mustTime(t *testing.T, v string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, v)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// Finding: a pointer whose target file is missing reported current.
func TestDoctorReviewPointerTarget(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	must(t, "", "install", "claude")
	pointer := func() string {
		for _, tp := range doctorJSON(t).agent(t, "claude-code").Installations[0].Templates {
			if tp.Kind == "pointer" {
				return tp.State
			}
		}
		return ""
	}
	if st := pointer(); st != install.TemplateCurrent {
		t.Fatalf("installed pointer: %s", st)
	}
	target := filepath.Join(home, ".kb", "POINTER.md")
	os.Remove(target)
	r := doctorJSON(t)
	if st := pointer(); st != install.TemplateMissing {
		t.Fatalf("pointer to a missing file: %s", st)
	}
	if p := r.problem("pointer", "is missing"); p == nil || !strings.HasPrefix(p.Fix, "kb install claude --global") {
		t.Fatalf("missing pointer target problem: %+v\n%s", p, r.dump())
	}
	os.WriteFile(target, []byte("edited\n"), 0o644)
	if st := pointer(); st != install.TemplateDrifted {
		t.Fatalf("pointer to an edited file: %s", st)
	}
	must(t, "", "install", "claude", "--global")
	if st := pointer(); st != install.TemplateCurrent {
		t.Fatalf("after the fix: %s", st)
	}
}

// Finding: a Codex v2-only store was reported at the v1 location.
func TestDoctorReviewCodexV2Location(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	v2 := filepath.Join(home, ".codex", "memories_v2", "rollout_summaries")
	os.MkdirAll(v2, 0o755)
	os.WriteFile(filepath.Join(v2, "a.md"), []byte("thread_id: t1\nupdated_at: 2026-11-28T10:00:00Z\ncwd: "+repo+"\n\nA note.\n"), 0o644)
	cm := doctorJSON(t).source(t, "codex", "memory")
	if cm.Location != filepath.Join(home, ".codex", "memories_v2") || len(cm.Locations) != 0 || cm.Files != 1 {
		t.Fatalf("v2-only store: %+v", cm)
	}
	os.MkdirAll(filepath.Join(home, ".codex", "memories"), 0o755)
	if cm = doctorJSON(t).source(t, "codex", "memory"); len(cm.Locations) != 2 {
		t.Fatalf("both stores: %+v", cm)
	}
}

// --- the review of #17 (third round) ---

// 1. A subagent's own transcript is read by a scan only: the capture hooks
// read the session's main transcript.
func TestDoctorRound3SubagentsScanOnly(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "", "install", "claude") // full capture
	nested := filepath.Join(home, ".claude", "projects", "-x-aiproxy", "sess", "subagents")
	os.MkdirAll(nested, 0o755)
	sub := filepath.Join(nested, "agent-one.jsonl")
	os.WriteFile(sub, []byte(transcriptLine(repo, "sess", "check the cache")), 0o644)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(sub, old, old)
	r := doctorJSON(t)
	tr := r.source(t, "claude-code", "transcripts")
	if tr.Capture == extract.CaptureHook || tr.Capture == extract.CaptureMixed {
		t.Fatalf("a subagent transcript counted as hook-covered: %+v", tr)
	}
	if p := r.problem("1 are subagents' own transcripts"); p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan claude") {
		t.Fatalf("subagent problem: %+v\n%s", p, r.dump())
	}
}

// 2. Settings are found the way Claude Code finds them for a session's
// start directory: the shared file there only, the local file at the
// repository root (the main checkout's, in a linked worktree).
func TestDoctorRound3SettingsFromStartDirectory(t *testing.T) {
	base, _ := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	must(t, "", "install", "claude", "--capture", "manual") // user-wide: no capture hooks
	os.Chdir(repo)
	must(t, "", "install", "claude", "--repo", "--capture", "full") // in repo/.claude/settings.json
	capture := func(dir string) install.AgentHealth {
		t.Helper()
		os.Chdir(dir)
		return doctorJSON(t).agent(t, "claude-code")
	}
	sub := filepath.Join(repo, "pkg")
	if a := capture(repo); a.Capture != kb.CaptureFull {
		t.Fatalf("at the root: %+v", a)
	}
	// The shared file is read from the start directory only: a session
	// started in pkg/ does not get the hooks kb installed at the root.
	if a := capture(sub); a.Capture != kb.CaptureManual {
		t.Fatalf("in a subdirectory: %+v", a)
	}
	// The local file is read at the repository root, also from pkg/.
	local := filepath.Join(repo, ".claude", "settings.local.json")
	setJSON(t, local, "disableAllHooks", true)
	if a := capture(sub); a.HooksOff == "" || !strings.Contains(a.HooksOff, filepath.Join(".claude", "settings.local.json")) || len(a.Hooks) != 0 {
		t.Fatalf("root local settings from a subdirectory: %+v", a)
	}
	// In a linked worktree, at the main checkout's root; a local file in
	// the start directory is read too, below it.
	wt := filepath.Join(base, "wt")
	git(t, repo, "worktree", "add", "-q", wt)
	if a := capture(wt); len(a.Hooks) != 0 || !strings.Contains(a.HooksOff, "disableAllHooks") {
		t.Fatalf("worktree, main checkout's local settings: %+v", a)
	}
	setJSON(t, filepath.Join(wt, ".claude", "settings.local.json"), "disableAllHooks", false)
	if a := capture(wt); !strings.Contains(a.HooksOff, "disableAllHooks") {
		t.Fatalf("worktree: the root's local file wins over the start directory's: %+v", a)
	}
}

// 3. A repository with its own bundle: its hooks feed that bundle, so they
// do not capture anything for the hub.
func TestDoctorRound3HooksFeedingAnotherStore(t *testing.T) {
	base, home := hubEnv(t)
	own := mkRemoteRepo(t, base, "agent-kb")
	must(t, "", "hub", "init")
	must(t, "", "install", "claude", "--capture", "manual") // user-wide
	os.Chdir(own)
	must(t, "", "init", "--install", "claude") // its own bundle and repo-level capture hooks
	pdir := filepath.Join(home, ".claude", "projects", "-x-agent-kb")
	os.MkdirAll(filepath.Join(pdir, "memory"), 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(transcriptLine(own, "s", "hi")), 0o644)
	os.WriteFile(filepath.Join(pdir, "memory", "project_x.md"), []byte("---\nname: x\ndescription: A note\ntype: project\n---\n\nA note.\n"), 0o644)
	os.Chdir(base) // the hub
	r := doctorJSON(t)
	if r.Store.Mode != "hub" {
		t.Fatalf("store: %+v", r.Store)
	}
	tr := r.source(t, "claude-code", "transcripts")
	if tr.Capture == extract.CaptureHook || tr.Capture == extract.CaptureMixed {
		t.Fatalf("a repository bundle's hook counted for the hub: %+v", tr)
	}
	if p := r.problem("whose hooks feed another knowledge base"); p == nil {
		t.Fatalf("no problem for sessions feeding another store\n%s", r.dump())
	}
	for _, s := range r.Sources {
		if s.Adapter == extract.AdapterClaudeMemory && s.Capture == extract.CaptureHook {
			t.Fatalf("memory counted as captured by another store's SessionEnd: %+v", s)
		}
	}
}

// 4 and 9. The upstream's fetch time is not refreshed by a fetch of
// another branch of the same remote; and a branch that tracks a local
// branch is repaired with an explicit push.
func TestDoctorRound3FetchAndRepair(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	hub := filepath.Join(home, ".kb")
	git(t, hub, "branch", "other")
	git(t, hub, "branch", "--set-upstream-to=other", "main")
	r := doctorJSON(t)
	if r.Sync.LocalUpstream != "other" || r.problem("no git remote") == nil || !strings.Contains(r.problem("no git remote").Fix, "push -u origin main") {
		t.Fatalf("local upstream, no remote: %+v\n%s", r.Sync, r.dump())
	}
	remote := filepath.Join(t.TempDir(), "hub.git")
	git(t, hub, "init", "-q", "--bare", "-b", "main", remote)
	git(t, hub, "remote", "add", "origin", remote)
	r = doctorJSON(t)
	if p := r.problem("tracks no remote branch"); r.Sync.Mode != kb.SyncNoUpstream || p == nil || !strings.Contains(p.Fix, "push -u origin main") {
		t.Fatalf("local upstream with origin: %+v %+v", r.Sync, p)
	}
	git(t, hub, "push", "-q", "-u", "origin", "main")
	git(t, hub, "push", "-q", "origin", "main:feature")
	git(t, hub, "fetch", "-q", "origin")
	git(t, hub, "reflog", "expire", "--expire=now", "--all")
	month := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(filepath.Join(hub, ".git", "FETCH_HEAD"), month, month)
	if r = doctorJSON(t); r.problem("origin/main was last fetched 30 day(s) ago") == nil {
		t.Fatalf("stale: %+v", r.Sync)
	}
	git(t, hub, "fetch", "-q", "origin", "feature")
	if r = doctorJSON(t); r.Sync.LastFetch != "" && time.Since(mustTime(t, r.Sync.LastFetch)) < time.Hour {
		t.Fatalf("a fetch of another branch was taken for the upstream's: %+v", r.Sync)
	}
}

// 5. Advice for a deletion the scan has not recorded yet runs the scan
// first; 6. a rename whose new file cannot be read defers the deletion
// check, and two notes sharing a name are ambiguous, not a rename.
func TestDoctorRound3ScanPlan(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(transcriptLine(repo, "s", "hi")), 0o644)
	note := func(file, name, desc string) string {
		p := filepath.Join(mem, file)
		os.WriteFile(p, []byte("---\nname: "+name+"\ndescription: "+desc+"\ntype: project\n---\n\n"+desc+".\n"), 0o644)
		return p
	}
	a := note("project_a.md", "shared", "Aiproxy deploys on Tuesdays")
	b := note("project_b.md", "shared", "Kubedl queues are created per team")
	scan := func() { t.Helper(); must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model") }
	scan()
	source := func(r *doctorReport) extract.SourceHealth {
		t.Helper()
		for _, s := range r.Sources {
			if s.Adapter == extract.AdapterClaudeMemory && strings.HasSuffix(s.Location, filepath.Join("-x-aiproxy", "memory")) {
				return s
			}
		}
		t.Fatalf("no memory source\n%s", r.dump())
		return extract.SourceHealth{}
	}
	// Two notes with one name: one renamed (and edited), the other deleted.
	// Which survived is not known: the scan imports and flags neither.
	os.Remove(a)
	os.Remove(b)
	note("project_c.md", "shared", "Aiproxy deploys on Tuesdays and Thursdays")
	r := doctorJSON(t)
	if m := source(r); m.Deleted != 0 || m.Ambiguous != 3 { // both gone notes and the new one
		t.Fatalf("a name shared by two notes: %+v", m)
	}
	if r.problem("may be renamed copies of one another") == nil {
		t.Fatalf("no ambiguity problem\n%s", r.dump())
	}
	// Settle it: deprecate both entries' sources by making c a new note.
	os.Remove(filepath.Join(mem, "project_c.md"))
	r = doctorJSON(t)
	p := r.problem("2 imported note(s) were deleted")
	if p == nil || !strings.HasPrefix(p.Fix, "kb extract --scan claude-memory first") {
		t.Fatalf("advice before the scan records the deletion: %+v\n%s", p, r.dump())
	}
	scan()
	r = doctorJSON(t)
	if p = r.problem("2 imported note(s) were deleted"); p == nil || strings.Contains(p.Fix, "first") {
		t.Fatalf("advice after the scan recorded it: %+v", p)
	}

	// A rename whose new file cannot be read: the scan checks no deletion
	// while the directory cannot be read completely (not even those it
	// flagged before), and neither does doctor.
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		return
	}
	d := note("project_d.md", "dee", "Kubedl uses volcano queues")
	scan()
	moved := filepath.Join(mem, "project_d2.md")
	os.Rename(d, moved)
	os.Chmod(moved, 0o000)
	t.Cleanup(func() { os.Chmod(moved, 0o644) })
	m := source(doctorJSON(t))
	if m.Deferred != 3 || m.Status != extract.StatusFailed || m.Deleted != 0 {
		t.Fatalf("unreadable rename destination: %+v", m)
	}
}

// 7. A failed summary is judged by the transcript and boundary the job
// recorded: a same-named transcript elsewhere does not stand in for it,
// and a turn appended after the transcript was read past the compaction
// does not make it look unread again.
func TestDoctorRound3SummaryBoundary(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "", "install", "claude")
	long := strings.Repeat("We traced the hang to the vitest worker pool on Node 24. ", 40)
	body := transcriptLine(repo, "s1", "why does pnpm test hang?") + `{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"text","text":"` + long + `"}]}}` + "\n"
	mk := func(project string) string {
		dir := filepath.Join(home, ".claude", "projects", project)
		os.MkdirAll(dir, 0o755)
		p := filepath.Join(dir, "s1.jsonl")
		os.WriteFile(p, []byte(body), 0o644)
		return p
	}
	transcript, twin := mk("-x-aiproxy"), mk("-y-aiproxy")
	info, _ := os.Stat(transcript)
	summary := filepath.Join(base, "summary.md")
	os.WriteFile(summary, []byte(strings.Repeat("The vitest worker pool deadlocks on Node 24; use --no-isolate. ", 10)), 0o644)
	t.Setenv(extract.BackgroundEnv, "summary\tPostCompact\ts1.jsonl")
	kbRun(t, "claude-code", "", "extract", "--summary", summary, "--session", "s1", "--covers", transcript, "--upto", strconv.FormatInt(info.Size(), 10), "--compaction", "1", "--cmd", "/nonexistent/model")
	t.Setenv(extract.BackgroundEnv, "")
	cmd, _ := fakeModel(t, base, "m", "[]")
	must(t, "claude-code", "extract", "--transcript", twin, "--final", "--cmd", cmd)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); !strings.Contains(tr.Detail, "still awaits capture up to byte") {
		t.Fatalf("the same-named twin stood in for the transcript: %+v", tr)
	}
	must(t, "claude-code", "extract", "--transcript", transcript, "--final", "--cmd", cmd)
	f, _ := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(transcriptLine(repo, "s1", "one more turn"))
	f.Close()
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); !strings.Contains(tr.Detail, "read past the compaction since") {
		t.Fatalf("an appended turn made the recovered range look unread: %+v", tr)
	}
}

// 8. A transcript store reached through a symbolic link is walked, and its
// files keep the paths their read positions were recorded under.
func TestDoctorRound3SymlinkedStore(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	real := filepath.Join(base, "elsewhere", "projects")
	os.MkdirAll(filepath.Join(real, "-x-aiproxy"), 0o755)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	if err := os.Symlink(real, filepath.Join(home, ".claude", "projects")); err != nil {
		t.Skip("no symbolic links here")
	}
	long := strings.Repeat("We traced the hang to the vitest worker pool on Node 24. ", 40)
	os.WriteFile(filepath.Join(real, "-x-aiproxy", "s.jsonl"), []byte(transcriptLine(repo, "s", "hi")+
		`{"type":"assistant","sessionId":"s","message":{"role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Files != 1 || tr.NeverImported != 1 {
		t.Fatalf("symlinked store: %+v", tr)
	}
	cmd, _ := fakeModel(t, base, "m", "[]")
	must(t, "claude-code", "extract", "--transcript", filepath.Join(home, ".claude", "projects", "-x-aiproxy", "s.jsonl"), "--final", "--cmd", cmd)
	if tr := doctorJSON(t).source(t, "claude-code", "transcripts"); tr.Imported != 1 {
		t.Fatalf("read position under the configured path: %+v", tr)
	}
}

// 10. Hidden and non-.json files in managed-settings.d are ignored; 11. the
// warning names what the suppressed hooks do, not more.
func TestDoctorRound3ManagedDropInsAndWarning(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "", "install", "claude")
	managedSettings(t, map[string]string{
		"managed-settings.json":                 `{}`,
		"managed-settings.d/.hidden.json":       `{"allowManagedHooksOnly": true}`,
		"managed-settings.d/team.json.disabled": `{"allowManagedHooksOnly": true}`,
	})
	if a := doctorJSON(t).agent(t, "claude-code"); a.Capture != kb.CaptureFull || a.HooksOff != "" {
		t.Fatalf("hidden or non-.json drop-ins were read: %+v", a)
	}
	// A managed SessionEnd keeps running under a user-level disableAllHooks:
	// sessions are still captured at their end, and the warning says only
	// what is lost.
	managedSettings(t, map[string]string{"managed-settings.json": `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"kb hook claude"}]}]}}`})
	setJSON(t, filepath.Join(home, ".claude", "settings.json"), "disableAllHooks", true)
	r := doctorJSON(t)
	p := r.problem("configured, but disableAllHooks is true in")
	if p == nil || strings.Contains(p.Message, "SessionEnd") || strings.Contains(p.Message, "not captured when they end") || !strings.Contains(p.Message, "sessions start without kb's rules") {
		t.Fatalf("warning: %+v\n%s", p, r.dump())
	}
}

// --- the review of merged #17 (fourth round) ---

// acceptArg is what a printed fix names after --accept-conflicts.
func acceptArg(t *testing.T, fix string) string {
	t.Helper()
	f := strings.Fields(fix)
	for i, w := range f {
		if w == "--accept-conflicts" && i+1 < len(f) {
			return f[i+1]
		}
	}
	t.Fatalf("no --accept-conflicts <name> in %q", fix)
	return ""
}

// P1: --accept-conflicts settles what it names, nothing else, and the
// commands doctor and the scan print name it. P2: the plan sees a revision
// conflict before the scan does, and a conflict is a status of its own.
func TestDoctorRound4ScopedAccept(t *testing.T) {
	base, home := hubEnv(t)
	aiproxy := mkRemoteRepo(t, base, "aiproxy")
	kubedl := mkRemoteRepo(t, base, "kubedl")
	must(t, "", "hub", "init")
	for _, repo := range []string{aiproxy, kubedl} {
		os.Chdir(repo)
		must(t, "claude-code", "add", "fact", "Seed fact for "+filepath.Base(repo), "-d", "so the project exists")
	}
	os.Chdir(base)
	topic := func(dir, file, name, desc string) {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, file), []byte("---\nname: "+name+"\ndescription: "+desc+"\ntype: project\n---\n\n"+desc+".\n"), 0o644)
	}
	one := filepath.Join(base, "mem-one")
	two := filepath.Join(base, "mem-two")
	topic(one, "project_one.md", "one", "Directory one deploys on Tuesdays")
	topic(two, "project_two.md", "two", "Directory two queues per team")
	scan := func(extra ...string) string {
		t.Helper()
		return must(t, "", append([]string{"extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model"}, extra...)...)
	}
	must(t, "", "extract", "--map-root", one+"=kubedl")
	must(t, "", "extract", "--map-root", two+"=aiproxy")
	scan()
	source := func(r *doctorReport, dir string) extract.SourceHealth {
		t.Helper()
		for _, s := range r.Sources {
			if s.Location == dir || s.Location == kb.RealPath(dir) {
				return s
			}
		}
		t.Fatalf("no source %s\n%s", dir, r.dump())
		return extract.SourceHealth{}
	}

	// Content conflicts in both: each entry edited by hand, each note edited.
	ids := map[string]string{one: "kubedl/facts/directory-one-deploys-on-tuesdays", two: "aiproxy/facts/directory-two-queues-per-team"}
	for dir, id := range ids {
		must(t, "codex", "update", id, "-b", "Edited by hand.", "-m", "merged by hand")
		topic(dir, filepath.Base(map[string]string{one: "project_one.md", two: "project_two.md"}[dir]), map[string]string{one: "one", two: "two"}[dir], "Edited note for "+filepath.Base(dir))
	}
	r := doctorJSON(t)
	for dir, id := range ids {
		m := source(r, dir)
		if m.Status != extract.StatusConflict || m.Conflicts != 1 {
			t.Fatalf("the plan must see the revision conflict before the scan (%s): %+v", dir, m)
		}
		var fix string
		for _, p := range r.Problems {
			if strings.Contains(p.Message, "in conflict") && strings.Contains(p.Message, id) {
				fix = p.Fix
			}
		}
		if acceptArg(t, fix) != id {
			t.Fatalf("conflict fix for %s names %q", id, fix)
		}
	}
	out := scan()
	if !strings.Contains(out, "--accept-conflicts "+ids[one]) || !strings.Contains(out, "--accept-conflicts "+ids[two]) {
		t.Fatalf("the scan must name what to accept:\n%s", out)
	}
	if m := source(doctorJSON(t), one); m.Status != extract.StatusConflict {
		t.Fatalf("after the scan a conflict is still not up to date: %+v", m)
	}
	scan("--accept-conflicts", ids[one])
	r = doctorJSON(t)
	if m := source(r, one); m.Status == extract.StatusConflict {
		t.Fatalf("the named conflict was not settled: %+v", m)
	}
	if m := source(r, two); m.Status != extract.StatusConflict {
		t.Fatalf("a conflict that was not named was settled: %+v", m)
	}
	scan("--accept-conflicts", ids[two])
	// The other kind of conflict: both notes turn into notes about the user,
	// which the scan does not apply over their entries.
	for dir := range ids {
		name := map[string]string{one: "project_one.md", two: "project_two.md"}[dir]
		os.WriteFile(filepath.Join(dir, name), []byte("---\nname: x\ndescription: The user prefers short PRs\ntype: user\n---\n\nShort PRs.\n"), 0o644)
	}
	scan()
	scan("--accept-conflicts", ids[one])
	r = doctorJSON(t)
	if m := source(r, one); m.Status == extract.StatusConflict {
		t.Fatalf("the named note-type conflict was not settled: %+v", m)
	}
	if m := source(r, two); m.Status != extract.StatusConflict {
		t.Fatalf("a note-type conflict that was not named was settled: %+v", m)
	}
	scan("--accept-conflicts", ids[two])
	topic(one, "project_one.md", "one", "Directory one deploys on Tuesdays and Thursdays")
	topic(two, "project_two.md", "two", "Directory two queues per team and per tenant")
	scan()

	// Two directories moved to other projects: both blocked.
	must(t, "", "extract", "--map-root", one+"=aiproxy")
	must(t, "", "extract", "--map-root", two+"=kubedl")
	r = doctorJSON(t)
	var fix string
	for _, p := range r.Problems {
		if strings.Contains(p.Subject, "mem-one") && strings.Contains(p.Message, "imported into kubedl") {
			fix = p.Fix
		}
	}
	if source(r, one).Status != extract.StatusBlocked || source(r, two).Status != extract.StatusBlocked {
		t.Fatalf("both blocked:\n%s", r.dump())
	}
	// Run the printed command, as printed.
	scan("--accept-conflicts", acceptArg(t, fix))
	r = doctorJSON(t)
	if m := source(r, one); m.Status == extract.StatusBlocked {
		t.Fatalf("the named directory is still blocked: %+v", m)
	}
	if m := source(r, two); m.Status != extract.StatusBlocked {
		t.Fatalf("a directory that was not named was moved: %+v", m)
	}
	if out := scan(); !strings.Contains(out, "mem-two: skipped") || !strings.Contains(out, "mem-two to import it into kubedl") {
		t.Fatalf("the scan must keep the other directory blocked and name it:\n%s", out)
	}
	// A bare --accept-conflicts names nothing: refused, not taken as "all"
	// (nor allowed to swallow the next flag).
	if _, errs, code := kbRun(t, "", "", "extract", "--scan", "claude-memory", "--accept-conflicts", "--cmd", "/nonexistent/model"); code == 0 || !strings.Contains(errs, "names what to settle") {
		t.Fatalf("a bare --accept-conflicts: %d %s", code, errs)
	}
	_ = home
}

// P2: a fetch by URL writes the upstream branch's line into FETCH_HEAD
// without moving the tracking ref: it is not credited to it.
func TestDoctorRound4FetchByURL(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	hub := filepath.Join(home, ".kb")
	remote := filepath.Join(t.TempDir(), "hub.git")
	git(t, hub, "init", "-q", "--bare", "-b", "main", remote)
	git(t, hub, "remote", "add", "origin", remote)
	must(t, "", "sync")
	other := filepath.Join(t.TempDir(), "other")
	git(t, hub, "clone", "-q", remote, other)
	os.WriteFile(filepath.Join(other, "global", "facts", "x.md"), []byte("---\ntitle: x\n---\n"), 0o644)
	git(t, other, "add", "-A")
	git(t, other, "commit", "-qm", "remote change")
	git(t, other, "push", "-q")
	git(t, hub, "reflog", "expire", "--expire=now", "--all") // only FETCH_HEAD could date the fetch
	git(t, hub, "fetch", "-q", remote, "main")
	r := doctorJSON(t)
	if r.Sync.UntrackedFetch == "" || r.Sync.Behind != 0 || r.Sync.LastFetch != "" {
		t.Fatalf("fetch by URL (its time must not be credited to origin/main): %+v", r.Sync)
	}
	if p := r.problem("a fetch by URL brought commit"); p == nil || !strings.Contains(p.Fix, "fetch origin") {
		t.Fatalf("no problem for the untracked fetch\n%s", r.dump())
	}
	git(t, hub, "fetch", "-q", "origin")
	if r = doctorJSON(t); r.Sync.UntrackedFetch != "" || r.Sync.Behind != 1 {
		t.Fatalf("after fetching the remote: %+v", r.Sync)
	}
}

// --- the review of #18 ---

// shellArgs splits a printed command the way a shell does (the part before
// any explanation in parentheses), with HOME expanded as the shell would.
func shellArgs(t *testing.T, fix string) []string {
	t.Helper()
	cmd := fix
	if i := strings.Index(cmd, " ("); i >= 0 {
		cmd = cmd[:i]
	}
	out, err := exec.Command("sh", "-c", "set -- "+cmd+"; for a in \"$@\"; do printf '%s\\n' \"$a\"; done").Output()
	if err != nil {
		t.Fatalf("sh %q: %v", cmd, err)
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

// 1 and 2: a printed repair acts on exactly the directory it names, even
// with a space in its path, and only while the directory still belongs to
// the project it promises.
func TestDoctorRound5RepairAsPrinted(t *testing.T) {
	base, home := hubEnv(t)
	must(t, "", "hub", "init")
	for _, name := range []string{"aiproxy", "kubedl", "cedar"} {
		repo := mkRemoteRepo(t, base, name)
		os.Chdir(repo)
		must(t, "claude-code", "add", "fact", "Seed fact for "+name, "-d", "so the project exists")
	}
	os.Chdir(base)
	team, notes := filepath.Join(home, "Team"), filepath.Join(home, "Team Notes")
	about := map[string]string{team: "Deploys freeze on Fridays", notes: "Volcano queues are created per tenant"}
	for _, dir := range []string{team, notes} {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "project_rule.md"), []byte("---\nname: r\ndescription: "+about[dir]+"\ntype: project\n---\n\n"+about[dir]+".\n"), 0o644)
		must(t, "", "extract", "--map-root", dir+"=aiproxy")
	}
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	for _, dir := range []string{team, notes} {
		must(t, "", "extract", "--map-root", dir+"=kubedl")
	}
	fixFor := func(r *doctorReport, dir string) string {
		t.Helper()
		for _, p := range r.Problems {
			if strings.HasSuffix(p.Subject, "/"+filepath.Base(dir)) && strings.Contains(p.Message, "imported into aiproxy") {
				return p.Fix
			}
		}
		t.Fatalf("no blocked problem for %s\n%s", dir, r.dump())
		return ""
	}
	status := func(r *doctorReport, dir string) string {
		for _, s := range r.Sources {
			if s.Location == dir || s.Location == kb.RealPath(dir) {
				return s.Status
			}
		}
		return ""
	}
	if out := must(t, "", "extract", "--scan", "claude-memory", "--dry-run", "--cmd", "/nonexistent/model"); !strings.Contains(out, "re-run with -p kubedl --accept-conflicts ~/'Team Notes' ") {
		t.Fatalf("the scan's own message must quote the path and bind the project:\n%s", out)
	}
	fix := fixFor(doctorJSON(t), notes)
	if !strings.Contains(fix, "-p kubedl") {
		t.Fatalf("the repair must bind the promised project: %s", fix)
	}
	args := shellArgs(t, fix)
	if args[0] != "kb" {
		t.Fatalf("printed command: %q", args)
	}
	must(t, "", args[1:]...)
	r := doctorJSON(t)
	if status(r, notes) == extract.StatusBlocked || status(r, team) != extract.StatusBlocked {
		t.Fatalf("the printed repair for %q acted on the wrong directory: notes %s, team %s\n%s", notes, status(r, notes), status(r, team), r.dump())
	}
	// A stray word (an unquoted path split by the shell) is refused.
	if _, errs, code := kbRun(t, "", "", "extract", "--scan", "claude-memory", "--accept-conflicts", team, "Notes"); code == 0 || !strings.Contains(errs, "unexpected argument") {
		t.Fatalf("a stray argument: %d %s", code, errs)
	}
	// The owner changes between doctor and the repair: it no longer moves
	// the directory into a project nobody chose.
	fix = fixFor(doctorJSON(t), team)
	must(t, "", "extract", "--map-root", team+"=cedar")
	must(t, "", shellArgs(t, fix)[1:]...)
	if got := must(t, "codex", "search", "Deploys freeze on Fridays", "-p", "cedar"); strings.Contains(got, "cedar/") {
		t.Fatalf("the repair imported into a project it did not name:\n%s", got)
	}
	if status(doctorJSON(t), team) != extract.StatusBlocked {
		t.Fatal("the directory should stay blocked until its new owner is settled")
	}
}

// 3: accepting settles the version the conflict recorded; a later edit of
// the note is kept as a conflict, not dropped.
func TestDoctorRound5AcceptRecordedVersion(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(transcriptLine(repo, "s", "hi")), 0o644)
	note := func(body string) {
		os.WriteFile(filepath.Join(mem, "project_deploy.md"), []byte("---\nname: deploy\ndescription: Aiproxy deploys on Tuesdays\ntype: project\n---\n\n"+body+"\n"), 0o644)
	}
	scan := func(extra ...string) string {
		t.Helper()
		return must(t, "", append([]string{"extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model"}, extra...)...)
	}
	note("Releases go out every Tuesday.")
	scan()
	id := "aiproxy/facts/aiproxy-deploys-on-tuesdays"
	must(t, "codex", "update", id, "-b", "Releases go out every Tuesday at noon.", "-m", "edited by hand")
	note("Releases go out every Tuesday after the freeze.") // revision 2 of the note
	if out := scan(); !strings.Contains(out, "1 conflicts") {
		t.Fatalf("conflict:\n%s", out)
	}
	must(t, "codex", "update", id, "-b", "Releases go out every Tuesday at noon, after the freeze.", "-m", "merged revision 2")
	note("Releases go out every Tuesday after the freeze; hotfixes any day.") // revision 3, not merged
	out := scan("--accept-conflicts", id)
	if !strings.Contains(out, "changed again after the conflict") {
		t.Fatalf("accepting must not drop the newer edit:\n%s", out)
	}
	for _, s := range doctorJSON(t).Sources {
		if s.Adapter == extract.AdapterClaudeMemory && s.Status != extract.StatusConflict {
			t.Fatalf("doctor after accepting with a newer edit: %+v", s)
		}
	}
	must(t, "codex", "update", id, "-b", "Releases go out every Tuesday at noon, after the freeze; hotfixes any day.", "-m", "merged revision 3")
	if out := scan("--accept-conflicts", id); strings.Contains(out, "conflict") {
		t.Fatalf("accepting the merged version:\n%s", out)
	}
	if out := scan(); strings.Contains(out, "conflict") {
		t.Fatalf("after accepting:\n%s", out)
	}
	// The same for a note that is no longer one note (a user note now):
	// accepted as recorded, not as edited after.
	user := func(body string) {
		os.WriteFile(filepath.Join(mem, "project_deploy.md"), []byte("---\nname: deploy\ndescription: The user deploys on Tuesdays\ntype: user\n---\n\n"+body+"\n"), 0o644)
	}
	user("The user deploys on Tuesdays.")
	if out := scan(); !strings.Contains(out, "can no longer be imported as one note") {
		t.Fatalf("note-type conflict:\n%s", out)
	}
	user("The user deploys on Tuesdays and Thursdays.")
	if out := scan("--accept-conflicts", id); !strings.Contains(out, "can no longer be imported as one note") {
		t.Fatalf("accepting a note-type conflict must not take a later edit:\n%s", out)
	}
}

// 4: the plan follows a rename into the checks after it, as the scan does.
func TestDoctorRound5RenameThenConflict(t *testing.T) {
	base, home := hubEnv(t)
	repo := mkRemoteRepo(t, base, "aiproxy")
	must(t, "", "hub", "init")
	os.Chdir(repo)
	must(t, "claude-code", "add", "fact", "Seed fact", "-d", "so the project exists")
	pdir := filepath.Join(home, ".claude", "projects", "-x-aiproxy")
	mem := filepath.Join(pdir, "memory")
	os.MkdirAll(mem, 0o755)
	os.WriteFile(filepath.Join(pdir, "s.jsonl"), []byte(transcriptLine(repo, "s", "hi")), 0o644)
	old := filepath.Join(mem, "project_deploy.md")
	os.WriteFile(old, []byte("---\nname: deploy\ndescription: Aiproxy deploys on Tuesdays\ntype: project\n---\n\nReleases go out every Tuesday.\n"), 0o644)
	must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model")
	must(t, "codex", "update", "aiproxy/facts/aiproxy-deploys-on-tuesdays", "-b", "Releases go out every Tuesday at noon.", "-m", "edited by hand")
	os.Remove(old)
	os.WriteFile(filepath.Join(mem, "project_deploy_days.md"), []byte("---\nname: deploy\ndescription: Aiproxy deploys on Tuesdays\ntype: project\n---\n\nReleases go out every Tuesday and Thursday.\n"), 0o644)
	for _, s := range doctorJSON(t).Sources {
		if s.Adapter == extract.AdapterClaudeMemory && (s.Conflicts != 1 || s.Status != extract.StatusConflict) {
			t.Fatalf("the plan must see the conflict behind the rename: %+v", s)
		}
	}
	if out := must(t, "", "extract", "--scan", "claude-memory", "--cmd", "/nonexistent/model"); !strings.Contains(out, "1 renamed") || !strings.Contains(out, "1 conflicts") {
		t.Fatalf("the scan:\n%s", out)
	}
}

// 5: a symbolic link and its target can select different stores, so
// discovery is cached by the path as given: the result does not depend on
// which session comes first.
func TestDoctorRound5SymlinkedSessionDirectory(t *testing.T) {
	base, home := hubEnv(t)
	inner := mkRemoteRepo(t, base, "aiproxy")
	own := mkRemoteRepo(t, base, "agent-kb")
	must(t, "", "hub", "init")
	must(t, "", "install", "claude") // user-wide capture hooks
	os.Chdir(own)
	must(t, "", "init") // its own bundle
	target := filepath.Join(inner, "pkg")
	link := filepath.Join(own, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symbolic links here")
	}
	pdir := filepath.Join(home, ".claude", "projects", "-x")
	os.MkdirAll(pdir, 0o755)
	os.Chdir(base)
	for _, order := range [][2]string{{link, target}, {target, link}} {
		os.WriteFile(filepath.Join(pdir, "a.jsonl"), []byte(transcriptLine(order[0], "a", "hi")), 0o644)
		os.WriteFile(filepath.Join(pdir, "b.jsonl"), []byte(transcriptLine(order[1], "b", "hi")), 0o644)
		tr := doctorJSON(t).source(t, "claude-code", "transcripts")
		if tr.Files != 2 || tr.Capture != extract.CaptureMixed {
			t.Fatalf("sessions in %s then %s: %+v", order[0], order[1], tr)
		}
	}
}

// 6 and 7: FETCH_HEAD's last line for the upstream branch is the latest
// look at it; a commit the tracking ref lacks, or an older one seen after
// it moved, is reported.
func TestDoctorRound5FetchObservations(t *testing.T) {
	_, home := hubEnv(t)
	must(t, "", "hub", "init")
	hub := filepath.Join(home, ".kb")
	remote := filepath.Join(t.TempDir(), "hub.git")
	git(t, hub, "init", "-q", "--bare", "-b", "main", remote)
	git(t, hub, "remote", "add", "origin", remote)
	must(t, "", "sync")
	os.WriteFile(filepath.Join(hub, "global", "facts", "y.md"), []byte("---\ntitle: y\n---\n"), 0o644)
	git(t, hub, "add", "-A")
	git(t, hub, "commit", "-qm", "second")
	git(t, hub, "push", "-q")
	git(t, hub, "fetch", "-q", "origin")
	other := filepath.Join(t.TempDir(), "other")
	git(t, hub, "clone", "-q", remote, other)
	os.WriteFile(filepath.Join(other, "global", "facts", "x.md"), []byte("---\ntitle: x\n---\n"), 0o644)
	git(t, other, "add", "-A")
	git(t, other, "commit", "-qm", "remote change")
	git(t, other, "push", "-q")
	// --append: the tracking ref's commit first, the new tip after it.
	git(t, hub, "reflog", "expire", "--expire=now", "--all")
	git(t, hub, "fetch", "-q", "--append", remote, "main")
	r := doctorJSON(t)
	if r.Sync.UntrackedFetch == "" || r.Sync.LastFetch != "" {
		t.Fatalf("an appended fetch of a newer tip: %+v", r.Sync)
	}
	// The remote rewinds by one commit, seen by a fetch by URL after the
	// tracking ref last moved.
	git(t, hub, "fetch", "-q", "origin") // the tracking ref takes the remote's tip
	git(t, other, "reset", "-q", "--hard", "HEAD~2")
	git(t, other, "push", "-q", "--force")
	git(t, hub, "fetch", "-q", remote, "main")
	later := time.Now().Add(time.Minute)
	fh := filepath.Join(hub, ".git", "FETCH_HEAD")
	os.Chtimes(fh, later, later)
	r = doctorJSON(t)
	if r.Sync.RewoundFetch == "" || r.problem("may have been rewound") == nil {
		t.Fatalf("a rewind seen after the tracking ref moved: %+v\n%s", r.Sync, r.dump())
	}
	// The same observation from before the tracking ref moved is old news.
	earlier := time.Now().Add(-time.Hour)
	os.Chtimes(fh, earlier, earlier)
	if r = doctorJSON(t); r.Sync.RewoundFetch != "" {
		t.Fatalf("an older observation reported as a rewind: %+v", r.Sync)
	}
}
