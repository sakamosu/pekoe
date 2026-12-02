package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"pekoe/internal/gitx"
	"pekoe/internal/state"
)

// ---- pekoe new --base <a branch not merged yet> ----
//
// A session made on another unmerged branch stacks its PR on that one:
// once the first PR is merged, the second has to be moved onto main and
// reviewed again. pekoe new still does it (a person may mean it), but warns
// and points at --after --hold, which starts from origin's base once the
// other session has landed.

// unmergedBaseWarning is the warning for a session s whose --base (s.Base)
// is a branch not merged into the repository's default base (def: the
// base without --base) as origin has it. "" when there is nothing to warn
// about or pekoed cannot tell:
//   - the base is the default base, or not a branch (a tag, a commit)
//   - the session's branch is review/… (an independent review is made on
//     the unmerged branch it reviews, on purpose)
//   - no origin, the fetch of the default base failed, or the default base
//     is not one of origin's branches
//   - a session of that branch landed (its PR may have been squashed: the
//     branch's commits are then not in the default base as they are)
//   - every commit of the branch that the default base lacks has an
//     equivalent there (a rebase merge: git cherry)
//
// It fetches the default base (fetchBaseRef: once more on failure, within
// fetchBaseTimeout). The caller looks at ctx.
func (d *Daemon) unmergedBaseWarning(ctx context.Context, s *state.Session, def string) string {
	base := s.Base
	if strings.HasPrefix(s.Branch, "review/") {
		return ""
	}
	branch := originBranch(base)
	if branch == originBranch(def) {
		return ""
	}
	if !isBranchRef(s.RepoDir, base) {
		return ""
	}
	tip, err := gitx.Run(s.RepoDir, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if err != nil || strings.TrimSpace(tip) == "" {
		return ""
	}
	tip = strings.TrimSpace(tip)
	ref, err := fetchBaseRef(ctx, s.RepoDir, def)
	if err != nil || ref == "" || ctx.Err() != nil {
		return "" // no origin, fetch failed, or not one of origin's branches: unknown
	}
	if p, _ := d.mergedBaseParent(s, branch); p != nil {
		return ""
	}
	if _, err := gitx.Run(s.RepoDir, "merge-base", "--is-ancestor", "--end-of-options", tip, ref); err == nil {
		return ""
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return "" // not "no": git could not tell
		}
	}
	if allPicked(s.RepoDir, ref, tip) {
		return ""
	}
	return fmt.Sprintf("base %s is not merged into %s yet: this session's PR stacks on it and needs a rebase and another review once that one merges. To build on another session's work, use pekoe new … --after <that session> --hold (starts from %s once it has landed)", base, ref, ref)
}

// isBranchRef: base names a local branch or one of origin's (origin/x or x).
func isBranchRef(dir, base string) bool {
	refs := []string{"refs/heads/" + base, "refs/remotes/origin/" + originBranch(base)}
	if strings.HasPrefix(base, "origin/") {
		refs = refs[1:]
	}
	for _, r := range refs {
		if _, err := gitx.Run(dir, "rev-parse", "--verify", "--quiet", "--end-of-options", r+"^{commit}"); err == nil {
			return true
		}
	}
	return false
}

// allPicked: every commit of tip not in upstream has an equivalent change
// in upstream (git cherry marks it "-"), as after a rebase merge.
func allPicked(dir, upstream, tip string) bool {
	out, err := gitx.Run(dir, "cherry", upstream, tip)
	if err != nil {
		return false
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return false
	}
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "- ") {
			return false
		}
	}
	return true
}
