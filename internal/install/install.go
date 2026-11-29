// Package install scaffolds knowledge bases (a multi-project hub or a
// single-repo bundle) and wires them into each agent's native, always-loaded
// context: pointer text, skills and hooks, either user-wide or per repo.
package install

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

//go:embed templates/pointer.md
var pointerTmpl string

//go:embed templates/bundle-readme.md
var readmeTmpl string

//go:embed templates/hub-readme.md
var hubReadmeTmpl string

//go:embed templates/skill.md
var skillTmpl string

//go:embed templates/hermes-skill.md
var hermesSkillTmpl string

const (
	mdBegin = "<!-- kb:begin (managed by 'kb install'; re-run it to update, edits here are overwritten) -->"
	mdEnd   = "<!-- kb:end -->"
	shBegin = "# kb:begin (managed by 'kb install')"
	shEnd   = "# kb:end"
)

const gitattributes = "# Append-only and generated files merge by union; 'kb index' then rewrites indexes.\nlog.md merge=union\nindex.md merge=union\n**/index.md merge=union\n"

// Result lists what an installer changed plus instructions to show the user.
type Result struct {
	Changed []string
	Notes   []string
}

func (r *Result) changed(path string, did bool) {
	if did {
		r.Changed = append(r.Changed, path)
	}
}

// Pointer is the always-on pointer text (same for every agent and mode).
func Pointer() string { return pointerTmpl }

// Skill is the progressive-disclosure skill.
func Skill() string { return skillTmpl }

// Init creates a single-repo bundle at <repo>/<name> (repo mode).
func Init(repoRoot, name string) (*kb.Store, *Result, error) {
	if name == "" {
		name = kb.DefaultBundleDir
	}
	dir := filepath.Join(repoRoot, name)
	res := &Result{}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	cfgPath := filepath.Join(dir, kb.ConfigFile)
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		if err := os.WriteFile(cfgPath, []byte(kb.DefaultConfigYAML), 0o644); err != nil {
			return nil, nil, err
		}
		res.Changed = append(res.Changed, cfgPath)
	}
	s, err := kb.Open(dir)
	if err != nil {
		return nil, nil, err
	}
	if err := scaffold(s, dir, readmeTmpl, res); err != nil {
		return nil, nil, err
	}
	return s, res, nil
}

// scaffold writes the shared files of a bundle or hub and its indexes.
func scaffold(s *kb.Store, dir, readme string, res *Result) error {
	for _, b := range s.Bundles() {
		for _, tk := range s.Cfg.TypeNames() {
			if err := os.MkdirAll(filepath.Join(b.Dir, s.Cfg.Types[tk].Dir), 0o755); err != nil {
				return err
			}
		}
	}
	files := map[string]string{
		"README.md":      readme,
		"POINTER.md":     Pointer(),
		".gitignore":     kb.LocalDir + "/\n",
		".gitattributes": gitattributes,
	}
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if rel != "POINTER.md" && fileExists(p) {
			continue // user-owned after creation
		}
		did, err := kb.WriteFileIfChanged(p, []byte(content))
		if err != nil {
			return err
		}
		res.changed(p, did)
	}
	logPath := filepath.Join(dir, "log.md")
	if !fileExists(logPath) {
		if err := os.WriteFile(logPath, []byte("# Knowledge log\n\nAppend-only record of changes made through `kb`. Newest last. Do not edit.\n\n"), 0o644); err != nil {
			return err
		}
		res.Changed = append(res.Changed, logPath)
	}
	changed, err := s.WriteIndex()
	if err != nil {
		return err
	}
	for _, c := range changed {
		res.Changed = append(res.Changed, filepath.Join(dir, c))
	}
	return nil
}

// HubInit creates (or completes) a multi-project hub as a git repository.
func HubInit(dir, remote string) (*Result, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	if err := os.MkdirAll(filepath.Join(abs, "projects"), 0o755); err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(abs, kb.ConfigFile)
	if !fileExists(cfgPath) {
		if err := os.WriteFile(cfgPath, []byte(kb.HubConfigYAML()), 0o644); err != nil {
			return nil, err
		}
		res.Changed = append(res.Changed, cfgPath)
	}
	keep := filepath.Join(abs, "projects", ".gitkeep")
	if !fileExists(keep) {
		_ = os.WriteFile(keep, nil, 0o644)
	}
	s, err := kb.Open(abs)
	if err != nil {
		return nil, err
	}
	if !s.Hub {
		return nil, fmt.Errorf("%s has a kb.yaml without 'mode: hub'", cfgPath)
	}
	if err := scaffold(s, abs, hubReadmeTmpl, res); err != nil {
		return nil, err
	}
	if _, err := kb.Git(abs, "rev-parse", "--git-dir"); err != nil {
		if _, err := kb.Git(abs, "init", "-q", "-b", "main"); err != nil {
			return nil, err
		}
	}
	_, _ = kb.Git(abs, "add", "-A")
	if _, err := kb.Git(abs, "diff", "--cached", "--quiet"); err != nil {
		if _, err := kb.Git(abs, "commit", "-q", "--no-verify", "-m", "kb: initialise knowledge hub"); err != nil {
			res.Notes = append(res.Notes, "could not commit (set git user.name/user.email): "+err.Error())
		}
	}
	if remote != "" {
		if _, err := kb.Git(abs, "remote", "get-url", "origin"); err == nil {
			_, err = kb.Git(abs, "remote", "set-url", "origin", remote)
			if err != nil {
				return nil, err
			}
		} else if _, err := kb.Git(abs, "remote", "add", "origin", remote); err != nil {
			return nil, err
		}
		res.Notes = append(res.Notes, "remote origin = "+remote+"; run 'kb sync' to push")
	}
	return res, nil
}

// HubClone puts an existing hub on this machine (laptop or Hermes host).
func HubClone(url, dir string) error {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s already exists and is not empty", dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if _, err := kb.Git(filepath.Dir(dir), "clone", "-q", url, dir); err != nil {
		return err
	}
	s, err := kb.Open(dir)
	if err != nil {
		return err
	}
	if !s.Hub {
		return fmt.Errorf("%s is not a kb hub (kb.yaml lacks 'mode: hub')", url)
	}
	return nil
}

// HubImport copies a repo bundle's entries into a hub project.
func HubImport(s *kb.Store, bundleDir, project string) (int, string, error) {
	if !s.Hub {
		return 0, "", errors.New("import needs a hub (kb hub init)")
	}
	src, err := filepath.Abs(bundleDir)
	if err != nil {
		return 0, "", err
	}
	if !fileExists(filepath.Join(src, kb.ConfigFile)) {
		return 0, "", fmt.Errorf("%s is not a kb bundle (no kb.yaml)", src)
	}
	if project == "" {
		project = s.Project
	}
	if project == "" {
		return 0, "", errors.New("cannot tell the project: pass -p <id>")
	}
	if err := s.EnsureProject(project); err != nil {
		return 0, "", err
	}
	dst := s.BundleDir(project)
	n := 0
	for _, tk := range s.Cfg.TypeNames() {
		dir := s.Cfg.Types[tk].Dir
		root := filepath.Join(src, dir)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".md") || strings.EqualFold(d.Name(), "index.md") {
				return nil
			}
			rel, _ := filepath.Rel(src, p)
			target := filepath.Join(dst, rel)
			if fileExists(target) {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if _, err := kb.WriteFileIfChanged(target, data); err != nil {
				return err
			}
			n++
			return nil
		})
		if err != nil {
			return n, project, err
		}
	}
	s.Invalidate()
	return n, project, s.RecordChange("import", project, kb.Actor{Producer: "kb"}, fmt.Sprintf("%d entries from %s", n, src))
}

func repoRoot(s *kb.Store) string {
	if top := s.GitTop(); top != "" {
		return top
	}
	return s.CodeRoot
}

// bundleRel is a repo bundle's path relative to its repo ("knowledge").
func bundleRel(s *kb.Store) string {
	base := repoRoot(s)
	if rel, err := filepath.Rel(base, s.Dir); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(s.Dir)
}

// Targets lists supported install targets.
var Targets = []string{"claude", "codex", "cursor", "antigravity", "hermes", "git-hooks"}

// Run installs one target. opts["scope"] is "global", "repo" or "" (hub
// stores install user-wide, repo bundles into the repo).
func Run(s *kb.Store, target string, opts map[string]string) (*Result, error) {
	global := s.Hub
	switch opts["scope"] {
	case "global":
		global = true
	case "repo":
		global = false
	}
	if !global && s.Hub && s.CodeRoot == "" {
		return nil, errors.New("--repo needs to run inside a repository")
	}
	switch target {
	case "claude", "claude-code":
		return Claude(s, global, opts)
	case "codex":
		return Codex(s, global)
	case "cursor":
		return Cursor(s, global)
	case "antigravity", "gemini":
		return Antigravity(s, global)
	case "hermes":
		return Hermes(s, opts["skills-dir"])
	case "git-hooks", "hooks":
		return GitHooks(s)
	}
	return nil, fmt.Errorf("unknown target %q (one of: %s)", target, strings.Join(Targets, ", "))
}

func claudeDir() string { return kb.ClaudeConfigDir() }

func codexDir() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

func geminiDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini")
}

// blockContent is what goes inside a managed block: the pointer, the rules
// (for files that cannot run commands, like ~/.codex/AGENTS.md), and a hub
// marker so refreshes only touch blocks written for this knowledge base.
func blockContent(s *kb.Store, withRules bool) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(Pointer(), "\n"))
	b.WriteString("\n")
	if withRules {
		if r := s.GlobalRulesText(); r != "" {
			b.WriteString("\n")
			b.WriteString(r)
		}
	}
	// Only user-level files (hub mode) need to know which hub wrote them; a
	// committed repo file must not carry a machine-specific path.
	if s.Hub {
		b.WriteString(hubMarker(s))
	}
	return b.String()
}

func hubMarker(s *kb.Store) string { return "<!-- kb:source " + s.Dir + " -->\n" }

// ownsBlock reports whether an existing managed block was written for this
// store (or is a legacy unmarked block and this store is the default hub).
func ownsBlock(s *kb.Store, data string) bool {
	i := strings.Index(data, mdBegin)
	if i < 0 {
		return false
	}
	block := data[i:]
	if j := strings.Index(block, mdEnd); j >= 0 {
		block = block[:j]
	}
	if strings.Contains(block, "<!-- kb:source ") {
		return strings.Contains(block, hubMarker(s))
	}
	home, err := os.UserHomeDir()
	return err == nil && s.Hub && kb.RealPath(filepath.Join(home, ".kb")) == s.Dir
}

// RefreshPointer rewrites POINTER.md and every managed block this store
// owns: user-level AGENTS.md / GEMINI.md (hub mode) or the repo's AGENTS.md
// (repo mode), including the current rules.
func RefreshPointer(s *kb.Store) (*Result, error) {
	res := &Result{}
	p := filepath.Join(s.Dir, "POINTER.md")
	did, err := kb.WriteFileIfChanged(p, []byte(Pointer()))
	if err != nil {
		return nil, err
	}
	res.changed(p, did)
	var candidates []string
	if s.Hub {
		candidates = []string{filepath.Join(codexDir(), "AGENTS.md"), filepath.Join(geminiDir(), "GEMINI.md")}
	} else if repoRoot(s) != "" {
		candidates = []string{filepath.Join(repoRoot(s), "AGENTS.md")}
	}
	for _, f := range candidates {
		data, err := os.ReadFile(f)
		if err != nil || !strings.Contains(string(data), mdBegin) {
			continue
		}
		if s.Hub && !ownsBlock(s, string(data)) {
			continue
		}
		did, err := upsertBlock(f, blockContent(s, true), mdBegin, mdEnd)
		if err != nil {
			return nil, err
		}
		res.changed(f, did)
	}
	// The rules file Claude Code loads itself, when an installation uses one.
	if err := refreshNativeRules(s, res); err != nil {
		return nil, err
	}
	return res, nil
}

// importPath is the CLAUDE.md @-import of the pointer file.
func importPath(s *kb.Store, global bool) string {
	p := filepath.Join(s.Dir, "POINTER.md")
	if !global {
		return "@" + bundleRel(s) + "/POINTER.md"
	}
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(kb.RealPath(home), p); err == nil && !strings.HasPrefix(rel, "..") {
			return "@~/" + filepath.ToSlash(rel)
		}
	}
	return "@" + p
}

// Hook events kb owns in Claude Code's settings. Rule delivery and capture
// are separate choices: delivery hooks are always installed, capture hooks
// only in full capture mode.
var (
	claudeDeliveryEvents = []string{"SessionStart", "SubagentStart"}
	claudeCaptureEvents  = []string{"PreCompact", "SessionEnd"}
	claudeRefreshEvent   = "PreToolUse"
	claudeSummaryEvent   = "PostCompact"
)

// minSummaryVersion is the first Claude Code version whose compaction hooks
// say which agent compacted.
const minSummaryVersion = "2.1.323"

// claudeVersion returns the installed Claude Code version: KB_CLAUDE_VERSION
// when set, else what 'claude --version' prints.
func claudeVersion() (string, error) {
	if v := strings.TrimSpace(os.Getenv("KB_CLAUDE_VERSION")); v != "" {
		return v, nil
	}
	out, err := exec.Command("claude", "--version").Output()
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", errors.New("'claude --version' printed nothing")
	}
	return f[0], nil
}

// versionAtLeast compares dotted numeric versions.
func versionAtLeast(v, min string) bool {
	a, b := strings.Split(v, "."), strings.Split(min, ".")
	for i := 0; i < len(b); i++ {
		var x, y int
		if i < len(a) {
			if _, err := fmt.Sscanf(a[i], "%d", &x); err != nil {
				return false
			}
		}
		fmt.Sscanf(b[i], "%d", &y)
		if x != y {
			return x > y
		}
	}
	return true
}

const claudeHookCmd = "kb hook claude"

// claudeFileHookCmd is the opt-in file-context hook. It is a command of its
// own so that it can sit beside kb's other hook on the same event and be
// added or removed without touching it.
const claudeFileHookCmd = "kb hook claude file"

// hookSpec is one hook entry kb owns in Claude Code's settings.
type hookSpec struct {
	Event, Matcher, Command string
	Timeout                 int
}

func generic(events ...string) []hookSpec {
	var out []hookSpec
	for _, ev := range events {
		out = append(out, hookSpec{Event: ev, Command: claudeHookCmd, Timeout: 30})
	}
	return out
}

// fileContextSpecs are the hooks of a file-context mode: after a successful
// Read, Edit or Write ("post"), and additionally before an Edit or Write
// ("pre"). Shell access to a file (cat, sed) goes through Bash and is not
// covered.
func fileContextSpecs(mode string) []hookSpec {
	var out []hookSpec
	if mode == kb.FileContextPost || mode == kb.FileContextPre {
		out = append(out, hookSpec{Event: "PostToolUse", Matcher: "Read|Edit|Write", Command: claudeFileHookCmd, Timeout: 5})
	}
	if mode == kb.FileContextPre {
		out = append(out, hookSpec{Event: "PreToolUse", Matcher: "Edit|Write", Command: claudeFileHookCmd, Timeout: 5})
	}
	return out
}

var claudeAllow = []string{"Bash(kb search:*)", "Bash(kb show:*)", "Bash(kb status:*)", "Bash(kb add:*)", "Bash(kb update:*)", "Bash(kb verify:*)", "Bash(kb deprecate:*)", "Bash(kb review:*)", "Bash(kb project:*)", "Bash(kb rules:*)"}

// Claude wires Claude Code: CLAUDE.md import, skill, hooks, permissions and,
// with a hub, a managed rules file for the global rules.
//
// opts: "capture" (full|manual), "native-rules" (on|off), "rule-refresh"
// (on|off). A choice given here is recorded for this machine; one not given
// keeps what was recorded; with no record the defaults are full capture,
// the managed rules file where it applies, and no rule-refresh hook. So a
// later bare 'kb install claude' never turns capture back on for an
// installation that was set to manual.
func Claude(s *kb.Store, global bool, opts map[string]string) (*Result, error) {
	res := &Result{}
	base := claudeDir()
	claudeMD := filepath.Join(base, "CLAUDE.md")
	settings := filepath.Join(base, "settings.json")
	scope := "user"
	if !global {
		base = filepath.Join(repoRoot(s), ".claude")
		claudeMD = filepath.Join(repoRoot(s), "CLAUDE.md")
		settings = filepath.Join(base, "settings.json")
		scope = repoRoot(s)
	}
	rec := s.LoadInstall()
	cur := rec.Claude[scope]
	in := &kb.ClaudeInstall{Capture: kb.CaptureFull, Settings: settings}
	recorded := cur != nil
	native := filepath.Join(base, "rules", "kb.md")
	if recorded {
		in.Capture, in.RuleRefresh, in.FileContext = cur.Capture, cur.RuleRefresh, cur.FileContext
		in.SummaryCapture, in.SummarySteering, in.ClaudeVersion = cur.SummaryCapture, cur.SummarySteering, cur.ClaudeVersion
		// The choice is remembered, not the place: this install writes the
		// settings of the current Claude configuration directory, so that is
		// where its rules file belongs. A file left in the directory of an
		// earlier install would go on being loaded there, unmaintained.
		if cur.NativeRules != "" && s.Hub && global {
			in.NativeRules = native
			if filepath.Clean(cur.NativeRules) != filepath.Clean(native) {
				if did, err := removeNativeRules(s, cur.NativeRules); err == nil && did {
					res.Notes = append(res.Notes, "removed "+cur.NativeRules+" (the managed rules file now lives in "+filepath.Dir(native)+")")
				}
			}
		}
	} else if s.Hub && global {
		in.NativeRules = native
	}
	switch opts["capture"] {
	case "":
	case kb.CaptureFull, kb.CaptureManual:
		in.Capture = opts["capture"]
	default:
		return nil, fmt.Errorf("--capture must be %s or %s", kb.CaptureFull, kb.CaptureManual)
	}
	if in.Capture != kb.CaptureManual {
		in.Capture = kb.CaptureFull
	}
	switch opts["native-rules"] {
	case "on":
		if !s.Hub || !global {
			return nil, errors.New("the managed rules file holds global rules: it needs a hub and a user-wide install")
		}
		in.NativeRules = native
	case "off":
		if in.NativeRules != "" {
			if did, err := removeNativeRules(s, in.NativeRules); err == nil && did {
				res.Notes = append(res.Notes, "removed "+in.NativeRules)
			}
		}
		in.NativeRules = ""
	}
	switch opts["rule-refresh"] {
	case "on":
		in.RuleRefresh = true
	case "off":
		in.RuleRefresh = false
	}
	switch opts["file-context"] {
	case "":
	case "off":
		in.FileContext = ""
	case kb.FileContextPost, kb.FileContextPre:
		in.FileContext = opts["file-context"]
	default:
		return nil, fmt.Errorf("--file-context must be off, %s or %s", kb.FileContextPost, kb.FileContextPre)
	}
	switch opts["summary-capture"] {
	case "on":
		// Before 2.1.323 a subagent's compaction hooks carried no agent id,
		// so its summary could not be told from the main session's and
		// would be attributed to the wrong conversation.
		v, err := claudeVersion()
		if err != nil {
			return nil, fmt.Errorf("summary capture needs Claude Code %s or later, and its version could not be determined (%v). Set KB_CLAUDE_VERSION if kb cannot run 'claude --version' here", minSummaryVersion, err)
		}
		if !versionAtLeast(v, minSummaryVersion) {
			return nil, fmt.Errorf("summary capture needs Claude Code %s or later (found %s): earlier versions do not say whether a compaction belongs to a subagent", minSummaryVersion, v)
		}
		in.SummaryCapture, in.ClaudeVersion = true, v
	case "off":
		in.SummaryCapture, in.SummarySteering = false, false
	}
	switch opts["summary-steering"] {
	case "on":
		if !in.SummaryCapture {
			return nil, errors.New("summary steering changes what Claude Code writes in its compaction summaries; it is only for use with --summary-capture on")
		}
		in.SummarySteering = true
	case "off":
		in.SummarySteering = false
	}
	if in.SummaryCapture && in.Capture != kb.CaptureFull {
		return nil, errors.New("summary capture is capture: it cannot be on in manual capture mode (--capture full, or --summary-capture off)")
	}
	// The record first: RefreshPointer writes the managed rules file from it.
	in.Updated = s.Now().UTC().Format("2006-01-02T15:04:05Z07:00")
	rec.Claude[scope] = in
	if err := s.SaveInstall(rec); err != nil {
		return nil, fmt.Errorf("could not record the installation choices: %w", err)
	}
	if r, err := RefreshPointer(s); err == nil {
		res.Changed = append(res.Changed, r.Changed...)
		res.Notes = append(res.Notes, r.Notes...)
	} else {
		return nil, err
	}
	did, err := upsertBlock(claudeMD, importPath(s, global), mdBegin, mdEnd)
	if err != nil {
		return nil, err
	}
	res.changed(claudeMD, did)
	skill := filepath.Join(base, "skills", "kb", "SKILL.md")
	did, err = kb.WriteFileIfChanged(skill, []byte(Skill()))
	if err != nil {
		return nil, err
	}
	res.changed(skill, did)
	want, drop := claudeHookPlan(in)
	did, err = mergeClaudeSettings(settings, want, drop)
	if err != nil {
		return nil, err
	}
	res.changed(settings, did)
	where := "every repository (user-wide)"
	if !global {
		where = "this repository"
	}
	how := "recorded for this machine"
	if !recorded && opts["capture"] == "" {
		how = "the default; 'kb install claude --capture manual' installs rule delivery without capture"
	}
	res.Notes = append(res.Notes, "Claude Code now loads the kb pointer in "+where+". SessionStart delivers the rules for the session's project plus reviews/disputes/stale entries, and SubagentStart gives each subagent the rules too.")
	if in.Capture == kb.CaptureFull {
		res.Notes = append(res.Notes, "Capture mode: full ("+how+"). PreCompact and SessionEnd run 'kb extract' in the background, and SessionEnd also imports Claude's own memory files (needs the 'claude' CLI; see extract.commands in kb.yaml).")
	} else {
		res.Notes = append(res.Notes, "Capture mode: manual ("+how+"). Nothing is captured automatically: kb's PreCompact and SessionEnd hooks are not installed. 'kb install claude --capture full' turns capture on.")
	}
	if in.NativeRules != "" {
		res.Notes = append(res.Notes, "Global rules that apply everywhere are written to "+in.NativeRules+", which Claude Code loads itself (also after compaction); the hooks deliver the rest.")
	}
	if in.RuleRefresh {
		res.Notes = append(res.Notes, "Rule refresh is on: a PreToolUse hook re-delivers the rules to an agent when they changed since it received them. It runs kb before every tool call.")
	}
	if in.SummaryCapture {
		note := "Compaction summaries are captured for main sessions: PreCompact records how far the transcript goes, the summary is extracted after compaction, and it stands for that part of the transcript. If a summary does not arrive or cannot be extracted, the transcript is read at session end as before."
		if in.SummarySteering {
			note += " Steering is on: PreCompact asks Claude Code to keep a list of durable learnings in the summary, which changes your summaries."
		}
		res.Notes = append(res.Notes, note)
	}
	switch in.FileContext {
	case kb.FileContextPost:
		res.Notes = append(res.Notes, "File context is on (post): after Claude reads or edits a file, kb adds the headers of entries anchored to it and the rules that apply to it, once per agent. It informs the work that follows, not the edit that triggered it. Files reached through shell commands are not covered.")
	case kb.FileContextPre:
		res.Notes = append(res.Notes, "File context is on (pre): as 'post', and kb also adds that context before an Edit or Write. It runs kb before every edit. Files reached through shell commands are not covered.")
	}
	res.Notes = append(res.Notes, "Optional MCP instead of the CLI: claude mcp add kb -- kb mcp --as claude-code")
	return res, nil
}

// claudeHookPlan is the kb hooks an installation's choices call for, and
// the kb hooks they leave out (removed from the settings if present).
func claudeHookPlan(in *kb.ClaudeInstall) (want, drop []hookSpec) {
	want = generic(claudeDeliveryEvents...)
	if in.Capture == kb.CaptureFull {
		want = append(want, generic(claudeCaptureEvents...)...)
	} else {
		drop = append(drop, generic(claudeCaptureEvents...)...)
	}
	if in.RuleRefresh {
		want = append(want, generic(claudeRefreshEvent)...)
	} else {
		drop = append(drop, generic(claudeRefreshEvent)...)
	}
	if in.SummaryCapture {
		want = append(want, generic(claudeSummaryEvent)...)
	} else {
		drop = append(drop, generic(claudeSummaryEvent)...)
	}
	fc := fileContextSpecs(in.FileContext)
	want = append(want, fc...)
	for _, sp := range fileContextSpecs(kb.FileContextPre) { // every file-context hook not wanted now
		wanted := false
		for _, w := range fc {
			wanted = wanted || w.Event == sp.Event
		}
		if !wanted {
			drop = append(drop, sp)
		}
	}
	return want, drop
}

// nativeRulesBlock is the managed rules file: the rules between kb's
// markers (HTML comments, which Claude Code drops before loading the file).
func nativeRulesBlock(s *kb.Store) string {
	text := s.NativeRulesText()
	if text == "" {
		return ""
	}
	return mdBegin + "\n" + strings.TrimRight(text, "\n") + "\n" + hubMarker(s) + mdEnd + "\n"
}

// refreshNativeRules writes the managed rules file for the user-wide
// installation, or removes it when no rule applies everywhere. A file this
// hub did not write is left alone.
func refreshNativeRules(s *kb.Store, res *Result) error {
	in := s.LoadInstall().Claude["user"]
	if in == nil || in.NativeRules == "" || !s.Hub {
		return nil
	}
	if data, err := os.ReadFile(in.NativeRules); err == nil && !(strings.Contains(string(data), mdBegin) && ownsBlock(s, string(data))) {
		res.Notes = append(res.Notes, in.NativeRules+" exists and was not written by this hub: left as it is (the hooks deliver the global rules instead)")
		return nil
	}
	block := nativeRulesBlock(s)
	if block == "" {
		did, err := removeNativeRules(s, in.NativeRules)
		res.changed(in.NativeRules, did)
		return err
	}
	did, err := kb.WriteFileIfChanged(in.NativeRules, []byte(block))
	res.changed(in.NativeRules, did)
	return err
}

// removeNativeRules deletes the managed rules file if this hub wrote it.
func removeNativeRules(s *kb.Store, path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, nil
	}
	if !strings.Contains(string(data), mdBegin) || !ownsBlock(s, string(data)) {
		return false, nil
	}
	return true, os.Remove(path)
}

// mergeClaudeSettings makes sure each wanted kb hook is registered and
// removes each dropped one. A hook is kb's when it runs exactly that kb
// command: other hooks and settings stay as they are.
func mergeClaudeSettings(path string, want, drop []hookSpec) (bool, error) {
	root := map[string]any{}
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &root); err != nil {
			return false, fmt.Errorf("%s: %w (fix the JSON or add the hooks by hand)", path, err)
		}
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	is := func(h any, cmd string) bool {
		hm, _ := h.(map[string]any)
		c, _ := hm["command"].(string)
		return strings.TrimSpace(c) == cmd
	}
	for _, sp := range want {
		groups, _ := hooks[sp.Event].([]any)
		present := false
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			hs, _ := gm["hooks"].([]any)
			var others []any
			ours := false
			for _, h := range hs {
				if is(h, sp.Command) {
					ours = true
				} else {
					others = append(others, h)
				}
			}
			if !ours {
				continue
			}
			cur, _ := gm["matcher"].(string)
			switch {
			case sp.Matcher == "" || cur == sp.Matcher:
				present = true
			case len(others) == 0:
				gm["matcher"] = sp.Matcher // kb's own group: its matcher is kb's to set
				present = true
			default:
				// The group is shared with someone else's command, and its
				// matcher is theirs too. kb's hook moves out into a group of
				// its own (added below); theirs stays exactly as it was.
				gm["hooks"] = others
			}
		}
		if !present {
			g := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": sp.Command, "timeout": sp.Timeout}}}
			if sp.Matcher != "" {
				g["matcher"] = sp.Matcher
			}
			groups = append(groups, g)
		}
		hooks[sp.Event] = groups
	}
	for _, sp := range drop {
		groups, ok := hooks[sp.Event].([]any)
		if !ok {
			continue
		}
		var keptGroups []any
		for _, g := range groups {
			gm, isMap := g.(map[string]any)
			hs, _ := gm["hooks"].([]any)
			if !isMap {
				keptGroups = append(keptGroups, g)
				continue
			}
			var kept []any
			removed := false
			for _, h := range hs {
				if is(h, sp.Command) {
					removed = true
					continue
				}
				kept = append(kept, h)
			}
			if removed && len(kept) == 0 {
				continue // the group held only this kb hook
			}
			if removed {
				gm["hooks"] = kept
			}
			keptGroups = append(keptGroups, gm)
		}
		if len(keptGroups) == 0 {
			delete(hooks, sp.Event)
		} else {
			hooks[sp.Event] = keptGroups
		}
	}
	root["hooks"] = hooks
	perms, _ := root["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	allow, _ := perms["allow"].([]any)
	have := map[string]bool{}
	for _, a := range allow {
		if s, ok := a.(string); ok {
			have[s] = true
		}
	}
	for _, a := range claudeAllow {
		if !have[a] {
			allow = append(allow, a)
		}
	}
	perms["allow"] = allow
	root["permissions"] = perms
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, err
	}
	return kb.WriteFileIfChanged(path, append(out, '\n'))
}

// pointerBlock writes the pointer (and the rules) into an AGENTS.md-style file.
func pointerBlock(s *kb.Store, path string, res *Result) error {
	did, err := upsertBlock(path, blockContent(s, true), mdBegin, mdEnd)
	if err != nil {
		return err
	}
	res.changed(path, did)
	return nil
}

// Codex wires Codex: AGENTS.md pointer block and a skill.
func Codex(s *kb.Store, global bool) (*Result, error) {
	res := &Result{}
	agents := filepath.Join(codexDir(), "AGENTS.md")
	skill := filepath.Join(codexDir(), "skills", "kb", "SKILL.md")
	if !global {
		agents = filepath.Join(repoRoot(s), "AGENTS.md")
		skill = filepath.Join(repoRoot(s), ".codex", "skills", "kb", "SKILL.md")
	}
	if err := pointerBlock(s, agents, res); err != nil {
		return nil, err
	}
	did, err := kb.WriteFileIfChanged(skill, []byte(Skill()))
	if err != nil {
		return nil, err
	}
	res.changed(skill, did)
	scanDir := s.Dir
	if !global {
		scanDir = repoRoot(s)
	}
	res.Notes = append(res.Notes,
		"Attribute Codex writes: add to ~/.codex/config.toml\n    [shell_environment_policy]\n    set = { KB_ACTOR = \"codex\" }",
		"Optional MCP instead of the CLI, in ~/.codex/config.toml:\n    [mcp_servers.kb]\n    command = \"kb\"\n    args = [\"mcp\", \"--as\", \"codex\"]",
		"Capture: Codex has no session hooks, so schedule the importers (sessions are routed to their projects; memory files are read only when they change), e.g. crontab:\n    17 2 * * * cd "+scanDir+" && kb extract --scan codex && kb extract --scan memories >> "+s.LocalPath("extract.log")+" 2>&1",
		"Codex gets global rules inside ~/.codex/AGENTS.md (refreshed when rules change) and project rules by running 'kb rules', as the pointer tells it.",
		"Share rules you wrote for one agent with all of them: kb rules import",
		"Check that your Codex version reads skills from "+filepath.Dir(filepath.Dir(skill))+".")
	return res, nil
}

// Cursor: it reads AGENTS.md natively; user-wide rules are a settings field.
func Cursor(s *kb.Store, global bool) (*Result, error) {
	res := &Result{}
	if global {
		res.Notes = append(res.Notes,
			"Cursor keeps user-wide rules in Settings > Rules (no file to write). Paste the pointer there: kb pointer",
			"Set KB_ACTOR for Cursor's terminal (e.g. KB_ACTOR=cursor/<model>).")
		return res, nil
	}
	if err := pointerBlock(s, filepath.Join(repoRoot(s), "AGENTS.md"), res); err != nil {
		return nil, err
	}
	res.Notes = append(res.Notes, "Cursor reads AGENTS.md natively; set KB_ACTOR=cursor/<model> in its terminal environment.")
	return res, nil
}

// Antigravity: user-wide via ~/.gemini/GEMINI.md, per repo via AGENTS.md.
func Antigravity(s *kb.Store, global bool) (*Result, error) {
	res := &Result{}
	target := filepath.Join(repoRoot(s), "AGENTS.md")
	if global {
		target = filepath.Join(geminiDir(), "GEMINI.md")
	}
	if err := pointerBlock(s, target, res); err != nil {
		return nil, err
	}
	res.Notes = append(res.Notes, "Set KB_ACTOR=antigravity/<model> in Antigravity's terminal environment.")
	return res, nil
}

// Hermes writes the Hermes skill and prints the hub sync setup.
func Hermes(s *kb.Store, skillsDir string) (*Result, error) {
	res := &Result{}
	if skillsDir == "" {
		home, _ := os.UserHomeDir()
		skillsDir = filepath.Join(home, ".hermes", "skills")
	}
	p := filepath.Join(skillsDir, "kb", "SKILL.md")
	did, err := kb.WriteFileIfChanged(p, []byte(hermesSkillTmpl))
	if err != nil {
		return nil, err
	}
	res.changed(p, did)
	res.Notes = append(res.Notes,
		"On the Hermes host: install kb, run 'kb hub clone <your hub remote>', and export KB_ACTOR=hermes/<model> in Hermes' environment.",
		"Keep it in sync with cron:\n    */15 * * * * KB_ACTOR=hermes kb sync >> ~/.kb/.kb/sync.log 2>&1",
		"Add one line to ~/.hermes/memories/MEMORY.md: 'Use the kb skill (kb rules -p <project>, kb search --all, kb add -p <project>) for project work.'",
		"Share Hermes' own memory with the other agents nightly: 15 3 * * * KB_ACTOR=hermes kb extract --scan hermes-memory && kb sync",
		"Optional MCP in Hermes config: mcp_servers: {kb: {command: kb, args: [mcp, --as, hermes]}}")
	return res, nil
}

// GitHooks installs pre-commit lint and post-merge reindex hooks in the
// repository that holds the knowledge files (the hub repo in hub mode).
func GitHooks(s *kb.Store) (*Result, error) {
	res := &Result{}
	top := s.KnowledgeTop()
	if top == "" {
		return nil, errors.New("the knowledge files are not in a git repository")
	}
	if runtime.GOOS == "windows" {
		return nil, errors.New("git hooks installer supports unix shells only")
	}
	hooksDir, err := kb.Git(top, "rev-parse", "--git-path", "hooks")
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(hooksDir) {
		hooksDir = filepath.Join(top, hooksDir)
	}
	rel := "."
	if r, err := filepath.Rel(top, s.Dir); err == nil {
		rel = filepath.ToSlash(r)
	}
	hooks := map[string]string{
		"pre-commit": fmt.Sprintf("if command -v kb >/dev/null 2>&1 && ! git diff --cached --quiet -- %q; then\n  kb lint --staged --quiet --root %q || { echo 'kb lint failed (run: kb lint; kb index)'; exit 1; }\nfi", rel, s.Dir),
		"post-merge": fmt.Sprintf("command -v kb >/dev/null 2>&1 && kb index --quiet --root %q || true", s.Dir),
	}
	for name, body := range hooks {
		p := filepath.Join(hooksDir, name)
		if !fileExists(p) {
			if err := os.MkdirAll(hooksDir, 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
				return nil, err
			}
		}
		did, err := upsertBlock(p, body, shBegin, shEnd)
		if err != nil {
			return nil, err
		}
		if err := os.Chmod(p, 0o755); err != nil {
			return nil, err
		}
		res.changed(p, did)
	}
	return res, nil
}

// upsertBlock inserts or replaces a marker-delimited block in a file.
func upsertBlock(path, content, begin, end string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	s := string(data)
	block := begin + "\n" + strings.TrimRight(content, "\n") + "\n" + end + "\n"
	if i := strings.Index(s, begin); i >= 0 {
		j := strings.Index(s[i:], end)
		if j < 0 {
			return false, fmt.Errorf("%s: found %q without %q", path, begin, end)
		}
		after := s[i+j+len(end):]
		after = strings.TrimPrefix(after, "\n")
		s = s[:i] + block + after
	} else {
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		if s != "" && !strings.HasSuffix(s, "\n\n") && !strings.HasPrefix(begin, "#") {
			s += "\n"
		}
		s += block
	}
	return kb.WriteFileIfChanged(path, []byte(s))
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
