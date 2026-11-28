package extract

import (
	"encoding/json"
	"fmt"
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
	StatusBlocked      = "blocked"       // imported into another project before: scans skip it until that is settled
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
	// Unsupported: files here no adapter reads. TooLarge: files larger
	// than one import takes, which stay pending until they are smaller.
	// Derived: files kb leaves out on purpose because another file it
	// reads says the same (Codex's aggregates of its session summaries).
	Unsupported int `json:"unsupported,omitempty"`
	TooLarge    int `json:"too_large,omitempty"`
	Derived     int `json:"derived,omitempty"`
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
	noRuns bool      // a hook reads it, and no background run was ever recorded
	// blockedFix: what settles a blocked directory.
	blockedFix string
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
	out = append(out, codexMemorySource(s))
	out = append(out, modelMemorySource(s, "hermes", []string{filepath.Join(homeDir(), ".hermes", "memories")}, "~/.hermes/memories", MemorySources(s, "hermes")))
	out = append(out, modelMemorySource(s, "antigravity", []string{filepath.Join(homeDir(), ".gemini", "antigravity", "knowledge")}, "~/.gemini/antigravity/knowledge", MemorySources(s, "antigravity")))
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
		h.Detail = fmt.Sprintf("the last background extraction (%s, %s, %s) failed: %s", last.Event, last.File, last.At, last.Error)
	}
	h.noRuns = capture == CaptureHook && last.Label == ""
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
			var tracked *ledgerEntry
			if l != nil {
				tracked = l.Sources[filepath.Join(keyDir, e.Name())]
			}
			// What the adapter leaves out on purpose: an index that only
			// links to topic files, notes about the user, empty topics.
			// Not a topic that became one of those after it was imported:
			// its entry stays, and the scan flags a conflict for it.
			if e.Name() == "MEMORY.md" {
				if _, rest := splitIndex(string(data), root.Dir); len([]rune(rest)) < minImportContentLen {
					continue
				}
			} else if t, err := parseTopic(data); err == nil && (t.Type == "user" || t.Body == "") && (tracked == nil || !entryAlive(s, tracked.Entry)) {
				continue
			}
			h.Files++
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
			h.Status, h.Detail = StatusFailed, fmt.Sprintf("the last background memory scan (%s) failed: %s", last.At, firstLineOf(last, root.Dir))
		case !root.Mapped && h.Files > 0:
			h.Status = StatusUnresolved
		case root.Mapped && l != nil:
			// A directory whose files went to another project before (its
			// mapping, or what establishes its owner, changed) is skipped
			// by every scan until someone says what happens to them.
			if was, entries := importedElsewhere(l, root); len(entries) > 0 {
				then, now := projectOr(s, was), projectOr(s, root.Project)
				h.Status = StatusBlocked
				h.Detail = fmt.Sprintf("%d of its files were imported into %s, and the directory now belongs to %s: scans skip it until that is settled", len(entries), then, now)
				h.blockedFix = fmt.Sprintf("kb extract --scan claude-memory --accept-conflicts (imports it into %s; the entries in %s stay), or map it back: kb extract --map-root %s=%s", now, then, displayPath(root.Dir), then)
			}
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

// --- memory read through the model (Hermes, Antigravity, older Codex) ---

// modelMemorySource reports the memory files of an agent without a typed
// format, read whole through the model, and any other Markdown under the
// same roots that no adapter reads.
func modelMemorySource(s *kb.Store, agent string, roots []string, by string, srcs []FileSource) SourceHealth {
	h := SourceHealth{Agent: agent, Kind: "memory", Adapter: "model-import", Location: roots[0], DiscoveredBy: by, Capture: CaptureScheduled, Project: globalOrCurrent(s)}
	if !anyDir(roots) {
		h.Status = StatusAbsent
		return h
	}
	read := map[string]bool{}
	for _, src := range srcs {
		data, err := os.ReadFile(src.Path)
		info, serr := os.Stat(src.Path)
		if err != nil || serr != nil {
			continue
		}
		read[kb.RealPath(src.Path)] = true
		h.Files++
		// What an import records: the hash of the whole content. One too
		// large to send is not imported at all and stays pending.
		content := importContent(data)
		if len(content) > maxImportBytes {
			h.TooLarge++
		}
		key, _ := src.key()
		st := loadState(s, key)
		switch {
		case st.Hash == "":
			h.NeverImported++
			h.example(src.Path)
			h.older(info.ModTime())
		default:
			h.Imported++
			h.latest(st.Updated)
			if st.Hash != importHash(content, src.Applies) {
				h.Changed++
				h.older(info.ModTime())
			}
		}
	}
	h.Unsupported, h.Detail = unreadMarkdown(roots, read, nil)
	h.Detail = joinNotes(h.Detail, tooLargeNote(h.TooLarge))
	return h
}

// --- Codex memory ---

// codexMemorySource reports Codex's memory as its adapter reads it: one
// unit per session, from its summaries in both stores, routed to the
// project the session ran in. Without any summary (an older Codex), the
// top-level files of the v1 store are read through the model instead.
func codexMemorySource(s *kb.Store) SourceHealth {
	home := codexDir()
	roots := []string{filepath.Join(home, codexStoreV1), filepath.Join(home, codexStoreV2)}
	by := "the Codex home (CODEX_HOME or ~/.codex)"
	sums, bad, files := codexSummaries(home)
	if files == 0 {
		return modelMemorySource(s, "codex", roots, by, globFiles(filepath.Join(home, codexStoreV1, "*.md"), codexAgent, globalOrCurrent(s)))
	}
	h := SourceHealth{Agent: "codex", Kind: "memory", Adapter: "codex-session-summary", Location: roots[0], DiscoveredBy: by, Capture: CaptureScheduled}
	read := map[string]bool{}
	bySession := map[string][]codexSummary{}
	for _, sum := range sums {
		read[kb.RealPath(sum.Path)] = true // a copy in the other store is read once, with its session
		bySession[sum.Thread] = append(bySession[sum.Thread], sum)
	}
	inScope := scopeOf(s)
	for _, thread := range sortedStrings(bySession) {
		st := loadState(s, codexSessionKey(thread))
		pick := pickCopy(bySession[thread], st.Hash)
		if !inScope(pick.CWD) {
			h.OutOfScope++ // ran outside any project here: never taken as global
			continue
		}
		info, err := os.Stat(pick.Path)
		if err != nil {
			continue
		}
		h.Files++
		if info.Size() > maxImportBytes {
			h.TooLarge++
		}
		switch {
		case st.Hash == "":
			h.NeverImported++
			h.example(pick.Path)
			h.older(info.ModTime())
		default:
			h.Imported++
			h.latest(st.Updated)
			if st.Hash != pick.Hash {
				h.Changed++
				h.older(info.ModTime())
			}
		}
	}
	// The top-level files of each store are aggregates Codex derives from
	// the same sessions: left out on purpose while there are summaries.
	topLevel := func(p string) bool {
		for _, r := range roots {
			if filepath.Dir(p) == r {
				return true
			}
		}
		return false
	}
	var unread string
	h.Unsupported, unread = unreadMarkdown(roots, read, func(p string) bool {
		if topLevel(p) {
			h.Derived++
			return true
		}
		return false
	})
	var notes []string
	if len(bad) > 0 {
		notes = append(notes, fmt.Sprintf("%d session summar(ies) whose header names no thread_id and cwd", len(bad)))
	}
	h.Detail = joinNotes(append(notes, unread, tooLargeNote(h.TooLarge))...)
	return h
}

// unreadMarkdown counts the Markdown files under roots that nothing reads:
// not in read, and not left out on purpose by skip.
func unreadMarkdown(roots []string, read map[string]bool, skip func(string) bool) (n int, note string) {
	var examples []string
	for _, r := range roots {
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return nil
			case d.IsDir() && d.Name() == ".git":
				return filepath.SkipDir // the agent's own history
			case d.IsDir() || !strings.HasSuffix(d.Name(), ".md") || read[kb.RealPath(p)]:
				return nil
			case skip != nil && skip(p):
				return nil
			}
			n++
			if len(examples) < 3 {
				examples = append(examples, displayPath(p))
			}
			return nil
		})
	}
	if n == 0 {
		return 0, ""
	}
	return n, fmt.Sprintf("%d Markdown file(s) here that no adapter reads (e.g. %s)", n, strings.Join(examples, ", "))
}

func tooLargeNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d file(s) larger than the %d KiB one import takes: they stay pending until they are smaller", n, maxImportBytes>>10)
}

func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, "; ")
}

func anyDir(roots []string) bool {
	for _, r := range roots {
		if isDir(r) {
			return true
		}
	}
	return false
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
	case h.Unsupported > 0 || h.TooLarge > 0:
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
	case StatusBlocked:
		add(h.Detail, h.blockedFix)
	case StatusUnsupported:
		add(h.Detail, "no kb command imports these yet: they stay out of the shared knowledge until one does")
		// What can be read is still worth a scan.
		if unread := h.NeverImported + h.Changed - h.TooLarge; unread > 0 && h.Capture == CaptureScheduled {
			what := unreadText(h)
			if h.Imported == 0 {
				what = "never scanned: " + what
			}
			add(what, scan+" (schedule it: no hook reads this source)")
		}
	case StatusNeverScanned:
		switch {
		case h.Capture == CaptureHook && h.Kind == "transcripts" && h.idle == 0:
			// Hooks are installed and every session is still recent: the
			// first one to end or compact will be read.
		case h.Capture == CaptureHook && h.noRuns:
			add(fmt.Sprintf("kb's hooks are installed, but %s and no background extraction was ever recorded: check that 'kb' is on the PATH Claude Code runs hooks with", unreadText(h)), scan)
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
		add(fmt.Sprintf("%d source(s) in conflict: they changed in a way kb would not apply over their entry (the entry was edited, or the source is no longer one note), so the entry was left as it is", h.Conflicts), "kb extract --scan claude-memory (lists them); after merging by hand: kb extract --scan claude-memory --accept-conflicts")
	}
}

func unreadText(h *SourceHealth) string {
	unit := "file(s)"
	switch {
	case h.Kind == "transcripts":
		unit = "transcript(s)"
	case h.Adapter == "codex-session-summary":
		unit = "session(s)"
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

// --- background runs ---

// BackgroundEnv carries, to a job a hook starts in the background, what it
// is: "<label>\t<hook event>\t<transcript file>". The job records its own
// outcome (RecordBackgroundRun). Jobs started together write to one log at
// the same time, so their output there cannot be told apart; each record
// can.
const BackgroundEnv = "KB_BACKGROUND_RUN"

// BackgroundRun is the outcome of the last background job of one kind
// ("extract", "memory", "summary", "sync"), as the job recorded it.
type BackgroundRun struct {
	Label  string `json:"label"`
	Event  string `json:"event,omitempty"` // the hook event that started it
	File   string `json:"file,omitempty"`  // the transcript it was started for
	At     string `json:"at"`
	Failed bool   `json:"failed"`
	Error  string `json:"error,omitempty"` // the first error
	// Errors: every error a memory scan reported, one per directory or file
	// (a scan reports them and goes on, so it still exits 0).
	Errors []string `json:"errors,omitempty"`
}

func backgroundPath(s *kb.Store, label string) string {
	return s.LocalPath("background", kb.Slugify(label)+".json")
}

// ParseBackgroundEnv reads BackgroundEnv; ok is false when this process is
// not a background job.
func ParseBackgroundEnv() (r BackgroundRun, ok bool) {
	v := os.Getenv(BackgroundEnv)
	if v == "" {
		return r, false
	}
	f := strings.SplitN(v, "\t", 3)
	r.Label = f[0]
	if len(f) > 1 {
		r.Event = f[1]
	}
	if len(f) > 2 {
		r.File = f[2]
	}
	return r, r.Label != ""
}

// RecordBackgroundRun replaces the record of the last run of its kind. It
// is local state, written whole and atomically: two runs of a kind ending
// together leave one of them, which is what "last" can mean then.
func RecordBackgroundRun(s *kb.Store, r BackgroundRun) error {
	if r.At == "" {
		r.At = time.Now().UTC().Format(time.RFC3339)
	}
	if len(r.Errors) > 0 {
		r.Failed = true
		if r.Error == "" {
			r.Error = r.Errors[0]
		}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	_, err = kb.WriteFileIfChanged(backgroundPath(s, r.Label), data)
	return err
}

// BackgroundRuns returns the recorded last run of each kind.
func BackgroundRuns(s *kb.Store) map[string]BackgroundRun {
	out := map[string]BackgroundRun{}
	files, _ := filepath.Glob(s.LocalPath("background", "*.json"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r BackgroundRun
		if json.Unmarshal(data, &r) == nil && r.Label != "" {
			out[r.Label] = r
		}
	}
	return out
}

// ReportErrors picks the failures out of a memory scan's report: a scan
// reports a directory or file it could not import and goes on. Each one is
// returned whole (a directory's line with its details), so it still names
// what failed. Every error a directory counts comes with an "error:"
// detail line; a file the model path could not import is "<file>: error:".
func ReportErrors(report []string) []string {
	var out []string
	for _, entry := range report {
		failed := false
		for _, l := range strings.Split(entry, "\n") {
			t := strings.TrimSpace(l)
			if strings.Contains(t, ": error: ") || strings.HasPrefix(t, "error: ") {
				failed = true
			}
		}
		if failed {
			out = append(out, strings.TrimSpace(entry))
		}
	}
	return out
}

// mentions reports whether a failed run concerns a memory directory: an
// error about the directory or a file in it, or one about no directory in
// particular (the ledger, its lock), which concerns them all.
func (r BackgroundRun) mentions(dir string) bool {
	errs := r.Errors
	if len(errs) == 0 && r.Error != "" {
		errs = []string{r.Error}
	}
	d := displayPath(dir)
	for _, e := range errs {
		switch {
		case strings.HasPrefix(e, d+" [") || strings.HasPrefix(e, d+"/") || strings.HasPrefix(e, d+":"):
			return true
		case !strings.HasPrefix(e, "/") && !strings.HasPrefix(e, "~"):
			return true // not about a path
		}
	}
	return false
}

// firstLineOf is the error a failed run reported about a directory, on one
// line: its first error that names the directory, else its first error.
func firstLineOf(r BackgroundRun, dir string) string {
	e := r.Error
	for _, x := range r.Errors {
		if strings.HasPrefix(x, displayPath(dir)) {
			e = x
			break
		}
	}
	return strings.Join(strings.Fields(e), " ")
}
