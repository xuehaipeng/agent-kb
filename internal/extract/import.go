package extract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xuehaipeng/agent-kb/internal/kb"
	"github.com/xuehaipeng/agent-kb/internal/okf"
)

// Whole-file sources: what agents saved on purpose (memory files) and what
// the user wrote for one agent (rule files). Unlike transcripts, these are
// already distilled and their author is known, so imported entries are
// recorded as verified by the source agent, with the file as evidence.
const (
	KindMemory = "memory"
	KindRules  = "rules"

	maxImportBytes      = 200 << 10
	maxMemoryClaims     = 15
	maxRuleClaims       = 30
	minImportContentLen = 40
)

// FileSource is one memory or rule file.
type FileSource struct {
	Path    string
	Kind    string   // KindMemory | KindRules
	Agent   kb.Actor // whose memory, or which agent the rule file was written for
	Project string   // default target: "" = current project, "global" = shared
	Content string   // when set, import this part of the file instead of all of it
	// Prepared: Content is the file as its agent loads it (frontmatter and
	// comments removed, imports expanded), even when that leaves nothing.
	Prepared bool
	// Applies makes every rule from this file conditional on matching files.
	Applies *okf.Applicability
	// Unsupported: the file has a condition kb cannot reproduce, so nothing
	// is imported from it. It is still a source: rules it gave earlier,
	// when it had no such condition, must not go on applying more widely
	// than the file now says.
	Unsupported string
	// StateKey records the import under this key instead of the file's
	// path: for a unit that can sit in several files over time (one Codex
	// session, whose summary moves between memory stores).
	StateKey string
	// Date is the revision date the source records about itself, when it
	// has one (a Codex summary's updated_at); otherwise the file's
	// modification time is used.
	Date time.Time
	// Session is the session the source says it came from (lineage).
	Session string
	// Owned: Project is where the source itself belongs (the repository a
	// session ran in), not a default. Every entry goes there, and the model
	// is not offered another project.
	Owned bool
}

// key names where a source's import is recorded.
func (src FileSource) key() (string, error) {
	if src.StateKey != "" {
		return src.StateKey, nil
	}
	return filepath.Abs(src.Path)
}

// ImportOptions controls an import run.
type ImportOptions struct {
	Command  []string // override extractor command
	DryRun   bool     // print the prompt instead of calling the model
	Force    bool     // re-import even if the file is unchanged
	Projects []string // hub: only import what belongs to these projects
	Out      io.Writer
	// Accept settles the import conflicts named, after a merge by hand: a
	// memory directory (its blocked move to another project, and every
	// conflict in it) or an entry id (the conflict of its source). The
	// entries as they are now become the baseline for their sources.
	// Nothing else is settled: one scan covers every project.
	Accept []string
	// Plan: run the Claude memory scan as a plan (PlanClaudeMemory) and
	// collect its decisions here.
	Plan *MemoryPlan
	// Settings names extra Claude Code settings files to read for a memory
	// directory override (what a session got through --settings).
	Settings []string
}

// acceptsDir reports whether a memory directory was named to accept.
func (o ImportOptions) acceptsDir(dir string) bool {
	for _, v := range o.Accept {
		if d := expandHome(v); isDir(d) {
			if abs, err := filepath.Abs(d); err == nil && kb.RealPath(abs) == kb.RealPath(dir) {
				return true
			}
		}
	}
	return false
}

// accepts reports whether the conflict of the source of entry, in dir, was
// named to accept: by its entry id or by its directory.
func (o ImportOptions) accepts(dir, entry string) bool {
	for _, v := range o.Accept {
		if entry != "" && v == entry {
			return true
		}
	}
	return o.acceptsDir(dir)
}

func (o ImportOptions) wants(project string) bool {
	if len(o.Projects) == 0 {
		return true
	}
	for _, p := range o.Projects {
		if p == project {
			return true
		}
	}
	return false
}

// skipUnchanged: the file's content was imported already.
const skipUnchanged = "unchanged since last import"

var kbBlockRe = regexp.MustCompile(`(?s)<!-- kb:begin.*?<!-- kb:end -->\n?`)

// ImportFile turns a memory or rule file into knowledge entries.
func ImportFile(s *kb.Store, src FileSource, o ImportOptions) (*Result, error) {
	res := &Result{}
	if src.Unsupported != "" {
		res.Skipped = "not imported"
		if o.DryRun {
			return res, nil
		}
		retired, err := retireFrom(s, src, o)
		res.Retired = retired
		if err != nil {
			return res, err
		}
		if key, kerr := src.key(); kerr == nil {
			res.Reimport = forgetDependents(s, retired, key)
		}
		// What was last imported from this file no longer stands. Forget
		// it, so that the file is imported again when it is supported
		// again, even with exactly the content it had before.
		if key, kerr := src.key(); kerr == nil && loadState(s, key).Hash != "" {
			return res, saveHash(s, key, "")
		}
		return res, nil
	}
	// The whole file, always: what is hashed is what the file says, so a
	// change anywhere in it is seen, however long the file is.
	p, err := planFile(s, src, o)
	if err != nil {
		return nil, err
	}
	content, hash, key, st := p.content, p.hash, p.key, p.st
	// The source's own date, not the time of this import: the date it
	// records about itself, or else its modification time.
	sourceDate, basis := src.Date.UTC(), kb.BasisSourceUpdatedAt
	if src.Date.IsZero() {
		sourceDate, basis = time.Time{}, kb.BasisSourceMtime
		if st, err := os.Stat(src.Path); err == nil {
			sourceDate = st.ModTime().UTC()
		}
	}
	// A project-filtered run only takes part of the file, so it neither
	// skips on, nor records, the content hash.
	filtered := len(o.Projects) > 0
	if p.decision == FileUnchanged {
		res.Skipped = skipUnchanged
		return res, nil
	}
	if filtered && src.Project != "" && src.Project != kb.GlobalProject && !o.wants(src.Project) {
		res.Skipped = "not in the selected projects"
		return res, nil
	}
	srcID := sourceID(src)
	minLen := minImportContentLen
	if src.Prepared {
		// Frontmatter and comments are already gone: a one-line rule file
		// is a whole rule, not noise.
		minLen = 10
	}
	if len(content) < minLen {
		// An emptied file states no rules and no condition. The rules it
		// gave earlier keep the condition they have: taking "no condition"
		// from a file with nothing in it would make them apply everywhere.
		res.Skipped = "nothing to import"
		if !o.DryRun {
			return res, saveHash(s, key, hash)
		}
		return res, nil
	}
	// One import sends a file whole or not at all. Cutting it would import
	// part of it as if it were all of it, and nothing would say what was
	// left out. A file too large is pending: it is reported on every scan,
	// and what was imported from it earlier stays as it is.
	if len(content) > maxImportBytes {
		res.TooLarge = true
		res.Skipped = fmt.Sprintf("too large to send: %d KiB, more than the %d KiB one import takes; nothing was sent, and it stays pending until it is smaller", (len(content)+1023)>>10, maxImportBytes>>10)
		switch st.TooLarge {
		case "":
		case hash:
			res.Skipped += "; unchanged since the last scan"
		default:
			res.Skipped += "; changed since the last scan"
		}
		if o.DryRun || filtered {
			return res, nil
		}
		return res, saveTooLarge(s, key, hash)
	}
	// Rules this file gave earlier under another condition than it has now.
	// A changed condition applies to what the file still states, and only
	// to that: a rule the file no longer contains keeps the condition it
	// has, so dropping a file's condition while replacing its text cannot
	// turn the old, narrower rule into one that applies everywhere. Which
	// rules it still states is known once the model has read the file, so
	// they are named in the prompt and matched against what comes back.
	var moved []*kb.Node
	if src.Kind == KindRules {
		own, err := rulesFrom(s, src, o)
		if err != nil {
			return nil, err
		}
		for _, n := range own {
			if !kb.SameApplies(n.Meta().AppliesTo, src.Applies) {
				moved = append(moved, n)
			}
		}
	}
	prompt := importPrompt(s, src, content, moved)
	if filtered {
		prompt = strings.Replace(prompt, "\nFile ", fmt.Sprintf("\nOnly extract notes about these projects: %s. Ignore everything else.\n\nFile ", strings.Join(o.Projects, ", ")), 1)
	}
	if o.DryRun {
		res.Prompt = prompt
		return res, nil
	}
	cmd := o.Command
	if len(cmd) == 0 {
		cmd = s.Cfg.Extract.Commands[src.Kind]
	}
	if len(cmd) == 0 {
		cmd = s.Cfg.Extract.Commands["text"]
	}
	if len(cmd) == 0 {
		return nil, fmt.Errorf("no extractor command (set extract.commands.%s or .text in kb.yaml)", src.Kind)
	}
	out, err := runModel(cmd, prompt, time.Duration(s.Cfg.Extract.TimeoutSec)*time.Second)
	if err != nil {
		return nil, err
	}
	claims, err := ParseClaims(out)
	if err != nil {
		return nil, err
	}
	limit := maxMemoryClaims
	if src.Kind == KindRules {
		limit = maxRuleClaims
	}
	if len(claims) > limit {
		claims = claims[:limit]
	}
	known := s.ProjectFiles()
	evidence := fmt.Sprintf("saved in %s's memory (%s)", src.Agent.Producer, displayPath(src.Path))
	if src.Kind == KindRules {
		evidence = fmt.Sprintf("user rule written for %s in %s", src.Agent.Producer, displayPath(src.Path))
	}
	var reliesOn []string // entries that already say what this file says
	for _, c := range claims {
		project := src.Project
		if s.Hub && !src.Owned {
			if p := strings.TrimSpace(c.Project); p == kb.GlobalProject {
				project = p
			} else if _, ok := known[p]; ok && p != "" {
				project = p
			}
			if project == "" && s.Project == "" {
				project = kb.GlobalProject
			}
		}
		if filtered && !o.wants(projectOr(s, project)) {
			continue
		}
		typ := c.Type
		if src.Kind == KindRules || typ == "" {
			typ = "convention"
		}
		in := kb.AddInput{
			Type: typ, Title: c.Title, Description: c.Description, Body: strings.TrimSpace(c.Body),
			Tags: c.Tags, Resources: c.Resources, Project: project, Actor: src.Agent,
			Evidence: evidence, NoDocCheck: src.Kind == KindRules, AppliesTo: src.Applies,
			// The default project comes from a real repository (or is global).
			NewProject: project == src.Project,
			Sources: []okf.Source{{ID: srcID, Resource: displayPath(src.Path), Author: src.Agent.String(),
				LastModified: sourceDate.Format(time.RFC3339), IngestedAt: s.Now().UTC().Format(time.RFC3339), Session: src.Session}},
			// Ingested, not checked against the code now: no commit, and the
			// deadline counts from the file's own date.
			SourceOnly: true, SourceDate: sourceDate, SourceDateBasis: basis,
		}
		if in.Description == "" {
			in.Description = c.Title
		}
		if in.Body != "" {
			in.Body += fmt.Sprintf(" [^%s]", srcID)
		} else {
			in.Body = in.Description + fmt.Sprintf(" [^%s]", srcID)
		}
		// The file still states a rule it gave earlier: that rule takes
		// the file's present condition, and nothing new is added for it.
		if n := stillStated(moved, in.Title+" "+in.Description); n != nil {
			if err := rescope(s, src, n, sourceDate); err != nil {
				return nil, err
			}
			res.Dupes++
			res.Rescoped = append(res.Rescoped, n.ID)
			var rest []*kb.Node
			for _, m := range moved {
				if m != n {
					rest = append(rest, m)
				}
			}
			moved = rest
			continue
		}
		if src.Kind == KindMemory {
			if ms := s.DocCoverage(projectOr(s, project), c.Title+" "+c.Description); len(ms) > 0 && ms[0].Coverage >= kb.DocWarnCoverage {
				res.Documented++
				if o.Out != nil {
					fmt.Fprintf(o.Out, "skip %q: already documented in %s\n", c.Title, ms[0].Section.Ref())
				}
				continue
			}
		}
		r, err := s.Add(in)
		var dup *kb.DuplicateError
		var documented *kb.DocCoveredError
		switch {
		case errors.As(err, &dup):
			res.Dupes++
			reliesOn = append(reliesOn, dup.Match.ID)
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
	// Files that relied on a rule this file just re-scoped state it too,
	// perhaps for other files: they are read again.
	res.Reimport = forgetDependents(s, res.Rescoped, key)
	if filtered {
		return res, nil
	}
	return res, saveHash(s, key, hash, reliesOn...)
}

// importContent is what an import reads from a file: all of it, without
// kb's own managed blocks (pointer, delivered rules), which are never
// imported back.
// What a whole-file import decides first, before any model is called.
const (
	FileUnchanged = "unchanged" // imported before, as it is now: skipped
	FileImport    = "import"    // never imported
	FileChanged   = "changed"   // imported before, changed since
	FileTooLarge  = "too-large" // larger than one import sends: pending
)

// filePlan is the start of an import: what it reads, where its record is,
// and what it decides from them. ImportFile acts on it; kb doctor reports
// it.
type filePlan struct {
	content, hash, key string
	st                 state
	decision           string
}

func planFile(s *kb.Store, src FileSource, o ImportOptions) (filePlan, error) {
	content, hash, err := sourceContent(src)
	if err != nil {
		return filePlan{}, err
	}
	key, err := src.key()
	if err != nil {
		return filePlan{}, err
	}
	p := filePlan{content: content, hash: hash, key: key, st: loadState(s, key)}
	switch {
	case !o.Force && len(o.Projects) == 0 && p.st.Hash == hash:
		p.decision = FileUnchanged
	case len(content) > maxImportBytes:
		p.decision = FileTooLarge
	case p.st.Hash == "":
		p.decision = FileImport
	default:
		p.decision = FileChanged
	}
	return p, nil
}

// sourceContent is what an import of src reads, and the hash it records
// for it. kb doctor compares the same hash to tell a changed source.
func sourceContent(src FileSource) (content, hash string, err error) {
	data, err := os.ReadFile(src.Path)
	if err != nil {
		return "", "", err
	}
	if src.Content != "" || src.Prepared {
		data = []byte(src.Content)
	}
	content = importContent(data)
	return content, importHash(content, src.Applies), nil
}

func importContent(data []byte) string {
	return strings.TrimSpace(kbBlockRe.ReplaceAllString(string(data), ""))
}

// importHash identifies what an import took from a file: its content and,
// for a conditional rule file, the condition, which lives in frontmatter the
// content no longer has.
func importHash(content string, applies *okf.Applicability) string {
	if applies != nil && len(applies.Paths) > 0 {
		content += "\x00applies_to\x00" + applies.Base + "\x00" + applies.Origin + "\x00" + strings.Join(applies.Paths, "\x00")
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// sourceID names a file's kind and agent on the entries it gives.
func sourceID(src FileSource) string { return src.Kind + "-" + kb.Slugify(src.Agent.Producer) }

// rulesFrom lists the rules in force that a file gave earlier.
func rulesFrom(s *kb.Store, src FileSource, o ImportOptions) ([]*kb.Node, error) {
	nodes, err := s.Nodes()
	if err != nil {
		return nil, err
	}
	id, resource := sourceID(src), displayPath(src.Path)
	var out []*kb.Node
	for _, n := range nodes {
		if !s.Cfg.AlwaysOn(n.TypeKey) || s.Trust(n).State == kb.StateDeprecated {
			continue
		}
		if len(o.Projects) > 0 && !o.wants(n.Project) {
			continue
		}
		for _, from := range n.Meta().Sources {
			if from.ID == id && from.Resource == resource {
				out = append(out, n)
				break
			}
		}
	}
	return out, nil
}

// retireFrom retires the rules a file gave earlier, now that the file has
// a condition kb cannot reproduce. Keeping them would apply them where the
// file no longer says they apply; kb cannot narrow them the same way, so
// they stop being delivered. It returns the entries it retired.
func retireFrom(s *kb.Store, src FileSource, o ImportOptions) ([]string, error) {
	rules, err := rulesFrom(s, src, o)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range rules {
		reason := "its rule file (" + displayPath(src.Path) + ") now has a condition kb cannot reproduce: " + src.Unsupported
		if _, err := s.Deprecate(n.ID, reason, src.Agent); err != nil {
			return out, fmt.Errorf("%s: %w", n.ID, err)
		}
		out = append(out, n.ID)
	}
	return out, nil
}

// stillStated finds, among the rules a file gave earlier, the one a claim
// from the file as it is now restates.
func stillStated(earlier []*kb.Node, text string) *kb.Node {
	var best *kb.Node
	score := 0.85 // the same bar a duplicate has to pass
	for _, n := range earlier {
		m := n.Meta()
		if sim := kb.Similarity(text, m.Title+" "+m.Description); sim >= score {
			best, score = n, sim
		}
	}
	return best
}

// rescope gives a rule the condition its file has now.
func rescope(s *kb.Store, src FileSource, n *kb.Node, date time.Time) error {
	reason := "its rule file no longer limits it to particular files"
	if src.Applies != nil && len(src.Applies.Paths) > 0 {
		reason = "its rule file now applies " + kb.AppliesNote(src.Applies)
	}
	// The condition is the user's own, like the rule: a rule in force
	// stays in force instead of waiting for a confirmation. One that was
	// not trusted before is not confirmed by a change of its condition.
	evidence := ""
	if s.Trust(n).Trusted() {
		evidence = fmt.Sprintf("user rule written for %s in %s", src.Agent.Producer, displayPath(src.Path))
	}
	if _, _, err := s.Update(kb.UpdateInput{Ref: n.ID, Reason: reason, Actor: src.Agent, AppliesTo: src.Applies, SetAppliesTo: true, Evidence: evidence,
		SourceOnly: true, SourceDate: date, SourceDateBasis: kb.BasisSourceMtime}); err != nil {
		return fmt.Errorf("%s: %w", n.ID, err)
	}
	return nil
}

func projectOr(s *kb.Store, p string) string {
	if p == "" {
		return s.Project
	}
	return p
}

func importPrompt(s *kb.Store, src FileSource, content string, moved []*kb.Node) string {
	var b strings.Builder
	agent := src.Agent.Producer
	projectField := ""
	if s.Hub && !src.Owned {
		var ids []string
		for id := range s.ProjectFiles() {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		def := src.Project
		if def == "" {
			def = s.Project
		}
		if def == "" {
			def = kb.GlobalProject
		}
		projectField = fmt.Sprintf(`, "project": "<one of: %s; default %s>"`, strings.Join(append(ids, kb.GlobalProject), ", "), def)
	}
	switch src.Kind {
	case KindRules:
		fmt.Fprintf(&b, `These are instructions the user wrote for one coding agent (%s) in %s. The other agents (Claude Code, Codex, Hermes, Cursor, ...) never read this file. Split it into atomic rules that every coding agent should follow.

Return ONLY a JSON array (no prose, no code fence) of at most %d objects shaped like:
{"title": "the rule as an instruction, <= 100 chars", "description": "one line of context or the reason"%s}

- Keep only rules that apply to any coding agent; skip instructions about %s's own tools, UI, commands or file locations.
- Keep the user's intent and wording; never invent rules. Skip anything that is not an instruction.
- Do not repeat rules that already exist (listed below). Return [] if nothing qualifies.
`, agent, displayPath(src.Path), maxRuleClaims, projectField, agent)
		// A rule that exists for other files only does not cover this file.
		if src.Applies != nil && len(src.Applies.Paths) > 0 {
			fmt.Fprintf(&b, "- The rules in this file apply only %s. An existing rule marked for other files is not a repeat: return it for this file too.\n", kb.AppliesNote(src.Applies))
		} else {
			b.WriteString("- The rules in this file apply everywhere. An existing rule marked \"only ...\" covers those files alone and is not a repeat: return it.\n")
		}
	default:
		fmt.Fprintf(&b, `These are notes a coding agent (%s) saved in its private memory. The other agents (Claude Code, Codex, Hermes, Cursor, ...) cannot see them. Turn the durable, shareable ones into entries for the knowledge base all agents share.

Return ONLY a JSON array (no prose, no code fence) of at most %d objects shaped like:
{"type": "fact|learning|decision|convention", "title": "specific, <= 90 chars", "description": "one line", "body": "1-4 sentences with the specifics"%s, "tags": ["short"]}

- "convention" = a rule or preference the user wants followed (style, workflow, tools, how to communicate); phrase it as an instruction.
- Skip notes about a single finished task, anything only %s itself can use, the user's identity or contact details, and secrets.
- Do not restate what the repositories' docs already say or entries that already exist (titles below). Return [] if nothing qualifies.
`, agent, maxMemoryClaims, projectField, agent)
	}
	if titles := existingTitles(s, src.Kind == KindRules); len(titles) > 0 {
		b.WriteString("\nExisting entries:\n")
		for _, t := range titles {
			b.WriteString("- " + t + "\n")
		}
	}
	if len(moved) > 0 {
		// Without this the "do not repeat" rule above would hide exactly
		// the rules whose condition has to follow the file.
		b.WriteString("\nThis file gave these rules earlier, when it applied to other files than it does now. Return every one of them that the file still states, with its title unchanged; leave out the ones it no longer states:\n")
		for _, n := range moved {
			b.WriteString("- " + n.Meta().Title + "\n")
		}
	}
	fmt.Fprintf(&b, "\nFile %s:\n\n%s\n", displayPath(src.Path), content)
	return b.String()
}

func existingTitles(s *kb.Store, rulesOnly bool) []string {
	nodes, err := s.Nodes()
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range nodes {
		if n.TypeKey == "review" || (rulesOnly && !s.Cfg.AlwaysOn(n.TypeKey)) || s.Trust(n).State == kb.StateDeprecated {
			continue
		}
		title := n.Meta().Title
		if rulesOnly && kb.Conditional(n.Meta()) {
			title += " (only " + kb.AppliesNote(n.Meta().AppliesTo) + ")"
		}
		out = append(out, title)
	}
	sort.Strings(out)
	if len(out) > 150 {
		out = out[len(out)-150:]
	}
	return out
}

func saveHash(s *kb.Store, path, hash string, reliesOn ...string) error {
	p := statePath(s, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, _ := json.Marshal(state{Path: path, Hash: hash, Updated: time.Now().UTC().Format(time.RFC3339), ReliesOn: reliesOn})
	return os.WriteFile(p, data, 0o644)
}

// saveTooLarge records the content of a file found too large to send,
// keeping what was imported from it earlier.
func saveTooLarge(s *kb.Store, path, hash string) error {
	p := statePath(s, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	st := loadState(s, path)
	st.Path, st.TooLarge, st.Updated = path, hash, time.Now().UTC().Format(time.RFC3339)
	data, _ := json.Marshal(st)
	return os.WriteFile(p, data, 0o644)
}

// forgetDependents clears the saved import of every file that added nothing
// because one of the given entries already said it. Those entries have just
// been narrowed or retired for their own file's sake; the other files may
// still state the rule as before, and must be read again to keep it. It
// returns the files it cleared.
func forgetDependents(s *kb.Store, entries []string, self string) []string {
	if len(entries) == 0 {
		return nil
	}
	changed := map[string]bool{}
	for _, id := range entries {
		changed[id] = true
	}
	files, _ := filepath.Glob(s.LocalPath("extract", "*.json"))
	var out []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var st state
		if json.Unmarshal(data, &st) != nil || st.Path == "" || st.Path == self || st.Hash == "" {
			continue
		}
		for _, id := range st.ReliesOn {
			if changed[id] {
				if saveHash(s, st.Path, "") == nil {
					out = append(out, st.Path)
				}
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func displayPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return p
}

// --- locating agents' memory and rule files ---

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

func codexDir() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".codex")
}

// claudeProjectDirName mirrors how Claude Code names per-project folders
// under ~/.claude/projects: the cwd with every non-alphanumeric rune as '-'.
func claudeProjectDirName(path string) string {
	var b strings.Builder
	for _, r := range path {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// MemorySources finds the memory files of agents without a typed format:
// "hermes", "antigravity", or "all". They go through the model.
// Claude Code's auto memory (ImportClaudeMemory) and Codex's memory
// (ImportCodexMemory) have their own importers.
func MemorySources(s *kb.Store, which string) []FileSource {
	var out []FileSource
	add := func(glob string, agent kb.Actor, project string) {
		out = append(out, globFiles(glob, agent, project)...)
	}
	if which == "hermes" || which == "all" {
		for _, f := range []string{"MEMORY.md", "USER.md"} {
			add(filepath.Join(homeDir(), ".hermes", "memories", f), kb.Actor{Producer: "hermes"}, globalOrCurrent(s))
		}
	}
	if which == "antigravity" || which == "all" {
		add(filepath.Join(homeDir(), ".gemini", "antigravity", "knowledge", "*", "artifacts", "*.md"), kb.Actor{Producer: "antigravity"}, globalOrCurrent(s))
	}
	return out
}

// globFiles lists the regular files a pattern matches as memory sources.
func globFiles(glob string, agent kb.Actor, project string) []FileSource {
	var out []FileSource
	matches, _ := filepath.Glob(glob)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && !st.IsDir() {
			out = append(out, FileSource{Path: m, Kind: KindMemory, Agent: agent, Project: project})
		}
	}
	return out
}

// globalOrCurrent: cross-project memory goes to global in a hub (the model
// may route single entries to a project); in repo mode, to the bundle.
func globalOrCurrent(s *kb.Store) string {
	if s.Hub {
		return kb.GlobalProject
	}
	return ""
}

// ImportAll imports a list of sources and returns one report line each.
func ImportAll(s *kb.Store, srcs []FileSource, o ImportOptions) []string {
	var report []string
	again := map[string]bool{}
	for _, src := range srcs {
		report = append(report, importOne(s, src, o, again)...)
	}
	// A file read earlier in this run whose rules relied on an entry that a
	// later file narrowed or retired: read it again now, once.
	for _, src := range srcs {
		abs, err := src.key()
		if err != nil || !again[abs] || src.Unsupported != "" || loadState(s, abs).Hash != "" {
			continue
		}
		delete(again, abs)
		report = append(report, importOne(s, src, o, map[string]bool{})...)
	}
	if len(report) == 0 && len(srcs) == 0 {
		report = append(report, "no files found")
	}
	return report
}

// importOne imports one file and reports what happened. Files whose saved
// import it invalidated are added to again.
func importOne(s *kb.Store, src FileSource, o ImportOptions, again map[string]bool) []string {
	var report []string
	{
		label := displayPath(src.Path)
		r, err := ImportFile(s, src, o)
		if err == nil {
			for _, p := range r.Reimport {
				again[p] = true
			}
		}
		switch {
		case err != nil:
			report = append(report, fmt.Sprintf("%s: error: %v", label, err))
		case src.Unsupported != "":
			// Why it is not imported is already in the notes.
			if len(r.Retired) > 0 {
				report = append(report, fmt.Sprintf("%s: it can no longer be imported, so %d rule(s) it gave earlier were retired instead of staying in force more widely than the file says %v", label, len(r.Retired), r.Retired))
			}
		case r.Skipped != "":
			report = append(report, fmt.Sprintf("%s: skipped (%s)", label, r.Skipped))
		case o.DryRun:
			report = append(report, fmt.Sprintf("%s: would import (%d-char prompt)", label, len(r.Prompt)))
		default:
			report = append(report, fmt.Sprintf("%s: added %d, duplicates %d, already documented %d %v", label, len(r.Added), r.Dupes, r.Documented, r.Added))
		}
		if err == nil && len(r.Rescoped) > 0 {
			report = append(report, fmt.Sprintf("%s: its condition changed; %d rule(s) follow it %v", label, len(r.Rescoped), r.Rescoped))
		}
		if err == nil && len(r.Reimport) > 0 {
			var names []string
			for _, p := range r.Reimport {
				names = append(names, displayPath(p))
			}
			report = append(report, fmt.Sprintf("%s: %d other file(s) stated the same rule(s) and are read again so the rule stays where they apply it: %s", label, len(names), strings.Join(names, ", ")))
		}
	}
	return report
}
