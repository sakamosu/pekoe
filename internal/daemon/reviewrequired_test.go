package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pekoe/internal/paths"
	"pekoe/internal/state"
)

// repoConf writes main's repos/<repo-id>.toml ("" removes it).
func repoConf(t *testing.T, d *Daemon, body string) {
	t.Helper()
	s, err := d.snapshot("main")
	if err != nil {
		t.Fatal(err)
	}
	p := paths.RepoConfig(s.RepoID)
	if body == "" {
		os.Remove(p)
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	confRequired = "[review]\nrequired = true\n"
	confOptional = "[review]\nrequired = false\n"
)

// [review] required: unset, true and a file that does not parse judge the
// review as ever; false asks for none (none reported, or a pass of any
// commit, is met), and still holds the merge on one pending or failed.
func TestMergeReviewRequired(t *testing.T) {
	confs := []struct {
		name, body string
		optional   bool
	}{
		{"unset", "", false},
		{"other key only", "[review]\ngatekeeper = \"\"\n", false},
		{"true", confRequired, false},
		{"false", confOptional, true},
		{"broken", confOptional + "[review\n", false},
		{"not a bool", "[review]\nrequired = \"false\"\n", false},
		{"not a bool, false elsewhere", confOptional + "[merge]\nmethod = 1\n", false},
	}
	reviews := []struct {
		name           string
		set            func(t *testing.T, d *Daemon)
		need, optional bool // the review's OK where required, and where not
		stale          bool // where required
	}{
		{"none", func(*testing.T, *Daemon) {}, false, true, false},
		{"pending", func(t *testing.T, d *Daemon) { review(t, d, "pending", mergeHead) }, false, false, false},
		{"fail", func(t *testing.T, d *Daemon) { review(t, d, "fail", mergeHead) }, false, false, false},
		{"pass", func(t *testing.T, d *Daemon) { review(t, d, "pass", mergeHead) }, true, true, false},
		{"pass without a sha", func(t *testing.T, d *Daemon) { review(t, d, "pass", "") }, false, true, false},
		{"pass, then the head moved", func(t *testing.T, d *Daemon) {
			review(t, d, "pass", mergeHead)
			d.update("main", func(x *state.Session) { c := *x.PRStatus; c.HeadSHA = mergeHead2; x.PRStatus = &c })
		}, false, true, true},
		{"pass, then pending", func(t *testing.T, d *Daemon) {
			review(t, d, "pass", mergeHead)
			review(t, d, "pending", mergeHead)
		}, false, false, false},
	}
	for _, rv := range reviews {
		t.Run(rv.name, func(t *testing.T) {
			d, _ := mergeSetupNoReview(t)
			rv.set(t, d)
			for _, cf := range confs {
				repoConf(t, d, cf.body) // read each time: no restart between them
				want, stale := rv.need, rv.stale
				if cf.optional {
					want, stale = rv.optional, false
				}
				c := mergeCheckOf(t, d)
				cond := condOf(t, c, "review")
				if cond.OK != want || c.Ready != want || c.ReviewStale != stale {
					t.Errorf("%s: ok %v ready %v stale %v, want %v %v %v: %+v", cf.name, cond.OK, c.Ready, c.ReviewStale, want, want, stale, c)
				}
				if none := cf.optional && rv.name == "none"; cond.NotRequired != none || none && cond.Detail != reviewNotRequired {
					t.Errorf("%s: not required: %+v", cf.name, cond)
				}
				if strings.Contains(cond.Detail, "needs a new review") && cf.optional {
					t.Errorf("%s: %q", cf.name, cond.Detail)
				}
			}
		})
	}
}

// Without a review the item is asked for, and withdrawn once the setting
// asks for one again.
func TestMergeReviewOptionalItem(t *testing.T) {
	d, _ := mergeSetupNoReview(t)
	repoConf(t, d, confOptional)
	d.checkMerges()
	its := mergeItems(t, d, "open")
	if len(its) != 1 || !strings.Contains(its[0].Context, "review: "+reviewNotRequired) {
		t.Fatalf("items: %+v", its)
	}
	repoConf(t, d, "")
	d.checkMerges()
	if its := mergeItems(t, d, "open"); len(its) != 0 {
		t.Fatalf("still open: %+v", its)
	}
}

// session.list (pekoe --json ls) and session.get always tell
// review_required, false too; nothing of it is kept in state.db.
func TestListReviewRequired(t *testing.T) {
	d, _ := mergeSetup(t)
	for body, want := range map[string]bool{"": true, confRequired: true, confOptional: false, "[review\n": true} {
		repoConf(t, d, body)
		raw, err := json.Marshal(call[[]map[string]any](t, d, "session.list", nil))
		if err != nil {
			t.Fatal(err)
		}
		var ss []map[string]any
		json.Unmarshal(raw, &ss)
		if len(ss) == 0 {
			t.Fatal("no sessions")
		}
		for _, s := range ss {
			if got, ok := s["review_required"]; !ok || got != want {
				t.Errorf("%q: %v: review_required %v (%v), want %v", body, s["slug"], got, ok, want)
			}
		}
		// as cmd/pekoe prints it: through state.Session and out again
		b, _ := json.Marshal(call[state.Session](t, d, "session.get", map[string]any{"slug": "main"}))
		if !strings.Contains(string(b), map[bool]string{true: `"review_required":true`, false: `"review_required":false`}[want]) {
			t.Errorf("%q: session.get: %s", body, b)
		}
	}
	d.setState("main", state.Idle, "")
	kept, err := d.DB.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range kept {
		if s.ReviewRequired != nil {
			t.Errorf("%s: kept in state.db", s.Slug)
		}
	}
}

// The steps: a review that is not required is skip, before and after the
// PR; one asked for shows as ever, and a pass stays done when the head
// moves on.
func TestPipelineReviewOptional(t *testing.T) {
	step := func(t *testing.T, d *Daemon) webStep {
		t.Helper()
		for _, s := range mainFlow(t, d).Steps {
			if s.Name == "review" {
				return s
			}
		}
		return webStep{}
	}
	d, _ := mergeSetupNoReview(t)
	if got := step(t, d); got.Status != stepTodo {
		t.Fatalf("required: %+v", got)
	}
	repoConf(t, d, confOptional)
	if got := step(t, d); got.Status != stepSkip || got.Detail != reviewNotRequired {
		t.Fatalf("none: %+v", got)
	}
	d.update("main", func(x *state.Session) { x.PR, x.PRStatus, x.Landing = 0, nil, false })
	s, _ := d.snapshot("main")
	if f := d.webFlowOf(s, nil); f.Steps[1].Status != stepSkip {
		t.Fatalf("no PR: %+v", f.Steps)
	}
	for verdict, want := range map[string]string{"pending": stepNow, "fail": stepFail, "pass": stepDone} {
		review(t, d, verdict, mergeHead)
		if got := step(t, d); got.Status != want {
			t.Errorf("%s: %+v", verdict, got)
		}
	}
	d.update("main", func(x *state.Session) {
		x.PR, x.Landing = 42, true
		x.PRStatus = &state.PRStatus{State: "OPEN", Pass: 3, MergeState: "CLEAN", HeadSHA: mergeHead2}
	})
	review(t, d, "pass", mergeHead)
	if got := step(t, d); got.Status != stepDone {
		t.Errorf("pass, head moved: %+v", got)
	}
}

// A branch sent back to work where no review is required: none reported
// stays skip and a pass done, working and stopped; a fail is asked again.
func TestPipelineReopenReviewOptional(t *testing.T) {
	for _, tc := range []struct{ name, verdict, working, stopped string }{
		{"none", "", stepSkip, stepSkip},
		{"pass", "pass", stepDone, stepDone},
		{"fail", "fail", stepTodo, stepTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := mergeSetupNoReview(t)
			s, _ := d.snapshot("main")
			repo := s.Path
			head := strings.TrimSpace(gitOut(t, repo, "rev-parse", "HEAD"))
			d.update("main", func(x *state.Session) { x.PRStatus.HeadSHA = head })
			repoConf(t, d, confOptional)
			if tc.verdict != "" {
				review(t, d, tc.verdict, head)
			}
			callAs[state.Report](t, d, agentAs("main"), "report.post", map[string]any{"summary": "landed", "status": "done"})
			time.Sleep(2 * time.Millisecond)
			tell(t, d, "also unify X")
			f := mainFlow(t, d)
			if !f.Reopened || f.Steps[1].Status != tc.working {
				t.Errorf("working: %v %s", f.Reopened, flowSteps(f))
			}
			if err := os.WriteFile(filepath.Join(repo, "x.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			d.setState("main", state.Done, "")
			f = mainFlow(t, d)
			if f.Reopened || f.Steps[0].Status != stepDone || f.Steps[1].Status != tc.stopped {
				t.Errorf("stopped: %v %s", f.Reopened, flowSteps(f))
			}
		})
	}
}

// pekoed's check right before it merges goes by the same review condition:
// it merges without a review where none is required, and not once the
// setting asks for one again, its file broke, or a review was asked for
// after the item.
func TestMergeRunReviewOptional(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, d *Daemon)
		want   string // "" merges
	}{
		{"none", func(*testing.T, *Daemon) {}, ""},
		{"required again", func(t *testing.T, d *Daemon) { repoConf(t, d, confRequired) }, "review: no independent review reported"},
		{"config broke", func(t *testing.T, d *Daemon) { repoConf(t, d, "[review\n") }, "not merged: "},
		{"review asked for", func(t *testing.T, d *Daemon) { review(t, d, "pending", mergeHead) }, "review: independent review in progress"},
		{"review failed", func(t *testing.T, d *Daemon) { review(t, d, "fail", mergeHead) }, "review: latest review"},
		{"passed at another commit", func(t *testing.T, d *Daemon) { review(t, d, "pass", mergeHead2) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ghd := fakeGH(t, "OPEN")
			d, _ := mergeSetupNoReview(t)
			greenPR(mergeHead).write(t, ghd)
			s, _ := d.snapshot("main")
			run(t, s.RepoDir, "git", "remote", "add", "origin", "https://github.com/me/app.git")
			d.ghRepos.Delete(s.RepoDir)
			repoConf(t, d, confOptional)
			d.checkMerges()
			its := mergeItems(t, d, "open")
			if len(its) != 1 {
				t.Fatalf("items: %+v", its)
			}
			tc.break_(t, d)
			answerMerge(t, d, its[0].ID)
			r := waitMergeEnd(t, d, its[0].ID)
			if tc.want == "" {
				if r.State != state.MergeMerged || len(ghMerges(ghd)) != 1 {
					t.Fatalf("run: %+v %q", r, ghMerges(ghd))
				}
				return
			}
			if r.State != state.MergeFailed || !strings.Contains(r.Detail, tc.want) || len(ghMerges(ghd)) != 0 {
				t.Fatalf("run: %+v %q", r, ghMerges(ghd))
			}
		})
	}
}
