package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// Codex keeps its memory under CODEX_HOME (default ~/.codex). What kb
// imports from it is one session at a time, from Codex's summary of it:
//
//	memories/rollout_summaries/*.md     (store v1)
//	memories_v2/rollout_summaries/*.md  (store v2)
//
// While Codex writes both stores, a session can have a summary in each,
// under another file name and with other text. A summary opens with plain
// "key: value" lines, not YAML frontmatter: thread_id, updated_at,
// rollout_path and cwd, then git_branch when the session had one. The
// layout is Codex's undocumented generated state (seen with Codex CLI
// 0.169.0), so a file without thread_id and cwd is reported, not guessed at.
//
//   - A session is one unit, recorded under its thread_id. Of its copies,
//     the one with the latest updated_at is read; among those, the copy
//     whose content was imported already, then v2, then the first path. A
//     session whose chosen copy was imported already is not read again.
//   - A unit belongs to the project of the directory it ran in (its cwd),
//     found the way session scans find it, and everything it gives goes
//     there. A unit whose cwd belongs to no project is reported and not
//     imported: it is never taken as global.
//   - The top-level files of v1 (MEMORY.md, raw_memories.md,
//     memory_summary.md) are aggregates Codex derives from the same
//     sessions. While there are per-session summaries they are not read,
//     so the sessions are not imported again as independent evidence; what
//     they gave earlier stays. Without any summaries they are read as before.
//   - Only the published summaries are read. Codex writes one only for a
//     chat it allowed into memory, so its own state (state_5.sqlite) is
//     not consulted.

const (
	codexStoreV1 = "memories"
	codexStoreV2 = "memories_v2"
	// codexFailLimit: failed units in a row after which a scan stops; the
	// rest is read on the next scan instead of failing one by one.
	codexFailLimit = 3
)

var codexAgent = kb.Actor{Producer: "codex"}

// codexSummary is one session summary file.
type codexSummary struct {
	Path, Store string
	Thread, CWD string // git_branch, when there is one, is not needed
	Updated     time.Time
	Hash        string // what an import of it would record
}

// A header line: a lower-case key, a colon, then a space and the value (or
// nothing). A line like "https://..." is not one.
var codexHeaderRe = regexp.MustCompile(`^([a-z][a-z0-9_]*):(?: (.*))?$`)

// parseCodexHeader reads the leading "key: value" lines of a summary, up to
// the first line that is not one. The first value of a key counts.
func parseCodexHeader(data []byte) map[string]string {
	h := map[string]string{}
	for _, line := range strings.Split(strings.TrimPrefix(string(data), "\xef\xbb\xbf"), "\n") {
		m := codexHeaderRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			break
		}
		if _, seen := h[m[1]]; !seen {
			h[m[1]] = strings.TrimSpace(m[2])
		}
	}
	return h
}

// codexSummaries reads every summary in both stores. Files that cannot be
// used are returned as report lines.
func codexSummaries(home string) (sums []codexSummary, bad []string, files int) {
	for _, store := range []string{codexStoreV1, codexStoreV2} {
		paths, _ := filepath.Glob(filepath.Join(home, store, "rollout_summaries", "*.md"))
		sort.Strings(paths)
		for _, p := range paths {
			st, err := os.Stat(p)
			if err != nil || st.IsDir() {
				continue
			}
			files++
			data, err := os.ReadFile(p)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: not read: %v", displayPath(p), err))
				continue
			}
			h := parseCodexHeader(data)
			if h["thread_id"] == "" || h["cwd"] == "" {
				bad = append(bad, fmt.Sprintf("%s: not read: its header names no thread_id and cwd, so neither its session nor its project is known", displayPath(p)))
				continue
			}
			sum := codexSummary{Path: p, Store: store, Thread: h["thread_id"], CWD: h["cwd"], Hash: importHash(importContent(data), nil)}
			sum.Updated, _ = parseSourceTime(h["updated_at"])
			sums = append(sums, sum)
		}
	}
	return sums, bad, files
}

// pickCopy chooses which of a session's summaries is read: the latest, then
// the one imported already (imported is the content hash recorded for the
// session), then v2, the store Codex is moving to, then the first path.
func pickCopy(copies []codexSummary, imported string) codexSummary {
	best := copies[0]
	for _, c := range copies[1:] {
		if codexBefore(c, best, imported) {
			best = c
		}
	}
	return best
}

func codexBefore(a, b codexSummary, imported string) bool {
	if !a.Updated.Equal(b.Updated) {
		return a.Updated.After(b.Updated)
	}
	if ai, bi := a.Hash == imported, b.Hash == imported; ai != bi {
		return ai
	}
	if a.Store != b.Store {
		return a.Store == codexStoreV2
	}
	return a.Path < b.Path
}

// codexSessionKey is where a session's import is recorded, whichever file
// it was read from.
func codexSessionKey(thread string) string { return "codex-session:" + thread }

// codexReport counts what a scan of Codex's memory did.
type codexReport struct {
	files, sessions, copies                int
	imported, unchanged, tooLarge, skipped int
	outside, unselected, bad, failed, left int
	unowned                                map[string]int // cwd -> sessions
	details                                []string
}

func (r *codexReport) lines(s *kb.Store, home string, dry bool) []string {
	verb := "imported"
	if dry {
		verb = "would be imported"
	}
	parts := []string{fmt.Sprintf("%d %s", r.imported, verb), fmt.Sprintf("%d unchanged", r.unchanged)}
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	add(r.copies, "also summarised in the other store (read once)")
	add(r.tooLarge, "too large (pending)")
	add(r.skipped, "skipped")
	n := 0
	for _, c := range r.unowned {
		n += c
	}
	add(n, "without a project (not imported)")
	add(r.outside, "ran outside this repository")
	add(r.unselected, "not in the selected projects")
	add(r.bad, "unreadable")
	add(r.failed, "failed")
	add(r.left, "left for the next scan")
	out := []string{fmt.Sprintf("%s [codex session summaries]: %d session(s) in %d file(s): %s", displayPath(home), r.sessions, r.files, strings.Join(parts, ", "))}
	for _, d := range r.details {
		out = append(out, "  "+d)
	}
	if len(r.unowned) > 0 {
		var gone, loose []string
		for _, dir := range sortedStrings(r.unowned) {
			d := fmt.Sprintf("%s (%d)", displayPath(dir), r.unowned[dir])
			if _, err := os.Stat(dir); err != nil {
				gone = append(gone, d)
			} else {
				loose = append(loose, d)
			}
		}
		out = append(out, "  not imported: no project is known for the directory these sessions ran in, and they are never taken as global knowledge (kb ties a directory to a project through its git repository)")
		if len(gone) > 0 {
			out = append(out, "    no longer there: "+strings.Join(gone, ", "))
		}
		if len(loose) > 0 {
			out = append(out, "    not in a repository kb ties to a project: "+strings.Join(loose, ", "))
		}
	}
	return out
}

// ImportCodexMemory imports Codex's memory: one unit per session summary,
// routed to the project the session ran in.
func ImportCodexMemory(s *kb.Store, o ImportOptions) []string {
	home := codexDir()
	sums, bad, files := codexSummaries(home)
	aggregates := globFiles(filepath.Join(home, codexStoreV1, "*.md"), codexAgent, globalOrCurrent(s))
	if files == 0 {
		// An older Codex, or one that has not summarised a session yet:
		// its aggregates are all there is.
		if len(aggregates) == 0 {
			return nil
		}
		return ImportAll(s, aggregates, o)
	}
	// One import of Codex's memory at a time: a session is read once, and
	// its record is not written by two scans at once.
	unlock, err := s.LockLocal("import-codex-memory.lock")
	if err != nil {
		return []string{displayPath(home) + ": error: " + err.Error()}
	}
	defer unlock()

	r := &codexReport{files: files, bad: len(bad), unowned: map[string]int{}}
	r.details = append(r.details, bad...)
	bySession := map[string][]codexSummary{}
	for _, sum := range sums {
		bySession[sum.Thread] = append(bySession[sum.Thread], sum)
	}
	r.sessions = len(bySession)
	type unit struct {
		codexSummary
		store *kb.Store // the store routed to the session's repository
	}
	var units []unit
	repo := s.GitTop()
	if repo == "" {
		repo = s.CodeRoot
	}
	// A session is imported through a store attached to the repository it
	// ran in, as a session scan does: a project created by the import then
	// records that repository.
	routes := map[string]*kb.Store{} // cwd -> its store, nil when it has no project
	for _, thread := range sortedStrings(bySession) {
		copies := bySession[thread]
		r.copies += len(copies) - 1
		pick := pickCopy(copies, loadState(s, codexSessionKey(thread)).Hash)
		route, seen := routes[pick.CWD]
		if !seen {
			switch {
			case s.Hub:
				if t := s.ForDir(pick.CWD); t.Project != "" {
					route = t
				}
			case repo != "" && within(repo, pick.CWD):
				route = s
			}
			routes[pick.CWD] = route
		}
		switch {
		case route == nil && s.Hub:
			r.unowned[pick.CWD]++
		case route == nil:
			r.outside++
		case len(o.Projects) > 0 && !o.wants(projectOr(s, route.Project)):
			r.unselected++
		default:
			units = append(units, unit{pick, route})
		}
	}
	// In file-name order, which is Codex's start-time order.
	sort.Slice(units, func(i, j int) bool {
		a, b := filepath.Base(units[i].Path), filepath.Base(units[j].Path)
		if a != b {
			return a < b
		}
		return units[i].Thread < units[j].Thread
	})
	// The unit is wholly in a selected project: it is imported as a whole
	// and recorded, like in a full scan.
	whole := o
	whole.Projects = nil
	fails := 0
	for i, u := range units {
		if fails >= codexFailLimit {
			r.left = len(units) - i
			r.details = append(r.details, fmt.Sprintf("stopped after %d failures in a row; %d session(s) are read on the next scan", codexFailLimit, r.left))
			break
		}
		label := displayPath(u.Path)
		project := ""
		if s.Hub {
			project = u.store.Project
			label = project + " " + label
			// Several stores write to the hub in one run: the prompt's
			// list of existing entries includes what the others added.
			u.store.Refresh()
		}
		// Every entry from a session goes to the project it ran in.
		res, err := ImportFile(u.store, FileSource{Path: u.Path, Kind: KindMemory, Agent: codexAgent, Project: project, Owned: true,
			StateKey: codexSessionKey(u.Thread), Date: u.Updated, Session: u.Thread}, whole)
		if err != nil {
			fails++
			r.failed++
			r.details = append(r.details, fmt.Sprintf("%s: error: %v", label, err))
			continue
		}
		fails = 0
		switch {
		case res.TooLarge:
			r.tooLarge++
			r.details = append(r.details, fmt.Sprintf("%s: %s", label, res.Skipped))
		case res.Skipped == skipUnchanged:
			r.unchanged++
		case res.Skipped != "":
			r.skipped++
			r.details = append(r.details, fmt.Sprintf("%s: skipped (%s)", label, res.Skipped))
		case o.DryRun:
			r.imported++
			r.details = append(r.details, fmt.Sprintf("%s: would import (%d-char prompt)", label, len(res.Prompt)))
		default:
			r.imported++
			r.details = append(r.details, fmt.Sprintf("%s: added %d, duplicates %d, already documented %d %v", label, len(res.Added), res.Dupes, res.Documented, res.Added))
		}
	}
	out := r.lines(s, home, o.DryRun)
	if len(aggregates) > 0 {
		var names []string
		for _, a := range aggregates {
			names = append(names, filepath.Base(a.Path))
		}
		out = append(out, fmt.Sprintf("  %s: not imported: Codex derives them from the session summaries above, which are imported instead; what they gave earlier stays", displayPath(filepath.Join(home, codexStoreV1))+"/{"+strings.Join(names, ", ")+"}"))
	}
	return out
}
