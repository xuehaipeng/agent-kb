package extract

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// Turns one transcript shares with another.
//
// Claude Code copies a session's earlier turns into a new transcript file
// when the session is branched (/branch, --fork-session), and moves the file
// when the session changes directory (/cd). A copied line keeps its uuid and
// the session id it had, and the copies come first in the new file. A
// transcript's read position is kept per path, so the new file is read from
// its start, and without more its copied turns reach the model again.
//
// So each project keeps a record of the turns already taken, by uuid. A turn
// is taken when it was in a prompt the model answered, or when a compaction
// summary the model answered is recorded as standing for the range it is in.
// A turn the read position moved past without sending it (shortened out of a
// long prompt, or in a session too short to extract) is not taken: a copy of
// it elsewhere is still read. A taken turn is left out when a transcript is
// read, before it is condensed. Lines without a uuid (other formats) are
// never left out and never recorded.
//
// A run reserves the turns it is about to send before it calls the model, so
// a run reading a copy of them meanwhile leaves them out. A run that fails
// gives its reservation back; one that dies leaves it to lapse.
//
// The record is local state, bounded, and changed under its own lock from
// what is on disk, so two runs never lose each other's turns.

const turnLedgerVersion = 1

// maxTakenTurns bounds a project's record. The oldest turns go first; a copy
// of a turn that has gone is read again, which is what happened before there
// was a record.
var maxTakenTurns = 50000

// ledgerReads counts reads of the record, for tests.
var ledgerReads atomic.Int64

type turnLedger struct {
	Version int         `json:"version"`
	Batches []turnBatch `json:"batches"` // oldest first
	Pending []turnClaim `json:"pending,omitempty"`
}

// turnBatch is turns one run took.
type turnBatch struct {
	Path    string   `json:"path"` // the transcript they were read from
	Session string   `json:"session,omitempty"`
	By      string   `json:"by"` // transcript | compaction-summary
	At      string   `json:"at"`
	UUIDs   []string `json:"uuids"`
}

// turnClaim is turns a run is sending to the model now.
type turnClaim struct {
	ID    string   `json:"id"`
	Path  string   `json:"path"`
	Host  string   `json:"host,omitempty"`
	PID   int      `json:"pid"`
	Until string   `json:"until"` // after this the claim has lapsed
	UUIDs []string `json:"uuids"`
}

// live says whether the claim still holds: it has not lapsed, and the
// process that made it, if it ran on this machine, is still there.
func (c turnClaim) live(now time.Time) bool {
	until, err := time.Parse(time.RFC3339, c.Until)
	if err != nil || now.After(until) {
		return false
	}
	return c.Host != hostname() || c.PID <= 0 || processAlive(c.PID)
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

type turnState int

const (
	turnFree    turnState = iota
	turnTaken             // the model has seen it
	turnSending           // another run is sending it now
)

// states says, for each uuid in the record, whether it is taken or being
// sent by a run other than except.
func (l *turnLedger) states(now time.Time, except string) map[string]turnState {
	m := map[string]turnState{}
	for _, c := range l.Pending {
		if c.ID != except && c.live(now) {
			for _, u := range c.UUIDs {
				m[u] = turnSending
			}
		}
	}
	for _, b := range l.Batches {
		for _, u := range b.UUIDs {
			m[u] = turnTaken
		}
	}
	return m
}

// record adds the uuids not in the record yet as one batch, and drops the
// oldest batches past the bound.
func (l *turnLedger) record(path, session, by string, uuids []string) {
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
		return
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
}

// unclaim removes uuids from claim id (all of them when uuids is nil).
func (l *turnLedger) unclaim(id string, uuids []string) {
	gone := map[string]bool{}
	for _, u := range uuids {
		gone[u] = true
	}
	var keep []turnClaim
	for _, c := range l.Pending {
		if c.ID == id {
			if uuids == nil {
				continue
			}
			var rest []string
			for _, u := range c.UUIDs {
				if !gone[u] {
					rest = append(rest, u)
				}
			}
			c.UUIDs = rest
		}
		keep = append(keep, c)
	}
	l.Pending = keep
	l.prune()
}

// prune drops the claims that are empty or no longer hold.
func (l *turnLedger) prune() {
	now := time.Now()
	var keep []turnClaim
	for _, c := range l.Pending {
		if len(c.UUIDs) > 0 && c.live(now) {
			keep = append(keep, c)
		}
	}
	l.Pending = keep
}

// turnScope names the project whose record this is: a turn taken for one
// project is not taken for another. Two project ids with the same slug
// (api_v2, api-v2) keep separate records.
func turnScope(s *kb.Store) string {
	if s.Project == "" {
		return "_default" // repo mode, or a hub run outside any project
	}
	h := sha256.Sum256([]byte(s.Project))
	return kb.Slugify(s.Project) + "-" + hex.EncodeToString(h[:6])
}

func turnsPath(s *kb.Store) string {
	return s.LocalPath("extract", "turns", turnScope(s)+".json")
}

func turnsLock(s *kb.Store) string {
	return "extract-turns-" + turnScope(s) + ".lock"
}

// loadTurnLedger reads the record. A missing or unreadable one is empty; one
// written by a newer kb is reported, so that it is not overwritten.
func loadTurnLedger(s *kb.Store) (*turnLedger, error) {
	ledgerReads.Add(1)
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

// changeTurns changes the record under its lock, from what is on disk now.
func changeTurns(s *kb.Store, change func(l *turnLedger)) error {
	unlock, err := s.LockLocal(turnsLock(s))
	if err != nil {
		return err
	}
	defer unlock()
	l, err := loadTurnLedger(s)
	if err != nil {
		return err
	}
	change(l)
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = kb.WriteFileIfChanged(turnsPath(s), data)
	return err
}

// takenTurns returns the uuids taken, or being sent, for the store's project.
func takenTurns(s *kb.Store) map[string]bool {
	l, _ := loadTurnLedger(s)
	taken := map[string]bool{}
	for u := range l.states(time.Now(), "") {
		taken[u] = true
	}
	return taken
}

// dropTurns leaves out the turns already taken or being sent by another run,
// and a second copy of a turn within msgs.
func dropTurns(msgs []Message, state func(string) turnState) (kept []Message, taken, sending int) {
	seen := map[string]bool{}
	for _, m := range msgs {
		if m.UUID != "" {
			if seen[m.UUID] {
				continue
			}
			seen[m.UUID] = true
			switch state(m.UUID) {
			case turnTaken:
				taken++
				continue
			case turnSending:
				sending++
				continue
			}
		}
		kept = append(kept, m)
	}
	return kept, taken, sending
}

// turnReservation is the turns a run reserved before calling the model.
type turnReservation struct {
	s    *kb.Store
	path string
	id   string // empty when nothing is reserved
}

// reserveTurns lets pick choose, from the record as it is on disk now and
// under its lock, the turns this run sends, given which are taken or being
// sent by another run; and reserves them until ttl from now. An error means
// nothing was reserved: pick has still chosen, from what could be read.
func reserveTurns(s *kb.Store, path string, ttl time.Duration, pick func(state func(string) turnState) []string) (*turnReservation, error) {
	r := &turnReservation{s: s, path: path}
	unlock, lerr := s.LockLocal(turnsLock(s))
	if lerr == nil {
		defer unlock()
	}
	l, err := loadTurnLedger(s)
	states := l.states(time.Now(), "")
	uuids := pick(func(u string) turnState { return states[u] })
	switch {
	case lerr != nil:
		return r, lerr
	case err != nil:
		return r, err
	case len(uuids) == 0:
		return r, nil
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	c := turnClaim{ID: hex.EncodeToString(id[:]), Path: path, Host: hostname(), PID: os.Getpid(), Until: time.Now().Add(ttl).UTC().Format(time.RFC3339), UUIDs: uuids}
	l.prune()
	l.Pending = append(l.Pending, c)
	data, err := json.Marshal(l)
	if err != nil {
		return r, err
	}
	if _, err := kb.WriteFileIfChanged(turnsPath(s), data); err != nil {
		return r, err
	}
	r.id = c.ID
	return r, nil
}

// peekTurns lets pick choose from the record as it is, reserving nothing (a
// dry run).
func peekTurns(s *kb.Store, pick func(state func(string) turnState) []string) {
	l, _ := loadTurnLedger(s)
	states := l.states(time.Now(), "")
	pick(func(u string) turnState { return states[u] })
}

// commit records uuids as taken (the model answered a prompt holding them)
// and gives back their reservation.
func (r *turnReservation) commit(session, by string, uuids []string) error {
	if r == nil || (len(uuids) == 0 && r.id == "") {
		return nil
	}
	return changeTurns(r.s, func(l *turnLedger) {
		l.record(r.path, session, by, uuids)
		if r.id != "" {
			l.unclaim(r.id, uuids)
		}
	})
}

// release gives back what is still reserved, without recording anything.
func (r *turnReservation) release() error {
	if r == nil || r.id == "" {
		return nil
	}
	id := r.id
	r.id = ""
	return changeTurns(r.s, func(l *turnLedger) { l.unclaim(id, nil) })
}

// recordTurns records turns as taken.
func recordTurns(s *kb.Store, path, session, by string, uuids []string) error {
	return (&turnReservation{s: s, path: path}).commit(session, by, uuids)
}

// warnTurns reports a record that could not be changed. It costs only a copy
// of the turns being read again (or, for a reservation, a run reading a copy
// meanwhile sending them too), so the run goes on.
func warnTurns(out interface{ Write([]byte) (int, error) }, path string, err error) {
	if err != nil && out != nil {
		fmt.Fprintf(out, "kb: the record of turns read from %s could not be updated (%v): a copy of them in another transcript may be read again\n", path, err)
	}
}
