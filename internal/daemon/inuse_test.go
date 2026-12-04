package daemon

import (
	"errors"
	"os"
	"path/filepath"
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

// the person answering the item ("they keep running") is not asked again
// every round while the hold lasts; once the processes go but the landing
// still waits for something else, the open item is withdrawn.
func TestLandInUseToldOncePerHold(t *testing.T) {
	d, _ := landingSetup(t)
	fe := d.Eng.(*fakeEngine)
	s := call[state.Session](t, d, "session.get", map[string]any{"slug": "feat-x"})
	d.setState("feat-x", state.Idle, "")
	setInUse(fe, s.Path, []engine.Leftover{{PID: 4242, Command: "sh run.sh"}}, nil)
	poll(d)
	d.watchMerges()
	heldLanding(t, d, "feat-x")
	items := d.inUseItems("feat-x")
	if len(items) != 1 {
		t.Fatalf("inbox: %+v", items)
	}
	call[any](t, d, "inbox.answer", map[string]any{"id": items[0].ID, "rev": items[0].Rev, "choice": 1})
	for i := 0; i < 3; i++ {
		d.watchMerges()
		heldLanding(t, d, "feat-x")
	}
	all := d.inUseItemsIn("feat-x", state.InboxOpen, state.InboxAnswered, state.InboxDismissed, state.InboxWithdrawn)
	if len(all) != 1 || all[0].Status != state.InboxAnswered {
		t.Fatalf("asked again after the answer: %+v", all)
	}

	// a hold for the processes and uncommitted work: once the processes
	// go, the open item is withdrawn while the landing still waits
	d2, _ := landingSetup(t)
	fe2 := d2.Eng.(*fakeEngine)
	s2 := call[state.Session](t, d2, "session.get", map[string]any{"slug": "feat-x"})
	d2.setState("feat-x", state.Idle, "")
	setInUse(fe2, s2.Path, []engine.Leftover{{PID: 4242, Command: "sh run.sh"}}, nil)
	os.WriteFile(filepath.Join(s2.Path, "wip.txt"), []byte("x\n"), 0o644)
	poll(d2)
	d2.watchMerges()
	heldLanding(t, d2, "feat-x")
	if n := len(d2.inUseItems("feat-x")); n != 1 {
		t.Fatalf("open items: %d", n)
	}
	setInUse(fe2, s2.Path, nil, nil)
	d2.watchMerges()
	x := heldLanding(t, d2, "feat-x")
	if x.State == state.Landed || !strings.Contains(x.LandHeld, "uncommitted") || strings.Contains(x.LandHeld, "process") {
		t.Fatalf("held: %+v", x)
	}
	waitFor(t, func() bool { return len(d2.inUseItems("feat-x")) == 0 })
}
