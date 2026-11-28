package extract

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// What 'kb doctor' reports about each place kb reads agents' sessions and
// memory from: where it was found, which adapter reads it, how far kb got,
// and why not further. It reads the sources and kb's local extraction
// state only: no lock (a running extraction is not held up), no write, no
// model call.

// Source statuses. A source has exactly one, the first that holds:
const (
	StatusFailed       = "failed"        // the last attempt to read it failed
	StatusUnresolved   = "unresolved"    // whose it is is not established, so nothing is imported
	StatusDisabled     = "disabled"      // capture is off for it here, and it holds unread content
	StatusUnsupported  = "unsupported"   // it holds files no adapter reads, or reads only in part
	StatusNeverScanned = "never_scanned" // it holds files, and none was ever read
	StatusPending      = "pending"       // some files are new or changed since kb read them
	StatusUpToDate     = "up_to_date"    // every file was read as it is now
	StatusEmpty        = "empty"         // the location exists and holds nothing to read
	StatusAbsent       = "absent"        // the location does not exist on this machine
)

// How a source is captured without anyone running kb.
const (
	CaptureHook      = "hook"      // a kb hook reads it (Claude Code, full capture)
	CaptureDisabled  = "disabled"  // a hook could, but is not installed here (manual capture)
	CaptureScheduled = "scheduled" // no hook exists: only a scan reads it (run by hand or cron)
)

// idleAfter: a transcript not written to for this long belongs to a session
// that has ended, so a hook should have read it.
const idleAfter = 24 * time.Hour

// SourceHealth is one place kb reads sessions or memory from.
type SourceHealth struct {
	Agent        string `json:"agent"`   // claude-code | codex | hermes | antigravity
	Kind         string `json:"kind"`    // transcripts | memory
	Adapter      string `json:"adapter"` // claude-transcript | codex-transcript | claude-memory | model-import
	Location     string `json:"location"`
	DiscoveredBy string `json:"discovered_by"`
	// Ownership: how the project it feeds was established, or why not.
	Ownership string `json:"ownership,omitempty"`
	// Project its knowledge goes to: a hub project or "global"; "" for a
	// repo bundle, or for transcripts (each session goes to its own).
	Project string `json:"project,omitempty"`
	Status  string `json:"status"`
	Capture string `json:"capture"`
	// Files: what the adapter reads here (for transcripts, sessions that
	// belong to this store). Imported were read at least once; Changed of
	// those were modified or grew since; NeverImported never were.
	Files         int `json:"files"`
	Imported      int `json:"imported"`
	Changed       int `json:"changed"`
	NeverImported int `json:"never_imported"`
	// Unsupported: files here no adapter reads. Truncated: files larger
	// than an adapter reads, so only their start is imported.
	Unsupported int `json:"unsupported,omitempty"`
	Truncated   int `json:"truncated,omitempty"`
	Conflicts   int `json:"conflicts,omitempty"` // changed sources kb would not apply over an edited entry
	Deleted     int `json:"deleted,omitempty"`   // sources gone whose entries still stand
	// OutOfScope: transcripts of sessions that ran outside this store's
	// projects (or repository), which no scan routes here.
	OutOfScope int      `json:"out_of_scope,omitempty"`
	Examples   []string `json:"never_imported_examples,omitempty"`
	LastImport string   `json:"last_import,omitempty"` // when content was last taken from it
	Detail     string   `json:"detail,omitempty"`

	Problems []kb.Problem `json:"-"`

	idle   int       // never-read transcripts idle for longer than idleAfter
	oldest time.Time // oldest file not read as it is now
	noRuns bool      // a hook reads it, and no background run was ever logged
}

// SourceCheck is what a source diagnosis needs from elsewhere.
type SourceCheck struct {
	// ClaudeHooks: the kb hook events a Claude Code session started here
	// gets (see install.Diagnose).
	ClaudeHooks map[string]bool
	// Settings: extra Claude Code settings files, as for a memory scan.
	Settings []string
}

// SourceDiagnosis is every source kb reads for this store.
type SourceDiagnosis struct {
	Sources []SourceHealth
	// Problems that span sources (one fix for several of them).
	Problems []kb.Problem
	// Elsewhere counts Claude Code memory directories of other
	// repositories, left out of a repo bundle's report: their sessions ran
	// outside this repository.
	Elsewhere int
}

// DiagnoseSources reports every source kb reads.
func DiagnoseSources(s *kb.Store, c SourceCheck) SourceDiagnosis {
	runs := BackgroundRuns(s)
	transcriptCapture := CaptureDisabled
	if c.ClaudeHooks["PreCompact"] || c.ClaudeHooks["SessionEnd"] {
		transcriptCapture = CaptureHook
	}
	memoryCapture := CaptureDisabled
	if c.ClaudeHooks["SessionEnd"] {
		memoryCapture = CaptureHook
	}
	var out []SourceHealth
	out = append(out, transcriptSource(s, "claude-code", filepath.Join(claudeDir(), "projects"), "the Claude Code configuration directory (CLAUDE_CONFIG_DIR or ~/.claude)", transcriptCapture, runs["extract"]))
	memory, elsewhere := claudeMemorySources(s, c, memoryCapture, runs["memory"])
	out = append(out, memory...)
	out = append(out, transcriptSource(s, "codex", filepath.Join(codexDir(), "sessions"), "the Codex home (CODEX_HOME or ~/.codex)", CaptureScheduled, BackgroundRun{}))
	out = append(out, modelMemorySource(s, "codex", []string{filepath.Join(codexDir(), "memories"), filepath.Join(codexDir(), "memories_v2")}, "the Codex home (CODEX_HOME or ~/.codex)"))
	out = append(out, modelMemorySource(s, "hermes", []string{filepath.Join(homeDir(), ".hermes", "memories")}, "~/.hermes/memories"))
	out = append(out, modelMemorySource(s, "antigravity", []string{filepath.Join(homeDir(), ".gemini", "antigravity", "knowledge")}, "~/.gemini/antigravity/knowledge"))
	d := SourceDiagnosis{Elsewhere: elsewhere}
	// Claude Code's memory directories share one fix when the hook that
	// imports them is missing: one problem for all of them.
	var dirs, never, changed int
	for i := range out {
		finish(&out[i])
		if h := &out[i]; h.Adapter == AdapterClaudeMemory && h.Status == StatusDisabled {
			dirs, never, changed = dirs+1, never+h.NeverImported, changed+h.Changed
		}
	}
	if dirs > 0 {
		d.Problems = append(d.Problems, kb.Problem{Area: "source", Subject: "claude-code memory",
			Message: fmt.Sprintf("Claude Code's memory is not imported automatically (no SessionEnd hook here): %d file(s) never read and %d changed since kb read them, in %d director(ies)", never, changed, dirs),
			Fix:     "kb install claude --capture full (or once: kb extract --scan claude-memory)"})
	}
	d.Sources = out
	return d
}

// --- transcripts ---

// transcriptSource reports an agent's session transcripts: Claude Code's
// per-project *.jsonl files, Codex's rollout-*.jsonl files. A session
// belongs to this store when a scan would route it here.
func transcriptSource(s *kb.Store, agent, root, by, capture string, last BackgroundRun) SourceHealth {
	adapter := "claude-transcript"
	if agent == "codex" {
		adapter = "codex-transcript"
	}
	h := SourceHealth{Agent: agent, Kind: "transcripts", Adapter: adapter, Location: root, DiscoveredBy: by, Capture: capture}
	if !isDir(root) {
		h.Status = StatusAbsent
		return h
	}
	var files []string
	if agent == "codex" {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), ".jsonl") {
				files = append(files, p)
			}
			return nil
		})
	} else {
		// Session transcripts; a subagent's live in a directory of their own.
		files, _ = filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	}
	sort.Strings(files)
	inScope := scopeOf(s)
	now := time.Now()
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		if tr, err := ReadMeta(f); err != nil || tr.CWD == "" || !inScope(tr.CWD) {
			h.OutOfScope++
			continue
		}
		h.Files++
		abs, _ := filepath.Abs(f)
		st := loadState(s, abs)
		switch {
		case st.Updated == "":
			h.NeverImported++
			h.example(f)
			h.older(info.ModTime())
			if now.Sub(info.ModTime()) > idleAfter {
				h.idle++
			}
		default:
			h.Imported++
			h.latest(st.Updated)
			if st.Offset < info.Size() {
				h.Changed++
				h.older(info.ModTime())
			}
		}
	}
	if last.Failed {
		h.Status = StatusFailed
		h.Detail = fmt.Sprintf("the last background extraction (%s, %s) failed: %s", last.Event, last.File, last.Error)
	}
	h.noRuns = capture == CaptureHook && !last.logged
	return h
}

// scopeOf decides whether a session that ran in dir belongs to this store:
// in a hub, when it ran in a project's repository; in a repo bundle, when
// it ran inside the repository.
func scopeOf(s *kb.Store) func(dir string) bool {
	seen := map[string]bool{}
	repo := s.GitTop()
	if repo == "" {
		repo = s.CodeRoot
	}
	return func(dir string) bool {
		if v, ok := seen[dir]; ok {
			return v
		}
		var in bool
		if s.Hub {
			in = s.ForDir(dir).Project != ""
		} else {
			in = repo != "" && within(repo, dir)
		}
		seen[dir] = in
		return in
	}
}

// --- Claude Code memory ---

func claudeMemorySources(s *kb.Store, c SourceCheck, capture string, last BackgroundRun) (out []SourceHealth, elsewhere int) {
	roots := ClaudeMemoryRoots(s, ImportOptions{Settings: c.Settings})
	l, lerr := loadLedger(s)
	for _, root := range roots {
		if !root.Mapped && !concerns(s, root) {
			elsewhere++
			continue
		}
		h := SourceHealth{Agent: "claude-code", Kind: "memory", Adapter: AdapterClaudeMemory, Location: root.Dir, DiscoveredBy: root.Kind, Ownership: root.Why, Capture: capture}
		if root.Mapped {
			h.Project = root.Project
		}
		entries, err := os.ReadDir(root.Dir)
		if err != nil {
			h.Status, h.Detail = StatusFailed, "the directory cannot be read: "+err.Error()
			out = append(out, h)
			continue
		}
		keyDir := kb.RealPath(root.Dir)
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			p := filepath.Join(root.Dir, e.Name())
			data, err := os.ReadFile(p)
			info, serr := os.Stat(p)
			if err != nil || serr != nil {
				h.Status, h.Detail = StatusFailed, e.Name()+" cannot be read"
				continue
			}
			if len(data) > maxImportBytes {
				data = data[:maxImportBytes]
			}
			// What the adapter leaves out on purpose: an index that only
			// links to topic files, notes about the user, empty topics.
			if e.Name() == "MEMORY.md" {
				if _, rest := splitIndex(string(data), root.Dir); len([]rune(rest)) < minImportContentLen {
					continue
				}
			} else if t, err := parseTopic(data); err == nil && (t.Type == "user" || t.Body == "") {
				continue
			}
			h.Files++
			var tracked *ledgerEntry
			if l != nil {
				tracked = l.Sources[filepath.Join(keyDir, e.Name())]
			}
			switch st := loadState(s, p); {
			case tracked != nil:
				h.Imported++
				h.latest(tracked.Updated)
				if tracked.Hash != contentHash(data) {
					h.Changed++
					h.older(info.ModTime())
				}
				if tracked.Conflict != "" {
					h.Conflicts++
				}
			case st.Hash != "": // imported through the model, which keeps a hash of its own
				h.Imported++
				h.latest(st.Updated)
				if modifiedSince(info.ModTime(), st.Updated) {
					h.Changed++
					h.older(info.ModTime())
				}
			default:
				h.NeverImported++
				h.example(p)
				h.older(info.ModTime())
			}
		}
		if l != nil {
			for _, e := range l.Sources {
				if e.Adapter == AdapterClaudeMemory && e.Root == keyDir && e.Missing != "" {
					h.Deleted++
				}
			}
		}
		switch {
		case h.Status == StatusFailed:
		case lerr != nil:
			h.Status, h.Detail = StatusFailed, "the import ledger cannot be read: "+lerr.Error()
		case last.Failed && last.mentions(root.Dir):
			h.Status, h.Detail = StatusFailed, "the last background memory scan failed: "+last.Error
		case !root.Mapped && h.Files > 0:
			h.Status = StatusUnresolved
		}
		out = append(out, h)
	}
	return out, elsewhere
}

// concerns reports whether a memory directory without an established
// project may hold this store's memory. Any may in a hub. For a repo
// bundle, a default per-project directory does only when one of its
// sessions ran in the repository or its name is the repository's: the
// directories of other repositories are none of its business. A directory
// shared by every project (named in user settings) may hold its memory.
func concerns(s *kb.Store, root MemoryRoot) bool {
	if s.Hub {
		return true
	}
	parent := filepath.Dir(root.Dir)
	if filepath.Dir(parent) != filepath.Join(claudeDir(), "projects") {
		return true
	}
	repo := s.GitTop()
	if repo == "" {
		repo = s.CodeRoot
	}
	if repo == "" {
		return true
	}
	if filepath.Base(parent) == claudeProjectDirName(repo) || filepath.Base(parent) == claudeProjectDirName(s.CodeRoot) {
		return true
	}
	ts, _ := filepath.Glob(filepath.Join(parent, "*.jsonl"))
	for _, t := range ts {
		if tr, err := ReadMeta(t); err == nil && tr.CWD != "" && within(repo, tr.CWD) {
			return true
		}
	}
	return false
}

// modifiedSince reports whether a file changed after an import recorded at
// at. The model import keeps its own content hash; its time is enough to
// tell an unchanged file from one written since.
func modifiedSince(mtime time.Time, at string) bool {
	t, err := time.Parse(time.RFC3339, at)
	return err != nil || mtime.Truncate(time.Second).After(t)
}

// --- memory read through the model (Codex, Hermes, Antigravity) ---

// modelMemorySource reports the memory files of an agent without a typed
// format: the files MemorySources finds, and any other Markdown under the
// same roots that no adapter reads.
func modelMemorySource(s *kb.Store, agent string, roots []string, by string) SourceHealth {
	h := SourceHealth{Agent: agent, Kind: "memory", Adapter: "model-import", Location: roots[0], DiscoveredBy: by, Capture: CaptureScheduled, Project: globalOrCurrent(s)}
	exists := false
	for _, r := range roots {
		exists = exists || isDir(r)
	}
	if !exists {
		h.Status = StatusAbsent
		return h
	}
	read := map[string]bool{}
	for _, src := range MemorySources(s, agent) {
		info, err := os.Stat(src.Path)
		if err != nil {
			continue
		}
		read[kb.RealPath(src.Path)] = true
		h.Files++
		if info.Size() > maxImportBytes {
			h.Truncated++
		}
		abs, _ := filepath.Abs(src.Path)
		st := loadState(s, abs)
		switch {
		case st.Hash == "":
			h.NeverImported++
			h.example(src.Path)
			h.older(info.ModTime())
		default:
			h.Imported++
			h.latest(st.Updated)
			if modifiedSince(info.ModTime(), st.Updated) {
				h.Changed++
				h.older(info.ModTime())
			}
		}
	}
	var unread []string
	for _, r := range roots {
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return nil
			case d.IsDir() && d.Name() == ".git":
				return filepath.SkipDir // the agent's own history
			case !d.IsDir() && strings.HasSuffix(d.Name(), ".md") && !read[kb.RealPath(p)]:
				h.Unsupported++
				if len(unread) < 3 {
					unread = append(unread, displayPath(p))
				}
			}
			return nil
		})
	}
	var notes []string
	if h.Unsupported > 0 {
		notes = append(notes, fmt.Sprintf("%d Markdown file(s) here that no adapter reads (e.g. %s)", h.Unsupported, strings.Join(unread, ", ")))
	}
	if h.Truncated > 0 {
		notes = append(notes, fmt.Sprintf("%d file(s) larger than %d KiB, of which only the start is read", h.Truncated, maxImportBytes>>10))
	}
	h.Detail = strings.Join(notes, "; ")
	return h
}

// --- status and problems ---

func (h *SourceHealth) example(p string) {
	if len(h.Examples) < 3 {
		h.Examples = append(h.Examples, p)
	}
}

func (h *SourceHealth) latest(at string) {
	if at > h.LastImport { // RFC 3339 in UTC sorts as time
		h.LastImport = at
	}
}

func (h *SourceHealth) older(t time.Time) {
	if h.oldest.IsZero() || t.Before(h.oldest) {
		h.oldest = t
	}
}

// days is a scan window that reaches the oldest file not read as it is.
func (h *SourceHealth) days() int {
	if h.oldest.IsZero() {
		return 3
	}
	return int(time.Since(h.oldest).Hours()/24) + 2
}

// finish settles a source's status and the problems it amounts to.
func finish(h *SourceHealth) {
	unread := h.NeverImported + h.Changed
	switch {
	case h.Status != "": // failed, unresolved or absent: settled while reading
	case h.Files == 0 && h.Unsupported == 0:
		h.Status = StatusEmpty
	case h.Capture == CaptureDisabled && unread > 0:
		h.Status = StatusDisabled
	case h.Unsupported > 0 || h.Truncated > 0:
		h.Status = StatusUnsupported
	case h.Imported == 0:
		h.Status = StatusNeverScanned
	case unread > 0:
		h.Status = StatusPending
	default:
		h.Status = StatusUpToDate
	}
	subject := h.Agent + " " + h.Kind + " " + displayPath(h.Location)
	scan := scanCommand(h)
	add := func(msg, fix string) {
		h.Problems = append(h.Problems, kb.Problem{Area: "source", Subject: subject, Message: msg, Fix: fix})
	}
	switch h.Status {
	case StatusFailed:
		add(h.Detail, "run '"+scan+"' to see the error")
	case StatusUnresolved:
		why := h.Ownership
		// The reason often ends with the remedy the fix line gives.
		for _, cut := range []string{": map it by hand", ", or map it by hand"} {
			if i := strings.Index(why, cut); i >= 0 {
				why = why[:i]
			}
		}
		add(fmt.Sprintf("%d file(s) not imported: %s", h.Files, why), "kb extract --map-root "+displayPath(h.Location)+"=<project>")
	case StatusDisabled:
		if h.Kind == "transcripts" { // memory directories: one problem for all, see DiagnoseSources
			add(fmt.Sprintf("Claude Code sessions are not captured: capture is manual here, and %s", unreadText(h)), "kb install claude --capture full (or once: "+scan+")")
		}
	case StatusUnsupported:
		add(h.Detail, "no kb command reads these yet: they stay out of the shared knowledge until an adapter does")
	case StatusNeverScanned:
		switch {
		case h.Capture == CaptureHook && h.Kind == "transcripts" && h.idle == 0:
			// Hooks are installed and every session is still recent: the
			// first one to end or compact will be read.
		case h.Capture == CaptureHook && h.noRuns:
			add(fmt.Sprintf("kb's hooks are installed, but %s and no background extraction was ever logged: check that 'kb' is on the PATH Claude Code runs hooks with", unreadText(h)), scan)
		case h.Capture == CaptureHook:
			add(fmt.Sprintf("kb's hooks are installed, but %s", unreadText(h)), scan)
		default:
			add(fmt.Sprintf("never scanned: %s", unreadText(h)), scan+" (schedule it: no hook reads this source)")
		}
	case StatusPending:
		switch {
		case h.Capture == CaptureScheduled:
			add(unreadText(h), scan+" (schedule it: no hook reads this source)")
		case h.Kind == "transcripts" && h.idle > 0:
			add(fmt.Sprintf("%d ended session(s) were never read (older than the hooks, or their extraction failed)", h.idle), scan)
		}
	}
	if h.Conflicts > 0 {
		add(fmt.Sprintf("%d source(s) changed after their entry was edited, so the change was not applied", h.Conflicts), "kb extract --scan claude-memory (lists them); after merging by hand: kb extract --scan claude-memory --accept-conflicts")
	}
}

func unreadText(h *SourceHealth) string {
	unit := "file(s)"
	if h.Kind == "transcripts" {
		unit = "transcript(s)"
	}
	parts := []string{fmt.Sprintf("%d %s never read", h.NeverImported, unit)}
	if h.Changed > 0 {
		parts = append(parts, fmt.Sprintf("%d changed since kb read them", h.Changed))
	}
	return strings.Join(parts, ", ")
}

// scanCommand is the command that reads a source now.
func scanCommand(h *SourceHealth) string {
	switch {
	case h.Kind == "transcripts":
		agent := "claude"
		if h.Agent == "codex" {
			agent = "codex"
		}
		return fmt.Sprintf("kb extract --scan %s --days %d", agent, h.days())
	case h.Agent == "claude-code":
		return "kb extract --scan claude-memory"
	}
	return "kb extract --scan " + h.Agent + "-memory"
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// --- the log of background runs ---

// BackgroundRun is the last logged run of one kind of background job the
// Claude Code hooks start ("extract", "memory", "summary", "sync").
type BackgroundRun struct {
	Event  string   `json:"event,omitempty"` // the hook event that started it
	File   string   `json:"file,omitempty"`  // the transcript it was started for
	Failed bool     `json:"failed"`
	Error  string   `json:"error,omitempty"`
	lines  []string // its output
	logged bool
}

// mentions reports whether the run's output names a directory with errors.
func (r BackgroundRun) mentions(dir string) bool {
	prefix := displayPath(dir) + " ["
	for _, l := range r.lines {
		if strings.HasPrefix(l, "kb: ") || strings.HasPrefix(l, "claude memory: error") {
			return true
		}
		if strings.HasPrefix(l, prefix) && strings.Contains(l, " errors") {
			return true
		}
	}
	return false
}

// maxLogTail bounds how much of the log is read: the last runs are at its end.
const maxLogTail = 1 << 20

// BackgroundRuns reads the end of the local log the hooks' background jobs
// write to (.kb/extract.log) and returns the last run of each kind. A run
// failed when kb reported an error ("kb: ..."). A sync started after an
// extraction reports there too, and counts as a sync. Output of anything
// else appended to the log (a cron job) is attributed to the run before it.
func BackgroundRuns(s *kb.Store) map[string]BackgroundRun {
	out := map[string]BackgroundRun{}
	f, err := os.Open(s.LocalPath("extract.log"))
	if err != nil {
		return out
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxLogTail {
		_, _ = f.Seek(st.Size()-maxLogTail, io.SeekStart)
	}
	data, _ := io.ReadAll(f)
	var label string
	var cur BackgroundRun
	flush := func() {
		if label != "" {
			out[label] = cur
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "--- ") {
			flush()
			// --- <event> <label> <transcript file> session=<id>
			f := strings.Fields(line)
			label, cur = "", BackgroundRun{logged: true}
			if len(f) >= 3 {
				cur.Event, label = f[1], f[2]
			}
			if len(f) >= 4 && !strings.HasPrefix(f[3], "session=") {
				cur.File = f[3]
			}
			continue
		}
		if label == "" {
			continue // the start of the tail, or lines before any run
		}
		if msg, ok := strings.CutPrefix(line, "kb: sync after extract: "); ok {
			out["sync"] = BackgroundRun{Event: cur.Event, File: cur.File, Failed: true, Error: msg, logged: true}
			continue
		}
		cur.lines = append(cur.lines, line)
		if msg, ok := strings.CutPrefix(line, "kb: "); ok && !cur.Failed {
			cur.Failed, cur.Error = true, msg
		}
	}
	flush()
	return out
}
