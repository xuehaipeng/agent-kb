package extract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	StatusConflict     = "conflict"      // changes kb will not apply over an entry until someone merges them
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
	CaptureMixed     = "mixed"     // hooks capture the sessions of some repositories, not of others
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
	// Ambiguous: notes that may be renamed copies of one another, so the
	// scan imports or flags none of them. Deferred: deletions not checked,
	// because the directory was not read completely.
	Ambiguous int `json:"ambiguous,omitempty"`
	Deferred  int `json:"deletions_deferred,omitempty"`
	// OutOfScope: transcripts of sessions that ran outside this store's
	// projects (or repository), which no scan routes here.
	OutOfScope int `json:"out_of_scope,omitempty"`
	// Unreadable: files or directories that could not be read, so what
	// they hold is not known (not empty, not out of scope).
	Unreadable         int      `json:"unreadable,omitempty"`
	UnreadableExamples []string `json:"unreadable_examples,omitempty"`
	// Locations: every root the source was found in, when there are several.
	Locations  []string `json:"locations,omitempty"`
	Examples   []string `json:"never_imported_examples,omitempty"`
	LastImport string   `json:"last_import,omitempty"` // when content was last taken from it
	Detail     string   `json:"detail,omitempty"`

	Problems []kb.Problem `json:"-"`

	idle   int       // never-read transcripts idle for longer than idleAfter
	oldest time.Time // oldest file not read as it is now
	noRuns bool      // a hook reads it, and no background run was ever recorded
	// blockedFix: what settles a blocked directory.
	blockedFix string
	// disabledUnread: unread files whose sessions got no capture hook, and
	// where those sessions ran.
	disabledUnread int
	disabledWhere  []string
	// Unread transcripts only a scan reads: subagents' own, and those of
	// sessions whose hook feeds another knowledge base (where).
	subagentUnread   int
	otherStoreUnread int
	otherStoreWhere  []string
	// deletedEntries: entries whose imported note was deleted;
	// deletedUnflagged of them are not recorded as deleted yet.
	deletedEntries   []string
	deletedUnflagged int
	// conflictEntries: the entries whose sources are in conflict.
	conflictEntries []string
}

// unreadable records a path that could not be read.
func (h *SourceHealth) unreadable(p string, err error) {
	h.Unreadable++
	if len(h.UnreadableExamples) < 3 {
		h.UnreadableExamples = append(h.UnreadableExamples, displayPath(p)+": "+errText(err))
	}
}

// errText is an error without the path it repeats.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// SourceCheck is what a source diagnosis needs from elsewhere.
type SourceCheck struct {
	// HooksAt: the kb hook events a Claude Code session started in a
	// directory runs, after Claude Code's settings precedence
	// (install.EffectiveClaudeHooks).
	HooksAt func(dir string) map[string]bool
	// Feeds reports whether a kb hook run in a directory uses this store:
	// the store discovery selects there (a repository with its own bundle
	// feeds that bundle instead).
	Feeds func(dir string) bool
	// Settings: extra Claude Code settings files, as for a memory scan.
	Settings []string
}

// hookReader answers, per start directory, which kb hooks a session there
// runs for this store: none when its hooks feed another store. Answers are
// cached.
type hookReader struct {
	c     SourceCheck
	seen  map[string]map[string]bool
	store map[string]bool // directory as given -> its hooks feed this store
}

func (c SourceCheck) hooks() *hookReader {
	return &hookReader{c: c, seen: map[string]map[string]bool{}, store: map[string]bool{}}
}

// at is the kb hooks a session started in dir runs, whichever store they
// feed.
func (r *hookReader) at(dir string) map[string]bool {
	if h, ok := r.seen[dir]; ok {
		return h
	}
	h := map[string]bool{}
	if r.c.HooksAt != nil {
		h = r.c.HooksAt(dir)
	}
	r.seen[dir] = h
	return h
}

// feeds reports whether a hook run in dir uses this store. Discovery runs
// git, so it is asked once per directory however many sessions ran there.
// Keyed by the path as given, not its target: discovery walks up the path
// as given, so a symbolic link and its target can select different stores.
func (r *hookReader) feeds(dir string) bool {
	if r.c.Feeds == nil {
		return true
	}
	key := filepath.Clean(dir)
	if v, ok := r.store[key]; ok {
		return v
	}
	v := r.c.Feeds(dir)
	r.store[key] = v
	return v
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
	hooks := c.hooks()
	scope := scopeOf(s)
	var out []SourceHealth
	out = append(out, transcriptSource(s, "claude-code", filepath.Join(claudeDir(), "projects"), "the Claude Code configuration directory (CLAUDE_CONFIG_DIR or ~/.claude)", scope.of, hooks, runs))
	memory, elsewhere := claudeMemorySources(s, c, memoryCapture(s, hooks, scope.dirs()), runs["memory"])
	out = append(out, memory...)
	out = append(out, transcriptSource(s, "codex", filepath.Join(codexDir(), "sessions"), "the Codex home (CODEX_HOME or ~/.codex)", scope.of, nil, nil))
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
			Message: fmt.Sprintf("Claude Code's memory is not imported automatically (no SessionEnd hook runs a memory scan): %d file(s) never read and %d changed since kb read them, in %d director(ies)", never, changed, dirs),
			Fix:     "kb install claude --capture full (or once: kb extract --scan claude-memory)"})
	}
	d.Sources = out
	return d
}

// memoryCapture: a SessionEnd hook imports Claude Code's memory, every
// directory of the store, whichever session ends. So it is captured when a
// session started somewhere the store's sessions start gets that hook and
// the hook feeds this store: the directories sessions of the store started
// in (seen), its registered checkouts, the home directory (hub) or the
// repository (repo bundle).
func memoryCapture(s *kb.Store, hooks *hookReader, seen []string) string {
	dirs := append([]string{}, seen...)
	if s.Hub {
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, home)
		}
		dirs = append(dirs, sortedStrings(knownCheckouts(s))...)
	} else if repo := repoOf(s); repo != "" {
		dirs = append(dirs, repo)
	}
	for _, d := range dirs {
		if hooks.at(d)["SessionEnd"] && hooks.feeds(d) {
			return CaptureHook
		}
	}
	return CaptureDisabled
}

func repoOf(s *kb.Store) string {
	if top := s.GitTop(); top != "" {
		return top
	}
	return s.CodeRoot
}

// --- transcripts ---

// transcriptSource reports an agent's session transcripts: Claude Code's
// *.jsonl files (a subagent's included), Codex's rollout-*.jsonl files, as
// a scan finds them. A session belongs to this store when a scan would
// route it here. A Claude Code session is captured by the hooks it got:
// those of the repository it ran in, not of the directory kb doctor runs
// in. Codex has no hooks (hooks is nil).
func transcriptSource(s *kb.Store, agent, root, by string, scope func(string) sessionScope, hooks *hookReader, runs map[string]BackgroundRun) SourceHealth {
	adapter := "claude-transcript"
	if agent == "codex" {
		adapter = "codex-transcript"
	}
	h := SourceHealth{Agent: agent, Kind: "transcripts", Adapter: adapter, Location: root, DiscoveredBy: by, Capture: CaptureScheduled}
	if hooks != nil {
		h.Capture = CaptureDisabled
		if here, err := os.Getwd(); err == nil && captures(hooks.at(here)) && hooks.feeds(here) {
			h.Capture = CaptureHook
		}
	}
	if !isDir(root) {
		h.Status = StatusAbsent
		return h
	}
	source := "claude"
	if agent == "codex" {
		source = "codex"
	}
	files, unreadable := DiscoverTranscripts(source, root)
	for p, err := range unreadable {
		h.unreadable(p, err)
	}
	now := time.Now()
	covered, disabled, scanOnly := 0, 0, 0
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			h.unreadable(f, err)
			continue
		}
		tr, err := ReadMeta(f)
		if err != nil {
			h.unreadable(f, err)
			continue
		}
		where := scope(tr.CWD)
		if tr.CWD == "" || !where.in {
			h.OutOfScope++
			continue
		}
		h.Files++
		// Which hook, if any, reads this file. A capture hook reads the
		// transcript of the session it runs in (transcript_path), so a
		// subagent's own transcript is read by a scan only; and a hook in
		// a repository with its own bundle feeds that bundle.
		capture, why := CaptureScheduled, ""
		if hooks != nil {
			switch {
			case isSubagentTranscript(root, f):
				capture, why = CaptureScheduled, "subagent"
			case !captures(hooks.at(tr.CWD)):
				capture = CaptureDisabled
			case !hooks.feeds(tr.CWD):
				capture, why = CaptureScheduled, "another knowledge base"
			default:
				capture = CaptureHook
			}
			switch capture {
			case CaptureHook:
				covered++
			case CaptureDisabled:
				disabled++
			default:
				scanOnly++
			}
		}
		abs, _ := filepath.Abs(f)
		st := loadState(s, abs)
		// Where extraction resumes: a file now shorter than the recorded
		// offset was rewritten, and is read again from its start.
		unread := ReadFrom(st.Offset, info.Size()) < info.Size()
		switch {
		case st.Updated == "":
			h.NeverImported++
			h.example(f)
			h.older(info.ModTime())
			if capture == CaptureHook && now.Sub(info.ModTime()) > idleAfter {
				h.idle++
			}
		default:
			h.Imported++
			h.latest(st.Updated)
			if unread {
				h.Changed++
				h.older(info.ModTime())
			}
		}
		if st.Updated == "" || unread {
			switch {
			case hooks != nil && capture == CaptureDisabled:
				h.disabledUnread++
				h.disabledWhere = appendOnce(h.disabledWhere, where.name)
			case hooks != nil && why == "subagent":
				h.subagentUnread++
			case hooks != nil && why != "":
				h.otherStoreUnread++
				h.otherStoreWhere = appendOnce(h.otherStoreWhere, where.name)
			}
		}
	}
	switch {
	case covered > 0 && disabled+scanOnly > 0:
		h.Capture = CaptureMixed
	case covered > 0:
		h.Capture = CaptureHook
	case disabled > 0 && scanOnly == 0:
		h.Capture = CaptureDisabled
	case disabled+scanOnly > 0:
		h.Capture = CaptureScheduled // only a scan reads them all
	}
	var failures []string
	if last := runs["extract"]; last.Failed {
		failures = append(failures, fmt.Sprintf("the last background extraction (%s, %s, %s) failed: %s", last.Event, last.File, last.At, last.Error))
	}
	// A compaction summary that could not be extracted stands for nothing:
	// its part of the transcript is read from the transcript instead.
	if last := runs["summary"]; last.Failed {
		f := fmt.Sprintf("the last compaction-summary extraction (%s, %s, %s) failed: %s", last.Event, last.File, last.At, last.Error)
		// The summary stood for the transcript up to the compaction; once
		// the transcript itself is read past that point, nothing is lost.
		switch {
		case last.Path == "" || last.Upto <= 0:
			f += "; which transcript range it stood for was not recorded"
		case loadState(s, last.Path).Offset >= last.Upto:
			f += "; the transcript has been read past the compaction since"
		default:
			f += fmt.Sprintf("; the transcript it stood for still awaits capture up to byte %d (%s)", last.Upto, displayPath(last.Path))
		}
		failures = append(failures, f)
	}
	if len(failures) > 0 {
		h.Status, h.Detail = StatusFailed, strings.Join(failures, "; ")
	}
	h.noRuns = h.Capture != CaptureDisabled && hooks != nil && runs["extract"].Label == ""
	return h
}

// isSubagentTranscript reports whether a transcript is a subagent's own
// (Claude Code keeps it in a subagents/ directory of its session).
func isSubagentTranscript(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/") {
		if part == "subagents" {
			return true
		}
	}
	return false
}

// captures reports whether a set of kb hooks captures transcripts.
func captures(hooks map[string]bool) bool { return hooks["PreCompact"] || hooks["SessionEnd"] }

func appendOnce(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// sessionScope is where a session ran, as far as this store is concerned.
type sessionScope struct {
	in    bool      // a scan would route it to this store
	repo  string    // the repository it ran in ("" outside any)
	name  string    // its project (hub), or "this repository"
	store *kb.Store // the store a scan reads it into
}

// scoper decides whether a session that ran in a directory belongs to this
// store: in a hub, when it ran in a project's repository; in a repo bundle,
// when it ran inside the repository. It remembers what it decided.
type scoper struct {
	s    *kb.Store
	seen map[string]sessionScope
}

func scopeOf(s *kb.Store) *scoper { return &scoper{s: s, seen: map[string]sessionScope{}} }

func (sc *scoper) of(dir string) sessionScope {
	if v, ok := sc.seen[dir]; ok {
		return v
	}
	var v sessionScope
	switch {
	case dir == "":
	case sc.s.Hub:
		t := sc.s.ForDir(dir)
		v = sessionScope{in: t.Project != "", repo: t.CodeRoot, name: t.Project, store: t}
	default:
		repo := repoOf(sc.s)
		v = sessionScope{in: repo != "" && within(repo, dir), repo: repo, name: "this repository", store: sc.s}
	}
	sc.seen[dir] = v
	return v
}

// dirs lists the directories the store's sessions seen so far started in.
func (sc *scoper) dirs() []string {
	set := map[string]bool{}
	for dir, v := range sc.seen {
		if v.in {
			set[dir] = true
		}
	}
	return sortedStrings(set)
}

// --- Claude Code memory ---

func claudeMemorySources(s *kb.Store, c SourceCheck, capture string, last BackgroundRun) (out []SourceHealth, elsewhere int) {
	// What a scan would do now, decided by the scan itself.
	plan := PlanClaudeMemory(s, ImportOptions{Settings: c.Settings})
	if plan.Err != nil {
		return []SourceHealth{{Agent: "claude-code", Kind: "memory", Adapter: AdapterClaudeMemory, Location: ledgerPath(s), DiscoveredBy: "the import ledger",
			Capture: capture, Status: StatusFailed, Detail: "the import ledger cannot be read: " + plan.Err.Error()}}, 0
	}
	for _, rp := range plan.Roots {
		root := rp.Root
		if !root.Mapped && !concerns(s, root) {
			elsewhere++
			continue
		}
		h := SourceHealth{Agent: "claude-code", Kind: "memory", Adapter: AdapterClaudeMemory, Location: root.Dir, DiscoveredBy: root.Kind, Ownership: root.Why, Capture: capture, LastImport: rp.LastImport}
		if root.Mapped {
			h.Project = root.Project
		}
		if rp.Gone || rp.Unchecked != "" {
			h.DiscoveredBy, h.Ownership = "the import ledger (imported before)", ""
		}
		for _, f := range rp.Files {
			h.planned(f)
		}
		switch {
		case rp.Unchecked != "":
			h.Status, h.Detail = StatusFailed, "imported before, and it cannot be checked now: "+rp.Unchecked
		case rp.Elsewhere != "":
			then, now := projectOr(s, rp.Elsewhere), projectOr(s, root.Project)
			h.Status = StatusBlocked
			h.Detail = fmt.Sprintf("%d of its files were imported into %s, and the directory now belongs to %s: scans skip it until that is settled", len(rp.ElsewhereEntries), then, now)
			// -p binds the move to the project promised here: if the
			// directory's owner changes before this runs, it stays blocked.
			h.blockedFix = fmt.Sprintf("kb extract --scan claude-memory -p %s --accept-conflicts %s (imports this directory into %s; its entries in %s stay), or map it back: kb extract --map-root %s=%s", kb.ShellWord(now), kb.ShellPath(root.Dir), now, then, kb.ShellPath(root.Dir), kb.ShellWord(then))
		case rp.Skipped != "":
			// The scan does not open it; what it holds is counted here.
			if n := markdownFiles(root.Dir); n > 0 {
				h.Files, h.Status = n, StatusUnresolved
			}
		case last.Failed && last.mentions(root.Dir):
			h.Status, h.Detail = StatusFailed, fmt.Sprintf("the last background memory scan (%s) failed: %s", last.At, firstLineOf(last, root.Dir))
		case rp.Gone:
			h.Detail = "the directory is gone"
		}
		if h.Deferred > 0 && h.Detail == "" {
			h.Detail = fmt.Sprintf("%d deletion(s) not checked: the directory was not read completely", h.Deferred)
		}
		out = append(out, h)
	}
	return out, elsewhere
}

// planned counts one decision of a scan plan.
func (h *SourceHealth) planned(f FilePlan) {
	switch f.Decision {
	case PlanSkip:
	case PlanUnchanged:
		h.Files++
		h.Imported++
		if f.Renamed {
			h.Changed++ // the entry still names the old file until a scan follows the rename
		}
	case PlanImport:
		h.Files++
		h.NeverImported++
		h.example(f.Path)
	case PlanUpdate, PlanRename:
		h.Files++
		h.Imported++
		h.Changed++
	case PlanConflict:
		h.Files++
		h.Imported++
		h.Conflicts++
		h.conflictEntries = appendOnce(h.conflictEntries, f.Entry)
	case PlanFallback:
		h.Files++
		switch f.Fallback {
		case FileUnchanged:
			h.Imported++
		case FileChanged:
			h.Imported++
			h.Changed++
		case FileTooLarge:
			h.TooLarge++
		default:
			h.NeverImported++
			h.example(f.Path)
		}
	case PlanAmbiguous:
		h.Ambiguous++
	case PlanError:
		h.unreadable(f.Path, errors.New("could not be read"))
	case PlanDeleted, PlanDeletedFlagged:
		h.Deleted++
		h.deletedEntries = append(h.deletedEntries, f.Entry)
		if f.Decision == PlanDeleted {
			h.deletedUnflagged++
		}
	case PlanDeferred:
		h.Deferred++
	}
}

// markdownFiles counts the notes a directory holds.
func markdownFiles(dir string) int {
	files, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	return len(files)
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

// --- memory read through the model (Hermes, Antigravity, older Codex) ---

// modelMemorySource reports the memory files of an agent without a typed
// format, read whole through the model, and any other Markdown under the
// same roots that no adapter reads.
func modelMemorySource(s *kb.Store, agent string, roots []string, by string, srcs []FileSource) SourceHealth {
	h := SourceHealth{Agent: agent, Kind: "memory", Adapter: "model-import", DiscoveredBy: by, Capture: CaptureScheduled, Project: globalOrCurrent(s)}
	h.locate(roots)
	if !anyDir(roots) {
		h.Status = StatusAbsent
		return h
	}
	read := map[string]bool{}
	for _, src := range srcs {
		read[kb.RealPath(src.Path)] = true
		info, err := os.Stat(src.Path)
		if err != nil {
			h.unreadable(src.Path, err)
			continue
		}
		// What an import reads and the hash it records: the whole
		// content. One too large to send is not imported at all and stays
		// pending.
		content, hash, err := sourceContent(src)
		if err != nil {
			h.unreadable(src.Path, err)
			continue
		}
		h.Files++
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
			if st.Hash != hash {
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
	h := SourceHealth{Agent: "codex", Kind: "memory", Adapter: "codex-session-summary", DiscoveredBy: by, Capture: CaptureScheduled}
	h.locate(roots)
	read := map[string]bool{}
	bySession := map[string][]codexSummary{}
	for _, sum := range sums {
		read[kb.RealPath(sum.Path)] = true // a copy in the other store is read once, with its session
		bySession[sum.Thread] = append(bySession[sum.Thread], sum)
	}
	inScope := scopeOf(s).of
	for _, thread := range sortedStrings(bySession) {
		st := loadState(s, codexSessionKey(thread))
		pick := pickCopy(bySession[thread], st.Hash)
		if !inScope(pick.CWD).in {
			h.OutOfScope++ // ran outside any project here: never taken as global
			continue
		}
		info, err := os.Stat(pick.Path)
		if err != nil {
			h.unreadable(pick.Path, err)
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

// locate sets where a source was found: the first of its roots that
// exists (the first root when none does), and all of them when several do.
func (h *SourceHealth) locate(roots []string) {
	h.Location = roots[0]
	var there []string
	for _, r := range roots {
		if isDir(r) {
			there = append(there, r)
		}
	}
	if len(there) > 0 {
		h.Location = there[0]
	}
	if len(there) > 1 {
		h.Locations = there
	}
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
	off := h.disabledUnread // unread files no hook will read
	if off == 0 && h.Capture == CaptureDisabled {
		off = unread
	}
	hooked := h.Capture == CaptureHook || h.Capture == CaptureMixed
	switch {
	case h.Status != "": // failed, unresolved, blocked or absent: settled while reading
	case h.Unreadable > 0:
		// What cannot be read is not known to be empty or read.
		h.Status, h.Detail = StatusFailed, fmt.Sprintf("%d path(s) here cannot be read (%s)", h.Unreadable, strings.Join(h.UnreadableExamples, "; "))
	case h.Files == 0 && h.Unsupported == 0 && h.Deleted == 0:
		h.Status = StatusEmpty
	case h.Conflicts > 0:
		h.Status = StatusConflict // not up to date until someone merges them
	case off > 0:
		h.Status = StatusDisabled
	case h.Unsupported > 0 || h.TooLarge > 0:
		h.Status = StatusUnsupported
	case h.Imported == 0 && h.Files > 0:
		h.Status = StatusNeverScanned
	case unread+h.Deleted > 0:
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
		if h.Unreadable > 0 {
			add(h.Detail, "make them readable (chmod u+r for a file, u+rx for a directory), then "+scan)
		} else {
			add(h.Detail, "run '"+scan+"' to see the error")
		}
	case StatusUnresolved:
		why := h.Ownership
		// The reason often ends with the remedy the fix line gives.
		for _, cut := range []string{": map it by hand", ", or map it by hand"} {
			if i := strings.Index(why, cut); i >= 0 {
				why = why[:i]
			}
		}
		add(fmt.Sprintf("%d file(s) not imported: %s", h.Files, why), "kb extract --map-root "+kb.ShellPath(h.Location)+"=<project>")
	case StatusDisabled:
		if h.Kind == "transcripts" { // memory directories: one problem for all, see DiagnoseSources
			where := "here"
			if names := h.disabledWhere; len(names) > 5 {
				where = fmt.Sprintf("in %s and %d other project(s)", strings.Join(names[:5], ", "), len(names)-5)
			} else if len(names) > 0 {
				where = "in " + strings.Join(names, ", ")
			}
			add(fmt.Sprintf("Claude Code sessions %s are not captured (they get no PreCompact or SessionEnd hook): %d of their transcript(s) not read", where, off), "kb install claude --capture full (or once: "+scan+")")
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
		case hooked && h.Kind == "transcripts" && h.idle == 0:
			// Hooks are installed and every session is still recent: the
			// first one to end or compact will be read.
		case hooked && h.noRuns:
			add(fmt.Sprintf("kb's hooks are installed, but %s and no background extraction was ever recorded: check that 'kb' is on the PATH Claude Code runs hooks with", unreadText(h)), scan)
		case hooked:
			add(fmt.Sprintf("kb's hooks are installed, but %s", unreadText(h)), scan)
		case h.Adapter == "claude-transcript": // what no hook reads is reported below
		default:
			add(fmt.Sprintf("never scanned: %s", unreadText(h)), scan+" (schedule it: no hook reads this source)")
		}
	case StatusPending:
		switch {
		case h.Capture == CaptureScheduled && h.Adapter != "claude-transcript":
			add(unreadText(h), scan+" (schedule it: no hook reads this source)")
		case h.Kind == "transcripts" && h.idle > 0:
			add(fmt.Sprintf("%d ended session(s) were never read (older than the hooks, or their extraction failed)", h.idle), scan)
		}
	}
	if n := h.subagentUnread + h.otherStoreUnread; n > 0 {
		var why []string
		if h.subagentUnread > 0 {
			why = append(why, fmt.Sprintf("%d are subagents' own transcripts, which a session's hooks do not read", h.subagentUnread))
		}
		if h.otherStoreUnread > 0 {
			why = append(why, fmt.Sprintf("%d are from sessions in %s, whose hooks feed another knowledge base (the repository's own bundle)", h.otherStoreUnread, strings.Join(h.otherStoreWhere, ", ")))
		}
		add(fmt.Sprintf("%d transcript(s) not read that only a scan reads: %s", n, strings.Join(why, "; ")), scan+" (schedule it)")
	}
	if h.Deleted > 0 {
		id := h.deletedEntries[0]
		fix := fmt.Sprintf("for each: if it still holds, kb verify %s --confirm -e \"...\"; if not, kb deprecate %s -m \"...\"", id, id)
		if h.deletedUnflagged > 0 {
			// A check made before the scan records the deletion does not
			// count as one made after it: the scan would ask again.
			fix = "kb extract --scan claude-memory first (it records the deletion), then " + fix
		}
		add(fmt.Sprintf("%d imported note(s) were deleted, but their entries still stand: %s", h.Deleted, strings.Join(h.deletedEntries, ", ")), fix)
	}
	if h.Ambiguous > 0 {
		add(fmt.Sprintf("%d note(s) may be renamed copies of one another, so the scan imports and flags none of them", h.Ambiguous),
			"kb extract --scan claude-memory (lists them); keep one file per note, or deprecate the entry")
	}
	if h.Conflicts > 0 {
		// Name what to settle: acceptance covers what is named only, since
		// one scan reads every project's memory.
		var accept []string
		for _, id := range h.conflictEntries {
			if id != "" {
				accept = append(accept, "--accept-conflicts "+id)
			}
		}
		fix := "kb extract --scan claude-memory (lists them); merge each by hand, then kb extract --scan claude-memory " + strings.Join(accept, " ")
		add(fmt.Sprintf("%d source(s) in conflict: they changed in a way kb would not apply over their entry (the entry was edited, or the source is no longer one note), so the entry was left as it is: %s", h.Conflicts, strings.Join(h.conflictEntries, ", ")), fix)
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
	// Path: the transcript the job read, as it named it. Upto: for a
	// compaction summary, how far into it the summary stood for.
	Path string `json:"path,omitempty"`
	Upto int64  `json:"upto,omitempty"`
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
