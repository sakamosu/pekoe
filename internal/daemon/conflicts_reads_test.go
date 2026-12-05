package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pekoe/internal/state"
)

// readEvent is a successful Read of path (PostToolUse), as Claude Code
// sends it.
func readEvent(t *testing.T, d *Daemon, slug, path string) {
	t.Helper()
	event(t, d, "PostToolUse", slug, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": path, "offset": 1, "limit": 20}})
}

func readsOf(d *Daemon, slug string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for p := range d.cf.read[slug] {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func sessionOf(t *testing.T, d *Daemon, slug string) state.Session {
	t.Helper()
	return call[state.Session](t, d, "session.get", map[string]any{"slug": slug})
}

func listReads(t *testing.T, d *Daemon) []ConflictPair {
	t.Helper()
	return call[[]ConflictPair](t, d, "conflicts.list", map[string]any{"reads": true})
}

// A successful Read adds the file to the session's read set, relative to
// its worktree; a path outside it and other tools do not.
func TestReadSetObserved(t *testing.T) {
	d, wa, _ := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	readEvent(t, d, "a", filepath.Join(wa, "sub", "g.go"))
	readEvent(t, d, "a", filepath.Join(t.TempDir(), "outside.txt"))
	readEvent(t, d, "a", "relative.txt")
	event(t, d, "PostToolUse", "a", map[string]any{"tool_name": "Grep", "tool_input": map[string]any{"path": filepath.Join(wa, "grep.txt")}})
	event(t, d, "PreToolUse", "a", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(wa, "pre.txt")}})
	if got := readsOf(d, "a"); !slices.Equal(got, []string{"f.txt", "sub/g.go"}) {
		t.Fatalf("read set: %v", got)
	}
	if got := readsOf(d, "b"); len(got) != 0 {
		t.Fatalf("b's read set: %v", got)
	}
}

// A file a read and b changes is on a's stale (b's stays empty: the
// relation has a direction). Once a changes it too, it leaves stale for
// Overlaps.
func TestStaleWriteRead(t *testing.T) {
	d, wa, wb := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	editLine(t, wb, 2, "from b")
	listReads(t, d)
	a, b := sessionOf(t, d, "a"), sessionOf(t, d, "b")
	want := []state.StaleRead{{Kind: "session", Peer: "b", Files: []string{"f.txt"}}}
	if !reflect.DeepEqual(a.Stale, want) || len(a.Overlaps) != 0 {
		t.Fatalf("a: stale %+v overlaps %+v", a.Stale, a.Overlaps)
	}
	if len(b.Stale) != 0 || len(b.Overlaps) != 0 {
		t.Fatalf("b: stale %+v overlaps %+v", b.Stale, b.Overlaps)
	}

	editLine(t, wa, 11, "from a")
	listReads(t, d)
	a = sessionOf(t, d, "a")
	if len(a.Stale) != 0 || len(a.Overlaps) != 1 || a.Overlaps[0].Slug != "b" {
		t.Fatalf("a after changing it: stale %+v overlaps %+v", a.Stale, a.Overlaps)
	}
}

// A commit on the base shows on the sessions that read or change the file
// it changed (kind base), and goes away when they rebase onto it.
func TestStaleBaseMoved(t *testing.T) {
	d, wa, wb := twoSessions(t)
	repo := sessionOf(t, d, "a").RepoDir
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	editLine(t, wb, 11, "from b")
	listReads(t, d)
	if a := sessionOf(t, d, "a"); len(a.Stale) != 1 || a.Stale[0].Kind != "session" {
		t.Fatalf("a before the base moved: %+v", a.Stale)
	}

	editLine(t, repo, 2, "from main")
	commit(t, repo)
	ps := listReads(t, d)
	a, b := sessionOf(t, d, "a"), sessionOf(t, d, "b")
	if !slices.ContainsFunc(a.Stale, func(r state.StaleRead) bool {
		return r.Kind == "base" && r.Peer == "main" && slices.Equal(r.Files, []string{"f.txt"}) && len(r.Changed) == 0
	}) {
		t.Fatalf("a: %+v", a.Stale)
	}
	if want := []state.StaleRead{{Kind: "base", Peer: "main", Changed: []string{"f.txt"}}}; !reflect.DeepEqual(b.Stale, want) {
		t.Fatalf("b: %+v", b.Stale)
	}
	if !slices.ContainsFunc(ps, func(p ConflictPair) bool { return p.Status == "base" && p.A == "b" && p.B == "main" }) {
		t.Fatalf("pairs: %+v", ps)
	}

	run(t, wa, "git", "rebase", "-q", "main")
	listReads(t, d)
	a = sessionOf(t, d, "a")
	if slices.ContainsFunc(a.Stale, func(r state.StaleRead) bool { return r.Kind == "base" }) {
		t.Fatalf("a after rebasing: %+v", a.Stale)
	}
}

// What stale adds changes nothing that was there: Overlaps (and the ⚠N the
// TUI counts from it), conflicts.list without reads, merge.check.
func TestStaleLeavesForecastAlone(t *testing.T) {
	d, wa, wb := twoSessions(t)
	editLine(t, wa, 2, "from a")
	editLine(t, wb, 2, "from b")
	os.WriteFile(filepath.Join(wb, "g.txt"), []byte("b\n"), 0o644)
	commit(t, wa)
	commit(t, wb)
	before := call[[]ConflictPair](t, d, "conflicts.list", map[string]any{})
	a0 := sessionOf(t, d, "a")
	check0 := call[[]state.MergeCheck](t, d, "merge.check", map[string]any{"slug": "a"})

	readEvent(t, d, "a", filepath.Join(wa, "g.txt")) // b added it
	after := call[[]ConflictPair](t, d, "conflicts.list", map[string]any{})
	a1 := sessionOf(t, d, "a")
	check1 := call[[]state.MergeCheck](t, d, "merge.check", map[string]any{"slug": "a"})
	if len(a1.Stale) != 1 {
		t.Fatalf("no stale to test with: %+v", a1.Stale)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("conflicts.list changed:\n%+v\n%+v", before, after)
	}
	if !reflect.DeepEqual(a0.Overlaps, a1.Overlaps) || len(a1.Overlaps) != 1 {
		t.Fatalf("overlaps changed:\n%+v\n%+v", a0.Overlaps, a1.Overlaps)
	}
	if !reflect.DeepEqual(check0, check1) {
		t.Fatalf("merge.check changed:\n%+v\n%+v", check0, check1)
	}
}

// conflicts.list with reads adds the read and base relations; without the
// token too, and within agentConflictsEvery it answers from the last scan.
func TestConflictsListReads(t *testing.T) {
	d, wa, wb := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	editLine(t, wb, 2, "from b")
	agent := &Caller{}
	agentList := func(reads bool) []ConflictPair {
		t.Helper()
		r, err := d.CallAs(agent, "conflicts.list", json.RawMessage(fmt.Sprintf(`{"reads":%v}`, reads)))
		if err != nil {
			t.Fatal(err)
		}
		return r.([]ConflictPair)
	}
	ps := agentList(true)
	if len(ps) != 1 || ps[0].Status != "read" || ps[0].A != "a" || ps[0].B != "b" || !slices.Equal(ps[0].Files, []string{"f.txt"}) {
		t.Fatalf("reads: %+v", ps)
	}
	if ps := agentList(false); len(ps) != 0 {
		t.Fatalf("without reads: %+v", ps)
	}
	d.cf.mu.Lock()
	scanned := d.cf.scanned
	d.cf.mu.Unlock()

	// within the window: no scan, the relations of the last one
	readEvent(t, d, "b", filepath.Join(wb, "x.txt"))
	run(t, wb, "git", "checkout", "-q", "--", "f.txt")
	if ps := agentList(true); len(ps) != 1 || ps[0].Status != "read" {
		t.Fatalf("cached reads: %+v", ps)
	}
	d.cf.mu.Lock()
	same := d.cf.scanned.Equal(scanned)
	d.cf.mu.Unlock()
	if !same {
		t.Fatal("an agent call within the window scanned")
	}
	// with the token: scanned again, b no longer changes f.txt
	if ps := listReads(t, d); len(ps) != 0 {
		t.Fatalf("fresh scan: %+v", ps)
	}
}

// Each relation is recorded once, however many scans see it; conflicts.log
// counts them by kind, file and day, and lands next to them.
func TestPeerLogOnce(t *testing.T) {
	d, wa, wb := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	editLine(t, wb, 2, "from b")
	for range 3 {
		listReads(t, d)
	}
	d.cf.mu.Lock()
	d.cf.logged = nil // as after a restart: the table itself refuses the second row
	d.cf.mu.Unlock()
	listReads(t, d)
	if err := d.DB.LogLand(state.LandRecord{RepoID: "r", Slug: "a", OK: true}); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.LogLand(state.LandRecord{RepoID: "r", Slug: "b", Reason: state.LandRebase}); err != nil {
		t.Fatal(err)
	}
	sum := call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{"days": 7})
	if sum.Kinds[state.PeerReadPeer] != 1 || len(sum.Kinds) != 1 {
		t.Fatalf("kinds: %+v", sum.Kinds)
	}
	if !reflect.DeepEqual(sum.Files, []state.Count{{Name: "f.txt", N: 1}}) {
		t.Fatalf("files: %+v", sum.Files)
	}
	if len(sum.Days) != 1 || sum.Days[0].Name != time.Now().Format("2006-01-02") || sum.Days[0].N != 1 {
		t.Fatalf("days: %+v", sum.Days)
	}
	if sum.Lands != (state.LandSummary{OK: 1, Rebase: 1}) {
		t.Fatalf("lands: %+v", sum.Lands)
	}
	// conflicts.log answers without the token too
	if _, err := d.CallAs(&Caller{}, "conflicts.log", nil); err != nil {
		t.Fatal(err)
	}
}

// A conflict is recorded once for each side.
func TestPeerLogConflict(t *testing.T) {
	d, wa, wb := twoSessions(t)
	editLine(t, wa, 2, "from a")
	editLine(t, wb, 2, "from b")
	commit(t, wa)
	commit(t, wb)
	call[[]ConflictPair](t, d, "conflicts.list", map[string]any{})
	sum := call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{})
	if sum.Kinds[state.PeerConflict] != 2 {
		t.Fatalf("kinds: %+v", sum.Kinds)
	}
}

// The read set goes with the session, and stops growing at maxReads.
func TestReadSetDroppedAndCapped(t *testing.T) {
	d, wa, _ := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	if len(readsOf(d, "a")) != 1 {
		t.Fatal("not read")
	}
	d.forget("a")
	if got := readsOf(d, "a"); len(got) != 0 {
		t.Fatalf("read set after forget: %v", got)
	}

	d.mu.Lock()
	b := d.sessions["b"]
	d.mu.Unlock()
	for i := range maxReads {
		d.noteRead("b", "Read", json.RawMessage(fmt.Sprintf(`{"file_path":%q}`, filepath.Join(b.Path, fmt.Sprintf("f%d.txt", i)))), "")
	}
	readEvent(t, d, "b", filepath.Join(b.Path, "one-more.txt"))
	got := readsOf(d, "b")
	if len(got) != maxReads || slices.Contains(got, "one-more.txt") {
		t.Fatalf("read set: %d files, one-more %v", len(got), slices.Contains(got, "one-more.txt"))
	}
}

// Lands that get as far as the rebase are counted in land_log: through,
// stopped by the rebase, stopped by the tests.
func TestLandLogged(t *testing.T) {
	d, _, repo := setup(t)
	// land's rebase (pekoed's git, in this process) replays the commits
	// and needs a committer; run gives its own git one, as CI has none
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	newSession := func(branch, slug string) state.Session {
		call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": branch})
		return waitState(t, d, slug, state.Running, state.Idle)
	}
	x, y := newSession("feat/x", "feat-x"), newSession("feat/y", "feat-y")
	os.WriteFile(filepath.Join(x.Path, "a.txt"), []byte("x\n2\n3\n"), 0o644)
	commit(t, x.Path)
	os.WriteFile(filepath.Join(y.Path, "y.txt"), []byte("y\n"), 0o644)
	commit(t, y.Path)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("main\n2\n3\n"), 0o644)
	commit(t, repo)

	if err := callErr(d, "land", map[string]any{"slug": "feat-x"}); err == nil || !strings.Contains(err.Error(), "rebase") {
		t.Fatalf("land feat-x: %v", err)
	}
	writeRepoConfig(t, d, repo, "[hooks]\ntest = \"false\"\n")
	if err := callErr(d, "land", map[string]any{"slug": "feat-y"}); err == nil || !strings.Contains(err.Error(), "tests failed") {
		t.Fatalf("land feat-y: %v", err)
	}
	writeRepoConfig(t, d, repo, "[hooks]\ntest = \"true\"\n")
	call[map[string]any](t, d, "land", map[string]any{"slug": "feat-y"})
	// refused before the rebase: not a land that ran
	callErr(d, "land", map[string]any{"slug": "nope"})

	sum := call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{})
	if sum.Lands != (state.LandSummary{OK: 1, Rebase: 1, Test: 1}) {
		t.Fatalf("lands: %+v", sum.Lands)
	}
}

// restartDaemon stops d as a restart would (the DB closed, the lock let
// go) and restores a new pekoed from the same state.db.
func restartDaemon(t *testing.T, d *Daemon) *Daemon {
	t.Helper()
	d.DB.Close()
	d.releaseLock()
	d2, err := New()
	if err != nil {
		t.Fatal(err)
	}
	d2.Eng = newFake()
	t.Cleanup(func() { d2.DB.Close(); d2.releaseLock() })
	d2.restore()
	return d2
}

// The read sets survive a restart (peer_reads): what a session read before
// it still makes a relation after. Rows of sessions that are gone, or of
// an older session of the same name, are dropped on restore; removing a
// session drops its rows.
func TestReadSetSurvivesRestart(t *testing.T) {
	d, wa, wb := twoSessions(t)
	readEvent(t, d, "a", filepath.Join(wa, "f.txt"))
	bashEvent(t, d, "b", wb, "cat g.txt") // g.txt does not exist: not a read
	os.WriteFile(filepath.Join(wb, "h.txt"), []byte("h\n"), 0o644)
	bashEvent(t, d, "b", wb, "cat h.txt")
	d.DB.AddReads("gone", "2026-01-01T00:00:00Z", []string{"x.txt"})
	d.DB.AddReads("a", "2000-01-01T00:00:00Z", []string{"older.txt"}) // an earlier "a"

	d2 := restartDaemon(t, d)
	if got := readsOf(d2, "a"); !slices.Equal(got, []string{"f.txt"}) {
		t.Fatalf("a's read set after restart: %v", got)
	}
	if got := readsOf(d2, "b"); !slices.Equal(got, []string{"h.txt"}) {
		t.Fatalf("b's read set after restart: %v", got)
	}
	rows, _ := d2.DB.Reads()
	for _, r := range rows {
		if r.Slug == "gone" || r.File == "older.txt" {
			t.Fatalf("kept after restore: %+v", rows)
		}
	}

	editLine(t, wb, 2, "from b")
	ps := listReads(t, d2)
	if len(ps) != 1 || ps[0].Status != "read" || ps[0].A != "a" || ps[0].B != "b" {
		t.Fatalf("reads after restart: %+v", ps)
	}
	if sum := call[state.PeerLogSummary](t, d2, "conflicts.log", map[string]any{}); sum.Kinds[state.PeerReadPeer] != 1 {
		t.Fatalf("peer log after restart: %+v", sum.Kinds)
	}

	d2.forget("a")
	rows, _ = d2.DB.Reads()
	if len(rows) != 1 || rows[0].Slug != "b" {
		t.Fatalf("rows after forgetting a: %+v", rows)
	}
}

// The chances for a relation are counted: a pair of sessions open at once
// once however many scans see it (a restart too), and a base move once
// per session and base tip.
func TestPeerChancesLogged(t *testing.T) {
	d, _, _ := twoSessions(t)
	repo := sessionOf(t, d, "a").RepoDir
	chances := func(d *Daemon) state.ChanceSummary {
		t.Helper()
		return call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{}).Chances
	}
	listReads(t, d)
	listReads(t, d)
	if c := chances(d); c != (state.ChanceSummary{Pairs: 1}) {
		t.Fatalf("chances: %+v", c)
	}
	editLine(t, repo, 11, "from main")
	commit(t, repo)
	listReads(t, d)
	listReads(t, d)
	if c := chances(d); c != (state.ChanceSummary{Pairs: 1, BaseMoves: 2}) {
		t.Fatalf("chances after the base moved: %+v", c)
	}
	d2 := restartDaemon(t, d)
	listReads(t, d2)
	if c := chances(d2); c != (state.ChanceSummary{Pairs: 1, BaseMoves: 2}) {
		t.Fatalf("chances after restart: %+v", c)
	}
	editLine(t, repo, 2, "from main again")
	commit(t, repo)
	listReads(t, d2)
	if c := chances(d2); c != (state.ChanceSummary{Pairs: 1, BaseMoves: 4}) {
		t.Fatalf("chances after the base moved again: %+v", c)
	}
	// a stopped session is out of the race: no new pair with it
	d2.update("b", func(s *state.Session) { s.Stopped = true })
	run(t, repo, "git", "commit", "-q", "--allow-empty", "-m", "empty")
	listReads(t, d2)
	if c := chances(d2); c != (state.ChanceSummary{Pairs: 1, BaseMoves: 5}) {
		t.Fatalf("chances with b stopped: %+v", c)
	}
}
