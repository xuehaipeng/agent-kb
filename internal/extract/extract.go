// Package extract turns agent session transcripts into knowledge proposals by
// condensing the transcript and asking a cheap model (any CLI that reads a
// prompt on stdin) for durable claims. Claims land as `unverified`.
package extract

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
	"github.com/xuehaipeng/agent-kb/internal/okf"
)

// GuardEnv is set for the extractor and its model subprocess so that the
// model CLI's own session hooks do not recursively trigger extraction.
const GuardEnv = "KB_EXTRACTING"

// Message is one condensed transcript turn.
type Message struct {
	Role string
	Text string
	// UUID is the line's own id where the format has one (Claude Code). A
	// copy of the turn in another transcript keeps it.
	UUID string
	// Session is the session id on the line (Claude Code). A turn a
	// branched session copied keeps the id of the session it came from.
	Session string
}

// Transcript is the parsed new portion of a session log.
type Transcript struct {
	Messages []Message
	CWD      string
	// SessionID is the session the file belongs to. In a Claude Code
	// transcript it is the one on the latest line: the turns a branched
	// session copied first keep the session they were copied from.
	SessionID string
	NewOffset int64
	Taken     int // turns left out because they were already taken
	Sending   int // turns left out because another run is sending them
}

var reminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// ParseJSONL reads a Claude Code or Codex JSONL transcript from offset.
// Only complete lines are consumed. Tool calls/results are skipped.
func ParseJSONL(path string, offset int64) (*Transcript, error) {
	return parseJSONL(path, offset, -1)
}

// parseJSONL reads the complete lines from offset up to limit, or to the end
// of the file when limit is negative.
func parseJSONL(path string, offset, limit int64) (*Transcript, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if offset > st.Size() {
		if limit >= 0 {
			return &Transcript{NewOffset: offset}, nil // the range is no longer there
		}
	}
	offset = ReadFrom(offset, st.Size())
	t := &Transcript{NewOffset: offset}
	// Read the head for session metadata even when resuming mid-file.
	readHead(f, t)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	pos := offset
	latest := ""
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // a partial last line is left for next time
		}
		if limit >= 0 && pos+int64(len(line)) > limit {
			break
		}
		pos += int64(len(line))
		var obj map[string]any
		if json.Unmarshal(bytes.TrimSpace(line), &obj) != nil {
			continue
		}
		meta(obj, t)
		if v, ok := obj["sessionId"].(string); ok && v != "" {
			latest = v
		}
		if m, ok := message(obj); ok {
			m.UUID, _ = obj["uuid"].(string)
			m.Session, _ = obj["sessionId"].(string)
			t.Messages = append(t.Messages, m)
		}
	}
	if latest != "" {
		t.SessionID = latest
	}
	t.NewOffset = pos
	return t, nil
}

// ReadMeta reads only session metadata (cwd, session id) from a transcript.
// ReadFrom is where reading a transcript resumes: at the recorded offset,
// or from its start when the file is now shorter than that (rotated or
// rewritten).
func ReadFrom(offset, size int64) int64 {
	if offset > size {
		return 0
	}
	return offset
}

func ReadMeta(path string) (*Transcript, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t := &Transcript{}
	readHead(f, t)
	return t, nil
}

func readHead(f *os.File, t *Transcript) {
	head := bufio.NewReader(io.LimitReader(f, 256*1024))
	for i := 0; i < 30 && (t.CWD == "" || t.SessionID == ""); i++ {
		line, err := head.ReadBytes('\n')
		if len(line) > 0 {
			var obj map[string]any
			if json.Unmarshal(line, &obj) == nil {
				meta(obj, t)
			}
		}
		if err != nil {
			break
		}
	}
}

func meta(obj map[string]any, t *Transcript) {
	if t.CWD == "" {
		if c, ok := obj["cwd"].(string); ok {
			t.CWD = c
		} else if p, ok := obj["payload"].(map[string]any); ok {
			if c, ok := p["cwd"].(string); ok {
				t.CWD = c
			}
		}
	}
	if t.SessionID == "" {
		for _, k := range []string{"sessionId", "session_id"} {
			if v, ok := obj[k].(string); ok {
				t.SessionID = v
			}
		}
		if obj["type"] == "session_meta" {
			if p, ok := obj["payload"].(map[string]any); ok {
				if v, ok := p["id"].(string); ok {
					t.SessionID = v
				}
			}
		}
	}
}

func message(obj map[string]any) (Message, bool) {
	if obj["type"] == "event_msg" || obj["isSidechain"] == true || obj["isMeta"] == true {
		return Message{}, false
	}
	var msg map[string]any
	if m, ok := obj["message"].(map[string]any); ok {
		msg = m
	} else if p, ok := obj["payload"].(map[string]any); ok && p["type"] == "message" {
		msg = p
	} else if _, ok := obj["role"]; ok {
		msg = obj
	}
	if msg == nil {
		return Message{}, false
	}
	role, _ := msg["role"].(string)
	if role != "user" && role != "assistant" {
		return Message{}, false
	}
	var parts []string
	switch c := msg["content"].(type) {
	case string:
		parts = append(parts, c)
	case []any:
		for _, it := range c {
			im, ok := it.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := im["type"].(string)
			if typ != "" && typ != "text" && typ != "input_text" && typ != "output_text" {
				continue
			}
			if s, ok := im["text"].(string); ok {
				parts = append(parts, s)
			}
		}
	}
	text := strings.TrimSpace(reminderRe.ReplaceAllString(strings.Join(parts, "\n"), ""))
	if text == "" {
		return Message{}, false
	}
	for _, skip := range []string{"<environment_context>", "<user_instructions>", "# AGENTS.md instructions", "<command-name>", "<local-command-stdout>", "Caveat: The messages below"} {
		if strings.HasPrefix(text, skip) {
			return Message{}, false
		}
	}
	return Message{Role: role, Text: text}, true
}

// Condense renders messages as a compact transcript, keeping the most recent
// content within maxChars.
func Condense(msgs []Message, perMsg, maxChars int) string {
	text, _ := condense(msgs, perMsg, maxChars)
	return text
}

// condense is Condense, also saying from which message on the text holds
// them (each in full, or shortened in the middle).
func condense(msgs []Message, perMsg, maxChars int) (string, int) {
	var blocks []string
	for _, m := range msgs {
		text := m.Text
		if r := []rune(text); len(r) > perMsg {
			text = string(r[:perMsg/2]) + "\n[...]\n" + string(r[len(r)-perMsg/2:])
		}
		blocks = append(blocks, strings.ToUpper(m.Role)+": "+text)
	}
	total := 0
	start := len(blocks)
	for start > 0 && total+len(blocks[start-1]) <= maxChars {
		start--
		total += len(blocks[start]) + 2
	}
	return strings.Join(blocks[start:], "\n\n"), start
}

// Claim is one proposal returned by the model.
type Claim struct {
	Project     string   `json:"project,omitempty"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Body        string   `json:"body"`
	Resources   []string `json:"resources"`
	Tags        []string `json:"tags"`
}

// ParseClaims extracts the JSON array of claims from model output.
func ParseClaims(out string) ([]Claim, error) {
	s := strings.TrimSpace(out)
	i := strings.Index(s, "[")
	j := strings.LastIndex(s, "]")
	if i < 0 || j < i {
		return nil, fmt.Errorf("no JSON array in extractor output: %q", truncate(s, 200))
	}
	var claims []Claim
	if err := json.Unmarshal([]byte(s[i:j+1]), &claims); err != nil {
		return nil, fmt.Errorf("extractor output: %w", err)
	}
	return claims, nil
}

// Prompt builds the extraction prompt. docs lists the repository's own
// documentation sections, which must not be restated.
func Prompt(transcript string, existing, docs []string, maxClaims int, types []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `You extract durable project knowledge from a coding-agent session transcript, for a knowledge base shared by several AI coding agents working on the same repository.

Return ONLY a JSON array (no prose, no code fence) of at most %d objects shaped like:
{"type": "%s", "title": "specific, <= 90 chars", "description": "one line, <= 160 chars", "body": "2-6 sentences: what, why, and the evidence (file paths, commands, error messages)", "resources": ["repo-relative globs of the code this depends on"], "tags": ["short", "keywords"]}

Include only knowledge that is:
- non-obvious from reading the code or git log: root causes, gotchas, invariants, environment quirks, decisions with their reasons, conventions the user stated;
- likely to stay true and to matter in future sessions;
- supported by the transcript, not speculation.
Exclude task progress, TODOs, abandoned attempts without a lesson, generic programming advice, and any secrets, credentials or personal data.
Exclude anything the repository's own documentation already states (sections listed below): agents read those docs directly, and copies drift. Only record what the docs do not say.
Do not repeat knowledge that already exists (titles below). Returning [] is normal and expected when nothing qualifies.
`, maxClaims, strings.Join(types, "|"))
	if len(docs) > 0 {
		b.WriteString("\nAlready documented in the repository (do not restate):\n")
		for _, d := range docs {
			b.WriteString("- " + d + "\n")
		}
	}
	if len(existing) > 0 {
		b.WriteString("\nExisting knowledge titles:\n")
		for _, t := range existing {
			b.WriteString("- " + t + "\n")
		}
	}
	b.WriteString("\nTranscript (oldest first):\n\n")
	b.WriteString(transcript)
	b.WriteString("\n")
	return b.String()
}

// Options configures one extraction run.
type Options struct {
	Path      string   // transcript (.jsonl) or plain text file
	Source    string   // claude | codex | text: picks the extractor command
	SessionID string   // optional; detected from the transcript
	Actor     kb.Actor // whose session this was
	Command   []string // override extractor command
	Final     bool     // advance the offset even if too little content (session end)
	DryRun    bool     // print the prompt instead of running the model
	Out       io.Writer
	// Resource overrides how the source is named on the entries (default
	// "<source> session <id>"); NoMinimum extracts however short the input
	// is. Both are for inputs that are already distilled, such as a
	// compaction summary.
	Resource  string
	NoMinimum bool
	// Whole: the input is already a distilled text (a compaction summary)
	// and stands for something else. It reaches the model complete or not
	// at all: it is never shortened in the middle, and one too long for a
	// single prompt is an error, so that nothing is marked as covered by a
	// text the model only saw part of.
	Whole bool
}

// Result summarises an extraction run.
type Result struct {
	Skipped    string
	Added      []string
	Dupes      int
	Documented int // claims dropped because the repo's docs already say them
	Prompt     string
	// Rescoped: rules from a file whose condition changed, now limited the
	// way the file says.
	Rescoped []string
	// Retired: rules from a file that can no longer be imported.
	Retired []string
	// Reimport: files whose rules relied on an entry this import narrowed
	// or retired; their saved import no longer stands.
	Reimport []string
	// TooLarge: the file is larger than one import sends, so nothing was
	// sent; it stays pending.
	TooLarge bool
}

type state struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"` // transcripts: bytes consumed
	Hash   string `json:"hash,omitempty"`   // memory/rule files: content imported
	// Covered lists ranges of a transcript taken over by another
	// representation of the same conversation (a compaction summary), so
	// the raw range is not sent to the model as well.
	Covered []coveredRange `json:"covered,omitempty"`
	Updated string         `json:"updated"`
	// ReliesOn: entries that already said what this file says, so nothing
	// was added for it. When one of them is narrowed or retired because
	// its own file changed, this file has to be imported again.
	ReliesOn []string `json:"relies_on,omitempty"`
	// TooLarge: the hash of the complete content last found too large to
	// send. Nothing of it was imported; it tells a later scan whether the
	// file changed meanwhile.
	TooLarge string `json:"too_large,omitempty"`
}

func statePath(s *kb.Store, path string) string {
	h := sha1.Sum([]byte(path))
	return s.LocalPath("extract", hex.EncodeToString(h[:8])+".json")
}

func loadState(s *kb.Store, path string) state {
	var st state
	if data, err := os.ReadFile(statePath(s, path)); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func saveState(s *kb.Store, path string, off int64) error {
	p := statePath(s, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	st := loadState(s, path) // keep what else is recorded about the source
	st.Path, st.Offset, st.Updated = path, off, time.Now().UTC().Format(time.RFC3339)
	data, _ := json.Marshal(st)
	return os.WriteFile(p, data, 0o644)
}

func sourceLock(abs string) string {
	h := sha1.Sum([]byte(abs))
	return "extract-" + hex.EncodeToString(h[:8]) + ".lock"
}

func sourceResource(o Options) string {
	if o.Resource != "" {
		return o.Resource
	}
	return fmt.Sprintf("%s session %s", o.Source, o.SessionID)
}

// MaxWholeChars is the most a text that must be taken whole may hold.
const MaxWholeChars = 60000

// Run extracts claims from the new part of a transcript and adds them.
func Run(s *kb.Store, o Options) (*Result, error) {
	if o.Actor.Zero() {
		return nil, kb.ErrNoActor
	}
	res := &Result{}
	abs, err := filepath.Abs(o.Path)
	if err != nil {
		return nil, err
	}
	// One extraction at a time per source: a run that takes over part of a
	// transcript (from a compaction summary) and the run that reads the
	// transcript itself must not both send the same range to the model.
	// Without the lock nothing is read: going on would let two runs send
	// the same range to the model and overwrite each other's position.
	unlock, lerr := s.LockLocal(sourceLock(abs))
	if lerr != nil {
		return nil, fmt.Errorf("another extraction of this source may be running, and its lock could not be taken (%v): nothing was read, and the next run starts where this one would have", lerr)
	}
	defer unlock()
	st := loadState(s, abs)
	var tr *Transcript
	if strings.HasSuffix(abs, ".jsonl") {
		tr, err = ParseJSONL(abs, st.Offset)
		if err != nil {
			return nil, err
		}
	} else {
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		st.Offset = ReadFrom(st.Offset, int64(len(data)))
		tr = &Transcript{Messages: []Message{{Role: "notes", Text: string(data[st.Offset:])}}, NewOffset: int64(len(data))}
	}
	if o.SessionID == "" {
		o.SessionID = tr.SessionID
	}
	short := func(n int) bool { return n < s.Cfg.Extract.MinChars && !o.NoMinimum }
	skip := func(n int) (*Result, error) {
		res.Skipped = fmt.Sprintf("only %d chars of new transcript (min %d)", n, s.Cfg.Extract.MinChars)
		if tr.Taken > 0 {
			res.Skipped += fmt.Sprintf("; %d turn(s) already read were left out", tr.Taken)
		}
		if tr.Sending > 0 {
			res.Skipped += fmt.Sprintf("; %d turn(s) another run is reading were left out", tr.Sending)
		}
		if o.Final && !o.DryRun {
			return res, saveState(s, abs, tr.NewOffset)
		}
		return res, nil
	}
	cmd := o.Command
	if len(cmd) == 0 {
		cmd = s.Cfg.Extract.Commands[o.Source]
	}
	timeout := time.Duration(s.Cfg.Extract.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	var parts []part
	var resv *turnReservation
	if o.Whole {
		var whole string
		for _, m := range tr.Messages {
			whole += strings.ToUpper(m.Role) + ": " + m.Text + "\n\n"
		}
		whole = strings.TrimSpace(whole)
		if n := len([]rune(whole)); n > MaxWholeChars {
			return nil, fmt.Errorf("the text is %d characters, more than the %d one prompt takes, and it is not taken in part", n, MaxWholeChars)
		}
		if short(len(whole)) {
			return skip(len(whole))
		}
		parts = []part{{session: o.SessionID, text: whole}}
	} else {
		// Too little new text even before anything is left out: the record
		// of taken turns is not read (a rescan of unchanged files reads
		// nothing but the files).
		if n := len(Condense(tr.Messages, perMsgChars, MaxWholeChars)); short(n) {
			return skip(n)
		}
		n := 0
		pick := func(state func(string) turnState) []string {
			// Turns already taken (copied here by a branched or moved
			// session), or being sent by another run, are left out before
			// condensing, so they reach the model once.
			var kept []Message
			kept, tr.Taken, tr.Sending = dropTurns(tr.Messages, state)
			parts, n = splitParts(kept, o.SessionID)
			if short(n) {
				parts = nil
			}
			var uuids []string
			for _, p := range parts {
				uuids = append(uuids, p.turns...)
			}
			return uuids
		}
		switch {
		case !hasUUIDs(tr.Messages):
			pick(func(string) turnState { return turnFree })
		case o.DryRun:
			peekTurns(s, pick)
		default:
			// Reserved until every part could have had its full time.
			resv, err = reserveTurns(s, abs, time.Duration(sessions(tr.Messages))*timeout+10*time.Minute, pick)
			warnTurns(o.Out, abs, err)
		}
		if len(parts) == 0 {
			return skip(n)
		}
	}
	if len(cmd) == 0 && !o.DryRun {
		warnTurns(o.Out, abs, resv.release())
		return nil, fmt.Errorf("no extractor command for source %q (set extract.commands.%s in kb.yaml)", o.Source, o.Source)
	}

	// Each session's turns go in a prompt of their own, so that an entry
	// names the session it came from: a branched session's transcript holds
	// turns of the session it was copied from.
	var prompts []string
	for _, p := range parts {
		titles, err := transcriptTitles(s)
		if err != nil {
			warnTurns(o.Out, abs, resv.release())
			return res, err
		}
		prompt := Prompt(p.text, titles, s.DocHeadings(80), s.Cfg.Extract.MaxClaims, claimTypes(s))
		if o.DryRun {
			prompts = append(prompts, prompt)
			continue
		}
		out, err := runModel(cmd, prompt, timeout)
		var claims []Claim
		if err == nil {
			claims, err = ParseClaims(out)
		}
		if err != nil {
			// The parts already answered are recorded; this one and the
			// rest are not, and the read position stays.
			warnTurns(o.Out, abs, resv.release())
			if len(res.Added) > 0 {
				err = fmt.Errorf("%w (the entries from another session's turns in this transcript were added: %s)", err, strings.Join(res.Added, ", "))
			}
			return res, err
		}
		po := o
		po.SessionID = p.session
		addClaims(s, po, claims, res)
		warnTurns(o.Out, abs, resv.commit(p.session, "transcript", p.turns))
	}
	if o.DryRun {
		res.Prompt = strings.Join(prompts, "\n\n")
		return res, nil
	}
	return res, saveState(s, abs, tr.NewOffset)
}

const (
	perMsgChars    = 2500
	defaultTimeout = 4 * time.Minute
)

// part is the new turns of one session, as one prompt holds them.
type part struct {
	session string
	text    string
	turns   []string // uuids of the turns the text holds
}

// splitParts condenses the turns of each session apart, in the order the
// sessions first appear. A line without a session id belongs to own. n is
// the length of all the text.
func splitParts(msgs []Message, own string) (parts []part, n int) {
	var order []string
	by := map[string][]Message{}
	for _, m := range msgs {
		k := m.Session
		if k == "" {
			k = own
		}
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], m)
	}
	for _, k := range order {
		ms := by[k]
		text, from := condense(ms, perMsgChars, MaxWholeChars)
		if text == "" {
			continue
		}
		p := part{session: k, text: text}
		for _, m := range ms[from:] {
			if m.UUID != "" {
				p.turns = append(p.turns, m.UUID)
			}
		}
		parts = append(parts, p)
		n += len(text)
	}
	return parts, n
}

// transcriptTitles are the entries the model is told about, so that it does
// not propose them again.
func transcriptTitles(s *kb.Store) ([]string, error) {
	nodes, err := s.Nodes()
	if err != nil {
		return nil, err
	}
	var titles []string
	for _, n := range nodes {
		if n.TypeKey != "review" && (n.Project == s.Project || n.Project == kb.GlobalProject || !s.Hub) && s.Trust(n).State != kb.StateDeprecated {
			titles = append(titles, n.Meta().Title)
		}
	}
	sort.Strings(titles)
	if len(titles) > 150 {
		titles = titles[len(titles)-150:]
	}
	return titles, nil
}

func claimTypes(s *kb.Store) []string {
	var types []string
	for _, t := range s.Cfg.TypeNames() {
		if t != "review" {
			types = append(types, t)
		}
	}
	return types
}

// sessions counts the sessions msgs hold turns of (at least one).
func sessions(msgs []Message) int {
	seen := map[string]bool{"": true}
	for _, m := range msgs {
		seen[m.Session] = true
	}
	return len(seen)
}

func hasUUIDs(msgs []Message) bool {
	for _, m := range msgs {
		if m.UUID != "" {
			return true
		}
	}
	return false
}

// addClaims adds the model's claims, naming o's session as their source.
func addClaims(s *kb.Store, o Options, claims []Claim, res *Result) {
	if len(claims) > s.Cfg.Extract.MaxClaims {
		claims = claims[:s.Cfg.Extract.MaxClaims]
	}
	srcID := "session"
	if o.SessionID != "" {
		srcID = "sess-" + truncate(kb.Slugify(o.SessionID), 12)
	}
	for _, c := range claims {
		if ms := s.DocCoverage(s.Project, c.Title+" "+c.Description); len(ms) > 0 && ms[0].Coverage >= kb.DocWarnCoverage {
			res.Documented++
			if o.Out != nil {
				fmt.Fprintf(o.Out, "skip %q: already documented in %s\n", c.Title, ms[0].Section.Ref())
			}
			continue
		}
		body := strings.TrimSpace(c.Body)
		if body == "" {
			body = c.Description
		}
		body += fmt.Sprintf(" [^%s]", srcID)
		r, err := s.Add(kb.AddInput{
			Type: c.Type, Title: c.Title, Description: c.Description, Body: body,
			Tags: c.Tags, Resources: c.Resources, Actor: o.Actor,
			Sources: []okf.Source{{
				ID: srcID, Resource: sourceResource(o),
				Author: o.Actor.String(), LastModified: time.Now().UTC().Format(time.RFC3339),
			}},
		})
		var dup *kb.DuplicateError
		var documented *kb.DocCoveredError
		switch {
		case errors.As(err, &dup):
			res.Dupes++
		case errors.As(err, &documented):
			res.Documented++
		case err != nil:
			if o.Out != nil {
				fmt.Fprintf(o.Out, "skip %q: %v\n", c.Title, err)
			}
		default:
			res.Added = append(res.Added, r.Node.ID)
		}
	}
}

func runModel(argv []string, prompt string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(prompt)
	// Run outside the repository so the model CLI does not load project
	// instructions or hooks, which would waste tokens and could recurse.
	cmd.Dir = os.TempDir()
	cmd.Env = append(os.Environ(), GuardEnv+"=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("extractor %s: %v: %s", argv[0], err, truncate(strings.TrimSpace(errb.String()), 300))
	}
	return out.String(), nil
}

// ScanOptions configures a sweep over an agent's session store.
type ScanOptions struct {
	Source  string // codex | claude
	Days    int
	Home    string // override ~/.codex or ~/.claude
	Command []string
	DryRun  bool
	Out     io.Writer
}

// Scan finds recent sessions of an agent whose cwd lies inside this repo and
// extracts each (offsets make repeated scans incremental).
func Scan(s *kb.Store, o ScanOptions) ([]string, error) {
	home := o.Home
	var root string
	var actor kb.Actor
	switch o.Source {
	case "codex":
		if home == "" {
			home = os.Getenv("CODEX_HOME")
		}
		if home == "" {
			h, _ := os.UserHomeDir()
			home = filepath.Join(h, ".codex")
		}
		root = filepath.Join(home, "sessions")
		actor = kb.Actor{Producer: "codex"}
	case "claude":
		if home == "" {
			home = claudeDir() // honors CLAUDE_CONFIG_DIR
		}
		root = filepath.Join(home, "projects")
		actor = kb.Actor{Producer: "claude-code"}
	default:
		return nil, fmt.Errorf("unknown scan source %q (codex or claude)", o.Source)
	}
	if o.Days <= 0 {
		o.Days = 3
	}
	cutoff := time.Now().Add(-time.Duration(o.Days) * 24 * time.Hour)
	var files []string
	found, _ := DiscoverTranscripts(o.Source, root)
	for _, f := range found {
		if info, err := os.Stat(f); err == nil && info.ModTime().After(cutoff) {
			files = append(files, f)
		}
	}
	var report []string
	scope := scopeOf(s)
	for _, f := range files {
		tr, err := ReadMeta(f)
		if err != nil || tr.CWD == "" {
			continue
		}
		// Route each session to the project of the repository it ran in
		// (kb doctor routes the same way). Each run gets a store of its
		// own: a store caches the entries it has read.
		if !scope.of(tr.CWD).in {
			continue
		}
		target := s
		if s.Hub {
			target = s.ForDir(tr.CWD)
		}
		label := filepath.Base(f)
		if target.Project != "" {
			label = target.Project + " " + label
		}
		r, err := Run(target, Options{Path: f, Source: o.Source, Actor: actor, Command: o.Command, DryRun: o.DryRun, Final: true, Out: o.Out})
		switch {
		case err != nil:
			report = append(report, fmt.Sprintf("%s: error: %v", label, err))
		case r.Skipped != "":
			report = append(report, fmt.Sprintf("%s: skipped (%s)", label, r.Skipped))
		case o.DryRun:
			report = append(report, fmt.Sprintf("%s: would extract (%d-char prompt)", label, len(r.Prompt)))
		default:
			report = append(report, fmt.Sprintf("%s: added %d, duplicates %d, already documented %d %v", label, len(r.Added), r.Dupes, r.Documented, r.Added))
		}
	}
	if len(report) == 0 {
		where := repoOf(s)
		if s.Hub {
			where = "any hub project"
		}
		report = append(report, fmt.Sprintf("no %s sessions for %s in the last %d day(s) under %s", o.Source, where, o.Days, root))
	}
	return report, nil
}

// DiscoverTranscripts lists an agent's session transcripts under root, in
// every directory below it (a Claude Code subagent's transcript sits in its
// session's directory). Paths that could not be read are returned with the
// error, so that "nothing found" is not mistaken for "nothing there".
func DiscoverTranscripts(source, root string) (files []string, unreadable map[string]error) {
	match := func(name string) bool { return strings.HasSuffix(name, ".jsonl") }
	if source == "codex" {
		match = func(name string) bool {
			return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl")
		}
	}
	unreadable = map[string]error{}
	// A root that is a symbolic link (a session store moved to another
	// disk) is followed. Paths are reported under the root as configured,
	// which is how the hooks name them and how their read positions are
	// recorded.
	walk := root
	if real, err := filepath.EvalSymlinks(root); err == nil {
		walk = real
	}
	under := func(p string) string {
		if rel, err := filepath.Rel(walk, p); err == nil {
			return filepath.Join(root, rel)
		}
		return p
	}
	_ = filepath.WalkDir(walk, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			if p != walk || !errors.Is(err, fs.ErrNotExist) {
				unreadable[under(p)] = err
			}
			return nil
		case !d.IsDir() && match(d.Name()):
			files = append(files, under(p))
		}
		return nil
	})
	sort.Strings(files)
	return files, unreadable
}

func within(root, p string) bool {
	rel, err := filepath.Rel(kb.RealPath(root), kb.RealPath(p))
	return err == nil && !strings.HasPrefix(rel, "..")
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
