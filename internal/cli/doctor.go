package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/extract"
	"github.com/xuehaipeng/agent-kb/internal/install"
	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// doctorVersion versions 'kb doctor --json'. Fields may be added within a
// version; removing or redefining one bumps it.
const doctorVersion = 1

// doctorReport is everything 'kb doctor' found, computed from local state.
type doctorReport struct {
	Version int                    `json:"version"`
	Store   kb.StoreInfo           `json:"store"`
	Sync    syncReport             `json:"sync"`
	Agents  []install.AgentHealth  `json:"agents"`
	Sources []extract.SourceHealth `json:"sources"`
	// SourcesElsewhere: Claude Code memory directories of other
	// repositories, left out of a repo bundle's report.
	SourcesElsewhere int          `json:"sources_elsewhere,omitempty"`
	Problems         []kb.Problem `json:"problems"`
}

type syncReport struct {
	kb.SyncHealth
	// The last 'kb sync' a hook started in the background, when the log
	// still has it.
	LastBackgroundSync *extract.BackgroundRun `json:"last_background_sync,omitempty"`
}

// cmdDoctor reports whether capture and sharing work on this machine. It
// changes nothing: the store is opened read-only, the remote is not
// fetched, no model runs and no lock is taken.
func (a *App) cmdDoctor(args []string) error {
	f := newFlags("doctor")
	a.globals(f)
	var asJSON bool
	f.boolean(&asJSON, "versioned JSON output", "json")
	if _, err := f.parse(args); err != nil {
		return err
	}
	s, err := kb.DiscoverReadOnly(a.root)
	if err != nil {
		return err
	}
	r := diagnose(s)
	if asJSON {
		return a.json(r)
	}
	a.out("%s", renderDoctor(r))
	return nil
}

func diagnose(s *kb.Store) *doctorReport {
	r := &doctorReport{Version: doctorVersion, Store: s.Info(), Sync: syncReport{SyncHealth: s.Sync()}}
	r.Agents = install.Diagnose(s)
	runs := extract.BackgroundRuns(s)
	if run, ok := runs["sync"]; ok {
		r.Sync.LastBackgroundSync = &run
	}
	// A session is captured by the hooks of the directory it started in,
	// when they feed this store: a kb hook run there uses the store that
	// discovery selects there.
	sr := extract.DiagnoseSources(s, extract.SourceCheck{
		HooksAt: func(dir string) map[string]bool { return install.EffectiveClaudeHooks(dir).Hooks },
		Feeds: func(dir string) bool {
			t, err := kb.DiscoverReadOnlyAt("", dir)
			return err == nil && kb.RealPath(t.Dir) == kb.RealPath(s.Dir)
		},
	})
	r.Sources, r.SourcesElsewhere = sr.Sources, sr.Elsewhere

	r.Problems = append(r.Problems, storeProblems(r)...)
	r.Problems = append(r.Problems, syncProblems(s, r.Sync)...)
	seen := map[string]bool{} // a file shared by agents (a repository's AGENTS.md) is reported once
	for _, ag := range r.Agents {
		for _, p := range ag.Problems {
			if !seen[p.Message] {
				seen[p.Message] = true
				r.Problems = append(r.Problems, p)
			}
		}
	}
	for _, src := range r.Sources {
		r.Problems = append(r.Problems, src.Problems...)
	}
	r.Problems = append(r.Problems, sr.Problems...)
	if r.Problems == nil {
		r.Problems = []kb.Problem{}
	}
	return r
}

func storeProblems(r *doctorReport) []kb.Problem {
	if r.Store.Executable != "" {
		return nil
	}
	for _, ag := range r.Agents {
		if len(ag.Hooks) > 0 {
			return []kb.Problem{{Area: "store", Subject: "kb", Message: "'kb' is not on this PATH, and Claude Code's hooks run 'kb hook claude': without it they do nothing",
				Fix: "put kb on the PATH Claude Code runs with (e.g. 'make install' in the kb source tree)"}}
		}
	}
	return nil
}

func syncProblems(s *kb.Store, h syncReport) []kb.Problem {
	var out []kb.Problem
	add := func(msg, fix string) {
		out = append(out, kb.Problem{Area: "sync", Subject: displayDir(s.Dir), Message: msg, Fix: fix})
	}
	top := h.GitTop
	switch h.Mode {
	case kb.SyncSnapshot:
		add("not in a git repository: nothing here is versioned or shared, and changes made where it was copied from never arrive",
			"git -C "+kb.ShellPath(s.Dir)+" init && git -C "+kb.ShellPath(s.Dir)+" remote add origin <url> && kb sync")
	case kb.SyncLocalOnly:
		fix := "git -C " + kb.ShellPath(top) + " remote add origin <url> && kb sync"
		if h.LocalUpstream != "" {
			// kb sync follows the branch's upstream, here a local branch:
			// it would push nothing to the new remote.
			fix = fmt.Sprintf("git -C %s remote add origin <url> && git -C %s push -u origin %s", kb.ShellPath(top), kb.ShellPath(top), kb.ShellWord(branchOr(h.Branch)))
		}
		add("no git remote: the knowledge stays on this machine (it is not synchronized anywhere)", fix)
	case kb.SyncNoUpstream:
		branch := h.Branch
		if branch == "" {
			branch = "HEAD"
		}
		// kb sync sets the upstream only on a remote named origin, and only
		// when the branch tracks nothing (a local branch counts).
		fix := "kb sync (pushes and sets the upstream)"
		if h.Remote != "origin" || h.LocalUpstream != "" {
			fix = fmt.Sprintf("git -C %s push -u %s %s (kb sync then keeps it in step)", kb.ShellPath(top), kb.ShellWord(h.Remote), kb.ShellWord(branch))
		}
		add(fmt.Sprintf("remote '%s' is set, but %s tracks no remote branch: nothing has been pushed or pulled", h.Remote, branch), fix)
	case kb.SyncGit:
		asOf := "never fetched"
		if h.LastFetch != "" {
			asOf = "as of the last fetch, " + h.LastFetch
		}
		if h.UntrackedFetch != "" {
			add(fmt.Sprintf("a fetch by URL brought commit %s of %s, which %s does not have: ahead and behind are counted without it", h.UntrackedFetch, h.Upstream, h.Upstream),
				fmt.Sprintf("git -C %s fetch %s (updates %s), or kb sync", kb.ShellPath(top), kb.ShellWord(h.Remote), h.Upstream))
		}
		if h.RewoundFetch != "" {
			add(fmt.Sprintf("a fetch saw the remote's branch at commit %s, older than %s: it may have been rewound, so commits counted as shared may be gone from it", h.RewoundFetch, h.Upstream),
				fmt.Sprintf("git -C %s fetch %s, then git -C %s log %s..HEAD (what the remote no longer has)", kb.ShellPath(top), kb.ShellWord(h.Remote), kb.ShellPath(top), h.Upstream))
		}
		if h.Behind > 0 {
			add(fmt.Sprintf("%d commit(s) in %s are not merged here (%s)", h.Behind, h.Upstream, asOf), "kb sync")
		}
		if h.Ahead > 0 {
			add(fmt.Sprintf("%d local commit(s) are not pushed to %s", h.Ahead, h.Upstream), "kb sync")
		}
		if t, err := time.Parse(time.RFC3339, h.LastFetch); err == nil && time.Since(t) > 7*24*time.Hour {
			add(fmt.Sprintf("%s was last fetched %d day(s) ago, so what the remote holds is not known here (kb doctor does not fetch)", h.Upstream, int(time.Since(t).Hours()/24)), "kb sync")
		} else if h.LastFetch == "" {
			// FETCH_HEAD is from another remote and the ref's history is
			// gone: say so rather than take the other fetch for this one.
			add(fmt.Sprintf("when %s was last fetched is not known, so what the remote holds is not known here (kb doctor does not fetch)", h.Upstream), "kb sync")
		}
	}
	if h.Uncommitted > 0 && h.Mode != kb.SyncSnapshot {
		add(fmt.Sprintf("%d knowledge file(s) are not committed", h.Uncommitted), "kb sync (commits them)")
	}
	if run := h.LastBackgroundSync; run != nil && run.Failed {
		add("the last background sync failed: "+run.Error, "kb sync")
	}
	return out
}

// --- text ---

func renderDoctor(r *doctorReport) string {
	var b strings.Builder
	b.WriteString("kb doctor (read-only: nothing fetched, written or sent to a model)\n")
	st := r.Store
	switch {
	case st.Mode == "repo":
		fmt.Fprintf(&b, "store: repo bundle %s (scope: this repository)\n", displayDir(st.Dir))
	case st.ProjectState == "none":
		fmt.Fprintf(&b, "store: hub %s; no project (not in a repository: only the global scope applies)\n", displayDir(st.Dir))
	case st.ProjectState == "new":
		fmt.Fprintf(&b, "store: hub %s; project %s (%s), new: the first write creates it\n", displayDir(st.Dir), st.Project, displayDir(st.CodeRoot))
	default:
		fmt.Fprintf(&b, "store: hub %s; project %s (%s)\n", displayDir(st.Dir), st.Project, displayDir(st.CodeRoot))
	}
	b.WriteString("sync: " + syncLine(r.Sync) + "\n")

	b.WriteString("agents:\n")
	var absent []string
	for _, ag := range r.Agents {
		if !ag.Installed {
			absent = append(absent, ag.Agent)
			continue
		}
		b.WriteString("  " + agentLine(ag) + "\n")
	}
	if len(absent) > 0 {
		b.WriteString("  not installed: " + strings.Join(absent, ", ") + "\n")
	}

	b.WriteString("sources:\n")
	var gone, empty []string
	emptyN := map[string]int{}
	for _, src := range r.Sources {
		name := src.Agent + " " + src.Kind
		switch src.Status {
		case extract.StatusAbsent:
			gone = append(gone, name)
		case extract.StatusEmpty:
			if emptyN[name] == 0 {
				empty = append(empty, name)
			}
			emptyN[name]++
		default:
			b.WriteString("  " + sourceLine(src) + "\n")
		}
	}
	if len(empty) > 0 {
		for i, name := range empty {
			if emptyN[name] > 1 {
				empty[i] = fmt.Sprintf("%s (%d places)", name, emptyN[name])
			}
		}
		b.WriteString("  empty: " + strings.Join(empty, ", ") + "\n")
	}
	if len(gone) > 0 {
		b.WriteString("  not on this machine: " + strings.Join(gone, ", ") + "\n")
	}
	if r.SourcesElsewhere > 0 {
		fmt.Fprintf(&b, "  not shown: %d Claude Code memory director(ies) of other repositories\n", r.SourcesElsewhere)
	}

	if len(r.Problems) == 0 {
		b.WriteString("no problems found\n")
		return b.String()
	}
	fmt.Fprintf(&b, "problems (%d):\n", len(r.Problems))
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "  - %s: %s\n    fix: %s\n", p.Subject, p.Message, p.Fix)
	}
	return b.String()
}

func syncLine(h syncReport) string {
	var s string
	switch h.Mode {
	case kb.SyncSnapshot:
		s = "snapshot: not in a git repository, so nothing syncs"
	case kb.SyncLocalOnly:
		s = "local only: no git remote, so nothing leaves this machine"
	case kb.SyncNoUpstream:
		s = fmt.Sprintf("not synced yet: remote '%s' is set, but no branch tracks it", h.Remote)
	default:
		asOf := "never fetched"
		if h.LastFetch != "" {
			asOf = "last fetch " + h.LastFetch
		}
		s = fmt.Sprintf("git, tracking %s: %d ahead, %d behind (%s; not fetched now)", h.Upstream, h.Ahead, h.Behind, asOf)
		if h.UntrackedFetch != "" {
			s += fmt.Sprintf("; a later fetch by URL brought %s, which %s does not have", h.UntrackedFetch, h.Upstream)
		}
		if h.RewoundFetch != "" {
			s += fmt.Sprintf("; a later fetch saw the remote's branch at an older commit (%s)", h.RewoundFetch)
		}
	}
	if h.Uncommitted > 0 {
		s += fmt.Sprintf("; %d uncommitted", h.Uncommitted)
	}
	return s
}

func agentLine(ag install.AgentHealth) string {
	var line string
	if ag.Agent == "claude-code" {
		hooks := "no kb hooks"
		if len(ag.Hooks) > 0 {
			hooks = "hooks " + strings.Join(ag.Hooks, " ")
		}
		line = fmt.Sprintf("claude-code: capture %s here (%s)", ag.Capture, hooks)
	} else {
		line = ag.Agent + ": capture manual (kb installs no hooks for it)"
	}
	for _, in := range ag.Installations {
		where := "user-wide"
		if in.Scope != "user" {
			where = displayDir(in.Scope)
		}
		if !in.ForThisStore {
			line += "; " + where + ": written for another knowledge base (not checked)"
			continue
		}
		var notes []string
		if ag.Agent == "claude-code" {
			if in.Recorded {
				notes = append(notes, "recorded capture "+in.RecordedCapture)
			} else {
				notes = append(notes, "not recorded")
			}
			if len(in.MissingHooks) > 0 {
				notes = append(notes, "missing "+strings.Join(in.MissingHooks, " "))
			}
		}
		drift := 0
		for _, t := range in.Templates {
			if t.State != install.TemplateCurrent {
				notes = append(notes, t.Kind+" "+t.State)
				drift++
			}
		}
		if drift == 0 {
			notes = append(notes, "files current")
		}
		line += "; " + where + ": " + strings.Join(notes, ", ")
	}
	return line
}

func sourceLine(src extract.SourceHealth) string {
	line := src.Agent + " " + src.Kind + " " + displayDir(src.Location)
	if src.Project != "" {
		line += " -> " + src.Project
	}
	line += " [" + src.Adapter + "]: " + strings.ReplaceAll(src.Status, "_", " ")
	var counts []string
	if src.Files > 0 {
		unit := "file(s)"
		switch {
		case src.Kind == "transcripts":
			unit = "transcript(s)"
		case src.Adapter == "codex-session-summary":
			unit = "session(s)"
		}
		counts = append(counts, fmt.Sprintf("%d %s, %d read", src.Files, unit, src.Imported))
		if src.Changed > 0 {
			counts = append(counts, fmt.Sprintf("%d changed since", src.Changed))
		}
	}
	if src.Unsupported > 0 {
		counts = append(counts, fmt.Sprintf("%d unsupported", src.Unsupported))
	}
	if src.OutOfScope > 0 {
		counts = append(counts, fmt.Sprintf("%d outside this store", src.OutOfScope))
	}
	if src.LastImport != "" {
		counts = append(counts, "last import "+src.LastImport[:min(10, len(src.LastImport))])
	}
	if len(counts) > 0 {
		line += "; " + strings.Join(counts, ", ")
	}
	return line
}

// displayDir shortens a path under the home directory to ~/...
func displayDir(p string) string {
	if p == "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, h := range []string{home, kb.RealPath(home)} {
			if rel, err := filepath.Rel(h, p); err == nil && !strings.HasPrefix(rel, "..") {
				if rel == "." {
					return "~"
				}
				return "~/" + filepath.ToSlash(rel)
			}
		}
	}
	return p
}

func branchOr(b string) string {
	if b == "" {
		return "HEAD"
	}
	return b
}
