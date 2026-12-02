package daemon

import (
	"fmt"
	"strings"

	"pekoe/internal/paths"
	"pekoe/internal/style"
)

// styleP: style.get. Repo is --repo (a repo-id, a short name or a path,
// as repo.resolve takes); without it the repository is the caller's
// session's, or (outside every pekoe window) the one Cwd is in. Slot
// narrows the answer to one slot.
type styleP struct {
	Repo string `json:"repo"`
	Cwd  string `json:"cwd"`
	Slot string `json:"slot"`
}

// StyleR is what style.get answers: the slots layered (internal/style),
// for RepoID ("" when there is no repository: tapi chat, or outside one,
// so only style.md and the defaults).
type StyleR struct {
	RepoID string `json:"repo_id"`
	style.Result
}

// hStyleGet is style.get (`pekoe style`): pekoed reads style.md and
// repos/<repo-id>.md, which the agents' sandbox hides, and returns them
// layered over the defaults. Open to agents: it is the person's text,
// meant for them; nothing is written and no file inside a repository is
// read, so an agent cannot change what it is told.
func (d *Daemon) hStyleGet(who *Caller, p styleP) (any, error) {
	slot := strings.ToLower(strings.TrimSpace(p.Slot))
	if slot != "" {
		if _, ok := style.ByName(slot); !ok {
			return nil, fmt.Errorf("style.get: no slot %q (one of %s)", p.Slot, strings.Join(style.Names(), " | "))
		}
	}
	repoID, err := d.styleRepo(who, p)
	if err != nil {
		return nil, err
	}
	layers := []style.Layer{{Label: "style.md", Path: paths.StyleFile()}}
	if repoID != "" {
		layers = append(layers, style.Layer{Label: "repos/" + repoID + ".md", Path: paths.RepoStyle(repoID)})
	}
	r := StyleR{RepoID: repoID, Result: style.Resolve(layers...)}
	if slot != "" {
		for _, e := range r.Slots {
			if e.Name == slot {
				r.Slots = []style.Entry{e}
				break
			}
		}
	}
	return r, nil
}

// styleRepo is the repository style.get layers: --repo, else the caller's
// session's (none for tapi chat), else the one Cwd is in when the caller
// is in no pekoe window ("" when Cwd is in none).
func (d *Daemon) styleRepo(who *Caller, p styleP) (string, error) {
	if strings.TrimSpace(p.Repo) != "" {
		r, err := d.resolveRepoRef(p.Repo, p.Cwd)
		if err != nil {
			return "", fmt.Errorf("style.get: %w", err)
		}
		return r.ID, nil
	}
	switch pane := who.Pane(); {
	case pane == TapiSlug:
		return "", nil
	case pane != "":
		if s, err := d.snapshot(pane); err == nil {
			return s.RepoID, nil
		}
		return "", nil
	}
	if p.Cwd == "" {
		return "", nil
	}
	if r, err := d.resolveRepoRef(p.Cwd, p.Cwd); err == nil {
		return r.ID, nil
	}
	return "", nil // not in a repository: style.md only
}
