package extract

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

func claudeLine(uuid, session, role, text string) string {
	return `{"type":"` + role + `","uuid":"` + uuid + `","cwd":"/r","sessionId":"` + session + `","message":{"role":"` + role + `","content":"` + text + `"}}` + "\n"
}

// A branched session's transcript starts with turns copied from the session
// it came from, which keep that session's id. The file belongs to the session
// on its latest line, and each turn keeps its uuid and its session.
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
		ids = append(ids, m.UUID+"@"+m.Session)
	}
	if strings.Join(ids, ",") != "u1@parent,u2@parent,f1@fork" {
		t.Fatalf("turns %v", ids)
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

func TestDropTurns(t *testing.T) {
	msgs := []Message{{Role: "user", Text: "a", UUID: "u1"}, {Role: "user", Text: "b", UUID: "u2"}, {Role: "user", Text: "codex line"}, {Role: "user", Text: "b again", UUID: "u2"}, {Role: "user", Text: "c", UUID: "u3"}}
	states := map[string]turnState{"u1": turnTaken, "u3": turnSending}
	kept, taken, sending := dropTurns(msgs, func(u string) turnState { return states[u] })
	if len(kept) != 2 || kept[0].UUID != "u2" || kept[1].Text != "codex line" || taken != 1 || sending != 1 {
		t.Fatalf("kept %+v taken %d sending %d", kept, taken, sending)
	}
}

// Each session's turns are condensed apart, and a part names only the turns
// its text holds: one shortened out of a long prompt is not among them.
func TestSplitParts(t *testing.T) {
	long := strings.Repeat("x", 2000)
	msgs := []Message{{Role: "user", Text: "early", UUID: "p0", Session: "parent"}}
	for i := 0; i < 40; i++ {
		msgs = append(msgs, Message{Role: "assistant", Text: long, UUID: fmt.Sprint("p", i+1), Session: "parent"})
	}
	msgs = append(msgs, Message{Role: "user", Text: "next", UUID: "f1", Session: "fork"}, Message{Role: "user", Text: "no session"})
	parts, n := splitParts(msgs, "fork")
	if len(parts) != 2 || parts[0].session != "parent" || parts[1].session != "fork" {
		t.Fatalf("parts %+v", parts)
	}
	if strings.Contains(parts[0].text, "early") || parts[0].turns[0] == "p0" || len(parts[0].turns) >= 41 || parts[0].turns[len(parts[0].turns)-1] != "p40" {
		t.Fatalf("the parent's part holds %d turns from %s", len(parts[0].turns), parts[0].turns[0])
	}
	if strings.Join(parts[1].turns, ",") != "f1" || !strings.Contains(parts[1].text, "no session") || n != len(parts[0].text)+len(parts[1].text) {
		t.Fatalf("the fork's part %+v, n %d", parts[1], n)
	}
}

func testStore(t *testing.T) *kb.Store {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), "knowledge")
	os.MkdirAll(bundle, 0o755)
	os.WriteFile(filepath.Join(bundle, kb.ConfigFile), []byte(kb.DefaultConfigYAML), 0o644)
	s, err := kb.Open(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A run reserves the turns it sends before calling the model: another run
// leaves them out meanwhile. A claim whose process is gone, or whose time
// is up, no longer holds.
func TestTurnReservation(t *testing.T) {
	s := testStore(t)
	all := func(uuids ...string) func(func(string) turnState) []string {
		return func(state func(string) turnState) []string {
			var free []string
			for _, u := range uuids {
				if state(u) == turnFree {
					free = append(free, u)
				}
			}
			return free
		}
	}
	a, err := reserveTurns(s, "/a.jsonl", time.Hour, all("x1", "x2"))
	if err != nil || a.id == "" {
		t.Fatalf("reserve: %v %+v", err, a)
	}
	var got []string
	b, _ := reserveTurns(s, "/b.jsonl", time.Hour, func(state func(string) turnState) []string {
		got = all("x1", "x2", "x3")(state)
		return got
	})
	if strings.Join(got, ",") != "x3" {
		t.Fatalf("a second run took %v", got)
	}
	// a's model answered for x1 only; then it fails, giving x2 back.
	if err := a.commit("s", "transcript", []string{"x1"}); err != nil {
		t.Fatal(err)
	}
	if err := a.release(); err != nil {
		t.Fatal(err)
	}
	if err := b.release(); err != nil {
		t.Fatal(err)
	}
	l, _ := loadTurnLedger(s)
	if st := l.states(time.Now(), ""); st["x1"] != turnTaken || st["x2"] != turnFree || st["x3"] != turnFree || len(l.Pending) != 0 {
		t.Fatalf("states %v pending %+v", st, l.Pending)
	}

	// A claim by a process that has ended, and one whose time is up.
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Skip("no true command")
	}
	changeTurns(s, func(l *turnLedger) {
		now := time.Now()
		l.Pending = []turnClaim{
			{ID: "dead", Host: hostname(), PID: ended.Process.Pid, Until: now.Add(time.Hour).UTC().Format(time.RFC3339), UUIDs: []string{"y1"}},
			{ID: "late", Host: hostname(), PID: os.Getpid(), Until: now.Add(-time.Minute).UTC().Format(time.RFC3339), UUIDs: []string{"y2"}},
			{ID: "away", Host: "another-machine", PID: 1, Until: now.Add(time.Hour).UTC().Format(time.RFC3339), UUIDs: []string{"y3"}},
		}
	})
	c, _ := reserveTurns(s, "/c.jsonl", time.Hour, func(state func(string) turnState) []string {
		got = all("y1", "y2", "y3")(state)
		return got
	})
	if strings.Join(got, ",") != "y1,y2" {
		t.Fatalf("free after lapsed claims: %v", got)
	}
	if l, _ := loadTurnLedger(s); len(l.Pending) != 2 || l.Pending[0].ID != "away" || l.Pending[1].ID != c.id {
		t.Fatalf("lapsed claims are not dropped: %+v", l.Pending)
	}
}

// A rescan of a transcript with nothing new, or too little to extract, does
// not read the record of taken turns.
func TestShortDeltaLeavesTheRecordUnread(t *testing.T) {
	s := testStore(t)
	p := filepath.Join(t.TempDir(), "sess.jsonl")
	os.WriteFile(p, []byte(claudeLine("u1", "sess", "user", strings.Repeat("deploys need a canary. ", 100))), 0o644)
	actor := kb.Actor{Producer: "claude-code"}
	before := ledgerReads.Load()
	if r, err := Run(s, Options{Path: p, Source: "claude", Actor: actor, DryRun: true}); err != nil || r.Prompt == "" || ledgerReads.Load() == before {
		t.Fatalf("enough new text is checked against the record: %v %+v (reads %d)", err, r, ledgerReads.Load()-before)
	}
	abs, _ := filepath.Abs(p)
	saveState(s, abs, int64(len(claudeLine("u1", "sess", "user", strings.Repeat("deploys need a canary. ", 100)))))
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(claudeLine("u2", "sess", "user", "ok"))
	f.Close()
	before = ledgerReads.Load()
	for i := 0; i < 2; i++ {
		r, err := Run(s, Options{Path: p, Source: "claude", Actor: actor, Final: true, Command: []string{"false"}})
		if err != nil || r.Skipped == "" {
			t.Fatalf("run %d: %v %+v", i, err, r)
		}
	}
	if n := ledgerReads.Load() - before; n != 0 {
		t.Fatalf("the record was read %d time(s)", n)
	}
}

func TestTurnRecordIsBoundedAndPerProject(t *testing.T) {
	s := testStore(t)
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
	// A turn taken for one project is not taken for another, even one whose
	// id has the same slug.
	s.Project = "other"
	if len(takenTurns(s)) != 0 {
		t.Fatal("another project sees this project's turns")
	}
	s.Project = "api_v2"
	must(recordTurns(s, "/f.jsonl", "s6", "transcript", []string{"f1"}))
	path := turnsPath(s)
	s.Project = "api-v2"
	if turnsPath(s) == path || len(takenTurns(s)) != 0 {
		t.Fatalf("api-v2 shares api_v2's record (%s)", turnsPath(s))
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

// Two runs reading copies of the same turns at once (a session and its
// branch, as two processes would): the turns the first is sending are left
// out of the second's prompt.
func TestOverlappingRunsSendSharedTurnsOnce(t *testing.T) {
	first := testStore(t)
	second, err := kb.Open(first.Dir)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls, marks := filepath.Join(dir, "calls"), filepath.Join(dir, "marks")
	os.MkdirAll(calls, 0o755)
	os.MkdirAll(marks, 0o755)
	// The first call waits until the test lets it answer.
	model := filepath.Join(dir, "model.sh")
	os.WriteFile(model, []byte(`#!/bin/sh
N=$(ls '`+calls+`' | wc -l | tr -d ' ')
cat > '`+calls+`'/$N.txt
touch '`+marks+`'/started-$N
if [ "$N" = 0 ]; then i=0; while [ ! -f '`+marks+`'/release ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done; fi
set -- alpha bravo charlie
shift $N
printf '[{"type":"learning","title":"Stub finding %s","description":"Recorded in stub call %s."}]' "$1" "$1"
`), 0o755)
	turn := func(mark string) string {
		return strings.Repeat(mark+" is what this turn established about the deploy pipeline. ", 30)
	}
	prefix := claudeLine("p1", "parent", "user", "why do deploys fail?") + claudeLine("p2", "parent", "assistant", turn("PREFIXMARK"))
	parent, fork := filepath.Join(dir, "parent.jsonl"), filepath.Join(dir, "fork.jsonl")
	os.WriteFile(parent, []byte(prefix), 0o644)
	os.WriteFile(fork, []byte(prefix+claudeLine("f1", "fork", "user", "and the canary?")+claudeLine("f2", "fork", "assistant", turn("FORKMARK"))), 0o644)
	actor := kb.Actor{Producer: "claude-code"}

	done := make(chan error, 1)
	go func() {
		_, err := Run(first, Options{Path: parent, Source: "claude", Actor: actor, Final: true, Command: []string{model}})
		done <- err
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(marks, "started-0")); err == nil {
			break
		}
		if i > 400 {
			t.Fatal("the first run never reached the model")
		}
		time.Sleep(25 * time.Millisecond)
	}
	r, err := Run(second, Options{Path: fork, Source: "claude", Actor: actor, Final: true, Command: []string{model}})
	if err != nil || len(r.Added) != 1 {
		t.Fatalf("the branch's run: %v %+v", err, r)
	}
	os.WriteFile(filepath.Join(marks, "release"), nil, 0o644)
	if err := <-done; err != nil {
		t.Fatalf("the first run: %v", err)
	}
	p0, _ := os.ReadFile(filepath.Join(calls, "0.txt"))
	p1, _ := os.ReadFile(filepath.Join(calls, "1.txt"))
	if !strings.Contains(string(p0), "PREFIXMARK") || strings.Contains(string(p1), "PREFIXMARK") || !strings.Contains(string(p1), "FORKMARK") {
		t.Fatalf("the shared turns were sent twice:\n%.300s\n----\n%.300s", p0, p1)
	}
	if n, _ := os.ReadDir(calls); len(n) != 2 {
		t.Fatalf("%d model calls", len(n))
	}
	l, _ := loadTurnLedger(first)
	if st := l.states(time.Now(), ""); len(l.Pending) != 0 || st["p1"] != turnTaken || st["p2"] != turnTaken || st["f1"] != turnTaken || st["f2"] != turnTaken {
		t.Fatalf("record %+v", l)
	}
}
