package engine

import (
	"errors"
	"os/exec"
	"reflect"
	"runtime"
	"sort"
	"syscall"
	"testing"
	"time"
)

// pick counts a person's processes with a terminal working in the
// worktree, and leaves what the session's windows started (by the pane
// or the environment), pekoed's, the server's, daemons without a
// terminal, and what works elsewhere (or in a worktree whose name only
// starts the same).
func TestInUsePick(t *testing.T) {
	const wt = "/w/repo/feat-x"
	a := []string{"PEKOE_SESSION=feat-x", "TMUX=/s/pekoe,10,0"}
	procs := map[int]proc{}
	ttys := map[int]string{}
	env := map[int][]string{}
	cwd := map[int]string{}
	add := func(pid, ppid int, tty string, e []string, dir string) {
		procs[pid] = proc{pid: pid, ppid: ppid, cmd: "p"}
		ttys[pid], env[pid], cwd[pid] = tty, e, dir
	}
	add(10, 1, "??", nil, "/")                                                        // the tmux server
	add(20, 1, "??", nil, "/")                                                        // pekoed
	add(21, 20, "??", nil, wt)                                                        // a hook pekoed runs there
	add(30, 10, "ttys001", nil, wt)                                                   // the session's pane (zsh: env unreadable)
	add(31, 30, "ttys001", a, wt)                                                     // its agent
	add(40, 1, "??", a, wt)                                                           // a leftover of the agent's (no terminal)
	add(41, 1, "ttys009", a, wt)                                                      // born in its window, with a terminal
	add(50, 1, "??", []string{"HOME=/h"}, wt)                                         // git fsmonitor, a setup's database
	add(60, 1, "ttys002", nil, "/Users/me")                                           // a person's login shell elsewhere
	add(61, 60, "ttys002", nil, wt)                                                   // the person's script in the worktree
	add(62, 61, "ttys002", nil, wt+"/sub")                                            // its child, in a subdirectory
	add(63, 60, "ttys002", nil, wt+"-2")                                              // another worktree, same prefix
	add(70, 1, "ttys003", nil, wt)                                                    // a person's shell in the worktree
	add(80, 10, "ttys004", []string{"PEKOE_SESSION=other", "TMUX=/s/pekoe,10,0"}, wt) // another session's agent cd'd in
	r := inUseRule{slug: "feat-x", socket: "/s/pekoe", dir: wt, keepTree: []int{20, 30}, keepOnly: []int{10}}
	var asked []int
	got, err := r.pick(procs, ttys, func(pid int) []string { return env[pid] }, func(pids []int) (map[int]string, error) {
		asked = append(asked, pids...)
		return cwd, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, p := range got {
		pids = append(pids, p.pid)
	}
	sort.Ints(pids)
	if want := []int{61, 62, 70, 80}; !reflect.DeepEqual(pids, want) {
		t.Fatalf("picked %v, want %v", pids, want)
	}
	sort.Ints(asked)
	if want := []int{60, 61, 62, 63, 70, 80}; !reflect.DeepEqual(asked, want) {
		t.Errorf("working directories asked of %v, want only candidates %v", asked, want)
	}

	// working directories that cannot be read: the error, not "nobody"
	boom := errors.New("lsof: not found")
	if _, err := r.pick(procs, ttys, func(pid int) []string { return env[pid] }, func([]int) (map[int]string, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("err %v, want %v", err, boom)
	}
}

func TestHasTTY(t *testing.T) {
	for tty, want := range map[string]bool{"ttys001": true, "pts/3": true, "??": false, "?": false, "": false, "-": false, "console": true} {
		if got := hasTTY(tty); got != want {
			t.Errorf("hasTTY(%q) = %v, want %v", tty, got, want)
		}
	}
}

func TestParseTTYs(t *testing.T) {
	got := parseTTYs([]byte("  1 ??\n 812 ttys003\nbad\n 9 pts/1\n"))
	want := map[int]string{1: "??", 812: "ttys003", 9: "pts/1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

// on the running system (macOS: ps's tty, lsof's cwd): a sleep with a
// terminal (script(1) gives it a pty) working in the worktree is found;
// one without (setsid: no controlling terminal), and one elsewhere, are
// not.
func TestInUseRealProcesses(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("script(1)'s arguments here are macOS's")
	}
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("no script(1)")
	}
	wt, other := t.TempDir(), t.TempDir()
	start := func(c *exec.Cmd) *exec.Cmd {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		return c
	}
	start(exec.Command("script", "-q", "/dev/null", "sh", "-c", "cd '"+wt+"' && exec sleep 61"))
	start(exec.Command("script", "-q", "/dev/null", "sh", "-c", "cd '"+other+"' && exec sleep 62"))
	daemon := exec.Command("sleep", "63")
	daemon.Dir = wt
	daemon.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	start(daemon)
	r := inUseRule{slug: "x", socket: "/nowhere", dir: wt}
	// until the answer settles: script(1)'s sh has a terminal and works in
	// the worktree too for the moment between its cd and its exec of
	// sleep (a fast machine, such as CI's, reads it then), so the first
	// thing found is not the answer. What is wrongly found (the setsid
	// sleep, the one elsewhere) stays, and fails at the deadline.
	want := []string{"sleep 61"}
	var cmds []string
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		procs, err := listProcs()
		if err != nil {
			t.Skipf("ps: %v", err)
		}
		ttys, err := listTTYs()
		if err != nil {
			t.Skipf("ps: %v", err)
		}
		got, err := r.pick(procs, ttys, procEnv, procCwdsChecked)
		if err != nil {
			t.Fatal(err)
		}
		cmds = cmds[:0]
		for _, p := range got {
			cmds = append(cmds, p.cmd)
		}
		if reflect.DeepEqual(cmds, want) || time.Now().After(end) {
			break
		}
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Fatalf("found %q, want only the sleep with a terminal in the worktree", cmds)
	}
}
