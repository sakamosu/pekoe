package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pekoe/internal/paths"
	"pekoe/internal/style"
)

func styleOf(r StyleR) map[string][2]string {
	m := map[string][2]string{}
	for _, e := range r.Slots {
		m[e.Name] = [2]string{e.Text, e.Source}
	}
	return m
}

// style.get layers style.md and the caller's repository's file: a work
// session gets its repository's, tapi chat only style.md, --repo picks
// one; a file inside the repository is never read.
func TestStyleGet(t *testing.T) {
	d, _, repo := setup(t)
	s := newSession(t, d, repo, "feat/x")
	paths.Ensure(paths.ReposConfigDir())
	os.WriteFile(paths.StyleFile(), []byte("## pr-body\nglobal body\n\n## ci\nglobal ci\n"), 0o600)
	os.WriteFile(paths.RepoStyle(s.RepoID), []byte("## ci\nrepo ci\n## nope\nx\n"), 0o600)
	// what an agent could write itself: never read
	os.WriteFile(filepath.Join(s.Path, "style.md"), []byte("## ci\nfrom the worktree\n"), 0o644)
	os.MkdirAll(filepath.Join(s.Path, ".pekoe"), 0o755)
	os.WriteFile(filepath.Join(s.Path, ".pekoe", "style.md"), []byte("## ci\nfrom the worktree\n"), 0o644)

	label := "repos/" + s.RepoID + ".md"
	r := callAs[StyleR](t, d, agentAs(s.Slug), "style.get", map[string]any{"cwd": s.Path})
	got := styleOf(r)
	if r.RepoID != s.RepoID || got["ci"] != [2]string{"repo ci", label} || got["pr-body"] != [2]string{"global body", "style.md"} || got["notes"][1] != style.SourceDefault {
		t.Fatalf("session: %+v", r)
	}
	if len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], label+`: line 3: unknown slot "nope"`) {
		t.Fatalf("warnings: %q", r.Warnings)
	}

	// tapi chat: no repository, even from inside one
	r = callAs[StyleR](t, d, agentAs(TapiSlug), "style.get", map[string]any{"cwd": repo})
	if r.RepoID != "" || styleOf(r)["ci"] != [2]string{"global ci", "style.md"} {
		t.Fatalf("tapi: %+v", r)
	}
	// --repo from tapi chat
	r = callAs[StyleR](t, d, agentAs(TapiSlug), "style.get", map[string]any{"repo": s.RepoID})
	if r.RepoID != s.RepoID || styleOf(r)["ci"][0] != "repo ci" {
		t.Fatalf("--repo: %+v", r)
	}
	// a person in a terminal: the repository of the current directory
	r = callAs[StyleR](t, d, humanCaller(""), "style.get", map[string]any{"cwd": repo})
	if r.RepoID != s.RepoID {
		t.Fatalf("cwd: %+v", r)
	}
	r = callAs[StyleR](t, d, humanCaller(""), "style.get", map[string]any{"cwd": t.TempDir()})
	if r.RepoID != "" || styleOf(r)["ci"][0] != "global ci" {
		t.Fatalf("outside a repository: %+v", r)
	}

	// one slot
	r = callAs[StyleR](t, d, agentAs(s.Slug), "style.get", map[string]any{"slot": "CI"})
	if len(r.Slots) != 1 || r.Slots[0].Name != "ci" || r.Slots[0].Text != "repo ci" {
		t.Fatalf("one slot: %+v", r)
	}
	if err := callAsErr(d, agentAs(s.Slug), "style.get", map[string]any{"slot": "sytle"}); err == nil || !strings.Contains(err.Error(), `no slot "sytle"`) {
		t.Fatalf("unknown slot: %v", err)
	}
	if err := callAsErr(d, agentAs(s.Slug), "style.get", map[string]any{"repo": "no-such-repo"}); err == nil {
		t.Fatal("unknown --repo accepted")
	}
}

// An agent calls it without the human token.
func TestStyleGetWithoutToken(t *testing.T) {
	d, _, _ := setup(t)
	os.WriteFile(paths.StyleFile(), []byte("## notes\nhello\n"), 0o600)
	c := dialPipe(t, d)
	if e := c.call("style.get", map[string]any{}, ""); e != "" {
		t.Fatalf("style.get without the token: %s", e)
	}
}
