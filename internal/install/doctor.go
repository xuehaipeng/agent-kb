package install

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/xuehaipeng/agent-kb/internal/kb"
)

// What 'kb doctor' reports about each agent kb installs into: the kb hooks
// its configuration holds now (not what an install recorded), the capture
// mode those hooks amount to, and whether the files kb wrote still match
// what this kb would write. It reads files only.
//
// An installation is judged only when it belongs to the store being
// diagnosed. A user-wide installation seen from a repo bundle was made
// for the hub, which writes its own pointer there: it is listed, not
// judged, and its fix would have to run against the hub. kb's hooks are
// different: they find the store from the session's directory, so every
// kb hook a session here gets counts, whoever installed it.

// AgentHealth is how kb is wired into one agent on this machine.
type AgentHealth struct {
	Agent     string `json:"agent"` // claude-code | codex | antigravity | hermes
	Installed bool   `json:"installed"`
	// Capture is how sessions are captured without anyone running kb.
	// claude-code: full, partial or manual, from the kb hooks a session
	// started in this directory gets. The others are always manual: kb
	// installs no hooks for them, so their sessions and memory are read
	// only when a scan is run.
	Capture string `json:"capture"`
	// Hooks: the kb hook events a Claude Code session started here gets,
	// from every settings file it reads (user, project, local, managed),
	// after disableAllHooks and allowManagedHooksOnly.
	Hooks []string `json:"hooks"`
	// HooksOff says what turns configured kb hooks off here, if anything.
	HooksOff      string         `json:"hooks_off,omitempty"`
	Installations []Installation `json:"installations"`
	Problems      []kb.Problem   `json:"-"`
}

// Installation is one place kb is installed for an agent.
type Installation struct {
	Scope string `json:"scope"` // "user" or a repository root
	// ForThisStore: written for the store being diagnosed. Otherwise
	// (another hub, or the hub seen from a repo bundle) it is not judged.
	ForThisStore bool `json:"for_this_store"`
	// Recorded: the installation's choices are in this store's local
	// install record (Claude Code only), so a bare 'kb install' keeps them.
	Recorded        bool   `json:"recorded"`
	RecordedCapture string `json:"recorded_capture,omitempty"`
	// Capture from the kb hooks in Config alone: full, partial or manual.
	Capture         string     `json:"capture,omitempty"`
	Config          string     `json:"config,omitempty"` // settings file holding the hooks
	ExpectedHooks   []string   `json:"expected_hooks,omitempty"`
	Hooks           []string   `json:"hooks,omitempty"`
	MissingHooks    []string   `json:"missing_hooks,omitempty"`
	UnexpectedHooks []string   `json:"unexpected_hooks,omitempty"`
	Templates       []Template `json:"templates"`
}

// Template is one file (or managed block) kb wrote for an agent.
type Template struct {
	Kind string `json:"kind"` // skill | pointer | instructions | rules-file
	Path string `json:"path"`
	// State: current (what this kb would write), drifted (differs),
	// missing, foreign (written for another knowledge base) or unreadable.
	State string `json:"state"`
}

// Template states.
const (
	TemplateCurrent    = "current"
	TemplateDrifted    = "drifted"
	TemplateMissing    = "missing"
	TemplateForeign    = "foreign"
	TemplateUnreadable = "unreadable"
)

// Diagnose reports every agent kb installs into.
func Diagnose(s *kb.Store) []AgentHealth {
	return []AgentHealth{diagnoseClaude(s), diagnoseCodex(s), diagnoseAntigravity(s), diagnoseHermes(s)}
}

// natural reports whether a scope is where this store installs by
// default: user-wide for a hub, the repository for a repo bundle.
func natural(s *kb.Store, scope string) bool {
	if s.Hub {
		return scope == "user"
	}
	return scope == repoRoot(s)
}

// hookName names a kb hook: its event, and for the file-context command
// which one it is.
func hookName(sp hookSpec) string {
	if sp.Command == claudeFileHookCmd {
		return sp.Event + ":file-context"
	}
	return sp.Event
}

// kbHooks lists the kb hooks a Claude Code settings file registers, by
// hookName. A missing file has none; a file that cannot be parsed is an
// error.
func kbHooks(path string) (map[string]bool, error) {
	out := map[string]bool{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return out, nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	hooks, _ := root["hooks"].(map[string]any)
	for event, v := range hooks {
		groups, _ := v.([]any)
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			hs, _ := gm["hooks"].([]any)
			for _, h := range hs {
				hm, _ := h.(map[string]any)
				c, _ := hm["command"].(string)
				// The installer writes "kb hook claude [file]"; a path to
				// kb runs the same command.
				f := strings.Fields(c)
				if len(f) < 3 || filepath.Base(f[0]) != "kb" || f[1] != "hook" || f[2] != "claude" {
					continue
				}
				switch {
				case len(f) == 3:
					out[event] = true
				case len(f) == 4 && f[3] == "file":
					out[event+":file-context"] = true
				}
			}
		}
	}
	return out, nil
}

// captureOf is the capture mode a set of kb hooks amounts to.
func captureOf(hooks map[string]bool) string {
	n := 0
	for _, ev := range claudeCaptureEvents {
		if hooks[ev] {
			n++
		}
	}
	switch n {
	case 0:
		return kb.CaptureManual
	case len(claudeCaptureEvents):
		return kb.CaptureFull
	}
	return "partial"
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// fileState compares a file kb writes whole with what it would write now.
func fileState(path, want string) string {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return TemplateMissing
	case err != nil:
		return TemplateUnreadable
	case string(data) != want:
		return TemplateDrifted
	}
	return TemplateCurrent
}

// readBlock returns the inside of a file's kb managed block.
func readBlock(path string) (inner, text string, state string) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", "", TemplateMissing
	case err != nil:
		return "", "", TemplateUnreadable
	}
	text = string(data)
	i := strings.Index(text, mdBegin)
	if i < 0 {
		return "", text, TemplateMissing
	}
	rest := text[i+len(mdBegin):]
	j := strings.Index(rest, mdEnd)
	if j < 0 {
		return "", text, TemplateDrifted
	}
	return strings.TrimPrefix(rest[:j], "\n"), text, ""
}

// blockState compares an AGENTS.md-style managed block with what kb would
// write there now. A block another hub wrote is foreign.
func blockState(s *kb.Store, path, want string) string {
	inner, text, st := readBlock(path)
	switch {
	case st != "":
		return st
	case !ownedHere(s, text):
		return TemplateForeign
	case inner != strings.TrimRight(want, "\n")+"\n":
		return TemplateDrifted
	}
	return TemplateCurrent
}

// pointerState checks the CLAUDE.md block: it imports a POINTER.md, and the
// file it imports says which knowledge base it is for.
func pointerState(s *kb.Store, claudeMD string) string {
	inner, _, st := readBlock(claudeMD)
	if st != "" {
		return st
	}
	ref := strings.TrimSpace(inner)
	if !strings.HasPrefix(ref, "@") || !strings.HasSuffix(ref, "POINTER.md") || strings.Contains(ref, "\n") {
		return TemplateDrifted
	}
	p := strings.TrimPrefix(ref, "@")
	switch {
	case strings.HasPrefix(p, "~/"):
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		p = filepath.Join(filepath.Dir(claudeMD), p)
	}
	// Compared by its directory: the file itself may be missing, and a
	// missing file's path cannot be resolved.
	if filepath.Base(p) != "POINTER.md" || kb.RealPath(filepath.Dir(p)) != kb.RealPath(s.Dir) {
		return TemplateForeign
	}
	// The import works only if the file it names is there, and says what
	// this kb would write.
	return fileState(p, Pointer())
}

// hasBlock reports whether a file holds a kb managed block.
func hasBlock(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(data), mdBegin)
}

// ownedHere reports whether a managed block was written for this store: a
// hub marks its blocks; a repo bundle's blocks carry no marker.
func ownedHere(s *kb.Store, data string) bool {
	if s.Hub {
		return ownsBlock(s, data)
	}
	i := strings.Index(data, mdBegin)
	block := data[i:]
	if j := strings.Index(block, mdEnd); j >= 0 {
		block = block[:j]
	}
	return !strings.Contains(block, "<!-- kb:source ")
}

// installCmd is the command that (re)installs an agent at a scope.
func installCmd(agent, scope string) string {
	if scope == "user" {
		return "kb install " + agent + " --global"
	}
	return "cd " + kb.ShellPath(scope) + " && kb install " + agent + " --repo"
}

func display(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		for _, h := range []string{home, kb.RealPath(home)} {
			if rel, err := filepath.Rel(h, p); err == nil && !strings.HasPrefix(rel, "..") {
				return "~/" + filepath.ToSlash(rel)
			}
		}
	}
	return p
}

func subjectOf(agent, scope string) string {
	if scope == "user" {
		return agent + " (user-wide)"
	}
	return agent + " (" + display(scope) + ")"
}

func templateProblems(agent, scope string, ts []Template) []kb.Problem {
	var out []kb.Problem
	cmd := agent
	if agent == "claude-code" {
		cmd = "claude"
	}
	for _, t := range ts {
		var msg string
		switch t.State {
		case TemplateCurrent:
			continue
		case TemplateMissing:
			msg = t.Kind + " " + display(t.Path) + " is missing"
		case TemplateDrifted:
			msg = t.Kind + " " + display(t.Path) + " differs from what this kb writes (edited, or written by another version)"
		case TemplateForeign:
			msg = t.Kind + " " + display(t.Path) + " was written for another knowledge base, so the agent follows that one"
		case TemplateUnreadable:
			msg = t.Kind + " " + display(t.Path) + " cannot be read"
		}
		out = append(out, kb.Problem{Area: "agent", Subject: subjectOf(agent, scope), Message: msg, Fix: installCmd(cmd, scope) + " (rewrites it)"})
	}
	return out
}

// --- Claude Code ---

// claudeRepoSettings are the project settings files a session started in
// repo reads; kb writes the first.
func claudeRepoSettings(repo string) []string {
	return []string{filepath.Join(repo, ".claude", "settings.json"), filepath.Join(repo, ".claude", "settings.local.json")}
}

func diagnoseClaude(s *kb.Store) AgentHealth {
	a := AgentHealth{Agent: "claude-code", Hooks: []string{}, Installations: []Installation{}}
	rec := s.LoadInstall()
	repo := repoRoot(s)
	userSettings := filepath.Join(claudeDir(), "settings.json")

	// What a session started here gets, after Claude Code's settings
	// precedence: hooks merge across levels, and disableAllHooks or
	// allowManagedHooksOnly can turn them off.
	here, err := os.Getwd()
	if err != nil {
		here = repo
	}
	eff := EffectiveClaudeHooks(here)
	a.Hooks = sortedKeys(eff.Hooks)
	a.Capture = captureOf(eff.Hooks)
	a.HooksOff = eff.Off
	if eff.Off != "" && len(eff.Configured) > 0 {
		a.Problems = append(a.Problems, kb.Problem{Area: "agent", Subject: "claude-code",
			Message: strings.Join(eff.Suppressed(), ", ") + " configured, but " + eff.Off + missingEffect(eff.Suppressed()),
			Fix:     eff.Fix})
	}

	// Recorded installations, and unrecorded ones kb's files show.
	scopes := sortedScopes(rec.Claude)
	if rec.Claude["user"] == nil && claudeTraces(userSettings, filepath.Join(claudeDir(), "CLAUDE.md")) {
		scopes = append([]string{"user"}, scopes...)
	}
	if repo != "" && rec.Claude[repo] == nil && claudeTraces(claudeRepoSettings(repo)[0], filepath.Join(repo, "CLAUDE.md")) {
		scopes = append(scopes, repo)
	}
	for _, scope := range scopes {
		in, p := claudeInstallation(s, scope, rec.Claude[scope])
		a.Installations = append(a.Installations, in)
		a.Problems = append(a.Problems, p...)
	}
	a.Installed = len(a.Installations) > 0
	return a
}

// claudeTraces reports whether kb left anything in a Claude Code
// configuration: a kb hook (or a settings file that cannot be checked),
// the skill, or the CLAUDE.md block.
func claudeTraces(settings, claudeMD string) bool {
	hs, err := kbHooks(settings)
	return err != nil || len(hs) > 0 || fileExists(filepath.Join(filepath.Dir(settings), "skills", "kb", "SKILL.md")) || hasBlock(claudeMD)
}

// sortedScopes orders installation scopes: user-wide first, then
// repositories by path.
func sortedScopes[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == "user") != (keys[j] == "user") {
			return keys[i] == "user"
		}
		return keys[i] < keys[j]
	})
	return keys
}

func claudeInstallation(s *kb.Store, scope string, rec *kb.ClaudeInstall) (Installation, []kb.Problem) {
	subject := subjectOf("claude-code", scope)
	global := scope == "user"
	in := Installation{Scope: scope, Recorded: rec != nil, Templates: []Template{}}
	config := filepath.Join(claudeDir(), "settings.json")
	if !global {
		config = claudeRepoSettings(scope)[0]
	}
	// The pointer says which knowledge base the installation is for. Only
	// an installation of this directory has one to judge: another
	// repository's points at its own bundle.
	pointer := ""
	switch {
	case global:
		pointer = filepath.Join(claudeDir(), "CLAUDE.md")
	case scope == repoRoot(s):
		pointer = filepath.Join(scope, "CLAUDE.md")
	}
	pstate := ""
	if pointer != "" {
		pstate = pointerState(s, pointer)
	}
	in.ForThisStore = rec != nil || pstate == TemplateCurrent || (pstate != TemplateForeign && natural(s, scope))

	var probs []kb.Problem
	if rec != nil {
		in.RecordedCapture = rec.Capture
		if rec.Settings != "" {
			if global && filepath.Clean(rec.Settings) != filepath.Clean(config) {
				probs = append(probs, kb.Problem{Area: "agent", Subject: subject,
					Message: "the install was recorded for " + display(rec.Settings) + ", but a session started here reads " + display(config) + " (CLAUDE_CONFIG_DIR)",
					Fix:     installCmd("claude", scope) + " (installs into the configuration directory in effect)"})
			}
			config = rec.Settings
		}
	}
	in.Config = config
	present, err := kbHooks(config)
	if err != nil {
		probs = append(probs, kb.Problem{Area: "agent", Subject: subject, Message: display(config) + " cannot be read as JSON (" + err.Error() + "): Claude Code may ignore it, and its kb hooks cannot be checked",
			Fix: "fix the JSON in " + display(config) + ", then " + installCmd("claude", scope)})
		present = map[string]bool{}
	}
	in.Hooks = sortedKeys(present)
	in.Capture = captureOf(present)
	if rec != nil {
		want, _ := claudeHookPlan(rec)
		expected := map[string]bool{}
		for _, sp := range want {
			expected[hookName(sp)] = true
		}
		in.ExpectedHooks = sortedKeys(expected)
		for h := range expected {
			if !present[h] {
				in.MissingHooks = append(in.MissingHooks, h)
			}
		}
		for h := range present {
			if !expected[h] {
				in.UnexpectedHooks = append(in.UnexpectedHooks, h)
			}
		}
		sort.Strings(in.MissingHooks)
		sort.Strings(in.UnexpectedHooks)
		if len(in.MissingHooks) > 0 && err == nil {
			probs = append(probs, kb.Problem{Area: "agent", Subject: subject,
				Message: strings.Join(in.MissingHooks, ", ") + " recorded by 'kb install' but missing from " + display(config) + missingEffect(in.MissingHooks),
				Fix:     installCmd("claude", scope) + " (keeps the recorded choices)"})
		}
		if len(in.UnexpectedHooks) > 0 {
			msg := strings.Join(in.UnexpectedHooks, ", ") + " present in " + display(config) + " although the recorded choices leave them out"
			fix := installCmd("claude", scope) + " (removes them)"
			if rec.Capture == kb.CaptureManual && in.Capture != kb.CaptureManual {
				msg += ": capture is recorded as manual, but these hooks capture sessions"
				fix = installCmd("claude", scope) + " --capture manual (removes them), or --capture full to keep capturing"
			}
			probs = append(probs, kb.Problem{Area: "agent", Subject: subject, Message: msg, Fix: fix})
		}
	} else if in.ForThisStore {
		switch {
		case len(present) > 0 || err != nil:
			probs = append(probs, kb.Problem{Area: "agent", Subject: subject,
				Message: "installed without a record of its choices (by an older kb or by hand): a bare 'kb install claude' assumes full capture",
				Fix:     installCmd("claude", scope) + " --capture " + recordCapture(in.Capture) + " (records the mode it has now)"})
		default:
			probs = append(probs, kb.Problem{Area: "agent", Subject: subject,
				Message: "installed without kb's hooks (pointer and skill only): sessions get no rules when they start, and nothing is captured",
				Fix:     installCmd("claude", scope) + " --capture manual (rule delivery only), or --capture full (also capture)"})
		}
	}

	in.Templates = append(in.Templates, Template{Kind: "skill", Path: filepath.Join(filepath.Dir(config), "skills", "kb", "SKILL.md")})
	in.Templates[0].State = fileState(in.Templates[0].Path, Skill())
	if pointer != "" {
		in.Templates = append(in.Templates, Template{Kind: "pointer", Path: pointer, State: pstate})
	}
	if global && rec != nil && rec.NativeRules != "" && s.Hub {
		in.Templates = append(in.Templates, Template{Kind: "rules-file", Path: rec.NativeRules, State: nativeRulesState(s, rec.NativeRules)})
	}
	if !in.ForThisStore {
		return in, nil
	}
	return in, append(probs, templateProblems("claude-code", scope, in.Templates)...)
}

// recordCapture is the --capture value that keeps a capture mode.
func recordCapture(mode string) string {
	if mode == kb.CaptureManual {
		return kb.CaptureManual
	}
	return kb.CaptureFull
}

// missingEffect says what a session loses without these hooks.
func missingEffect(missing []string) string {
	var effects []string
	seen := map[string]bool{}
	for _, h := range missing {
		var e string
		switch h {
		case "SessionStart":
			e = "sessions start without kb's rules"
		case "SubagentStart":
			e = "subagents start without kb's rules"
		case "PreCompact":
			e = "nothing is captured before a compaction"
		case "SessionEnd":
			e = "sessions and Claude's memory are not captured when they end"
		case "PostCompact":
			e = "compaction summaries are not captured"
		case "PreToolUse":
			e = "changed rules are not re-delivered"
		default:
			e = "file context is not handed over"
		}
		if !seen[e] {
			seen[e] = true
			effects = append(effects, e)
		}
	}
	return ": " + strings.Join(effects, "; ")
}

// nativeRulesState compares the managed rules file with what the rules
// now call for (no file when no global rule applies everywhere).
func nativeRulesState(s *kb.Store, path string) string {
	want := nativeRulesBlock(s)
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && want == "":
		return TemplateCurrent
	case errors.Is(err, fs.ErrNotExist):
		return TemplateMissing
	case err != nil:
		return TemplateUnreadable
	case !strings.Contains(string(data), mdBegin) || !ownsBlock(s, string(data)):
		return TemplateForeign
	case string(data) != want:
		return TemplateDrifted
	}
	return TemplateCurrent
}

// --- agents kb installs no hooks for ---

type place struct {
	scope, instructions, skill, skillText string
}

// pointerInstallations reports the AGENTS.md-style files kb writes the
// pointer (and global rules) into for an agent, and its skill file. An
// installation is listed when either is there.
func pointerInstallations(s *kb.Store, agent string, places []place) AgentHealth {
	a := AgentHealth{Agent: agent, Capture: kb.CaptureManual, Hooks: []string{}, Installations: []Installation{}}
	for _, pl := range places {
		var ts []Template
		found, foreign := false, false
		if pl.instructions != "" {
			found = found || hasBlock(pl.instructions)
			st := blockState(s, pl.instructions, blockContent(s, true))
			foreign = st == TemplateForeign
			ts = append(ts, Template{Kind: "instructions", Path: pl.instructions, State: st})
		}
		if pl.skill != "" {
			found = found || fileExists(pl.skill)
			ts = append(ts, Template{Kind: "skill", Path: pl.skill, State: fileState(pl.skill, pl.skillText)})
		}
		if !found {
			continue
		}
		in := Installation{Scope: pl.scope, Capture: kb.CaptureManual, Templates: ts,
			ForThisStore: (pl.instructions != "" && hasBlock(pl.instructions) && !foreign) || (!foreign && natural(s, pl.scope))}
		a.Installations = append(a.Installations, in)
		if in.ForThisStore {
			a.Problems = append(a.Problems, templateProblems(agent, pl.scope, ts)...)
		}
	}
	a.Installed = len(a.Installations) > 0
	return a
}

func diagnoseCodex(s *kb.Store) AgentHealth {
	places := []place{{scope: "user", instructions: filepath.Join(codexDir(), "AGENTS.md"), skill: filepath.Join(codexDir(), "skills", "kb", "SKILL.md"), skillText: Skill()}}
	if repo := repoRoot(s); repo != "" {
		places = append(places, place{scope: repo, instructions: filepath.Join(repo, "AGENTS.md"), skill: filepath.Join(repo, ".codex", "skills", "kb", "SKILL.md"), skillText: Skill()})
	}
	return pointerInstallations(s, "codex", places)
}

func diagnoseAntigravity(s *kb.Store) AgentHealth {
	places := []place{{scope: "user", instructions: filepath.Join(geminiDir(), "GEMINI.md")}}
	if repo := repoRoot(s); repo != "" {
		places = append(places, place{scope: repo, instructions: filepath.Join(repo, "AGENTS.md")})
	}
	return pointerInstallations(s, "antigravity", places)
}

// diagnoseHermes checks the default skills directory; one given with
// --skills-dir is not recorded, so it cannot be found again.
func diagnoseHermes(s *kb.Store) AgentHealth {
	home, _ := os.UserHomeDir()
	return pointerInstallations(s, "hermes", []place{{scope: "user", skill: filepath.Join(home, ".hermes", "skills", "kb", "SKILL.md"), skillText: hermesSkillTmpl}})
}

// --- Claude Code's settings precedence ---

// ManagedSettingsDir is where Claude Code's managed settings file and its
// drop-in directory live on this system. A variable so tests can move it.
var ManagedSettingsDir = func() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/ClaudeCode"
	case "windows":
		return `C:\Program Files\ClaudeCode`
	}
	return "/etc/claude-code"
}

// settingsLayer is one Claude Code settings file, read for what decides
// which kb hooks run.
type settingsLayer struct {
	path    string
	managed bool
	hooks   map[string]bool
	disable *bool // disableAllHooks, when the file sets it
	only    *bool // allowManagedHooksOnly, when a managed file sets it
}

// claudeLayers are the settings files a session started in dir reads,
// lowest precedence first: user, project, local, then managed settings and
// their drop-ins (Claude Code's own order). Files that do not exist or
// cannot be parsed are left out: Claude Code cannot use them either.
func claudeLayers(dir string) []settingsLayer {
	type file struct {
		path    string
		managed bool
	}
	files := []file{{filepath.Join(claudeDir(), "settings.json"), false}}
	if dir != "" {
		shared, locals := projectSettings(dir)
		files = append(files, file{shared, false})
		for _, l := range locals {
			files = append(files, file{l, false})
		}
	}
	managed := ManagedSettingsDir()
	// The drop-ins merge after managed-settings.json, in alphabetical
	// order; hidden files and files not ending in .json are ignored.
	var drop []string
	entries, _ := os.ReadDir(filepath.Join(managed, "managed-settings.d"))
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".json") {
			drop = append(drop, filepath.Join(managed, "managed-settings.d", e.Name()))
		}
	}
	sort.Strings(drop)
	for _, f := range append([]string{filepath.Join(managed, "managed-settings.json")}, drop...) {
		files = append(files, file{f, true})
	}
	var out []settingsLayer
	for _, f := range files {
		data, err := os.ReadFile(f.path)
		if err != nil {
			continue
		}
		var root map[string]any
		if json.Unmarshal(data, &root) != nil {
			continue
		}
		hooks, _ := kbHooks(f.path)
		l := settingsLayer{path: f.path, managed: f.managed, hooks: hooks}
		if v, ok := root["disableAllHooks"].(bool); ok {
			l.disable = &v
		}
		if v, ok := root["allowManagedHooksOnly"].(bool); ok && f.managed {
			l.only = &v
		}
		out = append(out, l)
	}
	return out
}

// projectSettings are the project settings files a session started in dir
// reads, as Claude Code's settings documentation describes them. The shared
// .claude/settings.json is read from the start directory only. The local
// file is read at the repository root (in a linked worktree, the main
// checkout's root), lower in precedence an older local file left in the
// start directory too; it stays with the shared file outside a git
// repository, when the root is the home directory, on Windows, or when the
// root, its .git or its .claude is not the user's own.
func projectSettings(dir string) (shared string, locals []string) {
	shared = filepath.Join(dir, ".claude", "settings.json")
	start := filepath.Join(dir, ".claude", "settings.local.json")
	root := localSettingsRoot(dir)
	if root == "" || kb.RealPath(root) == kb.RealPath(dir) {
		return shared, []string{start}
	}
	return shared, []string{start, filepath.Join(root, ".claude", "settings.local.json")}
}

// localSettingsRoot is where Claude Code keeps the local settings file of a
// session started in dir: "" when it stays in dir.
func localSettingsRoot(dir string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	// One git call for both: this runs once per session directory.
	out, err := kb.Git(dir, "rev-parse", "--show-toplevel", "--git-common-dir")
	lines := strings.Split(out, "\n")
	if err != nil || len(lines) != 2 || lines[0] == "" {
		return ""
	}
	root := lines[0]
	// A linked worktree's common git directory is the main checkout's .git.
	if common := lines[1]; common != "" {
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		if filepath.Base(common) == ".git" {
			root = filepath.Dir(common)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && kb.RealPath(home) == kb.RealPath(root) {
		return ""
	}
	for _, p := range []string{root, filepath.Join(root, ".git"), filepath.Join(root, ".claude")} {
		if !ownedByUser(p) {
			return ""
		}
	}
	return root
}

// ClaudeHooks is what decides which kb hooks a Claude Code session runs.
type ClaudeHooks struct {
	Hooks      map[string]bool // kb hook events that run
	Configured map[string]bool // kb hook events in some settings file
	Off        string          // what turns configured hooks off ("" when nothing does)
	Fix        string          // what turns them back on
}

// EffectiveClaudeHooks applies Claude Code's settings precedence to the kb
// hooks of a session started in dir ("" for user and managed settings
// only): hooks merge across levels; disableAllHooks takes the value
// of the highest-precedence file that sets it, but set below managed
// settings it cannot turn off managed hooks; managed allowManagedHooksOnly
// turns off every other hook. Settings a file cannot hold (an MDM profile,
// the Windows registry, server-managed settings, --settings) are not seen.
func EffectiveClaudeHooks(dir string) ClaudeHooks {
	h := ClaudeHooks{Hooks: map[string]bool{}, Configured: map[string]bool{}}
	// Both settings are scalars: the last file that sets one decides, so a
	// later managed drop-in's false clears an earlier true.
	var disable, managedDisable, onlyBy *settingsLayer
	layers := claudeLayers(dir)
	for i := range layers {
		l := &layers[i]
		for ev := range l.hooks {
			h.Configured[ev] = true
		}
		if l.disable != nil {
			disable = l
			if l.managed {
				managedDisable = l
			}
		}
		if l.only != nil {
			onlyBy = l
		}
	}
	only := ""
	if onlyBy != nil && *onlyBy.only {
		only = onlyBy.path
	}
	userOff := disable != nil && *disable.disable
	managedOff := managedDisable != nil && *managedDisable.disable
	for _, l := range layers {
		switch {
		case managedOff:
		case l.managed:
			for ev := range l.hooks {
				h.Hooks[ev] = true
			}
		case userOff || only != "":
		default:
			for ev := range l.hooks {
				h.Hooks[ev] = true
			}
		}
	}
	switch {
	case managedOff:
		h.Off, h.Fix = "disableAllHooks is true in "+display(managedDisable.path)+" (managed settings)", "ask whoever manages "+display(managedDisable.path)+" (managed settings) to allow hooks"
	case userOff:
		h.Off, h.Fix = "disableAllHooks is true in "+display(disable.path), "remove disableAllHooks from "+display(disable.path)+" (or set it to false)"
	case only != "":
		h.Off, h.Fix = "allowManagedHooksOnly is true in "+display(only)+" (managed settings)", "ask whoever manages "+display(only)+" to allow these hooks, or to install kb's hooks in managed settings"
	}
	if h.Off != "" && len(h.Suppressed()) == 0 {
		h.Off, h.Fix = "", "" // nothing kb configured is turned off
	}
	return h
}

// Suppressed lists the kb hooks configured somewhere that do not run.
func (h ClaudeHooks) Suppressed() []string {
	var out []string
	for _, ev := range sortedKeys(h.Configured) {
		if !h.Hooks[ev] {
			out = append(out, ev)
		}
	}
	return out
}
