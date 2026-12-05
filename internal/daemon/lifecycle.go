package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pekoe/internal/config"
	"pekoe/internal/engine"
	"pekoe/internal/gitx"
	"pekoe/internal/initdetect"
	"pekoe/internal/paths"
	"pekoe/internal/sandbox"
	"pekoe/internal/state"
)

// ---- worktree list ----

type WorktreeView struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Slug    string `json:"slug,omitempty"`
	Port    int    `json:"port,omitempty"`
	Managed bool   `json:"managed"`
	Main    bool   `json:"main"`
	State   string `json:"state,omitempty"`
}

type wtListP struct {
	RepoID string `json:"repo_id"`
	Repo   string `json:"repo"` // a path inside the repository
}

func (d *Daemon) hWorktreeList(p wtListP) (any, error) {
	repoDirs := map[string]bool{}
	if p.Repo != "" {
		if r, err := resolveRepo(p.Repo); err == nil {
			repoDirs[r.Dir] = true
		}
	}
	d.mu.Lock()
	var ss []*state.Session
	for _, s := range d.sessions {
		if p.RepoID == "" || s.RepoID == p.RepoID {
			if p.Repo == "" {
				repoDirs[s.RepoDir] = true
			}
			c := *s
			ss = append(ss, &c)
		}
	}
	d.mu.Unlock()
	// keyed by the resolved path: git lists worktrees with symlinks resolved
	// (/private/tmp on macOS) while a session keeps PEKOE_WORKTREES as given
	bySlugPath := map[string]*state.Session{}
	for _, s := range ss {
		bySlugPath[realpath(s.Path)] = s
	}
	out := []WorktreeView{}
	for dir := range repoDirs {
		wts, err := gitx.Worktrees(dir)
		if err != nil {
			continue
		}
		for i, w := range wts {
			if w.Bare {
				continue
			}
			v := WorktreeView{Path: w.Path, Branch: w.Branch, Main: i == 0, Managed: paths.UnderWorktrees(w.Path)}
			if s := bySlugPath[realpath(w.Path)]; s != nil {
				v.Slug, v.Port, v.State = s.Slug, s.Port, string(s.State)
			}
			out = append(out, v)
		}
	}
	return out, nil
}

// ---- rm: teardown → remove worktree (only under ~/worktrees) ----

type rmP struct {
	Slug  string `json:"slug"`
	Force bool   `json:"force"`
}

func (d *Daemon) teardown(s *state.Session) error {
	cfg := d.repoConfig(s)
	v := d.vars(s)
	for _, c := range cfg.Hooks.Teardown {
		cmd := v.ExpandShell(c)
		watched := d.watchGit(s, "teardown")
		out, err := d.shell(context.Background(), s.Path, s.Env, cmd, 10*time.Minute)
		watched()
		if err != nil {
			return fmt.Errorf("teardown %q: %v\n%s", cmd, err, tail(out, 10))
		}
	}
	return nil
}

// stopLeftovers stops what s's closed windows left running (a busy loop
// or a server an agent sent to the background: Engine.KillLeftovers) and
// logs how many and the head of each command. what names the caller (rm,
// land); own: s's worktree is its own (pekoe made it, no other session
// lives there), so a process there whose environment cannot be read is
// judged by the place. Only a session that goes: a stopped one
// (session.kill) keeps what it started for when it runs again.
func (d *Daemon) stopLeftovers(what string, s *state.Session, own bool) {
	scope := engine.LeftoverScope{Slug: s.Slug, Since: s.CreatedAt}
	if own && s.Managed && paths.UnderWorktrees(s.Path) {
		scope.Dir = s.Path
	}
	slug := s.Slug
	ps, err := d.Eng.KillLeftovers(scope)
	if err != nil {
		log.Printf("%s %s: leftover processes: %v", what, slug, err)
	}
	if len(ps) == 0 {
		return
	}
	heads := make([]string, 0, len(ps))
	for i, p := range ps {
		if i == 10 {
			heads = append(heads, fmt.Sprintf("… %d more", len(ps)-i))
			break
		}
		heads = append(heads, fmt.Sprintf("%d %s", p.PID, commandHead(p.Command)))
	}
	log.Printf("%s %s: stopped %d leftover process(es): %s", what, slug, len(ps), strings.Join(heads, "; "))
}

// commandHead is the start of a command line, for a log line.
func commandHead(c string) string {
	if r := []rune(c); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return c
}

// holdFinishing takes slug's place in d.finishing: one finishLand or rm of
// a session at a time, so neither tears down a worktree the other has
// already handed on (to a new session of the same slug, at the same path).
// With wait it waits for the one running; without, it gives up (ok false).
func (d *Daemon) holdFinishing(slug string, wait bool) (release func(), ok bool) {
	ch := make(chan struct{})
	for {
		v, busy := d.finishing.LoadOrStore(slug, ch)
		if !busy {
			return func() { d.finishing.Delete(slug); close(ch) }, true
		}
		if !wait {
			return nil, false
		}
		<-v.(chan struct{})
	}
}

func (d *Daemon) hRm(p rmP) (any, error) {
	// a teardown after a merge (finishLand) runs to its end first: rm then
	// finds the session landed and its worktree gone
	release, _ := d.holdFinishing(p.Slug, true)
	defer release()
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	if s.State == state.Queued {
		// the queue must not start it while it goes (queue.go): with
		// queueMu held it stays queued, or it has already left the queue
		d.queueMu.Lock()
		if s, err = d.snapshot(p.Slug); err != nil {
			d.queueMu.Unlock()
			return nil, err
		}
		if s.State == state.Queued {
			defer d.queueMu.Unlock()
		} else {
			// it left the queue meanwhile: an ordinary rm, which must
			// not hold the queue up through its teardown
			d.queueMu.Unlock()
		}
	} else if s.State == state.Creating {
		// a session leaving the queue is creating before its creation is
		// registered (startQueued, under queueMu): let that finish first
		d.queueMu.Lock()
		d.queueMu.Unlock()
	}
	// without force, uncommitted changes refuse the rm: checked before a
	// creation is stopped, so that a refusal leaves the session as it was
	if !p.Force {
		if err := d.rmDirty(p.Slug); err != nil {
			return nil, err
		}
	}
	// a session still being created: stop its creation and wait for it to
	// end, so no setup hook or agent start comes after the teardown and the
	// removal below (a session still queued under queueMu has none)
	d.stopCreation(p.Slug)
	if s, err = d.snapshot(p.Slug); err != nil { // as the creation left it (own_dir …)
		return nil, err
	}
	exists, owner, foreign, shared := d.rmWhere(s)
	if !foreign {
		d.devMu.Lock()
		if err := d.stopDev(p.Slug, true); err != nil {
			log.Printf("rm %s: %v", p.Slug, err) // the worktree goes all the same
		}
		d.devMu.Unlock()
	}
	_ = d.Eng.KillSession(p.Slug)
	d.stopLeftovers("rm", s, exists && !foreign && !shared)
	deleted := false
	if exists && foreign {
		log.Printf("rm %s: %s is a worktree of another repository; left as is", p.Slug, s.Path)
	} else if exists && shared {
		// another session still works there: neither its teardown nor its
		// directory is this session's to take
		log.Printf("rm %s: %s is another session's worktree too; left as is", p.Slug, s.Path)
		gitx.DeleteRefs(s.RepoDir, "refs/pekoe/"+p.Slug+"/")
	} else if exists {
		// teardown undoes what setup did, and only pekoe's own worktrees
		// had a setup: a checkout pekoe did not make (session.open on the
		// repository itself) is only forgotten
		ours := s.Managed && paths.UnderWorktrees(s.Path)
		if ours {
			if err := d.teardown(s); err != nil && !p.Force {
				return nil, err
			}
		}
		gitx.DeleteRefs(s.RepoDir, "refs/pekoe/"+p.Slug+"/") // shared by all worktrees
		if ours {
			if owner == nil {
				deleted = gitx.RemoveWorktree(s.RepoDir, s.Path, true) == nil
			}
			if !deleted && s.OwnDir {
				// not registered (half-created): delete the directory this
				// session made, and nothing else
				deleted = os.RemoveAll(s.Path) == nil
				_, _ = gitx.Run(s.RepoDir, "worktree", "prune")
			}
		}
	} else if !exists && !shared && s.Managed && paths.UnderWorktrees(s.Path) {
		// pekoe's own worktree whose directory is gone (deleted by hand,
		// restore found it missing): git still has it registered, which
		// would refuse a new worktree at the same path ("missing but
		// already registered"), and its refs are still there. git removes
		// the registration of a missing worktree and nothing else; one this
		// repository does not have registered is an error, left alone. A
		// checkout pekoe did not make (one on a disk not mounted now) is
		// only forgotten, as when it is there.
		gitx.DeleteRefs(s.RepoDir, "refs/pekoe/"+p.Slug+"/")
		_ = gitx.RemoveWorktree(s.RepoDir, s.Path, true)
	}
	held := d.purge(s)
	d.removed(s)
	res := map[string]any{"removed": p.Slug, "worktree_deleted": deleted}
	if held != nil {
		res["port_held"] = held
	}
	return res, nil
}

// rmWhere is where rm of s stands: whether its directory exists, whose
// worktree it is (owner: CheckWorktreeOf's answer), whether that is
// another repository's (foreign: a fork shares ~/worktrees/<name>, so it
// is not ours to run hooks in or to delete), and whether another session
// lives in it too (shared: an open of it by a symlinked name before paths
// were compared resolved; then it stays).
func (d *Daemon) rmWhere(s *state.Session) (exists bool, owner error, foreign, shared bool) {
	_, statErr := os.Stat(s.Path)
	exists = statErr == nil
	if exists {
		owner = gitx.CheckWorktreeOf(s.RepoDir, s.Path)
	}
	foreign = errors.Is(owner, gitx.ErrForeignWorktree)
	shared = d.pathShared(s.Path, s.Slug)
	return exists, owner, foreign, shared
}

// rmDirty refuses rm without force of a session whose worktree has
// uncommitted changes. A session being created whose directory its
// creation made (own_dir) has only what the creation put there (setup's
// files): nothing to lose, and rm stops the creation as session.cancel
// does. One whose creation reuses an existing worktree is checked.
func (d *Daemon) rmDirty(slug string) error {
	s, err := d.snapshot(slug)
	if err != nil {
		return err
	}
	// the directory is looked at first: a creation sets own_dir before it
	// makes it, so a directory there with own_dir unset is not its own
	exists, _, foreign, shared := d.rmWhere(s)
	if s, err = d.snapshot(slug); err != nil {
		return err
	}
	if !exists || !s.Managed || foreign || shared || (s.State == state.Creating && s.OwnDir) {
		return nil
	}
	if out, _ := gitx.Run(s.Path, "status", "--porcelain"); out != "" {
		return fmt.Errorf("%s has uncommitted changes (use force)", s.Path)
	}
	return nil
}

// hAgentRm is rm without the human token (call routes it here), for the
// hub agent cleaning up after land. Only a landed session: pekoed has
// already torn it down and removed its worktree when it saw the merge, so
// all that is left is pekoe's record of it (the row, its prompts and
// reviews, the files kept for it), and the code is on the base branch.
// rm of any other session removes a worktree and its uncommitted changes,
// which stays a person's decision; so does force. A landed session whose
// worktree is still there (the removal failed) is refused too: deleting
// that directory is rm's job, with the token.
//
// The state is checked again in forgetIf, under the lock that removes the
// session: a session.new of the same slug replaces a landed session, and a
// check made before that must not let rm through to the new one.
func (d *Daemon) hAgentRm(p rmP) (any, error) {
	if p.Force {
		return nil, fmt.Errorf("rm with force: %w", ErrHumanOnly)
	}
	s, err := d.get(p.Slug)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	st, path, managed := s.State, s.Path, s.Managed
	d.mu.Unlock()
	if st != state.Landed {
		return nil, fmt.Errorf("rm of a %s session removes its worktree (an agent may remove only landed sessions): %w", st, ErrHumanOnly)
	}
	if path != "" && managed {
		if _, err := os.Stat(path); err == nil {
			return nil, fmt.Errorf("%s has landed but its worktree %s is still there (removing it takes rm with the human token): %w", p.Slug, path, ErrHumanOnly)
		}
	}
	var snap *state.Session
	if !d.forgetIf(p.Slug, func(x *state.Session) bool {
		if x != s || x.State != state.Landed {
			return false
		}
		snap = d.copyLocked(x)
		return true
	}) {
		return nil, fmt.Errorf("%s changed while being removed (no longer the landed session): %w", p.Slug, ErrHumanOnly)
	}
	held := d.holdDevPort(snap)
	d.purgeFiles(snap)
	d.removed(snap)
	res := map[string]any{"removed": p.Slug, "worktree_deleted": false}
	if held != nil {
		res["port_held"] = held
	}
	return res, nil
}

// purge drops everything pekoe keeps about a session (not its worktree):
// the row and its prompts, reviews, comments and risks, the picks, errors,
// attachments and preview addressed to it. Its port goes back to the
// ledger, or is held for a while (holdDevPort; answered then).
func (d *Daemon) purge(s *state.Session) *state.HeldPort {
	cur := s
	if c, err := d.snapshot(s.Slug); err == nil && c.RepoID == s.RepoID {
		cur = c // as rm's stopDev left it
	}
	held := d.holdDevPort(cur)
	// out of memory and state.db together, before anything else can save it
	// again (an update racing with rm used to write it back: see persist)
	d.forget(s.Slug)
	d.purgeFiles(s)
	return held
}

// devPortHold is how long a removed session's port stays out of the ledger
// when its [hooks] dev_stop did not succeed.
var devPortHold = 7 * 24 * time.Hour

// holdDevPort keeps s's port from the next sessions for devPortHold when s
// goes while [hooks] dev_stop is still owed (devStopPending: it did not
// run, or it failed): what its dev hook started outside its own process
// (a compose Postgres on port+20000) may still hold ports derived from it,
// and a new session given the same port would fail to start its own. A
// repository with no [hooks] dev_stop holds nothing (pekoe cannot tell
// there is anything outside the hook). nil when nothing is held.
func (d *Daemon) holdDevPort(s *state.Session) *state.HeldPort {
	if s.Port <= 0 || !devStopPending(s) || strings.TrimSpace(d.repoConfig(s).Hooks.DevStop) == "" {
		return nil
	}
	h := state.HeldPort{Port: s.Port, RepoID: s.RepoID, Slug: s.Slug, Until: time.Now().Add(devPortHold).Truncate(time.Second)}
	if err := d.DB.HoldPort(h); err != nil {
		log.Printf("hold port %d of %s: %v", s.Port, s.Slug, err)
		return nil
	}
	log.Printf("%s: [hooks] dev_stop did not succeed; port %d held from new sessions until %s", s.Slug, s.Port, h.Until.Format(time.RFC3339))
	return &h
}

// purgeFiles is purge after the session is forgotten: the picks, errors,
// attachments, images from the web UI, preview and agent settings kept
// outside its row.
func (d *Daemon) purgeFiles(s *state.Session) {
	d.recordSession(s, nil, true) // what stats keeps of it (stats.go)
	// picks addressed to this session go with it (no leftovers)
	if picks, err := d.DB.Picks(1000); err == nil {
		for _, pk := range picks {
			if pk.Slug == s.Slug && pk.RepoID == s.RepoID {
				os.Remove(pk.File)
				if pk.Image != "" {
					os.Remove(pk.Image)
				}
				_ = d.DB.DeletePick(pk.ID)
			}
		}
	}
	d.catch.Forget(s.Slug)
	d.inboxSessionGone(s.Slug) // what it asked is not the next same-named session's
	removeAttachments(s.RepoID, s.Slug)
	removeWebImages(s.Slug) // the images sent to it from the web UI
	d.dropPreview(s)
	d.forgetDevLog(s.Slug)
	os.Remove(agentSettingsFile(s.Slug))
}

// ---- dev server ----

// While it runs, a second call stops it and runs [hooks] dev_stop
// (devlog.go). The output goes to the session's dev log as well.
func (d *Daemon) hDevToggle(p slugP) (any, error) {
	d.devMu.Lock()
	defer d.devMu.Unlock()
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	if d.Eng.Alive(p.Slug, engine.WinDev) {
		stopErr := d.stopDev(p.Slug, false)
		x, err := d.snapshot(p.Slug)
		if err != nil {
			return nil, err
		}
		if stopErr != nil {
			// stopped all the same; the session says how dev_stop ended
			return nil, fmt.Errorf("dev server stopped, but %w", stopErr)
		}
		return x, nil
	}
	if s.Dev {
		// it ended by itself and checkDevExits has not seen it yet: record
		// the end and run its dev_stop before starting it again
		if err := d.stopDev(p.Slug, true); err != nil {
			log.Printf("dev %s: %v", p.Slug, err)
		}
		if s, err = d.snapshot(p.Slug); err != nil {
			return nil, err
		}
	}
	// never outside the worktree (worktreeReady), as run.start
	if s.State == state.Creating {
		return nil, fmt.Errorf("%s is still being created", p.Slug)
	}
	if err := worktreeReady(s); err != nil {
		return nil, err
	}
	cfg := d.repoConfig(s)
	if cfg.Hooks.Dev == "" {
		path := paths.RepoConfig(s.RepoID)
		return nil, fmt.Errorf("no [hooks] dev command in %s: %s", path, config.DescribeHooks(path, "dev"))
	}
	cmd := d.vars(s).ExpandShell(cfg.Hooks.Dev)
	// the hook's own exit status stays the window's (checkDevExits reads it)
	full := cmd + `; pekoe_st=$?; printf '\n[pekoe] dev server exited (%s)\n' "$pekoe_st"; exit "$pekoe_st"`
	// the dev server runs the worktree's code (package.json …) and keeps
	// running: in the sandbox, or not at all
	full, err = d.sbx.ShellLine(userShell(), full)
	if err != nil {
		return nil, fmt.Errorf("dev server %w", err)
	}
	d.startDevWatch(s)
	d.devLogNote(p.Slug, "dev hook started on :%d: %s", s.Port, cmd)
	if err := d.Eng.Spawn(engine.Spawn{Slug: p.Slug, Window: engine.WinDev, Dir: s.Path, Env: append(s.Env, "PEKOE_SESSION="+p.Slug), Command: full, Width: 120, Height: 40}); err != nil {
		d.endDevWatch(p.Slug)
		d.devLogNote(p.Slug, "dev hook did not start: %v", err)
		return nil, err
	}
	return d.update(p.Slug, func(x *state.Session) { x.Dev, x.DevExit, x.DevLog = true, nil, devLogPath(p.Slug) })
}

// hAgentDevToggle is dev.toggle without the human token (call routes it
// here): an agent starts or stops the dev server of its own session only,
// to look at its UI (its own sandbox cannot listen on a port). The command
// is the repository's [hooks] dev, run in pekoed's hooks sandbox like
// [hooks] test, which any Stop runs: no new way to run something. The
// session is the caller's window (caller.go), never the agent's word; a
// process pekoed cannot place, tapi chat and another session are refused.
func (d *Daemon) hAgentDevToggle(who *Caller, p slugP) (any, error) {
	pane := who.Pane()
	switch {
	case pane == "":
		return nil, errUnknownCaller("dev.toggle")
	case pane == TapiSlug:
		return nil, fmt.Errorf("dev.toggle: tapi chat has no dev server; a session starts its own")
	case p.Slug != "" && p.Slug != pane:
		return nil, fmt.Errorf("dev.toggle: a session starts or stops only its own dev server (%s, not %s): %w", pane, p.Slug, ErrHumanOnly)
	}
	return d.hDevToggle(slugP{Slug: pane})
}

// ---- run: one command in the worktree (TUI `!`) ----

type runP struct {
	Slug    string `json:"slug"`
	Command string `json:"command"` // empty: only report the run window's state
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

// RunState is what run.start and run.close answer: whether the session's
// run window is still running, or holds a finished command waiting to be
// closed, which command it is (the daemon keeps it: every TUI, and one
// restarted meanwhile, names the same) and how it ended. Started is set
// when this call spawned it.
type RunState struct {
	Running    bool   `json:"running"`
	Finished   bool   `json:"finished"`
	Started    bool   `json:"started"`
	Command    string `json:"command,omitempty"`
	ExitStatus int    `json:"exit_status"`      // -1: still running, unknown, or killed by Signal
	Signal     string `json:"signal,omitempty"` // "SIGINT" when Ctrl-C ended it
}

// runState reads the session's run window. Callers hold runMu.
func (d *Daemon) runState(s *state.Session) RunState {
	st := RunState{Command: s.Run, ExitStatus: -1}
	if d.Eng.Alive(s.Slug, engine.WinRun) {
		st.Running = true
		return st
	}
	if sc, err := d.Eng.Capture(s.Slug, engine.WinRun); err == nil && sc.Dead {
		st.Finished = true
		st.ExitStatus, st.Signal = sc.ExitStatus, sc.Signal
	}
	return st
}

// hRunStart runs one command in a pty of its own, in the worktree with the
// dev server's environment, through the user's shell. A session has at most
// one run window: while one is running (or finished but not closed), the
// call starts nothing and says so, and the TUI shows that window instead.
// Calls are serialized (runMu): Enter pressed twice must not let the second
// Spawn kill the first run and start the command again.
func (d *Daemon) hRunStart(p runP) (any, error) {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	if st := d.runState(s); st.Running || st.Finished {
		return st, nil
	}
	cmd := strings.TrimSpace(p.Command)
	if cmd == "" {
		return RunState{ExitStatus: -1}, nil
	}
	// never outside the worktree: tmux starts in $HOME when -c is missing
	if s.State == state.Creating {
		return nil, fmt.Errorf("%s is still being created", p.Slug)
	}
	if err := worktreeReady(s); err != nil {
		return nil, err
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	w, h := d.spawnSize(p.Width, p.Height)
	full := "/bin/sh -c " + shellQuote(runScript(sh, cmd, w, h))
	env := append(append([]string{}, s.Env...), "PEKOE_SESSION="+p.Slug)
	if err := d.Eng.Spawn(engine.Spawn{Slug: p.Slug, Window: engine.WinRun, Dir: s.Path, Env: env, Command: full, Width: w, Height: h, Quiet: true}); err != nil {
		return nil, err
	}
	d.update(p.Slug, func(x *state.Session) { x.Run = cmd })
	return RunState{Running: true, Started: true, Command: cmd, ExitStatus: -1}, nil
}

// hRunClose closes the run window (finished or not) and answers how it
// ended, for the TUI's "tell the agent?".
func (d *Daemon) hRunClose(p slugP) (any, error) {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	st := d.runState(s)
	_ = d.Eng.Kill(p.Slug, engine.WinRun)
	if s.Run != "" {
		d.update(p.Slug, func(x *state.Session) { x.Run = "" })
	}
	return st, nil
}

// runScript is the run window's sh script. It waits (up to 1 s) for the pty
// to get its size: tmux makes the window at the session's size and resizes
// it (and sets Quiet's option) right after, and a command over before that
// (echo) would have its output pushed into the scrollback by the shrink.
// Then it echoes the command (dim) so the window says what ran, and hands
// the pty to the user's shell, whose exit status becomes the pane's.
func runScript(sh, cmd string, w, h int) string {
	return fmt.Sprintf(`i=0; while [ "$(stty size 2>/dev/null)" != "%d %d" ] && [ $i -lt 20 ]; do sleep 0.05; i=$((i+1)); done; `, h, w) +
		`printf '\033[2m$ %s\033[0m\n' ` + shellQuote(cmd) + "; exec " + shellQuote(sh) + " -c " + shellQuote(cmd)
}

// ---- land: rebase → test → push → gh pr create; teardown after merge ----

func (d *Daemon) hLand(p slugP) (any, error) { return d.land(p, false) }

// hAgentLand is land without the human token (call routes it here). An
// agent whose sandbox allows github.com could push and run gh pr create
// itself, so pushing the session's branch and opening its PR is no more
// than it can do; merging stays a person's decision, and the teardown
// waits for that merge (the PR poller or watchMerges sees it). A repository without origin is
// different: land fast-forwards the base branch in the main checkout and
// removes the worktree right away, with nobody merging, so that stays
// human-only. The check sits in land itself, where it reads origin, so
// removing origin after a check cannot slip past it.
func (d *Daemon) hAgentLand(p slugP) (any, error) { return d.land(p, true) }

func (d *Daemon) land(p slugP, agent bool) (res any, err error) {
	// how the land went, once it got as far as the rebase (land_log):
	// whether it went through, else what stopped it
	attempted, why := false, state.LandOther
	defer func() {
		if attempted {
			d.logLand(p.Slug, err == nil, why)
		}
	}()
	own, err := d.get(p.Slug)
	if err != nil {
		return nil, err
	}
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	// still: the session is the one this land started for. rm does not
	// wait for a land (its test may run for minutes), and a new session of
	// the same branch then has the same slug, path and branch: this land
	// must not push, fast-forward, record or tear down that one
	still := func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.sessions[p.Slug] == own
	}
	gone := func() error {
		return fmt.Errorf("%s was removed while landing (a new session of the same name may have taken its place): not landed", p.Slug)
	}
	if s.PRReview {
		return nil, errors.New("this is someone else's PR; nothing to land")
	}
	if !s.Managed {
		// a checkout pekoe did not make (pekoe open of the repository's
		// main checkout, or of a worktree outside ~/worktrees): land would
		// rebase and push someone's own checkout, its base branch among them
		return nil, fmt.Errorf("%s is not a session pekoe made (pekoe open of %s): land only sessions made with pekoe new", p.Slug, s.Path)
	}
	if s.Branch == "" || s.Branch == "HEAD" {
		return nil, fmt.Errorf("%s has no branch to push: nothing to land", p.Slug)
	}
	if out, err := gitx.Run(s.Path, "status", "--porcelain"); err != nil {
		return nil, err
	} else if out != "" {
		return nil, errors.New("uncommitted changes in the worktree: ask the agent to commit first")
	}
	base := s.Base
	if base == "" {
		base = gitx.DefaultBase(s.Path)
	}
	if err := gitx.CheckRefArg("base", base); err != nil {
		return nil, err
	}
	if err := gitx.CheckRefArg("branch", s.Branch); err != nil {
		return nil, err
	}
	if s.Branch == originBranch(base) {
		// pushing it would put the commits on the base itself, with no PR
		return nil, fmt.Errorf("%s is on %s, its base: land pushes a branch and opens a PR into the base, so there is nothing to land", p.Slug, s.Branch)
	}
	if cur := gitx.CurrentBranch(s.Path); cur != s.Branch {
		// land rebases and pushes HEAD as s.Branch: what is checked out now
		return nil, fmt.Errorf("the worktree has %s checked out, not the session's branch %s: check out %s first", cur, s.Branch, s.Branch)
	}
	hasOrigin := gitx.Origin(s.Path) != ""
	if !hasOrigin && agent {
		return nil, fmt.Errorf("land in a repository without origin fast-forwards %s and removes the worktree with nobody merging: %w", base, ErrHumanOnly)
	}
	steps := []string{}
	moved := s.BaseFrom != "" // moved before (moveStackedBases): its drop point stands
	if hasOrigin {
		// base "origin/main" (session.new takes it) names origin's main:
		// fetch, rebase onto and open the PR against main, as fetchBase does
		base = originBranch(base)
		// stacked on a branch whose PR was merged: go on from that
		// branch's base (basemerged.go), not the branch origin may no
		// longer have
		if mv, ok := d.resolveMergedBase(s, base); ok {
			if err := gitx.CheckRefArg("base", mv.To); err != nil {
				return nil, err
			}
			if !d.moveBase(p.Slug, own, mv) {
				return nil, gone()
			}
			if s.BaseFrom == "" {
				s.BaseFrom = s.Base
			}
			if mv.Tip != "" {
				s.BaseFromSHA = mv.Tip
			}
			s.Base, base, moved = mv.To, mv.To, true
			steps = append(steps, fmt.Sprintf("base %s was merged (%s): landing onto %s instead", mv.From, mv.Why, mv.To))
		} else if moved {
			steps = append(steps, fmt.Sprintf("base %s was merged earlier: landing onto %s instead", originBranch(s.BaseFrom), base))
		}
	}
	onto := base
	fetched := false
	if hasOrigin {
		if _, err := gitx.Run(s.Path, "fetch", "--end-of-options", "origin", base); err == nil {
			onto = "origin/" + base
			fetched = true
		} else {
			steps = append(steps, fmt.Sprintf("fetch origin %s failed (%v): rebasing onto %s as it is here", base, err, onto))
		}
	}
	rebase := []string{"rebase", "--end-of-options", onto}
	drop := ""
	if moved {
		// the commits up to the merged base's last one went in with its
		// PR: replay only what came after (git drops the ones onto has)
		drop = dropPoint(s)
		if drop != "" {
			rebase = []string{"rebase", "--onto", onto, "--end-of-options", drop}
		}
	}
	attempted = true
	if _, err := gitx.Run(s.Path, rebase...); err != nil {
		why = state.LandRebase
		_, _ = gitx.Run(s.Path, "rebase", "--abort")
		return nil, fmt.Errorf("rebase onto %s failed (aborted): %v", onto, err)
	}
	if drop != "" {
		steps = append(steps, fmt.Sprintf("rebased onto %s (commits up to %.9s, %s's, left out)", onto, drop, s.BaseFrom))
	} else {
		steps = append(steps, "rebased onto "+onto)
	}
	cfg := d.repoConfig(s)
	if cfg.Hooks.Test != "" {
		cmd := d.vars(s).ExpandShell(cfg.Hooks.Test)
		watched := d.watchGit(s, "test (land)")
		out, err := d.shell(context.Background(), s.Path, s.Env, cmd, 30*time.Minute)
		watched()
		if errors.Is(err, sandbox.ErrUnavailable) {
			return nil, fmt.Errorf("tests %w", err)
		}
		t := testResult(out, err)
		d.update(p.Slug, func(x *state.Session) {
			if x == own {
				x.Test = t
			}
		})
		if t.Status == "error" {
			return nil, fmt.Errorf("tests could not run ([hooks] test: command not found): %s", t.Summary)
		}
		if err != nil {
			why = state.LandTest
			return nil, fmt.Errorf("tests failed: %s", t.Summary)
		}
		steps = append(steps, "tests passed")
	} else {
		d.dropTest(s)
	}
	if !still() {
		return nil, gone()
	}
	if !hasOrigin {
		// local-only repository: fast-forward the base branch in the main worktree
		mainBranch := gitx.CurrentBranch(s.RepoDir)
		if mainBranch == base {
			if _, err := gitx.Run(s.RepoDir, "merge", "--ff-only", "--end-of-options", s.Branch); err != nil {
				return nil, err
			}
		} else if _, err := gitx.Run(s.RepoDir, "branch", "-f", "--end-of-options", base, s.Branch); err != nil {
			return nil, err
		}
		steps = append(steps, "fast-forwarded "+base)
		// of own: not a new session of the same slug that took its place
		if err := d.finishLandOf(p.Slug, false, own); err != nil {
			return nil, err
		}
		return map[string]any{"steps": steps, "landed": true}, nil
	}
	if _, err := gitx.Run(s.Path, "push", "-u", "--force-with-lease", "--end-of-options", "origin", "HEAD:"+s.Branch); err != nil {
		return nil, err
	}
	steps = append(steps, "pushed "+s.Branch)
	pr := s.PR
	kept := 0 // the old PR, when only GitHub can tell whether a new one is needed
	if pr != 0 {
		// a PR that is no longer open (merged or closed before this land:
		// the agent's own gh pr create, a person) cannot carry the new
		// commits: open a new one. Asked of GitHub now; PRStatus is what the
		// poller saw last, and only when GitHub cannot be asked.
		st := prState(d.ghRepo(s), pr)
		if st == "" && s.PRStatus != nil {
			st = s.PRStatus.State
		}
		if st == "OPEN" && moved {
			// opened into the base that was merged: GitHub moves it only
			// when it deletes that branch
			if _, err := ghOutput(d.ghRepo(s), "pr", "edit", strconv.Itoa(pr), "--repo", d.ghRepo(s), "--base", base); err != nil {
				steps = append(steps, fmt.Sprintf("PR #%d: could not move it into %s (%v)", pr, base, err))
			} else {
				steps = append(steps, fmt.Sprintf("PR #%d now goes into %s", pr, base))
			}
		}
		if st != "" && st != "OPEN" {
			// only with commits that are not in the base yet: with none (a
			// person merged the agent's own PR, land is for the teardown)
			// gh pr create fails with "No commits between", and the old PR's
			// merge is what lands the session
			if n, err := gitx.Run(s.Path, "rev-list", "--count", "--end-of-options", onto+"..HEAD"); err == nil && strings.TrimSpace(n) != "0" {
				if fetched {
					steps = append(steps, fmt.Sprintf("PR #%d is %s: opening a new one", pr, st))
				} else {
					// the base here may be behind origin's and lack the old
					// PR's own commits, which then count as new: GitHub,
					// which has origin's base, tells (gh pr create answers
					// "No commits between" when there is nothing new), and
					// with nothing new the old PR stays the session's
					steps = append(steps, fmt.Sprintf("PR #%d is %s, and %s here may be stale (fetch failed): asking GitHub for a new PR", pr, st, onto))
					kept = pr
				}
				pr = 0
			}
		}
	}
	if pr == 0 {
		ri := d.ghRepoInfoOf(s.RepoDir)
		repo := ri.Base
		if repo == "" {
			return nil, fmt.Errorf("pushed %s, but no PR: %w of %s", s.Branch, errNoGHRepo, s.RepoDir)
		}
		// what gh pr create --fill would read from git, read by pekoed's git
		msgs, err := gitx.Run(s.Path, "log", "--reverse", "--format=%s%x00%b%x1e", "--end-of-options", onto+"..HEAD")
		if err != nil {
			return nil, err
		}
		title, body := prText(s.Branch, parseCommitMsgs(msgs))
		c, done, err := ghCommand(context.Background(), repo, "pr", "create", "--repo", repo, "--head", ri.headRef(s.Branch), "--base", base, "--title="+title, "--body-file", "-")
		if err != nil {
			return nil, err
		}
		c.Stdin = strings.NewReader(body)
		out, err := c.CombinedOutput()
		done()
		if err != nil && kept != 0 && strings.Contains(string(out), "No commits between") {
			// nothing beyond origin's base after all: the old PR's merge
			// is what lands the session, as with a fetch that worked
			pr = kept
			steps = append(steps, fmt.Sprintf("no commits beyond origin's %s: PR #%d kept", base, pr))
		} else {
			if err != nil && !strings.Contains(string(out), "already exists") {
				msg := strings.TrimSpace(string(out))
				if h := d.prCreateHint(s, base, onto, msg); h != "" {
					return nil, fmt.Errorf("gh pr create --base %s: %s\n%s", base, msg, h)
				}
				return nil, fmt.Errorf("gh pr create: %s", msg)
			}
			pr = prNumber(string(out))
			if pr == 0 {
				pr = openPRForBranch(ri, s.Branch)
			}
			steps = append(steps, fmt.Sprintf("PR #%d", pr))
		}
	}
	if !still() {
		return nil, gone()
	}
	d.update(p.Slug, func(x *state.Session) {
		if x != own {
			return
		}
		if x.PR != pr {
			// the summary and the held teardown were the old PR's
			x.PRStatus = nil
			x.LandHeld, x.LandHeldAt = "", time.Time{}
		}
		x.PR = pr
		x.Landing = true
	})
	return map[string]any{"steps": steps, "pr": pr}, nil
}

var prURLRe = regexp.MustCompile(`/pull/(\d+)`)

func prNumber(s string) int {
	if m := prURLRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// commitMsg is one commit's message: its subject line and the rest.
type commitMsg struct{ Subject, Body string }

// parseCommitMsgs reads git log --format=%s%x00%b%x1e.
func parseCommitMsgs(log string) []commitMsg {
	var cs []commitMsg
	for _, r := range strings.Split(log, "\x1e") {
		r = strings.TrimLeft(r, "\n")
		if r == "" {
			continue
		}
		sub, body, _ := strings.Cut(r, "\x00")
		cs = append(cs, commitMsg{Subject: strings.TrimSpace(sub), Body: strings.TrimSpace(body)})
	}
	return cs
}

// prText is the title and body of the PR for branch with commits cs
// (oldest first), as gh pr create --fill makes them: one commit, its
// subject and body; more (or none), the branch name as words and a list
// of the subjects.
func prText(branch string, cs []commitMsg) (title, body string) {
	if len(cs) == 1 && cs[0].Subject != "" {
		return cs[0].Subject, cs[0].Body
	}
	title = strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return ' '
		}
		return r
	}, branch)
	var b strings.Builder
	for _, c := range cs {
		fmt.Fprintf(&b, "- %s\n", c.Subject)
	}
	return title, b.String()
}

// prForBranch is the number of the PR of branch in r.Base (from r.Origin's
// owner, headRef), 0 when there is none or gh cannot tell. A PR merged or
// closed before since (the session's created_at) is not the session's: a
// branch name used again still has its old PR on GitHub, and gh pr view
// <branch> returns it when no PR of the branch is open;
// taken for the session's, land would open no PR and the old PR's MERGED
// would tear the session down. Zero since takes any.
func prForBranch(r ghRepoInfo, branch string, since time.Time) int {
	c, done, err := ghCommand(context.Background(), r.Base, "pr", "view", r.headRef(branch), "--repo", r.Base, "--json", "number,state,closedAt")
	if err != nil {
		return 0
	}
	defer done()
	out, err := c.Output()
	if err != nil {
		return 0
	}
	var v struct {
		Number   int        `json:"number"`
		State    string     `json:"state"`
		ClosedAt *time.Time `json:"closedAt"`
	}
	if json.Unmarshal(out, &v) != nil {
		return 0
	}
	if v.State != "OPEN" && v.ClosedAt != nil && !since.IsZero() && v.ClosedAt.Before(since) {
		return 0
	}
	return v.Number
}

// openPRForBranch is prForBranch, but only an open PR: gh pr view
// <branch> also answers with the branch's merged or closed PR when it has
// no open one, and that PR cannot carry new commits.
func openPRForBranch(r ghRepoInfo, branch string) int {
	c, done, err := ghCommand(context.Background(), r.Base, "pr", "view", r.headRef(branch), "--repo", r.Base, "--json", "number,state")
	if err != nil {
		return 0
	}
	defer done()
	out, err := c.Output()
	if err != nil {
		return 0
	}
	var v struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	json.Unmarshal(out, &v)
	if v.State != "OPEN" {
		return 0
	}
	return v.Number
}

// prState is the state of PR pr in repo as GitHub has it now (OPEN,
// MERGED, CLOSED); "" when gh cannot tell.
func prState(repo string, pr int) string {
	c, done, err := ghCommand(context.Background(), repo, "pr", "view", strconv.Itoa(pr), "--repo", repo, "--json", "state")
	if err != nil {
		return ""
	}
	defer done()
	out, err := c.Output()
	if err != nil {
		return ""
	}
	var v struct {
		State string `json:"state"`
	}
	json.Unmarshal(out, &v)
	return v.State
}

// finishLanding tears down a session whose work went in (pekoe land on a
// local-only repository: its own agent asked for it, so nothing holds it).
func (d *Daemon) finishLanding(slug string) error { return d.finishLand(slug, false) }

// finishLand is finishLanding; merged: the PR was merged on GitHub (by
// pekoed on a person's answer, or outside pekoe), maybe while the agent
// was still at work. Then a session whose agent is running or waiting, or
// whose worktree has work not committed, is not torn down: the PR is
// recorded merged, the window and worktree stay, land_held and a pr
// change say why, and watchMerges (every 2 minutes) or the agent going
// idle or done tries again.
func (d *Daemon) finishLand(slug string, merged bool) error { return d.finishLandOf(slug, merged, nil) }

// finishLandOf is finishLand of the session want (any, when nil).
func (d *Daemon) finishLandOf(slug string, merged bool, want *state.Session) error {
	// one at a time per session: watchMerges (at start and every 2 minutes)
	// and the PR poller seeing MERGED (applyPRStatus) both start it, and a
	// slow teardown must not run twice in the same worktree
	// rm takes the same place (holdFinishing), and waits for this one
	release, ok := d.holdFinishing(slug, false)
	if !ok {
		return nil
	}
	defer release()
	d.mu.Lock()
	orig := d.sessions[slug]
	var s *state.Session
	if orig != nil {
		s = d.copyLocked(orig)
	}
	d.mu.Unlock()
	if orig == nil {
		return fmt.Errorf("no such session: %s", slug)
	}
	if want != nil && orig != want {
		return fmt.Errorf("%s was removed while landing (a new session of the same name took its place): not landed", slug)
	}
	// still: the session is the one torn down here, not a new one of the
	// same slug (and path) that replaced it meanwhile
	still := func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.sessions[slug] == orig
	}
	if s.State == state.Landed { // finished by a run that started earlier
		return nil
	}
	if merged {
		d.readMergedHead(s)
		if why, inUse, failed := d.landHold(s); why != "" {
			d.holdLanding(s, why)
			if !failed {
				d.tellInUse(s, inUse) // inuse.go: only the person can end them
			}
			return nil
		}
	}
	// when pekoe saw it merged, before the teardown's minutes; a held
	// landing, when it was first seen merged, not when the hold ended
	mergedAt := time.Now()
	if !s.LandHeldAt.IsZero() {
		mergedAt = s.LandHeldAt
	}
	foreign := errors.Is(gitx.CheckWorktreeOf(s.RepoDir, s.Path), gitx.ErrForeignWorktree)
	if !foreign {
		d.devMu.Lock()
		if err := d.stopDev(slug, true); err != nil {
			log.Printf("land %s: %v", slug, err)
		}
		d.devMu.Unlock()
	}
	_ = d.Eng.KillSession(slug)
	shared := d.pathShared(s.Path, slug)
	d.stopLeftovers("land", s, !foreign && !shared)
	if foreign {
		log.Printf("land %s: %s is a worktree of another repository; left as is", slug, s.Path)
	} else if shared {
		log.Printf("land %s: %s is another session's worktree too; left as is", slug, s.Path)
		gitx.DeleteRefs(s.RepoDir, "refs/pekoe/"+slug+"/")
	} else {
		// teardown undoes what setup did, and only pekoe's own worktrees
		// had a setup: a checkout pekoe did not make (session.open on the
		// repository itself) is only marked landed, as rm only forgets it
		if s.Managed && paths.UnderWorktrees(s.Path) {
			if err := d.teardown(s); err != nil {
				log.Printf("teardown %s: %v", slug, err)
			}
		}
		gitx.DeleteRefs(s.RepoDir, "refs/pekoe/"+slug+"/") // shared by all worktrees
	}
	if !still() {
		log.Printf("land %s: replaced by a new session during the teardown; its worktree is left as is", slug)
		return nil
	}
	if s.Managed && paths.UnderWorktrees(s.Path) && !shared {
		if err := gitx.RemoveWorktree(s.RepoDir, s.Path, false); err != nil {
			log.Printf("remove worktree %s: %v", s.Path, err)
		}
	}
	ours := false
	landed, _ := d.update(slug, func(x *state.Session) {
		if x != orig {
			return
		}
		ours = true
		x.State, x.Landing, x.Dev, x.Stopped = state.Landed, false, false, true
		x.LandHeld, x.LandHeldAt = "", time.Time{}
		landedPRMerged(x)
	})
	if landed != nil && ours {
		d.mu.Lock()
		d.dropReadsLocked(slug) // conflicts.go: out of the race
		d.mu.Unlock()
		d.dropKeptReads(slug)
		// inuse.go: an inbox item that said its worktree was in use
		d.withdrawInUse(slug, "landed: nothing works in the worktree any more")
		d.recordSession(landed, &mergedAt, false) // stats.go
		d.moveStackedBases(landed)                // basemerged.go
		d.refreshBaseAfterLand(landed)            // conflicts.go: the others see the base move
	}
	return nil
}

// logLand records one land's outcome in land_log (`pekoe conflicts --log`).
func (d *Daemon) logLand(slug string, ok bool, why string) {
	s, err := d.snapshot(slug)
	if err != nil || d.DB == nil {
		return
	}
	r := state.LandRecord{RepoID: s.RepoID, Slug: slug, Born: state.Born(s), OK: ok}
	if !ok {
		r.Reason = why
	}
	if err := d.DB.LogLand(r); err != nil {
		log.Printf("land log %s: %v", slug, err)
	}
}

// readMergedHead reads the merged PR's head from GitHub when s's worktree
// has commits the head pekoed has lacks (landHold would hold for them).
// That head is what the PR poller read last: a second pekoe land into the
// same PR, merged before the poller's next read or seen by watchMerges
// (which reads only the state), pushed commits it does not know, and
// MERGED is never read again. s and the session take the head read; when
// gh cannot tell, the head stays as it was (and the landing held).
func (d *Daemon) readMergedHead(s *state.Session) {
	if n, err := d.commitsBeyondPR(s); err != nil || n == 0 {
		return
	}
	repo := d.ghRepo(s)
	if repo == "" || s.PR == 0 || !ghAvailable() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	v, err := fetchPRView(ctx, repo, s.PR)
	cancel()
	if err != nil {
		return
	}
	head := v.Summary().HeadSHA
	if head == "" || (s.PRStatus != nil && head == s.PRStatus.HeadSHA) {
		return
	}
	ps := state.PRStatus{State: "MERGED"}
	if s.PRStatus != nil {
		ps = *s.PRStatus
	}
	ps.HeadSHA = head
	s.PRStatus = &ps
	d.update(s.Slug, func(x *state.Session) {
		if x.PR != s.PR {
			return
		}
		c := state.PRStatus{State: "MERGED"}
		if x.PRStatus != nil {
			c = *x.PRStatus
		}
		c.HeadSHA = head
		x.PRStatus = &c
	})
}

// holdLanding records s's PR merged without tearing s down (finishLand):
// why goes into land_held, and, when it is new, into the log and a pr
// change for the session's parent (pekoe wait).
func (d *Daemon) holdLanding(s *state.Session, why string) {
	note := fmt.Sprintf("PR #%d merged while the session is still at work (%s): window and worktree kept; it lands once that is over", s.PR, why)
	changed := false
	c, err := d.update(s.Slug, func(x *state.Session) {
		if x.PRStatus == nil || x.PRStatus.State != "MERGED" {
			ps := state.PRStatus{}
			if x.PRStatus != nil {
				ps = *x.PRStatus
			}
			ps.State = "MERGED"
			ps.Attention, ps.AttentionAt = nil, time.Time{}
			x.PRStatus = &ps
		}
		changed = x.LandHeld == "" // told once per hold; the text keeps up
		x.LandHeld = note
		if x.LandHeldAt.IsZero() {
			x.LandHeldAt = time.Now() // the first sighting: stats' merge time
		}
	})
	if err != nil || !changed {
		return
	}
	log.Printf("land %s: %s", s.Slug, note)
	d.changes.add(Change{Kind: kindPR, Slug: s.Slug, Summary: s.Slug + ": " + note, parent: c.Parent, parentBorn: c.ParentBorn})
}

// watchPRs fills in the PR number of sessions whose branch got a PR outside
// pekoe (e.g. the agent ran `gh pr create`), so the list can show it.
func (d *Daemon) watchPRs() {
	d.mu.Lock()
	var check []state.Session
	for _, s := range d.sessions {
		if s.PR == 0 && !s.PRReview && s.State != state.Landed &&
			s.Branch != "" && s.Branch != s.Base && s.Path != "" {
			check = append(check, *s)
		}
	}
	d.mu.Unlock()
	for _, s := range check {
		if pr := prForBranch(d.ghRepoInfoOf(s.RepoDir), s.Branch, s.CreatedAt); pr > 0 {
			d.update(s.Slug, func(x *state.Session) {
				if x.PR == 0 {
					x.PR = pr
				}
			})
		}
	}
}

// landMerged finishes the landing of a session whose PR was seen merged.
func (d *Daemon) landMerged(slug string) {
	if err := d.finishLand(slug, true); err != nil {
		log.Printf("land %s: %v", slug, err)
	}
}

// watchMerges detects merged PRs of landing sessions and tears them down.
func (d *Daemon) watchMerges() {
	d.mu.Lock()
	var landing []*state.Session
	for _, s := range d.sessions {
		if s.Landing && s.PR > 0 {
			c := *s
			landing = append(landing, &c)
		}
	}
	d.mu.Unlock()
	for _, s := range landing {
		if s.LandHeld != "" && s.PRStatus != nil && s.PRStatus.State == "MERGED" {
			d.landMerged(s.Slug) // seen merged already; held while its agent was at work
			continue
		}
		repo := d.ghRepo(s)
		c, done, err := ghCommand(context.Background(), repo, "pr", "view", strconv.Itoa(s.PR), "--repo", repo, "--json", "state")
		if err != nil {
			continue
		}
		out, err := c.Output()
		done()
		if err != nil {
			continue
		}
		var v struct {
			State string `json:"state"`
		}
		json.Unmarshal(out, &v)
		if v.State == "MERGED" {
			d.landMerged(s.Slug)
		}
	}
}

// ---- editor.open (MCP → nvim) ----

type editorP struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Note string `json:"note"`
	Slug string `json:"slug"`
}

func (d *Daemon) hEditorOpen(p editorP) (any, error) {
	if p.Path == "" {
		return nil, errors.New("path required")
	}
	if !filepath.IsAbs(p.Path) && p.Slug != "" {
		if s, err := d.snapshot(p.Slug); err == nil {
			p.Path = filepath.Join(s.Path, p.Path)
		}
	}
	d.emit("editor.open", p)
	return map[string]any{"ok": true}, nil
}

// ---- pekoe init ----

type initP struct {
	Path string `json:"path"`
}

func (d *Daemon) hInitDetect(p initP) (any, error) {
	repo, err := resolveRepo(p.Path)
	if err != nil {
		return nil, err
	}
	d.resolved(repo)
	return initdetect.Detect(repo.Dir, repo.ID)
}

type initWriteP struct {
	Path string `json:"path"`
	TOML string `json:"toml"`
	Over bool   `json:"overwrite"`
}

func (d *Daemon) hInitWrite(p initWriteP) (any, error) {
	repo, err := resolveRepo(p.Path)
	if err != nil {
		return nil, err
	}
	d.resolved(repo)
	dst := paths.RepoConfig(repo.ID)
	if _, err := os.Stat(dst); err == nil && !p.Over {
		return nil, fmt.Errorf("%s already exists", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), paths.DirPerm); err != nil {
		return nil, err
	}
	// repo_dir: the main checkout, where pekoe init then opens the main session
	return map[string]any{"path": dst, "repo_dir": repo.Dir}, os.WriteFile(dst, []byte(p.TOML), paths.FilePerm)
}

// ---- review surface (nvim in the session's review window) ----

type surfaceP struct {
	Slug   string `json:"slug"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// hReviewSurface swaps the right pane to nvim (claude keeps running in its
// own window). nvim gets PEKOE_SESSION and opens :PekoeReview by itself.
func (d *Daemon) hReviewSurface(p surfaceP) (any, error) {
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("nvim"); err != nil {
		return nil, errors.New("nvim not found; set [review] surface = \"tui\"")
	}
	d.hReviewStart(slugP{Slug: p.Slug})
	if d.Eng.Alive(p.Slug, engine.WinReview) {
		return nil, nil
	}
	cmd := "nvim"
	if sock := nvimSocket(p.Slug); sock != "" {
		// its server socket where the hooks sandbox cannot connect
		// (paths.NvimDir), not in $TMPDIR
		cmd += " --listen " + shellQuote(sock)
	}
	env := append(append([]string{}, s.Env...), "PEKOE_SESSION="+p.Slug, "PEKOE_REVIEW=1", "PEKOE_SOCK="+paths.Socket())
	// The plugin directory is pekoed's own, never the caller's: nvim reads
	// "|" in an Ex command as a separator ("set rtp+=/x | !cmd" would run
	// cmd outside the agent's sandbox). It reaches nvim through the
	// environment, so no path is spliced into the command. After the
	// user's config: plugin managers like lazy.nvim reset rtp at startup.
	if rtp := nvimPluginDir(); rtp != "" {
		env = append(env, "PEKOE_NVIM_PLUGIN="+rtp)
		cmd += " -c " + shellQuote(`lua vim.opt.rtp:append(vim.env.PEKOE_NVIM_PLUGIN); vim.cmd.runtime("plugin/pekoe.lua")`)
	}
	return nil, d.Eng.Spawn(engine.Spawn{Slug: p.Slug, Window: engine.WinReview, Dir: s.Path, Env: env, Command: cmd, Width: p.Width, Height: p.Height})
}

// nvimSocket is the review surface's nvim server socket for slug, in
// paths.NvimDir; a socket left by an nvim that is gone is removed. "": the
// directory cannot be made or the path is too long for a unix socket
// (nvim then makes its own in $TMPDIR, as before).
func nvimSocket(slug string) string {
	dir := paths.NvimDir()
	if err := os.MkdirAll(dir, paths.DirPerm); err != nil {
		log.Printf("review surface: %v", err)
		return ""
	}
	sum := sha256.Sum256([]byte(slug))
	sock := filepath.Join(dir, hex.EncodeToString(sum[:])[:12]+".sock")
	if len(sock) >= 100 { // sun_path: 104 bytes on macOS
		log.Printf("review surface: %s is too long for a socket; nvim makes its own", sock)
		return ""
	}
	if fi, err := os.Lstat(sock); err == nil && fi.Mode()&os.ModeSocket != 0 {
		os.Remove(sock) // the review window is not alive (checked by the caller)
	}
	return sock
}

func nvimPluginDir() string {
	if v := os.Getenv("PEKOE_NVIM_RTP"); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	for _, c := range []string{filepath.Join(filepath.Dir(exe), "..", "nvim"), filepath.Join(filepath.Dir(exe), "..", "share", "pekoe", "nvim")} {
		if _, err := os.Stat(filepath.Join(c, "lua", "pekoe", "init.lua")); err == nil {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	return ""
}

type windowP struct {
	Slug   string `json:"slug"`
	Window string `json:"window"`
}

func (d *Daemon) hWindowKill(p windowP) (any, error) {
	if p.Window == engine.WinAgent {
		return nil, errors.New("use session.kill for the agent window")
	}
	if p.Window == engine.WinDev {
		// closing the dev window stops a running hook: dev_stop runs
		d.devMu.Lock()
		err := d.stopDev(p.Slug, false)
		d.devMu.Unlock()
		if err != nil {
			log.Printf("window.kill %s: %v", p.Slug, err)
		}
	}
	_ = d.Eng.Kill(p.Slug, p.Window)
	if p.Window == engine.WinDev {
		d.update(p.Slug, devWindowClosed)
	}
	if p.Window == engine.WinReview {
		// leaving the review surface: back to done unless comments are pending
		_, _ = d.hReviewEnd(slugP{Slug: p.Slug})
	}
	if p.Window == engine.WinRun {
		_, err := d.hRunClose(slugP{Slug: p.Slug})
		return nil, err
	}
	return nil, nil
}
