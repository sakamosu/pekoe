package daemon

// Merge evidence (docs/orchestration.md 段階 3「マージしてよいかの根拠」):
// pekoed looks at the sessions it landed (pushed, PR open, waiting for a
// person to merge) and, once every condition holds, puts one item in the
// inbox, from pekoed, kind approve: "evidence ready to merge #42".
// The conditions are a fixed computation over what pekoed already keeps:
//
//   - land: pekoe land made the PR (Session.landing), and it is open
//   - review: the latest independent review (report.post --status review)
//     passed, and the commit it names is the PR's head on GitHub, or a
//     commit whose change, put onto the head's base, gives the head's tree to
//     the byte (land rebased it: sameChange). A pending review (asked for, under way)
//     does not count. A repository with [review] required = false asks for
//     no review: none reported is met, and so is a pass of any commit; a
//     review pending or failed still is not
//   - ci: every check of the PR's head passed (none failed, none running,
//     at least one)
//   - merge_state: GitHub's mergeStateStatus is CLEAN
//   - conflicts: the conflict forecast sees no conflict with another session
//   - after: every session this one comes after (pekoe new --after) landed
//   - settled: the session's work is over (settled.go): its agent is not
//     running or waiting, its worktree has no uncommitted changes or
//     untracked files, and nothing reached it (pekoe send from a person,
//     tapi or another session; an inbox answer) after its last done or
//     blocked report
//
// When one stops holding, or the PR's head moves, the item is withdrawn.
// One PR and head get one item: once a person answered it (or closed it),
// pekoed does not ask again until the head moves; an item pekoed withdrew
// itself is asked again when the conditions come back.
//
// The person decides to merge; pekoed merges only on that answer (決まったこと
// 1): the answers are "merge", "wait" (recorded only) and "send back" with a
// note, which is typed into the session's window as an inbox answer is
// (inbox.go: idle or done, no permission prompt, checked twice). On "merge"
// pekoed reads the PR again, checks every condition once more on what it
// read, and runs `gh pr merge <n> --repo <origin> --<method>
// --match-head-commit <the item's head>` itself (runMerge); anything off,
// and it merges nothing and says why on the item (answer.merge). The
// landing that follows is the PR poller's, as for a merge on GitHub.
// Nothing merges without that answer: no automatic merge.
//
// What is still missing, per session, is merge.check: the TUI dashboard and
// the Web UI's progress view read it.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"pekoe/internal/config"
	"pekoe/internal/gitx"
	"pekoe/internal/ids"
	"pekoe/internal/state"
)

// The answers to a merge item, by index. Items asked before pekoed merged
// itself have "merged" (the person merged on GitHub) at 0: only an item
// whose option 0 reads "merge" is merged on that answer (mergeAsked).
const (
	mergeMerge    = 0
	mergeWait     = 1
	mergeSendBack = 2
)

const mergeOptionMerge = "merge"

var mergeOptions = []string{mergeOptionMerge, "wait", "send back"}

// mergeable: the session has a PR of its own that has not been merged yet
// (the merge conditions are about it).
func mergeable(s *state.Session) bool {
	return s.PR > 0 && !s.PRReview && s.State != state.Landed
}

// isMergeItem: an item pekoed made itself (v1: only the merge evidence).
func isMergeItem(it *state.InboxItem) bool {
	return it.From == callerPekoed && it.Kind == "approve"
}

// mergeSentBack: a person answered a merge item with "send back"; the note
// goes to the session.
func mergeSentBack(it *state.InboxItem) bool {
	a := it.Answer
	return isMergeItem(it) && it.Status == state.InboxAnswered && a != nil && a.Choice != nil && *a.Choice == mergeSendBack
}

// mergeAsked: choice on it asks pekoed to merge: pekoed's own merge item,
// one that offers "merge" (not the older "merged", which only recorded).
func mergeAsked(it *state.InboxItem, choice *int) bool {
	return isMergeItem(it) && choice != nil && *choice == mergeMerge &&
		len(it.Options) > mergeMerge && it.Options[mergeMerge] == mergeOptionMerge
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// mergeCheck reads s against the merge conditions.
func (d *Daemon) mergeCheck(s *state.Session) *state.MergeCheck {
	c := &state.MergeCheck{Slug: s.Slug, PR: s.PR, Conds: []state.MergeCond{}, Missing: []string{}}
	ps := s.PRStatus
	if ps != nil {
		c.PRHead = ps.HeadSHA
	}
	add := func(name string, ok bool, format string, args ...any) {
		c.Conds = append(c.Conds, state.MergeCond{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
		if !ok {
			c.Missing = append(c.Missing, name)
		}
	}

	switch {
	case s.PRReview:
		add("land", false, "reviewing someone else's PR (not this session's)")
	case s.State == state.Landed:
		add("land", false, "landed (merged)")
	case s.PR == 0:
		add("land", false, "no PR (pekoe land not run yet)")
	case !s.Landing:
		add("land", false, "PR #%d exists but pekoe land not run yet", s.PR)
	case ps != nil && ps.State != "" && ps.State != "OPEN":
		add("land", false, "PR #%d is %s", s.PR, ps.State)
	default:
		add("land", true, "pekoe land done (PR #%d)", s.PR)
	}

	rv := d.latestReview(s.Slug)
	required := reviewRequired(s.RepoID)
	switch {
	case rv == nil && !required:
		add("review", true, "%s", reviewNotRequired)
		c.Conds[len(c.Conds)-1].NotRequired = true
	case rv == nil:
		add("review", false, "no independent review reported")
	case rv.Verdict == "pending":
		add("review", false, "independent review in progress (report %s · %s)", ids.Report(rv.ID), shortSHA(rv.ReviewedSHA))
	case rv.Verdict != "pass":
		add("review", false, "latest review (report %s) is %s", ids.Report(rv.ID), rv.Verdict)
	case !required:
		// asked for and passed: it need not be of this head
		of := ""
		if rv.ReviewedSHA == "" || !strings.HasPrefix(c.PRHead, rv.ReviewedSHA) {
			of = "; a review of PR HEAD is not required in this repository"
		}
		add("review", true, "pass in report %s (%s · %s)%s", ids.Report(rv.ID), cmp.Or(shortSHA(rv.ReviewedSHA), "no reviewed_sha"), reviewBy(s, rv), of)
	case rv.ReviewedSHA == "":
		add("review", false, "latest review (report %s) has no reviewed_sha", ids.Report(rv.ID))
	case c.PRHead == "":
		add("review", false, "PR HEAD not read yet (review is of %s)", shortSHA(rv.ReviewedSHA))
	case !strings.HasPrefix(c.PRHead, rv.ReviewedSHA):
		same, why := d.sameChange(s, rv.ReviewedSHA, c.PRHead)
		switch same {
		case changeSame:
			add("review", true, "pass in report %s (%s · %s); PR HEAD %s is a rebase with the same diff", ids.Report(rv.ID), shortSHA(rv.ReviewedSHA), reviewBy(s, rv), shortSHA(c.PRHead))
		case changeDiffers:
			c.ReviewStale = true
			add("review", false, "diff changed from reviewed %s to PR HEAD %s (needs a new review)", shortSHA(rv.ReviewedSHA), shortSHA(c.PRHead))
		default:
			c.ReviewStale = true
			add("review", false, "reviewed %s differs from PR HEAD %s (could not compare the diffs: %s)", shortSHA(rv.ReviewedSHA), shortSHA(c.PRHead), why)
		}
	default:
		add("review", true, "pass in report %s (%s · %s)", ids.Report(rv.ID), shortSHA(rv.ReviewedSHA), reviewBy(s, rv))
	}

	switch {
	case ps == nil:
		add("ci", false, "PR status not read yet")
	case ps.Fail > 0:
		add("ci", false, "%d failed", ps.Fail)
	case ps.Pending > 0:
		add("ci", false, "%d pending", ps.Pending)
	case ps.Cancelled > 0:
		// a cancelled check never tested the head (no runner, stopped):
		// not a pass. A re-run that passes meets it; else a person decides
		add("ci", false, "%d cancelled (%s)", ps.Cancelled, checkList(ps.CancelledChecks, ps.Cancelled))
	case ps.Pass == 0 && ps.Skip > 0:
		// checks there, none passed (all skipped): not met, as before;
		// only a PR with no checks at all is "not required"
		add("ci", false, "none passed (%d skipped)", ps.Skip)
	case ps.Pass == 0:
		// a repository with no CI: nothing to wait for, and pekoe does not
		// ask for one (the evidence is the local tests and the review)
		add("ci", true, "no CI checks (not required)")
	default:
		add("ci", true, "all %d passed", ps.Pass)
	}

	switch {
	case ps == nil:
		add("merge_state", false, "PR status not read yet")
	case ps.MergeState != "CLEAN":
		ms := ps.MergeState
		if ms == "" {
			ms = "unknown"
		}
		add("merge_state", false, "merge_state is %s", ms)
	default:
		add("merge_state", true, "CLEAN")
	}

	var conflicts, overlaps []string
	for _, o := range s.Overlaps {
		if o.Conflict {
			files := o.ConflictFiles
			if len(files) == 0 {
				files = o.Files
			}
			conflicts = append(conflicts, fmt.Sprintf("%s(%s)", o.Slug, strings.Join(files, ", ")))
		} else {
			overlaps = append(overlaps, o.Slug)
		}
	}
	switch {
	case len(conflicts) > 0:
		add("conflicts", false, "conflicts forecast: %s", strings.Join(conflicts, "; "))
	case len(overlaps) > 0:
		add("conflicts", true, "no conflicts forecast (overlaps %s, merges cleanly)", strings.Join(overlaps, ", "))
	default:
		add("conflicts", true, "no conflicts forecast")
	}

	// a session removed (pekoe rm) after it landed is met (queue.go's
	// recordGone kept that); one removed before is not. A session made
	// again with its slug is judged by its own state.
	var notYet, landed []string
	for _, dep := range s.After {
		ds, err := d.snapshot(dep)
		switch {
		case err != nil && d.goneLanded(dep):
			landed = append(landed, dep+" landed and was removed")
		case err != nil:
			notYet = append(notYet, dep+" is gone")
		case ds.State != state.Landed:
			notYet = append(notYet, fmt.Sprintf("%s is %s", dep, ds.State))
		default:
			landed = append(landed, dep+" landed")
		}
	}
	switch {
	case len(notYet) > 0:
		add("after", false, "%s", strings.Join(notYet, "; "))
	case len(s.After) > 0:
		add("after", true, "%s", strings.Join(landed, ", "))
	default:
		add("after", true, "no sessions to land first")
	}

	// the session's work is over: a PR that passed review and CI can
	// still be work in progress (settled.go). git runs only for sessions
	// waiting on a merge (the dashboards read every session).
	switch {
	case s.Landing && s.PR > 0:
		ok, detail := d.settledCheck(s)
		add("settled", ok, "%s", detail)
	case agentBusy(s) != "":
		add("settled", false, "%s", agentBusy(s))
	default:
		add("settled", true, "agent %s (worktree read after pekoe land)", s.State)
	}

	c.Ready = len(c.Missing) == 0
	return c
}

// reviewNotRequired is the review's detail while the repository asks for
// none and none was reported.
const reviewNotRequired = "no independent review (not required in this repository)"

// reviewRequired: the repository asks for an independent review ([review]
// required of its repos/<id>.toml). Read each time, so a change holds at
// once; a file that cannot be read or does not parse asks for one.
func reviewRequired(repoID string) bool {
	cfg, _, err := config.LoadRepo(repoID)
	return err != nil || cfg.Review.RequiredOn()
}

func reviewBy(s *state.Session, rv *state.Report) string {
	if rv.By == s.Slug {
		return "reviewed in the author's session"
	}
	return "reviewed by " + rv.By
}

// What sameChange found.
const (
	changeUnknown = iota // git could not tell (a commit is not here, the worktree is gone)
	changeSame
	changeDiffers
)

// sameChange: does head change the same as reviewed, against the base the
// PR goes into? pekoe land rebases onto origin/<base>, which gives the PR
// a new head though nothing the review read changed; gitx.SameChange
// tells that apart from a head that changes more, less or elsewhere: the
// reviewed change put onto the head's base must give the head's tree (a
// conflict only when both sides added lines at one place and head keeps
// both). A known answer is kept per pair of commits and the commit the
// base is at: neither the commits nor their merge-bases with that commit
// move, and an origin/<base> that was behind (head's merge-base with it
// is not where land put head) is read again once it moves. why says what
// kept git from telling (changeUnknown).
func (d *Daemon) sameChange(s *state.Session, reviewed, head string) (r int, why string) {
	if s.Path == "" || !d.checkGitDir(s) {
		return changeUnknown, "the worktree is gone or its git dir is blocked"
	}
	base := s.Base
	if base == "" {
		base = gitx.DefaultBase(s.Path)
	}
	if err := gitx.CheckRefArg("base", base); err != nil {
		return changeUnknown, err.Error()
	}
	if _, err := gitx.RevParse(s.Path, "origin/"+base); err == nil {
		base = "origin/" + base
	}
	at, err := gitx.RevParse(s.Path, base)
	if err != nil {
		return changeUnknown, fmt.Sprintf("%s not found", base)
	}
	key := s.RepoID + " " + reviewed + " " + head + " " + at
	if v, ok := d.changeSame.Load(key); ok {
		return v.(int), ""
	}
	same, err := gitx.SameChange(s.Path, reviewed, head, at)
	if err != nil {
		return changeUnknown, cutRunes(err.Error(), 200)
	}
	r = changeDiffers
	if same {
		r = changeSame
	}
	d.changeSame.Store(key, r)
	return r, ""
}

// mergeDetails is the one line of what is missing in c.
func mergeDetails(c *state.MergeCheck) string {
	var out []string
	for _, x := range c.Conds {
		if !x.OK {
			out = append(out, x.Name+": "+x.Detail)
		}
	}
	return strings.Join(out, " / ")
}

// mergeRecord is what pekoed last asked about for a session (kv): the PR,
// its head and the item. It keeps one PR and head to one item across
// restarts.
type mergeRecord struct {
	PR   int    `json:"pr"`
	Head string `json:"head"`
	ID   int64  `json:"id"`
}

func mergeKey(slug string) string { return "merge-evidence/" + slug }

func (d *Daemon) mergeRecordOf(slug string) mergeRecord {
	var r mergeRecord
	if v := d.DB.Get(mergeKey(slug)); v != "" {
		_ = json.Unmarshal([]byte(v), &r)
	}
	return r
}

// checkMerges brings the merge items in line with the sessions (the tick):
// asks for the sessions whose evidence is all there, withdraws the items
// whose evidence is not any more.
func (d *Daemon) checkMerges() {
	if !d.mergeTick.CompareAndSwap(false, true) {
		return
	}
	defer d.mergeTick.Store(false)
	d.mu.Lock()
	var landing []state.Session
	for _, s := range d.sessions {
		if s.Landing && s.PR > 0 && !s.PRReview {
			landing = append(landing, *s)
		}
	}
	d.mu.Unlock()
	sort.Slice(landing, func(i, j int) bool { return landing[i].Slug < landing[j].Slug })

	its, err := d.DB.InboxList(state.InboxFilter{Status: []string{state.InboxOpen}, From: callerPekoed})
	if err != nil {
		log.Printf("merge evidence: %v", err)
		return
	}
	open := map[string]*state.InboxItem{}
	for i := range its {
		if isMergeItem(&its[i]) {
			open[its[i].About] = &its[i]
		}
	}
	waiting := map[string]bool{}
	for i := range landing {
		s := &landing[i]
		waiting[s.Slug] = true
		d.syncMerge(s, open[s.Slug])
		delete(open, s.Slug)
	}
	d.mergeLogged.Range(func(k, _ any) bool {
		if !waiting[k.(string)] {
			d.mergeLogged.Delete(k)
		}
		return true
	})
	// items about sessions that are not waiting for a merge any more
	for slug, it := range open {
		note := "no longer after pekoe land"
		if s, err := d.snapshot(slug); err != nil {
			note = "session is gone"
		} else if s.State == state.Landed {
			note = "PR merged (landed)"
		}
		d.withdrawMerge(it.ID, note)
	}
}

// syncMerge asks about s when its evidence is all there, and withdraws
// it, its open item, when not (or when the PR's head moved).
func (d *Daemon) syncMerge(s *state.Session, it *state.InboxItem) {
	c := d.mergeCheck(s)
	d.logMerge(c)
	rec := d.mergeRecordOf(s.Slug)
	if it != nil {
		switch {
		case c.PR != rec.PR || c.PRHead != rec.Head:
			if c.PRHead != rec.Head {
				d.withdrawMerge(it.ID, fmt.Sprintf("PR HEAD moved (%s → %s)", shortSHA(rec.Head), shortSHA(c.PRHead)))
			} else {
				d.withdrawMerge(it.ID, fmt.Sprintf("PR changed (#%d → #%d)", rec.PR, c.PR))
			}
		case !c.Ready:
			d.withdrawMerge(it.ID, "evidence no longer holds: "+mergeDetails(c))
			return
		default:
			return // still holds
		}
	}
	if !c.Ready {
		return
	}
	if rec.ID != 0 && rec.PR == c.PR && rec.Head == c.PRHead {
		// asked about this PR and head already: ask again only if pekoed
		// withdrew that item itself (a condition broke and came back)
		prev, err := d.DB.InboxGet(rec.ID)
		if err == nil && !askAgain(prev) {
			return
		}
	}
	d.askMerge(s, c)
}

// logMerge writes to pekoed.log what the merge check found for a session
// after pekoe land, each time it changes: why no item was asked for stays
// readable after the PR merged and the session went (merge.check only
// shows sessions that have not landed).
func (d *Daemon) logMerge(c *state.MergeCheck) {
	line := fmt.Sprintf("PR #%d HEAD %s: ", c.PR, shortSHA(c.PRHead))
	if c.Ready {
		line += "evidence ready"
	} else {
		line += "not ready: " + mergeDetails(c)
	}
	if prev, ok := d.mergeLogged.Load(c.Slug); ok && prev.(string) == line {
		return
	}
	d.mergeLogged.Store(c.Slug, line)
	log.Printf("merge evidence %s: %s", c.Slug, line)
}

// askAgain: pekoed may ask about the same PR and head as prev again: it
// withdrew prev itself (a condition broke), or the merge a person asked
// for there failed (the person can answer "merge" again).
func askAgain(prev *state.InboxItem) bool {
	a := prev.Answer
	switch {
	case a == nil:
		return false
	case prev.Status == state.InboxWithdrawn && a.By == callerPekoed:
		return true
	default:
		return prev.Status == state.InboxAnswered && a.Merge != nil && a.Merge.State == state.MergeFailed
	}
}

// askMerge puts the merge item for s in the inbox.
func (d *Daemon) askMerge(s *state.Session, c *state.MergeCheck) {
	now := time.Now()
	it := &state.InboxItem{
		Kind: "approve", From: callerPekoed, About: s.Slug,
		Question: fmt.Sprintf("evidence ready to merge #%d (%s · HEAD %s)", c.PR, s.Slug, shortSHA(c.PRHead)),
		Options:  append([]string(nil), mergeOptions...),
		Links:    []string{},
		Rev:      1, Status: state.InboxOpen, Delivery: state.DeliveryNone, CreatedAt: now, UpdatedAt: now,
	}
	it.Facts = d.inboxFacts(s.Slug)
	if it.Facts.PRURL != "" {
		it.Links = append(it.Links, it.Facts.PRURL)
	}
	var b strings.Builder
	if f := it.Facts; f.PRRepo != "" {
		fmt.Fprintf(&b, "fork: the PR is in %s; the branch was pushed to %s (origin)\n", f.PRRepo, f.PushRepo)
	}
	b.WriteString("conditions pekoed checked:\n")
	for _, x := range c.Conds {
		fmt.Fprintf(&b, "- %s: %s\n", x.Name, x.Detail)
	}
	method, err := d.mergeMethod(s)
	if err != nil {
		method = "? (" + err.Error() + ")"
	}
	if rec := d.mergeRecordOf(s.Slug); rec.ID != 0 {
		if prev, err := d.DB.InboxGet(rec.ID); err == nil && prev.Answer != nil && prev.Answer.Merge != nil && prev.Answer.Merge.State == state.MergeFailed {
			fmt.Fprintf(&b, "last merge (inbox %s) failed: %s\n", ids.Question(prev.ID), prev.Answer.Merge.Detail)
		}
	}
	fmt.Fprintf(&b, "\"merge\": pekoed checks these again and runs gh pr merge --%s --match-head-commit %s (nothing merges otherwise). \"wait\" is recorded only. \"send back\" sends the note to the session", method, shortSHA(c.PRHead))
	it.Context = cleanInbox(b.String(), true)
	d.inboxMu.Lock()
	err = d.DB.AddInbox(it)
	if err == nil {
		v, _ := json.Marshal(mergeRecord{PR: c.PR, Head: c.PRHead, ID: it.ID})
		err = d.DB.Set(mergeKey(s.Slug), string(v))
	}
	d.inboxMu.Unlock()
	if err != nil {
		log.Printf("merge evidence %s: %v", s.Slug, err)
		return
	}
	d.mergeRuns.Delete(s.Slug) // asked again: the last run is in its context
	d.emit("inbox.updated", it)
}

// withdrawMerge closes pekoed's own open item with why.
func (d *Daemon) withdrawMerge(id int64, note string) {
	it, err := d.closeInbox(id, "merge evidence", func(it *state.InboxItem) error {
		it.Status = state.InboxWithdrawn
		it.Answer = &state.InboxAnswer{Note: note, By: callerPekoed, Via: callerPekoed, At: time.Now()}
		return nil
	})
	if err != nil {
		return // answered or closed in the meantime
	}
	d.emit("inbox.updated", it)
}

type mergeCheckP struct {
	Slug string `json:"slug"`
}

// hMergeCheck lists, per session that has not landed, which merge
// conditions hold and which do not (with slug: that session only).
func (d *Daemon) hMergeCheck(p mergeCheckP) (any, error) {
	var ss []state.Session
	if p.Slug != "" {
		s, err := d.snapshot(p.Slug)
		if err != nil {
			return nil, err
		}
		ss = append(ss, *s)
	} else {
		d.mu.Lock()
		for _, s := range d.sessions {
			if s.State != state.Landed && !s.PRReview {
				ss = append(ss, *s)
			}
		}
		d.mu.Unlock()
		sort.Slice(ss, func(i, j int) bool { return ss[i].Slug < ss[j].Slug })
	}
	open := map[string]int64{}
	if its, err := d.DB.InboxList(state.InboxFilter{Status: []string{state.InboxOpen}, From: callerPekoed}); err == nil {
		for i := range its {
			if isMergeItem(&its[i]) {
				open[its[i].About] = its[i].ID
			}
		}
	}
	out := []*state.MergeCheck{}
	for i := range ss {
		c := d.mergeCheck(&ss[i])
		c.Inbox = open[ss[i].Slug]
		c.Run = d.lastMergeRun(ss[i].Slug)
		out = append(out, c)
	}
	return out, nil
}
