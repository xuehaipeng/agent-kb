package kb

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// What 'kb doctor' reports about the store itself and how it is shared.
// Everything here is computed from local state: no fetch, no write.

// Problem is one thing a diagnosis found wrong, with the command that
// fixes it.
type Problem struct {
	Area    string `json:"area"`    // store | sync | agent | source
	Subject string `json:"subject"` // what it is about (an agent, a source, a file)
	Message string `json:"message"`
	Fix     string `json:"fix"` // the command that fixes it, or what to do when no command can
}

// ReadOnly reports whether the store was opened for a diagnosis.
func (s *Store) ReadOnly() bool { return s.readOnly }

// StoreInfo is the store a command in this directory uses.
type StoreInfo struct {
	Dir  string `json:"dir"`
	Mode string `json:"mode"` // hub | repo
	// Project is the current repository's project (hub), "" outside one.
	// A repo bundle has no projects: its scope is the repository.
	Project string `json:"project,omitempty"`
	// ProjectState: "exists", "new" (the first write creates it), or
	// "none" (no repository here, so only the global scope applies).
	ProjectState string `json:"project_state,omitempty"`
	CodeRoot     string `json:"code_root,omitempty"`
	// Executable is the 'kb' that hooks and scheduled scans run, as found
	// on this process's PATH ("" when none is).
	Executable string `json:"kb_executable"`
}

// Info describes the store.
func (s *Store) Info() StoreInfo {
	in := StoreInfo{Dir: s.Dir, Mode: "repo", CodeRoot: s.CodeRoot}
	if p, err := exec.LookPath("kb"); err == nil {
		in.Executable = p
	}
	if !s.Hub {
		return in
	}
	in.Mode, in.Project = "hub", s.Project
	switch _, ok := s.ProjectFiles()[s.Project]; {
	case s.Project == "":
		in.ProjectState = "none"
	case ok:
		in.ProjectState = "exists"
	default:
		in.ProjectState = "new"
	}
	return in
}

// Sync modes of a store.
const (
	SyncLocalOnly  = "local_only"      // in git, no remote: nothing leaves this machine
	SyncGit        = "git_synced"      // the branch tracks a remote branch
	SyncNoUpstream = "git_no_upstream" // a remote exists, but the branch tracks none of it
	SyncSnapshot   = "snapshot"        // not in git: a copy nothing updates
)

// SyncHealth is how the knowledge is shared, from local refs only: the
// remote is not contacted, so ahead and behind are as of the last fetch.
type SyncHealth struct {
	Mode     string `json:"mode"`
	GitTop   string `json:"git_top,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Remote   string `json:"remote,omitempty"` // the remote's name, never its URL
	Upstream string `json:"upstream,omitempty"`
	// Ahead and Behind count commits touching the knowledge directory that
	// are only local, or only in the remote-tracking branch.
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
	// Uncommitted counts changed or new knowledge files not yet committed.
	Uncommitted int `json:"uncommitted"`
	// LastFetch is when the remote-tracking refs were last updated ("" when
	// that is not known: a fresh clone, or never fetched).
	LastFetch string `json:"last_fetch,omitempty"`
	// LocalUpstream: the local branch this branch tracks instead of a
	// remote one (it shares nothing).
	LocalUpstream string `json:"local_upstream,omitempty"`
	// UntrackedFetch: a commit of the upstream branch that a fetch by URL
	// brought and the remote-tracking ref lacks. Ahead and behind are
	// counted against the tracking ref, so they leave it out.
	UntrackedFetch string `json:"untracked_fetch,omitempty"`
	// RewoundFetch: an older commit of the upstream branch than the
	// tracking ref's, seen by a fetch after the tracking ref last moved (or
	// in an order that cannot be told): the remote's branch may have been
	// rewound, so commits counted as shared may be gone from it.
	RewoundFetch string `json:"rewound_fetch,omitempty"`
}

// Sync reports how the knowledge is shared. It runs read-only git
// commands and never fetches.
func (s *Store) Sync() SyncHealth {
	top := s.KnowledgeTop()
	if top == "" {
		return SyncHealth{Mode: SyncSnapshot}
	}
	h := SyncHealth{GitTop: top}
	rel := "."
	if r, err := filepath.Rel(top, s.Dir); err == nil {
		rel = filepath.ToSlash(r)
	}
	// --no-optional-locks: status must not refresh (write) the index.
	if out, err := Git(top, "--no-optional-locks", "status", "--porcelain", "--", rel); err == nil && out != "" {
		h.Uncommitted = len(strings.Split(out, "\n"))
	}
	h.Branch, _ = Git(top, "symbolic-ref", "--quiet", "--short", "HEAD")
	// Only a remote-tracking branch of a configured remote shares anything:
	// a branch can also track another local branch (remote ".").
	if h.Branch != "" {
		remote, _ := Git(top, "config", "--get", "branch."+h.Branch+".remote")
		full, _ := Git(top, "rev-parse", "--symbolic-full-name", "@{upstream}")
		if url, err := Git(top, "remote", "get-url", remote); err == nil && url != "" && strings.HasPrefix(full, "refs/remotes/") {
			h.Remote = remote
			h.Upstream = strings.TrimPrefix(full, "refs/remotes/")
		} else if strings.HasPrefix(full, "refs/heads/") {
			h.LocalUpstream = strings.TrimPrefix(full, "refs/heads/")
		}
	}
	if h.Upstream == "" {
		h.Mode = SyncLocalOnly
		if remotes, err := Git(top, "remote"); err == nil && remotes != "" {
			h.Mode = SyncNoUpstream
			names := strings.Fields(remotes)
			h.Remote = names[0]
			for _, n := range names {
				if n == "origin" {
					h.Remote = n // what 'kb sync' pushes to
				}
			}
		}
		return h
	}
	h.Mode = SyncGit
	if out, err := Git(top, "rev-list", "--left-right", "--count", "@{upstream}...HEAD", "--", rel); err == nil {
		if f := strings.Fields(out); len(f) == 2 {
			h.Behind, _ = strconv.Atoi(f[0])
			h.Ahead, _ = strconv.Atoi(f[1])
		}
	}
	merge, _ := Git(top, "config", "--get", "branch."+h.Branch+".merge")
	h.LastFetch, h.UntrackedFetch, h.RewoundFetch = lastFetch(top, h.Remote, h.Upstream, strings.TrimPrefix(merge, "refs/heads/"))
	return h
}

// lastFetch is when the upstream was last brought up to date, and what a
// later look at the remote saw that the tracking ref does not show.
//
// The remote-tracking ref's reflog says when it last moved (a clone writes
// no FETCH_HEAD). FETCH_HEAD is rewritten by any fetch, appended to by
// "git fetch --append", and a fetch by URL ("git fetch <url> main") writes
// the upstream branch's line without moving the tracking ref. So its last
// line for the upstream branch is the latest look at it, and FETCH_HEAD's
// time counts only when that line is the tracking ref's own commit. A
// commit there the tracking ref lacks is reported (untracked); so is an
// older one seen after the tracking ref last moved, or when that order is
// not known: the remote's branch moved back (rewound). The URL is compared
// here and never reported.
func lastFetch(top, remote, upstream, branch string) (at, untracked, rewound string) {
	var refMoved time.Time
	if out, err := Git(top, "reflog", "show", "-n1", "--date=iso-strict", "--format=%gd", "refs/remotes/"+upstream); err == nil {
		if i, j := strings.LastIndex(out, "@{"), strings.LastIndex(out, "}"); i >= 0 && j > i {
			if t, err := time.Parse(time.RFC3339, out[i+2:j]); err == nil {
				refMoved = t
			}
		}
	}
	when := refMoved
	url, _ := Git(top, "remote", "get-url", remote)
	tracking, _ := Git(top, "rev-parse", "--verify", "--quiet", "refs/remotes/"+upstream)
	short := func(c string) string {
		if len(c) > 12 {
			return c[:12]
		}
		return c
	}
	if p, err := Git(top, "rev-parse", "--git-path", "FETCH_HEAD"); err == nil && url != "" && tracking != "" {
		if !filepath.IsAbs(p) {
			p = filepath.Join(top, p)
		}
		if st, err := os.Stat(p); err == nil {
			seen := fetchedCommits(p, url, branch)
			for _, c := range seen {
				if c == tracking {
					continue
				}
				if _, err := Git(top, "merge-base", "--is-ancestor", c, tracking); err != nil {
					untracked = short(c) // a commit the tracking ref lacks
				}
			}
			if n := len(seen); n > 0 {
				switch latest := seen[n-1]; {
				case latest == tracking:
					if st.ModTime().After(when) {
						when = st.ModTime()
					}
				case untracked == "" && (refMoved.IsZero() || st.ModTime().Truncate(time.Second).After(refMoved)):
					// An older commit than the tracking ref's, seen after it
					// moved (or in an order that cannot be told).
					rewound = short(latest)
				}
			}
		}
	}
	if !when.IsZero() {
		at = when.UTC().Format(time.RFC3339)
	}
	return at, untracked, rewound
}

// fetchedCommits are the commits a FETCH_HEAD records for the upstream
// branch fetched from url, oldest first (git writes "<commit>\t...\tbranch
// '<name>' of <url>", and --append adds lines at the end). None when it
// records none: a fetch of another branch or remote says nothing of it.
func fetchedCommits(fetchHead, url, branch string) []string {
	data, err := os.ReadFile(fetchHead)
	if err != nil || branch == "" {
		return nil
	}
	want := "branch '" + branch + "' of " + fetchHeadURL(url)
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), want) {
			if f := strings.Fields(l); len(f) > 0 {
				out = append(out, f[0])
			}
		}
	}
	return out
}

// fetchHeadURL is a remote URL as git writes it into FETCH_HEAD: without
// credentials, trailing slashes or a trailing ".git".
func fetchHeadURL(url string) string {
	if i := strings.Index(url, "://"); i >= 0 {
		rest := url[i+3:]
		if at, slash := strings.Index(rest, "@"), strings.Index(rest, "/"); at >= 0 && (slash < 0 || at < slash) {
			url = url[:i+3] + rest[at+1:]
		}
	}
	url = strings.TrimRight(url, "/")
	return strings.TrimSuffix(url, ".git")
}

// ShellPath writes a path for a command someone copies into a shell: under
// the home directory as ~/... (the tilde outside any quotes, so the shell
// still expands it), and single-quoted when it holds anything the shell
// would split or expand. A printed repair must act on the path it names.
func ShellPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		for _, h := range []string{home, RealPath(home)} {
			rel, err := filepath.Rel(h, p)
			switch {
			case err != nil || strings.HasPrefix(rel, ".."):
			case rel == ".":
				return "~"
			default:
				return "~/" + ShellWord(filepath.ToSlash(rel))
			}
		}
	}
	return ShellWord(p)
}

// ShellWord quotes a word for a POSIX shell when it needs it.
func ShellWord(w string) string {
	safe := w != ""
	for _, r := range w {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./,:@%+=", r)) {
			safe = false
			break
		}
	}
	if safe {
		return w
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}
