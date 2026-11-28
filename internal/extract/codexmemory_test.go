package extract

import (
	"reflect"
	"testing"
	"time"
)

// A Codex summary opens with plain "key: value" lines, git_branch only
// when the session had one; the header ends at the first other line.
func TestParseCodexHeader(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     map[string]string
	}{
		{"with branch", "thread_id: t1\nupdated_at: 2026-11-01T10:30:00+00:00\nrollout_path: /r.jsonl\ncwd: /src/a\ngit_branch: main\n\n# Title\nthread_id: not-header\n",
			map[string]string{"thread_id": "t1", "updated_at": "2026-11-01T10:30:00+00:00", "rollout_path": "/r.jsonl", "cwd": "/src/a", "git_branch": "main"}},
		{"without branch, CRLF and BOM", "\xef\xbb\xbfthread_id: t2\r\nupdated_at: 2026-11-02T00:00:00Z\r\ncwd: /src/b c\r\n\r\nbody\r\n",
			map[string]string{"thread_id": "t2", "updated_at": "2026-11-02T00:00:00Z", "cwd": "/src/b c"}},
		{"body right after the header", "thread_id: t3\ncwd: /x\nhttps://example.com/not-a-key\n",
			map[string]string{"thread_id": "t3", "cwd": "/x"}},
		{"empty value, first value counts", "thread_id: t4\ngit_branch:\nthread_id: t5\n",
			map[string]string{"thread_id": "t4", "git_branch": ""}},
		{"YAML frontmatter is not this header", "---\nthread_id: t6\n---\n", map[string]string{}},
	} {
		if got := parseCodexHeader([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Of a session's copies, the latest is read; among equals the one imported
// already, then v2, then the first path.
func TestPickCopy(t *testing.T) {
	t1 := time.Date(2026, 11, 3, 10, 30, 0, 0, time.UTC)
	v1 := codexSummary{Path: "/c/memories/rollout_summaries/b.md", Store: codexStoreV1, Updated: t1, Hash: "h1"}
	v2 := codexSummary{Path: "/c/memories_v2/rollout_summaries/a.md", Store: codexStoreV2, Updated: t1, Hash: "h2"}
	newer := v1
	newer.Updated, newer.Hash = t1.Add(time.Hour), "h3"
	other := v2
	other.Path, other.Hash = "/c/memories_v2/rollout_summaries/c.md", "h4"
	for _, c := range []struct {
		name     string
		copies   []codexSummary
		imported string
		want     string
	}{
		{"v2 among equals", []codexSummary{v1, v2}, "", "h2"},
		{"the copy imported already", []codexSummary{v2, v1}, "h1", "h1"},
		{"latest first, even over the imported copy", []codexSummary{v2, newer}, "h2", "h3"},
		{"then the first path", []codexSummary{other, v2}, "", "h2"},
	} {
		if got := pickCopy(c.copies, c.imported); got.Hash != c.want {
			t.Errorf("%s: picked %s (%s), want %s", c.name, got.Hash, got.Path, c.want)
		}
	}
}
