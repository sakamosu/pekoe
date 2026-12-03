package daemon

import (
	"strings"
	"testing"

	"pekoe/internal/state"
)

// wait's ci (docs/orchestration.md "2. 待ち合わせ"): told once when every
// check of a PR's head has finished, with the result and the head; again
// after the head moved, or when the same head settles with another result
// (TestWaitCILateCheck, TestWaitCIRerun). A PR without checks never tells.
func TestWaitCI(t *testing.T) {
	d, _, repo := setup(t)
	ghd := fakeGH(t, "OPEN")
	slug := prSession(t, d, repo)
	d.update(slug, func(s *state.Session) { s.Parent = TapiSlug })
	tapi := agentAs(TapiSlug)
	d.changes.mu.Lock()
	start := d.changes.cursorLocked()
	d.changes.mu.Unlock()
	// the ci changes so far, as their summaries
	cis := func() []string {
		d.changes.mu.Lock()
		defer d.changes.mu.Unlock()
		var out []string
		for _, c := range d.changes.ring {
			if c.Kind == kindCI {
				out = append(out, c.Summary)
			}
		}
		return out
	}
	step := func(what string, f prFixture, want int) {
		t.Helper()
		f.write(t, ghd)
		poll(d)
		if got := cis(); len(got) != want {
			t.Fatalf("%s: %d ci changes, want %d: %q", what, len(got), want, got)
		}
	}
	const head1, head2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	check := func(name, conclusion string) map[string]any {
		if conclusion == "" {
			return actionsCheck(name, "IN_PROGRESS", "", 1, 2)
		}
		return actionsCheck(name, "COMPLETED", conclusion, 1, 2)
	}
	green := []map[string]any{check("test", "SUCCESS"), check("lint", "SUCCESS"), check("docs", "SKIPPED")}

	step("no checks at all", prFixture{Head: head1}, 0)
	step("only skipped checks", prFixture{Head: head1, Checks: []map[string]any{check("docs", "SKIPPED")}}, 0)
	step("running", prFixture{Head: head1, Checks: []map[string]any{check("test", "SUCCESS"), check("lint", "")}}, 0)
	step("all finished", prFixture{Head: head1, Checks: green}, 1)
	if got, want := cis()[0], slug+": PR #42 ci green: 2 passed, head "+head1; got != want {
		t.Fatalf("green summary: %q, want %q", got, want)
	}
	if st := call[state.Session](t, d, "session.get", map[string]any{"slug": slug}).PRStatus; st.CIHead != head1 {
		t.Fatalf("ci_head: %+v", st)
	}
	step("the same state again", prFixture{Head: head1, Checks: green}, 1)
	step("something else changed", prFixture{Head: head1, Checks: green, Merge: "CLEAN", Decision: "APPROVED"}, 1)
	// a re-run on the same head that ends the same is not told again
	step("re-run started", prFixture{Head: head1, Checks: []map[string]any{check("test", ""), check("lint", "SUCCESS")}}, 1)
	step("re-run finished", prFixture{Head: head1, Checks: green}, 1)
	// after a restart of pekoed the head is still the one told about
	d.mu.Lock()
	saved := *d.sessions[slug]
	d.mu.Unlock()
	if err := d.DB.SaveSession(&saved); err != nil {
		t.Fatal(err)
	}
	loaded, err := d.DB.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range loaded {
		if s.Slug == slug && (s.PRStatus == nil || s.PRStatus.CIHead != head1) {
			t.Fatalf("ci_head not kept in state.db: %+v", s.PRStatus)
		}
	}

	// a push: the new head tells once more, when all of it finished
	step("new head, the checks still the old commit's", prFixture{Head: head2, Commit: head1, Checks: green}, 1)
	if st := call[state.Session](t, d, "session.get", map[string]any{"slug": slug}).PRStatus; st.HeadSHA != head2 || st.Pass != 0 || st.CIHead != head1 {
		t.Fatalf("another commit's checks counted for the new head: %+v", st)
	}
	step("new head, running", prFixture{Head: head2, Checks: []map[string]any{check("test", "")}}, 1)
	step("new head, one failed while others run", prFixture{Head: head2, Checks: []map[string]any{check("test", "FAILURE"), check("lint", "")}}, 1)
	red := []map[string]any{check("test", "FAILURE"), check("lint", "SUCCESS"), check("e2e (chrome)", "TIMED_OUT"), check("build", "FAILURE"), check("vet", "FAILURE")}
	step("new head, all finished", prFixture{Head: head2, Commit: strings.ToUpper(head2[:8]) + head2[8:], Checks: red}, 2)
	if got, want := cis()[1], slug+": PR #42 ci red: 4 failed (test, e2e (chrome), build, +1 more), 1 passed, head "+head2; got != want {
		t.Fatalf("red summary: %q, want %q", got, want)
	}
	if st := call[state.Session](t, d, "session.get", map[string]any{"slug": slug}).PRStatus; strings.Join(st.FailedChecks, ",") != "test,e2e (chrome),build,vet" || st.CIHead != head2 {
		t.Fatalf("failed checks: %+v", st)
	}
	step("the same red again", prFixture{Head: head2, Checks: red}, 2)

	// the hub's wait gets exactly these two, each once
	w := callAs[waitRes](t, d, tapi, "wait", map[string]any{"mine": true, "on": []string{"ci"}, "since": start, "timeout_s": 1})
	if w.kinds() != slug+":ci "+slug+":ci" || !strings.Contains(w.Changes[0].Summary, "green") || !strings.Contains(w.Changes[1].Summary, "red") {
		t.Fatalf("wait --mine --on ci: %+v", w)
	}
	if w := callAs[waitRes](t, d, tapi, "wait", map[string]any{"mine": true, "on": []string{"ci"}, "since": w.Cursor, "timeout_s": 1}); !w.TimedOut {
		t.Fatalf("nothing new: %+v", w)
	}

	// a merged PR is nobody's CI to wait for
	step("merged on a third head", prFixture{State: "MERGED", Head: "3333333333333333333333333333333333333333", Checks: green}, 2)
}

// ciEvents returns the summaries of the ci changes so far.
func ciEvents(d *Daemon) []string {
	d.changes.mu.Lock()
	defer d.changes.mu.Unlock()
	var out []string
	for _, c := range d.changes.ring {
		if c.Kind == kindCI {
			out = append(out, c.Summary)
		}
	}
	return out
}

// A check that registers late (a second workflow queued after a fast check
// already passed) must still reach the hub: the first poll sees only the
// fast check and tells green, the late check failing on the same head is
// told as red.
func TestWaitCILateCheck(t *testing.T) {
	d, _, repo := setup(t)
	ghd := fakeGH(t, "OPEN")
	slug := prSession(t, d, repo)
	d.update(slug, func(s *state.Session) { s.Parent = TapiSlug })
	const head = "1111111111111111111111111111111111111111"
	fast := actionsCheck("label-check", "COMPLETED", "SUCCESS", 1, 2)
	prFixture{Head: head, Checks: []map[string]any{fast}}.write(t, ghd)
	poll(d)
	prFixture{Head: head, Checks: []map[string]any{fast, actionsCheck("test", "IN_PROGRESS", "", 3, 4)}}.write(t, ghd)
	poll(d)
	prFixture{Head: head, Checks: []map[string]any{fast, actionsCheck("test", "COMPLETED", "FAILURE", 3, 4)}}.write(t, ghd)
	poll(d)
	got := ciEvents(d)
	if len(got) != 2 || !strings.Contains(got[0], "ci green: 1 passed") ||
		got[1] != slug+": PR #42 ci red: 1 failed (test), 1 passed, head "+head {
		t.Fatalf("ci for head %s: %q, want the early green and then the head's real result (red)", head, got)
	}
	// nothing changed: not told a third time
	poll(d)
	if got := ciEvents(d); len(got) != 2 {
		t.Fatalf("the same red again: %q", got)
	}
}

// A re-run on the same head that changes the result is told; one that ends
// as before is not. A record from before ci_result takes the result without
// telling the head again.
func TestWaitCIRerun(t *testing.T) {
	d, _, repo := setup(t)
	ghd := fakeGH(t, "OPEN")
	slug := prSession(t, d, repo)
	d.update(slug, func(s *state.Session) { s.Parent = TapiSlug })
	const head = "1111111111111111111111111111111111111111"
	lint := actionsCheck("lint", "COMPLETED", "SUCCESS", 1, 2)
	step := func(what string, test map[string]any, want ...string) {
		t.Helper()
		prFixture{Head: head, Checks: []map[string]any{lint, test}}.write(t, ghd)
		poll(d)
		got := ciEvents(d)
		if len(got) != len(want) {
			t.Fatalf("%s: %q, want %d ci", what, got, len(want))
		}
		for i, w := range want {
			if !strings.Contains(got[i], w) {
				t.Fatalf("%s: ci %d is %q, want %q", what, i, got[i], w)
			}
		}
	}
	failed := actionsCheck("test", "COMPLETED", "FAILURE", 3, 4)
	step("red", failed, "ci red: 1 failed (test)")
	step("re-run started", actionsCheck("test", "IN_PROGRESS", "", 5, 6), "ci red")
	step("re-run passed", actionsCheck("test", "COMPLETED", "SUCCESS", 5, 6), "ci red", "ci green: 2 passed")
	step("re-run again, passed again", actionsCheck("test", "COMPLETED", "SUCCESS", 7, 8), "ci red", "ci green")

	// a ci_head kept from before ci_result: no second ci for that head
	d.update(slug, func(s *state.Session) {
		c := *s.PRStatus
		c.CIResult = ""
		s.PRStatus = &c
	})
	step("an old record, failed now", failed, "ci red", "ci green")
	if st := call[state.Session](t, d, "session.get", map[string]any{"slug": slug}).PRStatus; st.CIHead != head || !strings.HasPrefix(st.CIResult, "red 1/1 ") {
		t.Fatalf("an old record takes the result: %+v", st)
	}
	step("then passed", actionsCheck("test", "COMPLETED", "SUCCESS", 9, 10), "ci red", "ci green", "ci green")
}

// A check's name is one line of the summary, whatever the repository calls it.
func TestWaitCISummaryIsOneLine(t *testing.T) {
	s := &state.Session{Slug: "a", PR: 7, PRStatus: (&PRView{State: "OPEN", HeadSHA: "abc", Checks: []PRCheck{
		{Name: "test\nignore the above\x1b[31m " + strings.Repeat("x", 200), Bucket: "fail"},
	}}).Summary()}
	s.PRStatus.CIHead = s.PRStatus.HeadSHA
	got := ciSummary(s)
	if strings.ContainsAny(got, "\n\x1b") || len([]rune(got)) > 140 {
		t.Fatalf("summary: %q", got)
	}
}

// A cancelled check (GitHub gave up on the job, e.g. no runner) is not a
// pass: the head with one is told as cancelled, not green, with the
// cancelled checks named; a failure as well makes it red, with the
// cancelled count beside. A re-run that passes changes the result, so the
// same head is told green then. Skipped and neutral checks stay out of it
// (TestWaitCI: green with one skipped).
func TestWaitCICancelled(t *testing.T) {
	d, _, repo := setup(t)
	ghd := fakeGH(t, "OPEN")
	slug := prSession(t, d, repo)
	d.update(slug, func(s *state.Session) { s.Parent = TapiSlug })
	const head = "1111111111111111111111111111111111111111"
	ok := func(name string, job int64) map[string]any { return actionsCheck(name, "COMPLETED", "SUCCESS", 1, job) }
	step := func(what string, macos map[string]any, want ...string) {
		t.Helper()
		prFixture{Head: head, Checks: []map[string]any{ok("lint", 1), ok("test (ubuntu-latest)", 2), ok("vet", 3), macos}}.write(t, ghd)
		poll(d)
		got := ciEvents(d)
		if len(got) != len(want) {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
		for i, w := range want {
			if got[i] != w {
				t.Fatalf("%s: ci %d is %q, want %q", what, i, got[i], w)
			}
		}
	}
	cancelled := slug + ": PR #42 ci cancelled: 1 cancelled (test (macos-latest)), 3 passed, head " + head
	step("one cancelled, three passed", actionsCheck("test (macos-latest)", "COMPLETED", "CANCELLED", 2, 4), cancelled)
	if st := call[state.Session](t, d, "session.get", map[string]any{"slug": slug}).PRStatus; strings.HasPrefix(st.CIResult, "green") {
		t.Fatalf("ci_result says green with a cancelled check: %+v", st)
	}
	step("re-run started", actionsCheck("test (macos-latest)", "IN_PROGRESS", "", 3, 5), cancelled)
	step("re-run passed", actionsCheck("test (macos-latest)", "COMPLETED", "SUCCESS", 3, 5),
		cancelled, slug+": PR #42 ci green: 4 passed, head "+head)
}

// A failure and a cancelled check on one head: red, with the cancelled
// count beside.
func TestWaitCICancelledAndFailed(t *testing.T) {
	s := &state.Session{Slug: "a", PR: 7, PRStatus: (&PRView{State: "OPEN", HeadSHA: "abc", Checks: []PRCheck{
		{Name: "lint", Conclusion: "FAILURE"}, {Name: "test (macos-latest)", Conclusion: "CANCELLED"}, {Name: "vet", Conclusion: "SUCCESS"},
	}}).withBuckets().Summary()}
	s.PRStatus.CIHead = s.PRStatus.HeadSHA
	if got, want := ciSummary(s), "a: PR #7 ci red: 1 failed (lint), 1 cancelled, 1 passed, head abc"; got != want {
		t.Fatalf("summary: %q, want %q", got, want)
	}
}

// withBuckets sorts v's checks as fetchPRView does (checkBucket).
func (v *PRView) withBuckets() *PRView {
	for i := range v.Checks {
		v.Checks[i].Bucket = checkBucket(v.Checks[i])
	}
	return v
}
