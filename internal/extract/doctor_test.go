package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// ReportErrors reads the reports the scans really print: a directory's
// summary line with its error count and details, a file the model path
// could not import, and a failure of the whole scan.
func TestReportErrors(t *testing.T) {
	home := homeDir()
	dir := filepath.Join(home, ".claude", "projects", "-x", "memory")
	other := filepath.Join(home, ".claude", "projects", "-y", "memory")
	bad := (&rootReport{imported: 1, errors: 1, details: []string{"error: b.md could not be read"}}).line(MemoryRoot{Dir: dir, Project: "p"}, false)
	good := (&rootReport{imported: 2}).line(MemoryRoot{Dir: other, Project: "q"}, false)
	report := []string{good, bad, displayPath(filepath.Join(other, "n.md")) + ": error: extractor x: not found", displayPath(other) + ": skipped (no project could be established)"}
	errs := ReportErrors(report)
	if len(errs) != 2 || errs[0] != bad {
		t.Fatalf("errors: %q", errs)
	}
	r := BackgroundRun{Errors: errs}
	if !r.mentions(dir) || !r.mentions(other) || r.mentions(filepath.Join(home, ".claude", "projects", "-z", "memory")) {
		t.Fatalf("attribution: %q", errs)
	}
	// An error about no directory in particular concerns them all.
	whole := ReportErrors([]string{"claude memory: error: import ledger is locked"})
	if len(whole) != 1 || !(BackgroundRun{Errors: whole}).mentions(dir) {
		t.Fatalf("scan-wide error: %q", whole)
	}
	if got := ReportErrors([]string{good, displayPath(other) + ": skipped (not in the selected projects)"}); len(got) != 0 {
		t.Fatalf("no errors expected: %q", got)
	}
}

// Store discovery runs git: it is asked once per directory, however many
// sessions started there.
func TestFeedsAskedOncePerDirectory(t *testing.T) {
	s := testStore(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	dir := filepath.Join(claudeDir(), "projects", "-x")
	os.MkdirAll(dir, 0o755)
	for i := 0; i < 200; i++ {
		line := `{"type":"user","cwd":"` + s.CodeRoot + `","sessionId":"s","message":{"role":"user","content":"hi"}}` + "\n"
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("s%03d.jsonl", i)), []byte(line), 0o644)
	}
	calls := map[string]int{}
	d := DiagnoseSources(s, SourceCheck{
		HooksAt: func(string) map[string]bool { return map[string]bool{"SessionEnd": true, "PreCompact": true} },
		Feeds:   func(dir string) bool { calls[kb.RealPath(dir)]++; return true },
	})
	if calls[kb.RealPath(s.CodeRoot)] != 1 {
		t.Fatalf("store discovery ran %d times for 200 sessions from one directory", calls[kb.RealPath(s.CodeRoot)])
	}
	for dir, n := range calls {
		if n > 1 {
			t.Fatalf("store discovery ran %d times for %s", n, dir)
		}
	}
	for _, h := range d.Sources {
		if h.Adapter == "claude-transcript" && (h.Files != 200 || h.Capture != CaptureHook) {
			t.Fatalf("transcripts: %+v", h)
		}
	}
}
