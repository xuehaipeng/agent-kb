// Package cli implements the kb command line.
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xuehaipeng/agent-kb/internal/extract"
	"github.com/xuehaipeng/agent-kb/internal/install"
	"github.com/xuehaipeng/agent-kb/internal/kb"
	"github.com/xuehaipeng/agent-kb/internal/mcp"
	"github.com/xuehaipeng/agent-kb/internal/okf"
)

// Version is set at build time.
var Version = "dev"

// App carries I/O and global options for one invocation.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	root   string
	as     string
	// scanErrors: what a memory scan reported it could not import. It
	// reports them and goes on, so they are not an error of the command.
	scanErrors []string
	// runPath, runUpto: the transcript a background job read, and for a
	// compaction summary how far into it the summary stood for.
	runPath string
	runUpto int64
}

const usage = `kb - shared, cross-checked knowledge for coding agents (agent-kb)

Retrieve (in a hub: current repo's project + global by default):
  kb search [query] [-f path]... [-p project] [--all] [--type t] [--trusted] [--deprecated] [--no-docs] [-n N] [--json]
                 (also lists matching sections of the repo's own docs: they are the source of truth)
  kb show <id>... [--raw]
  kb status [--brief] [-p project] [--all] [--json] [--access]
                 search/show/status compare code with a baseline checkout: [--checkout <work tree>] [--ref <ref>] override it
  Badges: <evidence>[,code-unchanged|code-changed|unknown-freshness|code-not-applicable][,stale]
          unknown-freshness = the code could not be compared on this machine (not a pass, not stale)

Rules (always-on conventions, delivered at session start):
  kb rules [-p project] [--all]      the rules that apply here (outside a project: only global rules that apply
                                     everywhere; --all lists every project's for inspection), plus proposed ones
           [--all-rules]             include rules a delivery cap leaves out (session start and MCP instructions
                                     are fitted to a size budget; kb status shows what was delivered)
  kb add rule "<instruction>" -d <why> -e "user said so" [--global [--core]] [--when <glob>]...
           --when makes it conditional: left out of session start, shown by kb rules -f <path> and kb search -f <path>
  kb rules core [<id>... [--remove] [-m why]]   list the core rules, or mark global rules as core: when a
                                     delivery cannot hold every rule, core rules are left out last (after other
                                     global rules and after project rules)
  kb rules -f <path>...              rules that apply only to these files
  kb rules --delivery                how rules reach Claude Code here: the managed rules file, the hooks, and what
                                     each recent session and subagent last received
  kb rules import [--user|--repo] [files...]   share rules written for one agent (CLAUDE.md, .cursor/rules, ~/.codex/AGENTS.md, ...)

Record and evolve:
  kb add <fact|learning|decision|convention> <title> -d <one line> [-b body|-b -] [-r glob]... [-t tag]...
         [-e evidence] [--global [--for p1,p2]] [-p project [--new-project]] [--supersedes id] [--force]
  kb add --from <file|-> [type] [-p project] [-e evidence]   seed many entries (JSON array or JSON lines)
  kb update <id> -m <why> [-t title] [-d line] [-b body|-b -] [-r glob]... [--tags t,..] [-e evidence]
  kb verify <id> --confirm|--dispute -e <evidence>
  kb deprecate <id> -m <reason>
  kb resolve <id> --keep|--deprecate [-m note] --as human:<name>

Projects (hub mode):
  kb hub init [--remote <git url>]   create the multi-project hub (~/.kb or $KB_HOME)
  kb hub clone <git url>             use an existing hub on this machine (e.g. the Hermes host)
  kb hub import <repo>/knowledge [-p project]   move a repo bundle into the hub
  kb project [list | link <id>]      show/list projects; map this repo to a project
  kb project checkout [list [project] | set [project] [--repo id] [--path dir] | clear [project] [--repo id]]
                                     this machine's checkouts and which one code is compared with

Cross-review:
  kb review submit <title> [-m summary] [--base ref] [--head ref] [-a assumption]...
  kb review list [--for-me|--mine] [--done] [-p project] [--all]
  kb review show <id>
  kb review verdict <id> --approve|--changes [-f finding]... [-m summary]
  kb review revise <id> [--head ref] [-m what changed]
  kb review close <id> [-m note]

Set up and maintain:
  kb init [--dir knowledge] [--install claude,codex,git-hooks]   single-repo bundle (repo mode)
  kb install <claude|codex|cursor|antigravity|hermes|git-hooks|all>... [--global|--repo]
           claude: [--capture full|manual] [--native-rules on|off] [--rule-refresh on|off] [--file-context off|post|pre]
                   [--summary-capture on|off] [--summary-steering on|off]
           (choices are remembered on this machine: a later bare install keeps them)
  kb bench file-context --cases <file.json>   measure what --file-context would inject for judged cases
                              ([{"file":"path","relevant":["id",...]}]): precision, recall, context cost, latency
  kb index [--quiet]          regenerate index.md files (deterministic)
  kb lint [--staged] [--fix]  deterministic checks; exit 1 on errors
  kb maintain                 index + pointer refresh + lint (cron-safe)
  kb sync [--no-push]         git pull --rebase, reindex, commit knowledge, push (hub or repo bundle)
  kb doctor [--json]          does capture and sharing work here? store, sync, each agent's hooks, capture mode
                              and installed files, each memory/transcript source; every problem names its fix.
                              Read-only: no fetch, no write, no model call. --json is versioned
  kb pointer                  print the always-on pointer text

Capture and integration:
  kb extract --transcript <file> [--source claude|codex|text] [--final] [--dry-run]
  kb extract --scan codex|claude [--days N]   (hub: routes each session to its project)
  kb extract --scan memories|claude-memory|codex-memory|hermes-memory|antigravity-memory [-p project]... [--force]
                              import what agents saved in their own memory (only changed files). Claude Code's
                              typed memory files are imported without a model and tracked: an edit updates the
                              same entry, a deleted file is flagged; [--accept-conflicts <memory dir | entry id>]...
                              after merging by hand: settles only the conflicts named
  kb extract --sources        which memory directories a scan sees, whose they are, and how far back transcripts go
  kb extract --map-root <dir>=<project>   say whose a shared memory directory is (local; <dir>= removes it)
  kb hook claude              Claude Code hook entry point (reads hook JSON on stdin)
  kb mcp [--as actor]         stdio MCP server (kb_search, kb_show, kb_add, kb_verify, kb_review)

Global: --root <bundle or hub dir> (or KB_ROOT), --as <actor> (or KB_ACTOR, e.g. codex/gpt-5.2, human:alice)
Hub location: $KB_HOME (default ~/.kb). A repo with knowledge/kb.yaml uses its own bundle instead.
`

// Run executes the command line and returns an exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &App{Stdin: stdin, Stdout: stdout, Stderr: stderr}
	// Global flags may precede the command.
	for len(args) > 0 {
		switch {
		case args[0] == "--root" && len(args) > 1:
			a.root, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--root="):
			a.root, args = strings.TrimPrefix(args[0], "--root="), args[1:]
		case args[0] == "--as" && len(args) > 1:
			a.as, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--as="):
			a.as, args = strings.TrimPrefix(args[0], "--as="), args[1:]
		default:
			goto done
		}
	}
done:
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "version", "--version":
		fmt.Fprintln(stdout, "kb", Version)
		return 0
	case "init":
		err = a.cmdInit(rest)
	case "install":
		err = a.cmdInstall(rest)
	case "search", "s":
		err = a.cmdSearch(rest)
	case "show":
		err = a.cmdShow(rest)
	case "add", "propose":
		err = a.cmdAdd(rest)
	case "verify":
		err = a.cmdVerify(rest)
	case "resolve":
		err = a.cmdResolve(rest)
	case "deprecate":
		err = a.cmdDeprecate(rest)
	case "update", "edit":
		err = a.cmdUpdate(rest)
	case "rules", "rule":
		err = a.cmdRules(rest)
	case "project", "projects":
		err = a.cmdProject(rest)
	case "hub":
		err = a.cmdHub(rest)
	case "review":
		err = a.cmdReview(rest)
	case "status":
		err = a.cmdStatus(rest)
	case "index":
		err = a.cmdIndex(rest)
	case "lint":
		return a.cmdLint(rest)
	case "maintain":
		return a.cmdMaintain(rest)
	case "sync":
		err = a.cmdSync(rest)
	case "doctor":
		err = a.cmdDoctor(rest)
	case "pointer":
		err = a.cmdPointer(rest)
	case "extract":
		err = a.cmdExtract(rest)
	case "hook":
		return a.cmdHook(rest)
	case "mcp":
		err = a.cmdMCP(rest)
	case "bench":
		err = a.cmdBench(rest)
	default:
		err = fmt.Errorf("unknown command %q (see 'kb help')", cmd)
	}
	if cmd == "extract" || cmd == "sync" {
		a.recordRun("", err)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintln(stderr, "kb:", err)
		return 1
	}
	return 0
}

// globals registers --root/--as on a subcommand's flags too.
func (a *App) globals(f *flags) {
	f.str(&a.root, a.root, "bundle directory", "root")
	f.str(&a.as, a.as, "actor", "as")
}

func (a *App) store() (*kb.Store, error) { return kb.Discover(a.root) }

func (a *App) actor() (kb.Actor, error) { return kb.DetectActor(a.as) }

func (a *App) out(format string, args ...any) { fmt.Fprintf(a.Stdout, format, args...) }

func (a *App) json(v any) error {
	enc := json.NewEncoder(a.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (a *App) cmdInit(args []string) error {
	f := newFlags("init")
	a.globals(f)
	dir := kb.DefaultBundleDir
	var targets []string
	f.str(&dir, dir, "bundle directory name", "dir")
	f.list(&targets, true, "install targets", "install")
	if _, err := f.parse(args); err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	root := wd
	if top, err := kb.Git(wd, "rev-parse", "--show-toplevel"); err == nil {
		root = top
	}
	s, res, err := install.Init(root, dir)
	if err != nil {
		return err
	}
	a.printResult(res)
	a.out("knowledge bundle ready at %s\n", s.Dir)
	for _, t := range expandTargets(targets) {
		r, err := install.Run(s, t, map[string]string{"scope": "repo"})
		if err != nil {
			return fmt.Errorf("install %s: %w", t, err)
		}
		a.out("\n[%s]\n", t)
		a.printResult(r)
	}
	if len(targets) == 0 {
		a.out("next: kb install claude codex git-hooks   (then commit %s/ and the pointer files)\n", dir)
		a.out("tip: working across several repos? 'kb hub init' keeps every project's knowledge in one place instead\n")
	}
	return nil
}

func expandTargets(ts []string) []string {
	var out []string
	for _, t := range ts {
		if t == "all" {
			out = append(out, "claude", "codex", "git-hooks")
			continue
		}
		out = append(out, t)
	}
	return out
}

func (a *App) printResult(r *install.Result) {
	for _, c := range r.Changed {
		a.out("wrote %s\n", c)
	}
	for _, n := range r.Notes {
		a.out("note: %s\n", n)
	}
}

func (a *App) cmdInstall(args []string) error {
	f := newFlags("install")
	a.globals(f)
	opts := map[string]string{}
	var skills string
	var global, repo bool
	f.str(&skills, "", "Hermes skills directory", "skills-dir")
	var capture, nativeRules, ruleRefresh string
	f.str(&capture, "", "claude: full (capture hooks) or manual (rule delivery only); remembered on this machine", "capture")
	f.str(&nativeRules, "", "claude: on|off, write global rules to a rules file Claude Code loads itself", "native-rules")
	f.str(&ruleRefresh, "", "claude: on|off, re-deliver rules that changed during a session (runs kb before every tool call)", "rule-refresh")
	var summaryCapture, summarySteering string
	f.str(&summaryCapture, "", "claude: on|off, capture from compaction summaries instead of the transcript range before them (needs Claude Code 2.1.323+)", "summary-capture")
	f.str(&summarySteering, "", "claude: on|off, with summary capture: ask Claude Code to keep durable learnings in its summaries (changes them)", "summary-steering")
	var fileContext string
	f.str(&fileContext, "", "claude: off|post|pre, hand an agent what is recorded about a file it reads or edits (off by default)", "file-context")
	f.boolean(&global, "install user-wide (default with a hub)", "global")
	f.boolean(&repo, "install into the current repository (default with a repo bundle)", "repo")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("install what? one or more of: %s, all", strings.Join(install.Targets, ", "))
	}
	if global && repo {
		return errors.New("--global and --repo are exclusive")
	}
	opts["skills-dir"] = skills
	opts["capture"], opts["native-rules"], opts["rule-refresh"] = capture, nativeRules, ruleRefresh
	opts["file-context"] = fileContext
	opts["summary-capture"], opts["summary-steering"] = summaryCapture, summarySteering
	if global {
		opts["scope"] = "global"
	}
	if repo {
		opts["scope"] = "repo"
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	for _, t := range expandTargets(pos) {
		r, err := install.Run(s, t, opts)
		if err != nil {
			return fmt.Errorf("install %s: %w", t, err)
		}
		a.out("[%s]\n", t)
		a.printResult(r)
		if len(r.Changed) == 0 && len(r.Notes) == 0 {
			a.out("already up to date\n")
		}
	}
	return nil
}

type hitJSON struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // entry | doc
	Project     string `json:"project,omitempty"`
	Path        string `json:"path,omitempty"` // doc hits: repo-relative file
	Line        int    `json:"line,omitempty"` // doc hits: heading line
	Type        string `json:"type,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Trust       string `json:"trust,omitempty"`
	Stale       bool   `json:"stale,omitempty"`
	StaleReason string `json:"stale_reason,omitempty"`
	// Absence of "stale" does not mean the code was checked: read
	// code_freshness (unchanged | changed | unknown | not_applicable).
	CodeFreshness   string       `json:"code_freshness,omitempty"`
	FreshnessCode   string       `json:"code_freshness_code,omitempty"`
	FreshnessReason string       `json:"code_freshness_reason,omitempty"`
	Overdue         bool         `json:"overdue,omitempty"`
	Baseline        *kb.Baseline `json:"baseline,omitempty"`
	Anchored        string       `json:"anchored,omitempty"`
	Resources       []string     `json:"resources,omitempty"`
	Score           float64      `json:"score"`
	// A conditional rule: the files it is limited to, and which of the
	// files asked about (-f) it governs. kind is "rule" when it is listed
	// because it applies to one of those files.
	AppliesTo *okf.Applicability `json:"applies_to,omitempty"`
	RuleFor   []string           `json:"rule_for,omitempty"`
}

func (a *App) cmdSearch(args []string) error {
	f := newFlags("search")
	a.globals(f)
	var q kb.SearchQuery
	var asJSON bool
	f.list(&q.Files, true, "file you will touch", "f", "file")
	f.list(&q.Types, true, "type filter", "type")
	f.list(&q.Projects, true, "project(s) to search (hub)", "p", "project")
	f.boolean(&q.AllProjects, "search every project (hub)", "all")
	f.boolean(&q.TrustedOnly, "only verified/cross-checked/reviewed", "trusted")
	f.boolean(&q.IncludeDeprecated, "include deprecated", "deprecated")
	f.boolean(&q.NoDocs, "skip matching sections of the repo's own docs", "no-docs")
	f.integer(&q.Limit, 0, "max results", "n", "limit")
	f.boolean(&asJSON, "JSON output", "json")
	base := a.baselineFlags(f)
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	q.Text = strings.Join(pos, " ")
	if q.Text == "" && len(q.Files) == 0 {
		return errors.New("usage: kb search <query> [-f path]...")
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	if err := base.apply(s); err != nil {
		return err
	}
	hits, err := s.Search(q)
	if err != nil {
		return err
	}
	s.NoteHits(hits)
	if asJSON {
		// The rules that apply only to the files asked about, as the text
		// output lists them: a conditional rule has no resources, so the
		// search itself does not find it by file.
		var rel []string
		for _, p := range q.Files {
			rel = append(rel, s.RelToCode(p))
		}
		var fileRules []*kb.Node
		if len(rel) > 0 {
			if fileRules, err = s.RulesForFiles(rel, q.Projects, q.AllProjects); err != nil {
				return err
			}
		}
		governs := map[string][]string{}
		for _, n := range fileRules {
			governs[n.ID] = kb.FilesGoverned(n, rel)
		}
		out := []hitJSON{}
		listed := map[string]bool{}
		for _, h := range hits {
			m := h.Node.Meta()
			item := hitJSON{ID: h.Node.ID, Kind: "entry", Project: h.Node.Project, Type: h.Node.TypeKey, Title: m.Title, Description: m.Description, Trust: h.Trust.State, Stale: h.Trust.Stale, StaleReason: h.Trust.StaleReason,
				CodeFreshness: h.Trust.CodeFreshness, FreshnessCode: h.Trust.FreshnessCode, FreshnessReason: h.Trust.FreshnessReason, Overdue: h.Trust.Overdue, Baseline: h.Trust.Baseline,
				Anchored: h.PathMatch, Resources: m.Resources, Score: h.Score}
			if kb.Conditional(m) {
				item.AppliesTo, item.RuleFor = m.AppliesTo, governs[h.Node.ID]
			}
			listed[h.Node.ID] = true
			out = append(out, item)
		}
		for _, n := range fileRules {
			if listed[n.ID] {
				continue
			}
			m, t := n.Meta(), s.Trust(n)
			out = append(out, hitJSON{ID: n.ID, Kind: "rule", Project: n.Project, Type: n.TypeKey, Title: m.Title, Description: m.Description, Trust: t.State, Stale: t.Stale, StaleReason: t.StaleReason,
				CodeFreshness: t.CodeFreshness, FreshnessCode: t.FreshnessCode, FreshnessReason: t.FreshnessReason, Overdue: t.Overdue,
				Resources: m.Resources, AppliesTo: m.AppliesTo, RuleFor: governs[n.ID]})
		}
		if q.Text != "" && !q.NoDocs {
			for _, d := range s.SearchDocs(q.Text, q.Projects, q.AllProjects, q.DocLimit) {
				out = append(out, hitJSON{ID: d.Section.Ref(), Kind: "doc", Project: d.Section.Project, Title: d.Section.Heading, Description: d.Section.Snippet(160), Path: d.Section.Path, Line: d.Section.Line, Score: d.Score})
			}
		}
		return a.json(out)
	}
	a.out("%s", s.RenderHits(hits, q))
	return nil
}

func (a *App) cmdShow(args []string) error {
	f := newFlags("show")
	a.globals(f)
	var raw bool
	f.boolean(&raw, "print the file as stored", "raw")
	base := a.baselineFlags(f)
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: kb show <id>...")
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	if err := base.apply(s); err != nil {
		return err
	}
	for i, id := range pos {
		n, err := s.Get(id)
		if err != nil {
			return err
		}
		if i > 0 {
			a.out("\n---\n\n")
		}
		if raw {
			data, err := os.ReadFile(n.Path)
			if err != nil {
				return err
			}
			a.out("%s", data)
			s.NoteAccess(kb.AccessShown, []string{n.ID})
			continue
		}
		a.out("%s", s.RenderNode(n))
		s.NoteAccess(kb.AccessShown, []string{n.ID})
	}
	return nil
}

// baseline holds the explicit baseline override of a read command.
type baseline struct{ checkout, ref string }

// baselineFlags registers --checkout/--ref: which work tree, and which ref
// in it, entries' code is compared with instead of the selected checkout's
// HEAD. Given explicitly, the result does not depend on the directory kb
// runs in.
func (a *App) baselineFlags(f *flags) *baseline {
	b := &baseline{}
	f.str(&b.checkout, "", "compare code with this work tree (for the repository it belongs to)", "checkout")
	f.str(&b.ref, "", "compare code with this ref instead of HEAD", "ref")
	return b
}

func (b *baseline) apply(s *kb.Store) error {
	if b.checkout == "" && b.ref == "" {
		return nil
	}
	return s.SetBaseline(b.checkout, b.ref)
}

func (a *App) readBody(v string) (string, error) {
	if v == "-" {
		data, err := io.ReadAll(a.Stdin)
		return string(data), err
	}
	return v, nil
}

func (a *App) cmdAdd(args []string) error {
	f := newFlags("add")
	a.globals(f)
	var in kb.AddInput
	var bodyFile string
	f.str(&in.Description, "", "one-line description", "d", "description")
	f.str(&in.Body, "", "body (- for stdin)", "b", "body")
	f.str(&bodyFile, "", "read body from file", "body-file")
	f.list(&in.Resources, true, "code glob", "r", "resource", "resources")
	f.list(&in.Tags, true, "tag", "t", "tag", "tags")
	f.list(&in.Supersedes, true, "id this replaces", "s", "supersedes")
	f.str(&in.Evidence, "", "how you know (makes the entry verified)", "e", "evidence")
	f.str(&in.Project, "", "target project (hub)", "p", "project")
	f.list(&in.Projects, true, "with --global: projects it applies to", "for")
	var when []string
	f.list(&when, false, "rule only: apply it only when working on files matching this glob", "when")
	var global bool
	var from string
	f.boolean(&global, "store in the global scope shared by all projects (hub)", "global")
	f.boolean(&in.Core, "global rule only: a core rule, the last to be left out when a delivery cannot hold every rule", "core")
	f.boolean(&in.Force, "skip duplicate check", "force")
	f.boolean(&in.NewProject, "allow creating the --project if it does not exist yet", "new-project")
	f.str(&from, "", "seed many entries from a JSON array or JSON lines file (- for stdin)", "from")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if global {
		in.Project = kb.GlobalProject
	}
	if len(when) > 0 {
		// Several patterns may share one flag, but a comma inside {a,b}
		// belongs to its pattern.
		var paths []string
		for _, w := range when {
			paths = append(paths, kb.SplitPatterns(w)...)
		}
		in.AppliesTo = &okf.Applicability{Paths: paths}
	}
	if from != "" {
		if in.Core {
			return errors.New("--core marks one rule; after seeding, mark the rules that must reach every session with 'kb rules core <id>...'")
		}
		if len(pos) > 0 {
			in.Type = pos[0] // default type for items that omit it
		}
		if in.Actor, err = a.actor(); err != nil {
			return err
		}
		return a.seed(from, in)
	}
	if len(pos) < 2 {
		return errors.New("usage: kb add <fact|learning|decision|convention> <title> -d <one line> [-b body] [-r glob]... [-e evidence] [--global]")
	}
	in.Type, in.Title = pos[0], strings.Join(pos[1:], " ")
	if bodyFile != "" {
		data, err := os.ReadFile(bodyFile)
		if err != nil {
			return err
		}
		in.Body = string(data)
	} else if in.Body, err = a.readBody(in.Body); err != nil {
		return err
	}
	if in.Actor, err = a.actor(); err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	res, err := s.Add(in)
	if err != nil {
		return err
	}
	a.out("%s", mcp.AddSummary(res))
	return nil
}

func (a *App) cmdVerify(args []string) error {
	f := newFlags("verify")
	a.globals(f)
	var confirm, dispute bool
	var evidence string
	f.boolean(&confirm, "the claim holds", "confirm", "c")
	f.boolean(&dispute, "the claim is wrong", "dispute")
	f.str(&evidence, "", "what you checked", "e", "evidence", "m")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || confirm == dispute {
		return errors.New("usage: kb verify <id> --confirm|--dispute -e <evidence>")
	}
	actor, err := a.actor()
	if err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	result := kb.ResultConfirmed
	if dispute {
		result = kb.ResultDisputed
	}
	n, t, err := s.Verify(kb.VerifyInput{Ref: pos[0], Result: result, Evidence: evidence, Actor: actor})
	if err != nil {
		return err
	}
	a.out("%s is now %s\n", n.ID, t.Ack())
	if t.State == kb.StateDisputed {
		a.out("a human decides: kb resolve %s --keep|--deprecate --as human:<name>\n", n.ID)
	}
	return nil
}

func (a *App) cmdResolve(args []string) error {
	f := newFlags("resolve")
	a.globals(f)
	var keep, deprecate bool
	var note string
	f.boolean(&keep, "keep (confirm) the claim", "keep")
	f.boolean(&deprecate, "deprecate the claim", "deprecate")
	f.str(&note, "", "note", "m", "note")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || keep == deprecate {
		return errors.New("usage: kb resolve <id> --keep|--deprecate [-m note] --as human:<name>")
	}
	actor, err := a.actor()
	if err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	n, t, err := s.Resolve(pos[0], keep, note, actor)
	if err != nil {
		return err
	}
	a.out("%s is now %s\n", n.ID, t.Ack())
	return nil
}

func (a *App) cmdDeprecate(args []string) error {
	f := newFlags("deprecate")
	a.globals(f)
	var reason string
	f.str(&reason, "", "reason", "m", "reason")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kb deprecate <id> -m <reason>")
	}
	actor, err := a.actor()
	if err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	n, err := s.Deprecate(pos[0], reason, actor)
	if err != nil {
		return err
	}
	a.out("%s deprecated\n", n.ID)
	return nil
}

func (a *App) cmdStatus(args []string) error {
	f := newFlags("status")
	a.globals(f)
	var brief, asJSON, access bool
	var o kb.StatusOptions
	f.boolean(&brief, "only what needs attention", "brief")
	f.boolean(&access, "local access statistics: what was never or least recently retrieved here", "access")
	f.boolean(&asJSON, "JSON output", "json")
	f.list(&o.Projects, true, "project(s) (hub)", "p", "project")
	f.boolean(&o.AllProjects, "every project (hub)", "all")
	base := a.baselineFlags(f)
	if _, err := f.parse(args); err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	if err := base.apply(s); err != nil {
		return err
	}
	o.Me, _ = a.actor()
	if access {
		out, err := s.RenderAccess(o, 20)
		if err != nil {
			return err
		}
		a.out("%s", out)
		return nil
	}
	r, err := s.StatusFor(o)
	if err != nil {
		return err
	}
	switch {
	case asJSON:
		return a.json(r)
	case brief:
		if b := r.Brief(); b != "" {
			a.out("%s\n", b)
		}
	default:
		a.out("%s", kb.RenderStatus(r))
	}
	return nil
}

func (a *App) cmdIndex(args []string) error {
	f := newFlags("index")
	a.globals(f)
	var quiet bool
	f.boolean(&quiet, "no output", "quiet", "q")
	if _, err := f.parse(args); err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	changed, err := s.WriteIndex()
	if err != nil {
		return err
	}
	if !quiet {
		if len(changed) == 0 {
			a.out("indexes up to date\n")
		}
		for _, c := range changed {
			a.out("wrote %s\n", filepath.Join(s.Dir, c))
		}
	}
	return nil
}

func (a *App) cmdLint(args []string) int {
	f := newFlags("lint")
	a.globals(f)
	var staged, fix, quiet, asJSON bool
	f.boolean(&staged, "check immutability of staged changes", "staged")
	f.boolean(&fix, "regenerate indexes first", "fix")
	f.boolean(&quiet, "only print errors", "quiet", "q")
	f.boolean(&asJSON, "JSON output", "json")
	if _, err := f.parse(args); err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	s, err := a.store()
	if err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	if fix {
		if _, err := s.WriteIndex(); err != nil {
			fmt.Fprintln(a.Stderr, "kb:", err)
			return 2
		}
		if _, err := install.RefreshPointer(s); err != nil {
			fmt.Fprintln(a.Stderr, "kb:", err)
			return 2
		}
		s.Refresh()
	}
	issues, err := s.Lint(kb.LintOptions{Staged: staged})
	if err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	return a.reportIssues(issues, quiet, asJSON)
}

func (a *App) reportIssues(issues []kb.Issue, quiet, asJSON bool) int {
	errs := 0
	for _, i := range issues {
		if i.Severity == "error" {
			errs++
		}
	}
	if asJSON {
		if issues == nil {
			issues = []kb.Issue{}
		}
		_ = a.json(issues)
	} else {
		for _, i := range issues {
			if quiet && i.Severity != "error" {
				continue
			}
			a.out("%s\n", i)
		}
		if !quiet {
			a.out("%d error(s), %d warning(s)\n", errs, len(issues)-errs)
		}
	}
	if errs > 0 {
		return 1
	}
	return 0
}

func (a *App) cmdMaintain(args []string) int {
	f := newFlags("maintain")
	a.globals(f)
	if _, err := f.parse(args); err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	s, err := a.store()
	if err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	changed, err := s.WriteIndex()
	if err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	for _, c := range changed {
		a.out("wrote %s\n", c)
	}
	if r, err := install.RefreshPointer(s); err == nil {
		a.printResult(r)
	}
	s.Refresh()
	issues, err := s.Lint(kb.LintOptions{})
	if err != nil {
		fmt.Fprintln(a.Stderr, "kb:", err)
		return 2
	}
	r, err := s.Status(kb.Actor{})
	if err == nil {
		a.out("%s", kb.RenderStatus(r))
	}
	return a.reportIssues(issues, false, false)
}

func (a *App) cmdPointer(args []string) error {
	f := newFlags("pointer")
	a.globals(f)
	if _, err := f.parse(args); err != nil {
		return err
	}
	a.out("%s", install.Pointer())
	return nil
}

func (a *App) cmdMCP(args []string) error {
	f := newFlags("mcp")
	a.globals(f)
	if _, err := f.parse(args); err != nil {
		return err
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	srv := &mcp.Server{Store: s}
	if a.as != "" {
		srv.Explicit = kb.ParseActor(a.as)
	}
	mcp.Version = Version
	return srv.Serve(a.Stdin, a.Stdout)
}

func (a *App) cmdExtract(args []string) error {
	f := newFlags("extract")
	a.globals(f)
	var o extract.Options
	var scan, cmdStr string
	var days int
	f.str(&o.Path, "", "transcript file", "transcript")
	f.str(&o.Source, "", "claude|codex|text", "source")
	f.str(&o.SessionID, "", "session id", "session")
	f.str(&scan, "", "scan an agent's session store: codex|claude", "scan")
	f.integer(&days, 3, "scan window in days", "days")
	f.str(&cmdStr, "", "override extractor command (space separated)", "cmd")
	f.boolean(&o.Final, "advance the offset even if too short", "final")
	f.boolean(&o.DryRun, "print the prompt, do not call a model", "dry-run")
	var thenSync, forceImport bool
	var accept []string
	f.boolean(&thenSync, "run 'kb sync' afterwards (hub mode)", "sync")
	f.boolean(&forceImport, "memory scans: re-import unchanged files", "force")
	f.list(&accept, false, "memory scans: after merging by hand, settle the conflicts of this memory directory or entry id (repeatable)", "accept-conflicts")
	var scanProjects []string
	f.list(&scanProjects, true, "memory scans: only these projects (hub)", "p", "project")
	var summaryFile, covers string
	var upto, compactionN int
	f.str(&summaryFile, "", "extract from a stored compaction summary (run by the PostCompact hook)", "summary")
	f.str(&covers, "", "with --summary: the transcript the summary stands for", "covers")
	f.integer(&upto, 0, "with --summary: how far the transcript went when the compaction began", "upto")
	f.integer(&compactionN, 0, "with --summary: which compaction of the session", "compaction")
	var mapRoots, settingsFiles []string
	var sources bool
	f.list(&mapRoots, false, "memory scans: <directory>=<project>, record whose a shared memory directory is (local)", "map-root")
	f.list(&settingsFiles, false, "memory scans: also read this Claude Code settings file (what --settings gave a session)", "settings")
	f.boolean(&sources, "report the memory directories a scan sees, whose they are, and transcript retention", "sources")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}

	for _, v := range accept {
		// A bare --accept-conflicts would take the next flag as its value.
		if strings.HasPrefix(v, "-") || strings.TrimSpace(v) == "" {
			return fmt.Errorf("--accept-conflicts names what to settle: a memory directory or an entry id (got %q); one scan covers every project, so nothing is settled without a name", v)
		}
	}
	// Everything kb extract takes is a flag value: a stray word is most
	// often half of a path with a space, which must not be dropped silently
	// (the rest of the path would be acted on instead).
	if len(pos) > 0 {
		return fmt.Errorf("unexpected argument(s) %q: kb extract takes flags only (quote a path that contains spaces)", pos)
	}
	if thenSync {
		defer func() {
			err := a.cmdSync(nil)
			if err != nil {
				fmt.Fprintln(a.Stderr, "kb: sync after extract:", err)
			}
			a.recordRun("sync", err)
		}()
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	var command []string
	if cmdStr != "" {
		command = strings.Fields(cmdStr)
	}
	for _, spec := range mapRoots {
		msg, err := extract.MapRoot(s, spec)
		if err != nil {
			return err
		}
		a.out("%s\n", msg)
	}
	if sources {
		a.out("%s\n", strings.Join(extract.SourcesReport(s, extract.ImportOptions{Settings: settingsFiles}), "\n"))
		return nil
	}
	if len(mapRoots) > 0 && scan == "" && o.Path == "" {
		return nil
	}
	if scan == "memories" || strings.HasSuffix(scan, "-memory") {
		which := strings.TrimSuffix(scan, "-memory")
		if scan == "memories" {
			which = "all"
		}
		report := extract.ScanMemories(s, which, extract.ImportOptions{Command: command, DryRun: o.DryRun, Force: forceImport, Projects: scanProjects, Out: a.Stderr, Accept: accept, Settings: settingsFiles})
		a.out("%s\n", strings.Join(report, "\n"))
		a.scanErrors = extract.ReportErrors(report)
		return nil
	}
	if scan != "" {
		report, err := extract.Scan(s, extract.ScanOptions{Source: scan, Days: days, Command: command, DryRun: o.DryRun, Out: a.Stderr})
		if err != nil {
			return err
		}
		a.out("%s\n", strings.Join(report, "\n"))
		return nil
	}
	if summaryFile != "" {
		if covers == "" || upto <= 0 || o.SessionID == "" {
			return errors.New("usage: kb extract --summary <file> --session <id> --covers <transcript> --upto <bytes> [--compaction n]")
		}
		actor, err := a.actor()
		if err != nil {
			actor = kb.Actor{Producer: "claude-code"}
		}
		if abs, err := filepath.Abs(covers); err == nil {
			a.runPath, a.runUpto = abs, int64(upto)
		}
		res, err := extract.RunSummary(s, extract.SummaryOptions{
			QueuedSummary: extract.QueuedSummary{File: summaryFile, Session: o.SessionID, Transcript: covers, Upto: int64(upto), N: compactionN},
			Actor:         actor, Command: command, DryRun: o.DryRun, Out: a.Stderr,
		})
		if err != nil {
			return fmt.Errorf("%w (the transcript keeps its position: its own extraction covers this range)", err)
		}
		switch {
		case o.DryRun:
			a.out("%s", res.Prompt)
		case res.Skipped != "":
			a.out("skipped: %s\n", res.Skipped)
		default:
			a.out("added %d claim(s) from compaction summary %d, %d duplicate(s), %d already in the repo's docs; the summary stands for the transcript up to byte %d\n", len(res.Added), compactionN, res.Dupes, res.Documented, upto)
		}
		return nil
	}
	if o.Path == "" {
		return errors.New("usage: kb extract --transcript <file> [--source claude|codex|text] | --scan codex|claude")
	}
	if o.Source == "" {
		o.Source = guessSource(o.Path)
	}
	if abs, err := filepath.Abs(o.Path); err == nil {
		a.runPath = abs
	}
	if o.Actor, err = a.actor(); err != nil {
		if o.Source == "codex" {
			o.Actor = kb.Actor{Producer: "codex"}
		} else if o.Source == "claude" {
			o.Actor = kb.Actor{Producer: "claude-code"}
		} else {
			return err
		}
	}
	o.Command = command
	o.Out = a.Stderr
	res, err := extract.Run(s, o)
	if err != nil {
		return err
	}
	switch {
	case o.DryRun:
		a.out("%s", res.Prompt)
	case res.Skipped != "":
		a.out("skipped: %s\n", res.Skipped)
	default:
		a.out("added %d claim(s), %d duplicate(s), %d already in the repo's docs\n", len(res.Added), res.Dupes, res.Documented)
		for _, id := range res.Added {
			a.out("  %s [unverified]\n", id)
		}
	}
	return nil
}

// cmdBench measures an opt-in feature against judged cases before anyone
// turns it on.
func (a *App) cmdBench(args []string) error {
	f := newFlags("bench")
	a.globals(f)
	var casesFile string
	var asJSON bool
	f.str(&casesFile, "", "JSON file of judged cases", "cases")
	f.boolean(&asJSON, "JSON output", "json")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] != "file-context" || casesFile == "" {
		return errors.New(`usage: kb bench file-context --cases <file.json>   ([{"file":"src/a.go","relevant":["learnings/x"]}, ...])`)
	}
	data, err := os.ReadFile(casesFile)
	if err != nil {
		return err
	}
	var cases []kb.FileContextCase
	if err := json.Unmarshal(data, &cases); err != nil {
		return fmt.Errorf("%s: %w", casesFile, err)
	}
	s, err := a.store()
	if err != nil {
		return err
	}
	b, err := s.BenchFileContext(cases, fileContextWait())
	if err != nil {
		return err
	}
	if asJSON {
		return a.json(b)
	}
	for _, l := range b.Lines {
		a.out("%s\n", l)
	}
	a.out("cases %d, injections %d: precision %.2f (%d of %d injected were judged relevant), recall %.2f (%d of %d judged relevant were injected)\n", b.Cases, b.Injected, b.Precision, b.Hits, b.Returned, b.Recall, b.Hits, b.Relevant)
	a.out("context per injection: mean %.0f, max %d units (budget %d); lookup: median %.1f ms, max %.1f ms\n", b.MeanUnits, b.MaxUnits, kb.FileContextBudget, b.MedianMillis, b.MaxMillis)
	if b.TimedOut > 0 {
		a.out("timed out: %d of %d cases took longer than the %.0f ms the hook waits; the hook would have injected nothing for them, and they are scored that way\n", b.TimedOut, b.Cases, b.DeadlineMS)
	}
	a.out("These numbers describe the judged cases only. File context stays off until they say it helps.\n")
	return nil
}

// recordRun lets a job a hook started in the background record its own
// outcome for kb doctor (its output shares a log with jobs running at the
// same time). label "" is the job's own kind; nothing is recorded outside
// such a job.
func (a *App) recordRun(label string, err error) {
	r, ok := extract.ParseBackgroundEnv()
	if !ok {
		return
	}
	if label != "" {
		r.Label = label
	} else {
		r.Errors, r.Path, r.Upto = a.scanErrors, a.runPath, a.runUpto
	}
	if err != nil {
		r.Failed, r.Error = true, err.Error()
	}
	if s, serr := a.store(); serr == nil {
		_ = extract.RecordBackgroundRun(s, r)
	}
}

func guessSource(p string) string {
	switch {
	case strings.Contains(p, ".codex") || strings.Contains(filepath.Base(p), "rollout-"):
		return "codex"
	case strings.HasSuffix(p, ".jsonl"):
		return "claude"
	}
	return "text"
}
