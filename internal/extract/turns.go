package extract

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// Turns one transcript shares with another.
//
// Claude Code copies a session's earlier turns into a new transcript file
// when the session is branched (/branch, --fork-session), and moves the file
// when the session changes directory (/cd). A copied line keeps its uuid,
// and the copies come first in the new file. A transcript's read position is
// kept per path, so the new file is read from its start, and without more its
// copied turns reach the model again.
//
// So each project keeps a record of the turns already taken, by uuid. A turn
// is taken when a transcript's read position moves past it (the same rule the
// read position applies within one file), or when a compaction summary is
// recorded as standing for the range it is in. A taken turn is left out when
// a transcript is read, before it is condensed. Lines without a uuid (other
// formats) are never left out and never recorded.
//
// The record is local state, bounded, and changed under its own lock from
// what is on disk, so two runs never lose each other's turns. They can still
// both send a shared turn if they read at the same moment, as before.

const turnLedgerVersion = 1

// maxTakenTurns bounds a project's record. The oldest turns go first; a copy
// of a turn that has gone is read again, which is what happened before there
// was a record.
var maxTakenTurns = 50000

type turnLedger struct {
	Version int         `json:"version"`
	Batches []turnBatch `json:"batches"` // oldest first
}

// turnBatch is the turns one run took.
type turnBatch struct {
	Path    string   `json:"path"` // the transcript they were read from
	Session string   `json:"session,omitempty"`
	By      string   `json:"by"` // transcript | compaction-summary
	At      string   `json:"at"`
	UUIDs   []string `json:"uuids"`
}

// turnScope names the project whose record this is: a turn taken for one
// project is not taken for another.
func turnScope(s *kb.Store) string {
	if s.Project == "" {
		return "_default" // repo mode, or a hub run outside any project
	}
	return kb.Slugify(s.Project)
}

func turnsPath(s *kb.Store) string {
	return s.LocalPath("extract", "turns", turnScope(s)+".json")
}

// loadTurnLedger reads the record. A missing or unreadable one is empty; one
// written by a newer kb is reported, so that it is not overwritten.
func loadTurnLedger(s *kb.Store) (*turnLedger, error) {
	l := &turnLedger{Version: turnLedgerVersion}
	data, err := os.ReadFile(turnsPath(s))
	if err != nil {
		return l, nil
	}
	var on turnLedger
	switch {
	case json.Unmarshal(data, &on) != nil:
		return l, nil
	case on.Version > turnLedgerVersion:
		return l, fmt.Errorf("%s was written by a newer kb (version %d)", turnsPath(s), on.Version)
	case on.Version != turnLedgerVersion:
		return l, nil
	}
	return &on, nil
}

// takenTurns returns the uuids of the turns already taken for the store's
// project. It reads without the lock: the record is replaced atomically.
func takenTurns(s *kb.Store) map[string]bool {
	taken := map[string]bool{}
	l, _ := loadTurnLedger(s)
	for _, b := range l.Batches {
		for _, u := range b.UUIDs {
			taken[u] = true
		}
	}
	return taken
}

// dropTaken leaves out of tr the turns already taken, from this transcript
// or a copy of them in another, and returns the uuids of the turns it keeps.
// A uuid seen twice in tr is kept once.
func dropTaken(tr *Transcript, taken map[string]bool) (kept []string) {
	msgs := tr.Messages[:0]
	for _, m := range tr.Messages {
		if m.UUID != "" {
			if taken[m.UUID] {
				tr.Taken++
				continue
			}
			taken[m.UUID] = true
			kept = append(kept, m.UUID)
		}
		msgs = append(msgs, m)
	}
	tr.Messages = msgs
	return kept
}

// recordTurns adds turns to the project's record, under its lock and into
// the record as it is on disk now.
func recordTurns(s *kb.Store, path, session, by string, uuids []string) error {
	if len(uuids) == 0 {
		return nil
	}
	unlock, err := s.LockLocal("extract-turns-" + turnScope(s) + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	l, err := loadTurnLedger(s)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	total := 0
	for _, b := range l.Batches {
		for _, u := range b.UUIDs {
			seen[u] = true
		}
		total += len(b.UUIDs)
	}
	var fresh []string
	for _, u := range uuids {
		if u != "" && !seen[u] {
			seen[u] = true
			fresh = append(fresh, u)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	l.Batches = append(l.Batches, turnBatch{Path: path, Session: session, By: by, At: time.Now().UTC().Format(time.RFC3339), UUIDs: fresh})
	total += len(fresh)
	for total > maxTakenTurns && len(l.Batches) > 1 {
		total -= len(l.Batches[0].UUIDs)
		l.Batches = l.Batches[1:]
	}
	if b := &l.Batches[0]; total > maxTakenTurns {
		b.UUIDs = b.UUIDs[len(b.UUIDs)-maxTakenTurns:] // one run took more than the bound: keep its latest
	}
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = kb.WriteFileIfChanged(turnsPath(s), data)
	return err
}

// noteTurns records the turns a run took. A record that cannot be written
// costs only a later copy of these turns being read again, so it is reported
// and the run goes on.
func noteTurns(s *kb.Store, out interface{ Write([]byte) (int, error) }, path, session, by string, uuids []string) {
	if err := recordTurns(s, path, session, by, uuids); err != nil && out != nil {
		fmt.Fprintf(out, "kb: the turns read from %s were not recorded (%v): a copy of them in another transcript will be read again\n", path, err)
	}
}
