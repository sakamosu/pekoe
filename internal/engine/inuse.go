package engine

// In use: whether someone works in a worktree that a session's landing
// would remove (docs/design.md "片付けで止めるプロセス"). The cleanup
// stops only what the session's windows left behind (leftover.go); a
// person's script, shell or editor that runs in the worktree is not
// stopped, and removing the directory under it leaves it working in a
// directory that is gone (its writes fail, a shell's next command may
// not run). So a landing first asks: does a process of this user, with a
// terminal, work in the worktree (its working directory is there), that
// is not one the session's windows started? Then the worktree stays.
//
// Only a process with a controlling terminal counts: one a person runs
// from a terminal (a script, a shell, an editor). What has none is a
// daemon (git's fsmonitor, a database a setup hook started: teardown is
// for them), something an agent's Bash tool set off with setsid (the
// leftovers), or a GUI app's helper; such a process would hold the
// landing until someone found and stopped it by hand.

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrUnsupported: this system cannot tell processes' working directories.
var ErrUnsupported = errors.New("telling which processes work in a directory is not supported on this system")

// inUseRule picks, from the process table, the processes working in a
// worktree that the session's own windows did not start.
type inUseRule struct {
	slug   string
	socket string // the tmux server's socket path, as in $TMUX
	dir    string
	// keepTree: these processes and all under them are not counted (the
	// roots of the session's own panes, pekoed). keepOnly: only these
	// (the tmux server, pekoed's parents).
	keepTree, keepOnly []int
}

// candidates is the processes of procs that may count: with a terminal
// (ttys: pid -> ps's tty), not pekoe's and not born in the session's
// windows (env, as leftovers are told).
func (r inUseRule) candidates(procs map[int]proc, ttys map[int]string, env func(pid int) []string) []int {
	tree := map[int]bool{}
	for _, p := range r.keepTree {
		tree[p] = true
	}
	only := map[int]bool{}
	for _, p := range r.keepOnly {
		only[p] = true
	}
	kept := func(pid int) bool {
		for n := 0; pid > 1 && n < 4096; n++ {
			if tree[pid] {
				return true
			}
			p, ok := procs[pid]
			if !ok {
				return false
			}
			pid = p.ppid
		}
		return false
	}
	var out []int
	for pid := range procs {
		if pid <= 1 || only[pid] || !hasTTY(ttys[pid]) || kept(pid) {
			continue
		}
		if bornIn(env(pid), r.slug, r.socket) {
			continue // the session's own: the landing closes or stops it
		}
		out = append(out, pid)
	}
	return out
}

// pick is the candidates whose working directory is in the worktree.
func (r inUseRule) pick(procs map[int]proc, ttys map[int]string, env func(int) []string, cwds func([]int) (map[int]string, error)) ([]proc, error) {
	look := r.candidates(procs, ttys, env)
	if len(look) == 0 {
		return nil, nil
	}
	cwd, err := cwds(look)
	if err != nil {
		return nil, err
	}
	dirs := []string{filepath.Clean(r.dir)}
	if real, err := filepath.EvalSymlinks(r.dir); err == nil {
		dirs = append(dirs, real)
	}
	var out []proc
	for _, pid := range look {
		if within(cwd[pid], dirs) {
			out = append(out, procs[pid])
		}
	}
	return out, nil
}

// hasTTY reports whether ps's tty column names a terminal ("??" on
// macOS, "?" on Linux: none).
func hasTTY(t string) bool {
	return strings.Trim(t, "?-") != ""
}

// listTTYs is ps's tty column: pid -> tty.
func listTTYs() (map[int]string, error) {
	c := exec.Command("ps", "-A", "-o", "pid=,tty=")
	c.Env = append(os.Environ(), "LC_ALL=C")
	out, err := c.Output()
	if err != nil {
		return nil, err
	}
	return parseTTYs(out), nil
}

func parseTTYs(out []byte) map[int]string {
	m := map[int]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil {
			m[pid] = f[1]
		}
	}
	return m
}

// InUse lists the processes of this user that work in dir (their working
// directory is in it) and run with a terminal, other than what slug's
// windows started (closed or stopped by the landing), pekoed and the tmux
// server: a person's script, shell or editor there. ErrUnsupported when
// this system cannot tell; another error when it could not this time.
func (t *Tmux) InUse(slug, dir string) ([]Leftover, error) {
	if !cwdsSupported {
		return nil, ErrUnsupported
	}
	out, err := t.run("display-message", "-p", "#{socket_path}\t#{pid}")
	if err != nil {
		return nil, err
	}
	sock, spid, _ := strings.Cut(strings.TrimSpace(out), "\t")
	server, _ := strconv.Atoi(spid)
	panes, err := t.Panes()
	if err != nil {
		return nil, err
	}
	ttys, err := listTTYs()
	if err != nil {
		return nil, err
	}
	procs, err := listProcs()
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	r := inUseRule{slug: slug, socket: sock, dir: dir, keepTree: []int{self}, keepOnly: append([]int{server}, ancestors(procs, self)...)}
	for _, p := range panes {
		// a dead pane's pid may be another process's by now: only a
		// child of the server is the pane's
		if pp, ok := procs[p.PID]; ok && p.Slug == slug && !p.Dead && p.PID > 1 && pp.ppid == server {
			r.keepTree = append(r.keepTree, p.PID)
		}
	}
	ps, err := r.pick(procs, ttys, procEnv, procCwdsChecked)
	if err != nil {
		return nil, err
	}
	res := make([]Leftover, 0, len(ps))
	for _, p := range ps {
		res = append(res, Leftover{PID: p.pid, Command: p.cmd})
	}
	return res, nil
}
