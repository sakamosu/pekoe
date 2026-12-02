package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pekoe/internal/state"
)

// branchOff makes branch from main with one commit of file, pushed to
// origin when push, and goes back to main.
func branchOff(t *testing.T, repo, branch, file string, push bool) {
	t.Helper()
	run(t, repo, "git", "checkout", "-q", "-b", branch)
	commitLocal(t, repo, file)
	if push {
		run(t, repo, "git", "push", "-q", "origin", branch)
	}
	run(t, repo, "git", "checkout", "-q", "main")
}

func unmergedWarned(ws []string) bool {
	return strings.Contains(strings.Join(ws, "\n"), "is not merged into")
}

// --base a pushed branch that main does not have yet: the session is made,
// with a warning that points at --after --hold.
func TestNewWarnsOnUnmergedBase(t *testing.T) {
	d, _, repo := setup(t)
	withOrigin(t, repo)
	branchOff(t, repo, "feat/a", "a.txt", true)
	s := call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": "feat/b", "base": "feat/a", "prompt": "go"})
	s = waitState(t, d, s.Slug, state.Idle, state.Running)
	if !exists(s.Path + "/a.txt") {
		t.Fatal("did not start from feat/a")
	}
	w := strings.Join(s.Warnings, "\n")
	if !unmergedWarned(s.Warnings) || !strings.Contains(w, "base feat/a is not merged into origin/main") || !strings.Contains(w, "--after") || !strings.Contains(w, "--hold") {
		t.Errorf("warnings: %v", s.Warnings)
	}
	if st := worktreeStep(t, d, s.Slug); !unmergedWarned(st.Warnings) {
		t.Errorf("worktree step warnings: %v", st.Warnings)
	}
	waitCreations(t, d)
}

// An independent review is made on the unmerged branch it reviews: no warning.
func TestNewReviewBranchNotWarned(t *testing.T) {
	d, _, repo := setup(t)
	withOrigin(t, repo)
	branchOff(t, repo, "feat/a", "a.txt", true)
	s := call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": "review/a", "base": "feat/a", "prompt": "go"})
	s = waitState(t, d, s.Slug, state.Idle, state.Running)
	if len(s.Warnings) != 0 {
		t.Errorf("warnings: %v", s.Warnings)
	}
	waitCreations(t, d)
}

func TestUnmergedBaseWarning(t *testing.T) {
	ctx := context.Background()
	sess := func(repo, branch, base string) *state.Session {
		return &state.Session{Slug: "x", Branch: branch, Base: base, RepoDir: repo, RepoID: "r"}
	}
	t.Run("unmerged", func(t *testing.T) {
		d, _, repo := setup(t)
		withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		for _, base := range []string{"feat/a", "origin/feat/a"} {
			if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", base), "main"); !strings.Contains(w, "not merged") {
				t.Errorf("%s: %q", base, w)
			}
		}
		// a branch only this repository has is not in origin's main either
		branchOff(t, repo, "feat/local", "l.txt", false)
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/local"), "main"); w == "" {
			t.Error("local-only branch: no warning")
		}
	})
	t.Run("merged", func(t *testing.T) {
		d, _, repo := setup(t)
		withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		run(t, repo, "git", "push", "-q", "origin", "feat/a:main") // merged on origin (fast-forward)
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/a"), "main"); w != "" {
			t.Errorf("merged branch: %q", w)
		}
	})
	t.Run("rebase merged", func(t *testing.T) {
		d, _, repo := setup(t)
		bare := withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		pushFromElsewhere(t, bare, "other.txt")
		// the same change put on top of origin's main (a rebase merge)
		run(t, repo, "git", "fetch", "-q", "origin", "main")
		run(t, repo, "git", "checkout", "-q", "-b", "tmp", "origin/main")
		run(t, repo, "git", "-c", "user.name=t", "-c", "user.email=t@t", "cherry-pick", "feat/a")
		run(t, repo, "git", "push", "-q", "origin", "tmp:main")
		run(t, repo, "git", "checkout", "-q", "main")
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/a"), "main"); w != "" {
			t.Errorf("rebase-merged branch: %q", w)
		}
	})
	t.Run("landed session", func(t *testing.T) {
		d, _, repo := setup(t)
		withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		d.mu.Lock()
		d.sessions["feat-a"] = &state.Session{Slug: "feat-a", Branch: "feat/a", RepoID: "r", State: state.Landed}
		d.mu.Unlock()
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/a"), "main"); w != "" {
			t.Errorf("landed (squashed) branch: %q", w)
		}
	})
	t.Run("default base, tag, review", func(t *testing.T) {
		d, _, repo := setup(t)
		withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		run(t, repo, "git", "tag", "v1", "feat/a")
		for _, c := range []struct{ branch, base string }{
			{"feat/b", "main"}, {"feat/b", "origin/main"}, {"feat/b", "v1"}, {"review/a", "feat/a"},
		} {
			if w := d.unmergedBaseWarning(ctx, sess(repo, c.branch, c.base), "main"); w != "" {
				t.Errorf("%s on %s: %q", c.branch, c.base, w)
			}
		}
	})
	t.Run("fetch fails", func(t *testing.T) {
		d, _, repo := setup(t)
		withOrigin(t, repo)
		branchOff(t, repo, "feat/a", "a.txt", true)
		real := fetchOrigin
		t.Cleanup(func() { fetchOrigin = real })
		fetchOrigin = func(context.Context, string, string) error { return errors.New("network down") }
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/a"), "main"); w != "" {
			t.Errorf("fetch failed: %q", w)
		}
	})
	t.Run("no origin", func(t *testing.T) {
		d, _, repo := setup(t)
		run(t, repo, "git", "branch", "feat/a")
		run(t, repo, "git", "checkout", "-q", "feat/a")
		commitLocal(t, repo, "a.txt")
		run(t, repo, "git", "checkout", "-q", "main")
		if w := d.unmergedBaseWarning(ctx, sess(repo, "feat/b", "feat/a"), "main"); w != "" {
			t.Errorf("no origin: %q", w)
		}
	})
}
