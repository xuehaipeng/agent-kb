package extract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

func claudeLine(uuid, session, role, text string) string {
	return `{"type":"` + role + `","uuid":"` + uuid + `","cwd":"/r","sessionId":"` + session + `","message":{"role":"` + role + `","content":"` + text + `"}}` + "\n"
}

// A branched session's transcript starts with turns copied from the session
// it came from, which keep that session's id. The file belongs to the session
// on its latest line, and each turn keeps its uuid.
func TestParseBranchedTranscript(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fork.jsonl")
	os.WriteFile(p, []byte(claudeLine("u1", "parent", "user", "q")+claudeLine("u2", "parent", "assistant", "a")+claudeLine("f1", "fork", "user", "next")), 0o644)
	tr, err := ParseJSONL(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	if tr.SessionID != "fork" {
		t.Fatalf("session %q, want the branch's own", tr.SessionID)
	}
	var ids []string
	for _, m := range tr.Messages {
		ids = append(ids, m.UUID)
	}
	if strings.Join(ids, ",") != "u1,u2,f1" {
		t.Fatalf("uuids %v", ids)
	}
	// A range stops at the last complete line inside it.
	st, _ := os.Stat(p)
	part, err := parseJSONL(p, 0, st.Size()-1)
	if err != nil || len(part.Messages) != 2 {
		t.Fatalf("range: %+v %v", part, err)
	}
	if none, _ := parseJSONL(p, st.Size()+10, st.Size()+20); len(none.Messages) != 0 {
		t.Fatalf("a range past the end of the file: %+v", none.Messages)
	}
}

func TestDropTaken(t *testing.T) {
	tr := &Transcript{Messages: []Message{{Role: "user", Text: "a", UUID: "u1"}, {Role: "user", Text: "b", UUID: "u2"}, {Role: "user", Text: "codex line"}, {Role: "user", Text: "b again", UUID: "u2"}}}
	kept := dropTaken(tr, map[string]bool{"u1": true})
	if strings.Join(kept, ",") != "u2" || tr.Taken != 2 || len(tr.Messages) != 2 || tr.Messages[1].Text != "codex line" {
		t.Fatalf("kept %v taken %d messages %+v", kept, tr.Taken, tr.Messages)
	}
}

func TestTurnRecordIsBoundedAndPerProject(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "knowledge")
	os.MkdirAll(bundle, 0o755)
	os.WriteFile(filepath.Join(bundle, kb.ConfigFile), []byte(kb.DefaultConfigYAML), 0o644)
	s, err := kb.Open(bundle)
	if err != nil {
		t.Fatal(err)
	}
	old := maxTakenTurns
	maxTakenTurns = 4
	t.Cleanup(func() { maxTakenTurns = old })

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(recordTurns(s, "/a.jsonl", "s1", "transcript", []string{"a1", "a2"}))
	must(recordTurns(s, "/b.jsonl", "s2", "transcript", []string{"a2", "b1", ""})) // a2 is there already
	l, _ := loadTurnLedger(s)
	if len(l.Batches) != 2 || strings.Join(l.Batches[1].UUIDs, ",") != "b1" {
		t.Fatalf("batches %+v", l.Batches)
	}
	// Past the bound the oldest run's turns go first.
	must(recordTurns(s, "/c.jsonl", "s3", "transcript", []string{"c1", "c2"}))
	if taken := takenTurns(s); taken["a1"] || taken["a2"] || !taken["b1"] || !taken["c2"] {
		t.Fatalf("after eviction: %v", taken)
	}
	// One run larger than the bound keeps its latest turns.
	must(recordTurns(s, "/d.jsonl", "s4", "transcript", []string{"d1", "d2", "d3", "d4", "d5"}))
	if l, _ := loadTurnLedger(s); len(l.Batches) != 1 || strings.Join(l.Batches[0].UUIDs, ",") != "d2,d3,d4,d5" {
		t.Fatalf("oversized run: %+v", l.Batches)
	}
	// A turn taken for one project is not taken for another.
	s.Project = "other"
	if len(takenTurns(s)) != 0 {
		t.Fatal("another project sees this project's turns")
	}
	// A record from a newer kb is left alone.
	s.Project = ""
	os.WriteFile(turnsPath(s), []byte(`{"version":99,"batches":[]}`), 0o644)
	if err := recordTurns(s, "/e.jsonl", "s5", "transcript", []string{"e1"}); err == nil {
		t.Fatal("a newer record was overwritten")
	}
	if data, _ := os.ReadFile(turnsPath(s)); !strings.Contains(string(data), `"version":99`) {
		t.Fatalf("record: %s", data)
	}
}
