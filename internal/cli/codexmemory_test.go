package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCodexSummary writes one Codex session summary: plain "key: value"
// header lines (git_branch only when branch is set), a blank line, the body.
func writeCodexSummary(t *testing.T, home, store, name, thread, updated, cwd, branch, body string) string {
	t.Helper()
	p := filepath.Join(home, store, "rollout_summaries", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	h := "thread_id: " + thread + "\nupdated_at: " + updated + "\nrollout_path: " + filepath.Join(home, "sessions", "rollout-"+thread+".jsonl") + "\ncwd: " + cwd + "\n"
	if branch != "" {
		h += "git_branch: " + branch + "\n"
	}
	if err := os.WriteFile(p, []byte(h+"\n# Session\n\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// recordingModel is a model stand-in that keeps each prompt and answers
// with one claim: the prompt's first "LESSON: " line, which it asks to put
// in global.
func recordingModel(t *testing.T, dir string) (cmd string, prompts func() []string) {
	t.Helper()
	calls := filepath.Join(dir, "calls")
	os.MkdirAll(calls, 0o755)
	cmd = filepath.Join(dir, "model.sh")
	os.WriteFile(cmd, []byte(`#!/bin/sh
N=$(ls '`+calls+`' | wc -l | tr -d ' ')
F='`+calls+`'/$(printf '%03d' "$N").txt
cat > "$F"
T=$(sed -n 's/^LESSON: //p' "$F" | head -1)
printf '[{"type":"learning","project":"global","title":"%s","description":"%s"}]' "$T" "$T"
`), 0o755)
	return cmd, func() []string {
		files, _ := filepath.Glob(filepath.Join(calls, "*.txt"))
		var out []string
		for _, f := range files {
			data, _ := os.ReadFile(f)
			out = append(out, string(data))
		}
		return out
	}
}

// Codex's memory in a hub: one unit per session, from either store, routed
// to the project its cwd belongs to; the v1 aggregates are not read while
// there are summaries; a session with no project stays out.
func TestCodexMemorySessions(t *testing.T) {
	base, home := hubEnv(t)
	aiproxy := mkRemoteRepo(t, base, "aiproxy")
	kubedl := mkRemoteRepo(t, base, "kubedl")
	must(t, "", "hub", "init")
	// A custom CODEX_HOME is the one read; the default location is not.
	codex := filepath.Join(base, "custom-codex")
	t.Setenv("CODEX_HOME", codex)
	writeCodexSummary(t, filepath.Join(home, ".codex"), "memories", "2026-11-01T09-00-00-zzzz-decoy.md", "t-decoy", "2026-11-01T09:10:00+00:00", aiproxy, "main",
		"LESSON: The decoy at the default location must never be read\n")
	scratch := filepath.Join(base, "scratch")
	os.MkdirAll(scratch, 0o755)

	v1only := writeCodexSummary(t, codex, "memories", "2026-11-01T10-00-00-aaaa-webhooks.md", "t-v1", "2026-11-01T10:30:00+00:00", aiproxy, "main",
		"LESSON: Payment webhooks retry for three days before giving up\n")
	// No git_branch line: the session had none.
	v2only := writeCodexSummary(t, codex, "memories_v2", "2026-11-02T10-00-00-bbbb-volcano.md", "t-v2", "2026-11-02T10:30:00+00:00", filepath.Join(kubedl, "pkg"), "",
		"LESSON: Volcano rejects podgroups without minMember\n")
	// Dual write: the same session in both stores, under other names and
	// with other text.
	dualV1 := writeCodexSummary(t, codex, "memories", "2026-11-03T10-00-00-cccc-grafana_alerts_fire_twice.md", "t-dual", "2026-11-03T10:30:00+00:00", aiproxy, "feature/alerts",
		"LESSON: Grafana alerting duplicates pages when both regions scrape\nV1-ONLY-DETAIL: the longer v1 rendering.\n")
	dualV2 := writeCodexSummary(t, codex, "memories_v2", "2026-11-03T10-00-00-cccc-grafana_alerts.md", "t-dual", "2026-11-03T10:30:00+00:00", aiproxy, "feature/alerts",
		"LESSON: Grafana alerting duplicates pages when both regions scrape\n")
	writeCodexSummary(t, codex, "memories", "2026-11-04T10-00-00-dddd-scratch.md", "t-scratch", "2026-11-04T10:30:00+00:00", scratch, "",
		"LESSON: Scratch directory notes belong to no project\n")
	// The v1 aggregates, derived from the same sessions.
	os.WriteFile(filepath.Join(codex, "memories", "MEMORY.md"), []byte("LESSON: Aggregated memory must not be imported as its own evidence\n"), 0o644)
	os.WriteFile(filepath.Join(codex, "memories", "raw_memories.md"), []byte("LESSON: Raw memories must not be imported either\n"), 0o644)

	model, prompts := recordingModel(t, base)
	out := must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	for _, want := range []string{
		codex + " [codex session summaries]: 4 session(s) in 5 file(s): 3 imported, 0 unchanged, 1 also summarised in the other store (read once), 1 without a project (not imported)",
		"aiproxy " + v1only + ": added 1",
		"kubedl " + v2only + ": added 1",
		"aiproxy " + dualV2 + ": added 1",
		"they are never taken as global knowledge",
		"    not in a repository kb ties to a project: " + scratch + " (1)",
		filepath.Join(codex, "memories") + "/{MEMORY.md, raw_memories.md}: not imported",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("scan output lacks %q:\n%s", want, out)
		}
	}
	sent := prompts()
	if len(sent) != 3 {
		t.Fatalf("%d model calls, want 3 (one per session with a project)", len(sent))
	}
	all := strings.Join(sent, "\n")
	for _, never := range []string{"decoy", "Aggregated memory", "Raw memories", "Scratch directory", "V1-ONLY-DETAIL"} {
		if strings.Contains(all, never) {
			t.Errorf("a prompt contains %q", never)
		}
	}
	if !strings.Contains(all, "cwd: "+filepath.Join(kubedl, "pkg")) {
		t.Errorf("the summary was not sent whole:\n%s", all)
	}
	// The third session's prompt lists what the first two added, though a
	// store routed to another repository added one of them.
	for _, title := range []string{"- Payment webhooks retry for three days before giving up", "- Volcano rejects podgroups without minMember"} {
		if !strings.Contains(sent[2], title) {
			t.Errorf("the third prompt does not list %q:\n%s", title, sent[2])
		}
	}
	// A session's project is not the model's to choose.
	if strings.Contains(all, `"project": "<one of`) {
		t.Errorf("the prompt offers other projects:\n%s", sent[0])
	}
	if strings.Contains(out, dualV1) {
		t.Errorf("the v1 copy of a dual-written session was read:\n%s", out)
	}
	// Each session's entry is in its project, dated and traced by the
	// summary; nothing went to global.
	entry, err := os.ReadFile(filepath.Join(home, ".kb", "projects", "aiproxy", "learnings", "payment-webhooks-retry-for-three-days-before-giving-up.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"origin_session: t-v1", "last_modified: \"2026-11-01T10:30:00Z\"", "saved in codex's memory"} {
		if !strings.Contains(string(entry), want) {
			t.Errorf("entry lacks %q:\n%s", want, entry)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".kb", "projects", "kubedl", "learnings", "volcano-rejects-podgroups-without-minmember.md")); err != nil {
		t.Errorf("the v2-only session's entry: %v", err)
	}
	// The model asked for global every time.
	g, _ := filepath.Glob(filepath.Join(home, ".kb", "global", "*", "*.md"))
	for _, f := range g {
		if filepath.Base(f) != "index.md" {
			t.Errorf("a codex session reached global: %s", f)
		}
	}
	// The scan ran outside both repositories, and the projects it created
	// record the repository their sessions ran in.
	for _, name := range []string{"aiproxy", "kubedl"} {
		if pf, _ := os.ReadFile(filepath.Join(home, ".kb", "projects", name, "project.yaml")); !strings.Contains(string(pf), "github.com/atlascloudteam/"+name) {
			t.Errorf("projects/%s/project.yaml does not record its repository:\n%s", name, pf)
		}
	}

	// An unchanged scan sends nothing.
	out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "0 imported, 3 unchanged") || len(prompts()) != 3 {
		t.Fatalf("rescan made %d model calls:\n%s", len(prompts())-3, out)
	}
	// Codex starts writing v2 too: a session imported from v1 gets a v2
	// copy of the same state. What was imported still stands.
	writeCodexSummary(t, codex, "memories_v2", "2026-11-01T10-00-00-aaaa-webhook_retries.md", "t-v1", "2026-11-01T10:30:00+00:00", aiproxy, "main",
		"LESSON: Webhooks are retried for three days\n")
	if out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model); !strings.Contains(out, "0 imported, 3 unchanged, 2 also summarised") || len(prompts()) != 3 {
		t.Fatalf("a new v2 copy of an imported session sent it again:\n%s", out)
	}
	// The copy not read changes (same session state): the session still
	// stands as imported.
	os.WriteFile(dualV1, append(readBytes(t, dualV1), []byte("Edited again by v1.\n")...), 0o644)
	if out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model); !strings.Contains(out, "3 unchanged") || len(prompts()) != 3 {
		t.Fatalf("a change to the copy not read sent the session again:\n%s", out)
	}
	// The session goes on: its newer summary is read.
	writeCodexSummary(t, codex, "memories", "2026-11-03T10-00-00-cccc-grafana_alerts_fire_twice.md", "t-dual", "2026-11-05T08:00:00+00:00", aiproxy, "feature/alerts",
		"LESSON: Grafana silences expire after the maintenance window ends\n")
	out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "aiproxy "+dualV1+": added 1") || len(prompts()) != 4 {
		t.Fatalf("the newer summary of a session:\n%s", out)
	}

	// A summary too large to send: nothing is cut or sent, it is reported
	// on every scan, and a change past the first 200 KiB is seen.
	big := writeCodexSummary(t, codex, "memories", "2026-11-06T10-00-00-eeee-big.md", "t-big", "2026-11-06T10:30:00+00:00", aiproxy, "main",
		"LESSON: A large session\n"+strings.Repeat("log line that keeps going\n", 9000))
	if st, _ := os.Stat(big); st.Size() <= 220<<10 {
		t.Fatalf("fixture is only %d bytes", st.Size())
	}
	out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "1 too large (pending)") || !strings.Contains(out, "aiproxy "+big+": too large to send") || strings.Contains(out, "since the last scan") || len(prompts()) != 4 {
		t.Fatalf("first scan of a large summary:\n%s", out)
	}
	if out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model); !strings.Contains(out, "too large to send") || !strings.Contains(out, "unchanged since the last scan") {
		t.Fatalf("second scan of a large summary:\n%s", out)
	}
	data := readBytes(t, big)
	copy(data[len(data)-10:], "CHANGED!!\n")
	os.WriteFile(big, data, 0o644)
	if out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model); !strings.Contains(out, "changed since the last scan") || len(prompts()) != 4 {
		t.Fatalf("a change past 200 KiB:\n%s", out)
	}
	os.Remove(big)

	// -p takes the sessions that ran in the selected projects, whole: a
	// later full scan does not send them again.
	writeCodexSummary(t, codex, "memories_v2", "2026-11-07T10-00-00-ffff-kubedl.md", "t-k2", "2026-11-07T10:30:00+00:00", kubedl, "main",
		"LESSON: Kubedl controllers need leader election in every region\n")
	writeCodexSummary(t, codex, "memories_v2", "2026-11-07T11-00-00-gggg-aiproxy.md", "t-a2", "2026-11-07T11:30:00+00:00", aiproxy, "main",
		"LESSON: Aiproxy streams must flush every server-sent event\n")
	out = must(t, "", "extract", "--scan", "codex-memory", "-p", "kubedl", "--cmd", model)
	if !strings.Contains(out, "1 imported, 1 unchanged") || !strings.Contains(out, "3 not in the selected projects") || len(prompts()) != 5 {
		t.Fatalf("-p kubedl:\n%s", out)
	}
	out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "1 imported, 4 unchanged") || len(prompts()) != 6 || !strings.Contains(prompts()[5], "Aiproxy streams") {
		t.Fatalf("full scan after -p:\n%s", out)
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// In a repository bundle, a session belongs to it when it ran inside the
// repository; the others are counted, not imported. Without any session
// summaries, the v1 aggregates are read as before, whole or not at all.
func TestCodexMemoryInARepository(t *testing.T) {
	dir := setupRepo(t)
	must(t, "", "init")
	tmp := t.TempDir()
	codex := filepath.Join(tmp, "codex")
	t.Setenv("CODEX_HOME", codex)
	other := filepath.Join(tmp, "other-repo")
	os.MkdirAll(other, 0o755)
	git(t, other, "init", "-q", "-b", "main")
	writeCodexSummary(t, codex, "memories", "2026-11-01T10-00-00-aaaa-here.md", "t-here", "2026-11-01T10:30:00+00:00", filepath.Join(dir, "src"), "",
		"LESSON: The app config loader rejects unknown keys\n")
	writeCodexSummary(t, codex, "memories_v2", "2026-11-01T11-00-00-bbbb-elsewhere.md", "t-elsewhere", "2026-11-01T11:30:00+00:00", other, "main",
		"LESSON: Another repository's lesson stays there\n")
	model, prompts := recordingModel(t, tmp)
	out := must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "2 session(s) in 2 file(s): 1 imported, 0 unchanged, 1 ran outside this repository") || len(prompts()) != 1 || strings.Contains(prompts()[0], "Another repository") {
		t.Fatalf("repo-mode scan:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "knowledge", "learnings", "the-app-config-loader-rejects-unknown-keys.md")); err != nil {
		t.Fatalf("entry in the bundle: %v\n%s", err, out)
	}
	if out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model); !strings.Contains(out, "0 imported, 1 unchanged") || len(prompts()) != 1 {
		t.Fatalf("rescan:\n%s", out)
	}

	// An older Codex: aggregates only. A small one is imported; one larger
	// than an import takes is reported, not cut.
	old := filepath.Join(tmp, "old-codex")
	t.Setenv("CODEX_HOME", old)
	os.MkdirAll(filepath.Join(old, "memories"), 0o755)
	os.WriteFile(filepath.Join(old, "memories", "MEMORY.md"), []byte("LESSON: Release tags are signed with the team key\n"), 0o644)
	os.WriteFile(filepath.Join(old, "memories", "raw_memories.md"), []byte("LESSON: Everything raw\n"+strings.Repeat("raw memory line\n", 15000)), 0o644)
	out = must(t, "", "extract", "--scan", "codex-memory", "--cmd", model)
	if !strings.Contains(out, "MEMORY.md: added 1") || !strings.Contains(out, "raw_memories.md: skipped (too large to send") || len(prompts()) != 2 {
		t.Fatalf("aggregates without summaries:\n%s", out)
	}
}
