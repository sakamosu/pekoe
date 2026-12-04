package daemon

// A landing that would remove a worktree someone still works in waits
// (docs/design.md "片付けで止めるプロセス"): a person's script, shell or
// editor running there (engine.InUse) is not stopped, and the worktree is
// not removed under it. The landing is held as for an agent still at
// work (land_held), the person is told in the inbox, and watchMerges
// (every 2 minutes) tries again; once the processes are gone it lands and
// the inbox item is withdrawn.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"pekoe/internal/engine"
	"pekoe/internal/gitx"
	"pekoe/internal/paths"
	"pekoe/internal/state"
)

// inUseQuestion starts the question of pekoed's inbox item about a held
// landing (how the item is found again to withdraw it).
const inUseQuestion = "worktree in use: "

// inUseOptions: pekoed does nothing with the answer; the landing waits
// for the processes either way.
var inUseOptions = []string{"seen: I'll end them or leave the directory (it lands by itself then)", "seen: they keep running for now (the worktree stays)"}

// worktreeInUse says who works in the worktree s's landing would remove
// (why "" when nobody, or when the landing removes none). A system that
// cannot tell lands as before; a check that failed this time holds (the
// next try asks again).
// failed: the check failed this time (why says so; ps says nothing).
func (d *Daemon) worktreeInUse(s *state.Session) (why string, ps []engine.Leftover, failed bool) {
	if !s.Managed || !paths.UnderWorktrees(s.Path) || d.pathShared(s.Path, s.Slug) {
		return "", nil, false
	}
	if _, err := os.Stat(s.Path); err != nil {
		return "", nil, false // gone already: nothing to keep
	}
	if errors.Is(gitx.CheckWorktreeOf(s.RepoDir, s.Path), gitx.ErrForeignWorktree) {
		return "", nil, false
	}
	ps, err := d.Eng.InUse(s.Slug, s.Path)
	switch {
	case errors.Is(err, engine.ErrUnsupported):
		return "", nil, false
	case err != nil:
		return "could not tell whether a process works in the worktree: " + cutRunes(err.Error(), 200), nil, true
	case len(ps) == 0:
		return "", nil, false
	}
	return fmt.Sprintf("%d process%s with a terminal work%s in the worktree, which pekoe does not stop (%s): end %s or leave the directory",
		len(ps), pluralES(len(ps)), verbS(len(ps)), inUseHeads(ps, 5), itThem(len(ps))), ps, false
}

func itThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// verbS is a verb's -s for n subjects.
func verbS(n int) string {
	if n == 1 {
		return "s"
	}
	return ""
}

func pluralES(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

// inUseHeads is "pid command; …" for the first max of ps.
func inUseHeads(ps []engine.Leftover, max int) string {
	heads := make([]string, 0, len(ps))
	for i, p := range ps {
		if i == max {
			heads = append(heads, fmt.Sprintf("… %d more", len(ps)-i))
			break
		}
		heads = append(heads, fmt.Sprintf("%d %s", p.PID, commandHead(p.Command)))
	}
	return strings.Join(heads, "; ")
}

// tellInUse puts an item in the inbox for the person: s's landing waits
// for the processes ps in its worktree. Once per hold: an item of
// pekoed's about s made since the hold began (open, or answered or
// dismissed by the person) says it already; one withdrawn (the processes
// went meanwhile) does not. With ps empty, an open item is withdrawn: the
// landing still waits, for something else.
func (d *Daemon) tellInUse(s *state.Session, ps []engine.Leftover) {
	if d.DB == nil {
		return
	}
	if len(ps) == 0 {
		d.withdrawInUse(s.Slug, "nothing works in the worktree any more")
		return
	}
	x, err := d.snapshot(s.Slug)
	if err != nil {
		return
	}
	for _, it := range d.inUseItemsIn(s.Slug, state.InboxOpen, state.InboxAnswered, state.InboxDismissed) {
		if !it.CreatedAt.Before(x.LandHeldAt.Truncate(time.Second)) {
			return
		}
	}
	now := time.Now()
	it := &state.InboxItem{
		Kind: "decision", From: callerPekoed, About: s.Slug,
		Question: cleanInbox(fmt.Sprintf("%sPR #%d of %s merged, but %d process%s still work%s in %s: the worktree is kept", inUseQuestion, s.PR, s.Slug, len(ps), pluralES(len(ps)), verbS(len(ps)), s.Path), false),
		Options:  append([]string(nil), inUseOptions...),
		Links:    []string{},
		Rev:      1, Status: state.InboxOpen, Delivery: state.DeliveryNone, CreatedAt: now, UpdatedAt: now,
	}
	it.Facts = d.inboxFacts(s.Slug)
	var b strings.Builder
	b.WriteString("pekoed does not stop a process it did not start, and does not remove a worktree a process works in (its writes would fail, a shell's next command may not run). ")
	b.WriteString("The landing waits: pekoed looks again every 2 minutes, and once these are gone it removes the worktree, marks the session landed and withdraws this item. Nothing is done with the answer.\n\n")
	b.WriteString("processes (pid command; their working directory is in the worktree):\n")
	for i, p := range ps {
		if i == 20 {
			fmt.Fprintf(&b, "… %d more\n", len(ps)-i)
			break
		}
		fmt.Fprintf(&b, "%d %s\n", p.PID, commandHead(p.Command))
	}
	ctx := cleanInbox(b.String(), true)
	if r := []rune(ctx); len(r) > inboxContextMax {
		ctx = string(r[:inboxContextMax-1]) + "…"
	}
	it.Context = ctx
	if r := []rune(it.Question); len(r) > inboxQuestionMax {
		it.Question = string(r[:inboxQuestionMax-1]) + "…"
	}
	d.inboxMu.Lock()
	err = d.DB.AddInbox(it)
	d.inboxMu.Unlock()
	if err != nil {
		log.Printf("land %s: inbox: %v", s.Slug, err)
		return
	}
	d.emit("inbox.updated", it)
}

// inUseItems is pekoed's open items about slug's worktree in use.
func (d *Daemon) inUseItems(slug string) []state.InboxItem {
	return d.inUseItemsIn(slug, state.InboxOpen)
}

// inUseItemsIn is pekoed's items about slug's worktree in use, in status.
func (d *Daemon) inUseItemsIn(slug string, status ...string) []state.InboxItem {
	open, err := d.DB.InboxList(state.InboxFilter{Status: status, From: callerPekoed})
	if err != nil {
		log.Printf("land %s: inbox: %v", slug, err)
		return nil
	}
	var out []state.InboxItem
	for _, it := range open {
		if it.About == slug && strings.HasPrefix(it.Question, inUseQuestion) {
			out = append(out, it)
		}
	}
	return out
}

// withdrawInUse withdraws pekoed's items about slug's worktree in use:
// the session landed (or went), so they say nothing any more.
func (d *Daemon) withdrawInUse(slug, note string) {
	if d.DB == nil {
		return
	}
	for _, o := range d.inUseItems(slug) {
		it, err := d.closeInbox(o.ID, "land", func(it *state.InboxItem) error {
			it.Status = state.InboxWithdrawn
			it.Answer = &state.InboxAnswer{Note: note, By: callerPekoed, Via: callerPekoed, At: time.Now()}
			return nil
		})
		if err == nil {
			d.emit("inbox.updated", it)
		}
	}
}
