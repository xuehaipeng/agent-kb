package extract

import (
	"path/filepath"
	"testing"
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
