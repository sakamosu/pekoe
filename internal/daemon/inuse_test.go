package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"

	"pekoe/internal/engine"
	"pekoe/internal/state"
)

func setInUse(fe *fakeEngine, dir string, ps []engine.Leftover, err error) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if fe.inUse == nil {
		fe.inUse = map[string][]engine.Leftover{}
	}
	fe.inUse[dir], fe.inUseErr = ps, err
}

// heldLanding waits for slug's landing to be held, and returns the session.
func heldLanding(t *testing.T, d *Daemon, slug string) state.Session {
	t.Helper()
	var x state.Session
	waitFor(t, func() bool {
		x = call[state.Session](t, d, "session.get", map[string]any{"slug": slug})
		_, busy := d.finishing.Load(slug)
		return (x.LandHeld != "" || x.State == state.Landed) && !busy
	})
	return x
}

// a person's script working in the worktree (the 2026-12-05 case: a
// long run started from their own terminal, and the PR merged meanwhile)
// holds the landing: the worktree is not removed under it, the person is
// told once in the inbox, and once the script is gone the next round
// lands it and withdraws the item.
func TestLandWaitsForWorktreeInUse(t *testing.T) {
	d, count := landingSetup(t)
	fe := d.Eng.(*fakeEngine)
	s := call[state.Session](t, d, "session.get", map[string]any{"slug": "feat-x"})
	d.setState("feat-x", state.Idle, "")
	setInUse(fe, s.Path, []engine.Leftover{{PID: 4242, Command: "/bin/bash phase0/run-series.sh"}}, nil)
	poll(d)
	d.watchMerges()
	x := heldLanding(t, d, "feat-x")
	if x.State == state.Landed || !strings.Contains(x.LandHeld, "1 process with a terminal works in the worktree, which pekoe does not stop (4242 /bin/bash phase0/run-series.sh)") {
		t.Fatalf("not held for the script: %+v", x)
	}
	if _, err := os.Stat(s.Path); err != nil {
		t.Fatal("worktree removed under the script")
	}
	if got := teardowns(count); len(got) != 0 {
		t.Fatalf("teardown ran: %v", got)
	}
	items := d.inUseItems("feat-x")
	if len(items) != 1 || items[0].From != callerPekoed || !strings.Contains(items[0].Context, "4242 /bin/bash phase0/run-series.sh") {
		t.Fatalf("inbox: %+v", items)
	}
	id := items[0].ID
	d.watchMerges() // still there: held again, told once
	heldLanding(t, d, "feat-x")
	if n := len(d.inUseItems("feat-x")); n != 1 {
		t.Fatalf("told %d times", n)
	}

	setInUse(fe, s.Path, nil, nil) // the script ended
	d.watchMerges()
	x = waitLanded(t, d, "feat-x")
	if x.LandHeld != "" {
		t.Fatalf("landed: %+v", x)
	}
	if _, err := os.Stat(s.Path); !os.IsNotExist(err) {
		t.Fatal("worktree not removed once the script ended")
	}
	it, err := d.DB.InboxGet(id)
	if err != nil || it.Status != state.InboxWithdrawn {
		t.Fatalf("inbox item after landing: %+v %v", it, err)
	}
}

// a system that cannot tell lands as before; a check that failed this
// time holds (the next round asks again), and tells nobody in the inbox.
func TestLandInUseCannotTell(t *testing.T) {
	t.Run("unsupported", func(t *testing.T) {
		d, _ := landingSetup(t)
		fe := d.Eng.(*fakeEngine)
		s := call[state.Session](t, d, "session.get", map[string]any{"slug": "feat-x"})
		d.setState("feat-x", state.Idle, "")
		setInUse(fe, s.Path, nil, engine.ErrUnsupported)
		poll(d)
		d.watchMerges()
		waitLanded(t, d, "feat-x")
		if _, err := os.Stat(s.Path); !os.IsNotExist(err) {
			t.Fatal("worktree not removed")
		}
	})
	t.Run("failed", func(t *testing.T) {
		d, _ := landingSetup(t)
		fe := d.Eng.(*fakeEngine)
		s := call[state.Session](t, d, "session.get", map[string]any{"slug": "feat-x"})
		d.setState("feat-x", state.Idle, "")
		setInUse(fe, s.Path, nil, errors.New("lsof: exec format error"))
		poll(d)
		d.watchMerges()
		x := heldLanding(t, d, "feat-x")
		if x.State == state.Landed || !strings.Contains(x.LandHeld, "could not tell whether a process works in the worktree: lsof: exec format error") {
			t.Fatalf("not held: %+v", x)
		}
		if n := len(d.inUseItems("feat-x")); n != 0 {
			t.Fatalf("inbox items: %d", n)
		}
		setInUse(fe, s.Path, nil, nil)
		d.watchMerges()
		waitLanded(t, d, "feat-x")
	})
}
