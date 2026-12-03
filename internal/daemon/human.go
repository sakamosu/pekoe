package daemon

// Human-only methods. An agent runs as the same user as pekoed, so the
// socket's 0600 does not tell a person from an agent: an agent allowed to
// run `pekoe` could answer its own (or another session's) permission
// prompt, or have pekoed (which runs outside the agent's sandbox) run
// commands or read files for it. Over the unix socket every method needs
// the human token, a random string pekoed keeps in
// $PEKOE_HOME/share/human-token (0600), except the few in agentMethods
// that agents are meant to call. The TUI, the CLI and the Neovim plugin
// read the file and send it with each request; agents get neither the
// token nor its path in their environment, and the docs show how to keep
// the agent's sandbox from reading the file.
//
// The other human entrances do not go through serve: the web UI (webGuard)
// and the Chrome extension (http-token) call the handlers in process.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"unicode"

	"pekoe/internal/config"
	"pekoe/internal/engine"
	"pekoe/internal/paths"
)

// agentMethods: what works over the socket without the human token. This
// is an allow list: a method that is not here needs the token, so a new
// method is human-only until someone decides an agent needs it (and checks
// it neither runs anything nor reads anything outside the agent's reach).
// TestEveryMethodClassified keeps this and humanMethods in step with the
// registered handlers.
var agentMethods = map[string]string{
	"session.event": "the agents' hooks (`pekoe event`)",
	"session.list":  "`pekoe ls`, the MCP server's session_list",
	"session.get":   "one entry of session.list",
	"session.new":   "the hub agent hands work to a new session (`pekoe new`); hAgentNew limits it to known repositories and sandboxed agents (or the caller's own)",
	"session.send":  "the hub agent's follow-up instructions (`pekoe send`); authorizeSend limits it",
	"repo.resolve":  "`pekoe ls` / `pekoe new --repo` find the repository",
	"editor.open":   "the MCP server's open_in_editor (only an event for nvim)",
	// push and PR creation: an agent whose sandbox allows github.com can
	// git push and gh pr create itself, so refusing land protected nothing.
	// The tests run in pekoed's sandbox; merging is a person's decision, and
	// the teardown waits for it. hAgentLand refuses a repository without
	// origin, where land would fast-forward the base branch right away.
	"land": "the hub agent lands a session it was asked to (`pekoe land`): rebase, test in pekoed's sandbox, push, gh pr create; hAgentLand refuses repositories without origin",
	// after land: a landed session's worktree is already gone (pekoed
	// removed it when it saw the merge), so rm only drops pekoe's record.
	// hAgentRm refuses every other state, force, and a landed session
	// whose worktree is still there.
	"worktree.rm": "the hub agent clears a landed session from the list (`pekoe rm`); hAgentRm refuses other states, force, and a worktree still on disk",
	// the dev server: [hooks] dev runs in pekoed's hooks sandbox, as [hooks]
	// test does on every Stop, so starting it is no new way to run
	// something; an agent's own sandbox cannot listen on a port, and it
	// needs the server to look at its UI. hAgentDevToggle limits it to the
	// caller's own session.
	"dev.toggle": "a session starts or stops its own dev server (`pekoe dev <slug>`); hAgentDevToggle limits it to the caller's own session, unknown callers refused; the command runs in pekoed's hooks sandbox, as [hooks] test does",
	// what the dev server it started printed: the output of its own
	// worktree's command, which another session's could leak
	"dev.log": "a session reads its own dev server's log (`pekoe dev --log`); hAgentDevLog limits it to the caller's own session, unknown callers refused",
	// orchestration (docs/orchestration.md): records only, nothing runs and
	// pekoed reads no file for them
	"report.post": "a session reports its own work (`pekoe report`); only for the caller's own session, unknown callers refused, sizes capped; evidence paths are kept as text, never read",
	"report.list": "the hub agent reads the reports: summaries the agents wrote, as public as session.list",
	"wait":        "the hub agent waits for its sessions (`pekoe wait`): one-line summaries of what session.list and the session events show; 8 waits per caller, an hour at most",
	"send.log":    "the hub agent reads back what it asked for; without the token only records the caller sent or received",
	// the inbox: asking a person is a record; nothing runs and the answer
	// is a person's (inbox.answer / inbox.dismiss are human only)
	"inbox.post":     "an agent asks a person (`pekoe ask-human`); unknown callers refused, 10 open items per caller, sizes capped, control characters dropped; facts are read by pekoed, not written by the agent",
	"inbox.list":     "the hub agent reads what is waiting for a person and the answers given (precedent): the agents' questions, pekoed's facts and the person's answers to agents",
	"inbox.get":      "one inbox item (`ask-human --wait` reads its answer)",
	"inbox.withdraw": "an agent takes back its own question; only the caller's own items",
	// the ledger is tapi chat's: without the token only a caller in tapi's
	// window (ledgerAllowed); records only
	"ledger.list":  "tapi chat reads back the requests still open (after a reset too); only from tapi's window",
	"ledger.close": "tapi chat closes a request (done with evidence, dropped, or not a request); only from tapi's window, a person can reopen it",
	"ledger.link":  "tapi chat ties a request to the session working on it; only from tapi's window",
	"ledger.keep":  "tapi chat keeps the input of its turn as a request, or opens again one pekoed closed itself as no request (never one tapi or a person closed); only from tapi's window",
	// the conflict forecast: the same pairs session.list already shows as
	// each session's overlaps; git runs in pekoed (read-only: diff and
	// merge-tree), at most every agentConflictsEvery (hAgentConflicts)
	"conflicts.list": "the hub agent orders parallel work by the files sessions share (`pekoe conflicts`); the overlaps session.list shows, rescanned at most every 10 s; with reads, also what a session read that changed elsewhere (session.list's stale)",
	// counts of the forecast's relations and of lands over some days, from
	// state.db (peer_log, land_log): file paths and counts, nothing an
	// agent wrote beyond the paths conflicts.list shows
	"conflicts.log": "the hub agent and a person read how often sessions read what changed elsewhere and which files they meet on (`pekoe conflicts --log`); counts and file paths only",
	// cleanup candidates: what session.list shows, sorted by why a session
	// may go, plus the number of uncommitted files and unpushed commits
	// (git status / rev-list in pekoed, read only, at most every 10 s per
	// worktree: hAgentCleanup). Removing stays worktree.rm's line
	"cleanup.list": "the hub agent lists what could be cleaned up (`pekoe cleanup`): landed, merged and long-stopped sessions with their uncommitted / unpushed counts; read only, git read at most every 10 s per worktree; removing is worktree.rm (an agent only landed ones)",
	// merge evidence: a computation over session.list (pr_status, overlaps,
	// after) and report.list, both open already; runs nothing
	"merge.check": "the hub agent and the dashboards read what a session still lacks before it may be merged; read only, from what session.list and report.list show",
	// counts only: dates, repository names, slugs, PR numbers and token
	// sums, no word an agent wrote; the transcripts it reads are the ones
	// the hooks already make pekoed read (readTokens), only the new lines
	// a tip: pekoed picks it from the built-in list and writes only
	// tips.json (the ids shown), which tapi chat's sandbox cannot write
	"tips.next": "tapi chat's greeting (`pekoe tip`): the next built-in tip, recorded in tips.json like the TUI's, and [keys] prefix to write ^q as; no params, writes only that file",
	// [keys] prefix only, which tapi chat's sandbox hides with the rest of
	// config.toml; a key name, no secret
	"tips.prefix": "`pekoe tip --list` / `pekoe tip <id>` in an agent's sandbox write ^q as [keys] prefix; no params, reads only that setting",
	// the person's style (internal/style): text they wrote for the agents
	// in the config directory, which the agents' sandbox hides; read only,
	// never a file inside a repository
	"style.get": "the agents read the person's style (`pekoe style`): style.md and repos/<repo-id>.md layered over the built-in defaults, for the caller's session's repository (none for tapi chat) or --repo; reads only those two files (a --repo given as a path also runs git to find the repository and reads its repos/<repo-id>.toml, as repo.resolve does); writes nothing",
	"stats":     "tapi chat and the hub agent answer how many PRs merged and how many tokens were used (`pekoe stats`); counts only, no agent text; reads only the new lines of the transcripts the hooks named",
}

// humanMethods: every other registered method, with why an agent may not
// call it. Only the classification test reads it; authorize refuses
// whatever is not in agentMethods.
var humanMethods = map[string]string{
	// a person's decision or keystrokes
	"session.answer":        "allow / deny / always on a permission prompt",
	"session.keys":          "raw keys: can pick a menu entry or switch modes",
	"tapi.send":             "tapi chat's input box",
	"tapi.keys":             "raw keys into tapi chat",
	"tapi.answer":           "allow / deny / always on tapi chat's permission prompt: tapi must not answer its own",
	"session.interrupt":     "one Escape into an agent's window: stops its turn (the local GUI's Interrupt)",
	"tapi.interrupt":        "one Escape into tapi chat's window: stops its turn (the local GUI's Interrupt)",
	"tapi.deliver_pause":    "the TUI says a person types into tapi chat: an agent must not hold back (or let go) what pekoed delivers to tapi",
	"review.approve":        "a person's review decision",
	"review.unapprove":      "a person's review decision",
	"review.reject":         "a person's review decision, sent to the agent",
	"review.comment":        "a person's review comment, sent to the agent",
	"review.comment.delete": "a person's review comment",
	"review.ask":            "a person's question, sent to the agent",
	"review.flush":          "sends the person's review to the agent",
	"pick.send":             "sends a Chrome pick to an agent",
	"pick.discard":          "a person's choice",
	"error.send":            "sends an error (with a source excerpt) to an agent",
	"error.ignore":          "a person's choice",
	"browser.send_errors":   "sends browser errors to an agent",
	"inbox.answer":          "a person's decision: an agent answering would empty the inbox of meaning",
	"inbox.dismiss":         "a person's decision (closing a question unanswered)",
	"ledger.reopen":         "a person's decision: tapi must not undo how a request was closed",
	"ledger.delete":         "a person's decision: tapi must not erase a request it let slip",
	"repo.forget":           "a person's decision: drops a repository from what pekoe knows (and may delete its config file)",
	// runs something outside the agent's sandbox
	"init.write":      "repo config: setup / dev commands run outside the agent",
	"run.start":       "runs a command in the worktree",
	"review.surface":  "starts nvim in the session's review window",
	"review.pr":       "gh: reads and writes the PR with the person's credentials",
	"session.open":    "starts an agent in any directory",
	"session.adopt":   "takes over an existing worktree",
	"session.restart": "restarts an agent",
	"session.undo":    "rewrites the worktree",
	"session.kill":    "stops an agent",
	"session.cancel":  "removes a session being created",
	"window.kill":     "stops a window",
	"run.close":       "stops the run window",
	"preview.capture": "drives Chrome on a URL",
	"preview.watch":   "makes the preview retake screenshots",
	"issues.list":     "gh: reads issues with the person's credentials",
	"issues.view":     "gh: reads an issue with the person's credentials",
	"pr.view":         "gh: reads the PR with the person's credentials",
	"pr.failed_log":   "gh: reads CI logs with the person's credentials",
	"tapi.open":       "starts tapi chat",
	"tapi.restart":    "restarts tapi chat",
	"tapi.reset":      "clears tapi chat",
	"daemon.stop":     "stops pekoed (and, with kill_agents, every agent)",
	// secrets, or what other sessions show or read
	"ext.info":           "returns the HTTP token of the Chrome extension",
	"web.status":         "returns the Web UI's login URL and backend errors",
	"gui.open":           "the local GUI: writes a one-time token that signs a browser in as the person (docs/gui.md)",
	"gui.status":         "the local GUI: whether it listens, its port and how many browsers are signed in",
	"gui.revoke":         "the local GUI: signs every browser out",
	"gui.stop":           "the local GUI: stops listening and signs every browser out",
	"session.screen":     "another session's screen",
	"tapi.screen":        "tapi chat's screen",
	"tapi.transcript":    "tapi chat's conversation (the words of the person and of tapi, the tools it called)",
	"session.transcript": "a session's conversation (the words of the person and of the agent, the tools it called): the local GUI's chat",
	"session.commands":   "the slash commands of a session's agent, with descriptions from the worktree's and the user's .claude: the local GUI's / Commands",
	"session.panel":      "a session's model, effort, permission mode, context and whether an update is installed; runs the agent's program with --version: the local GUI's Session panel",
	"config.show":        "config.toml's settings in use (secrets hidden), out of an agent's sandbox on purpose: the local GUI's Settings",
	"session.files":      "the file names of a session's worktree (git ls-files, run by pekoed): the local GUI's @ Files",
	"tapi.get":           "tapi chat's state and screen",
	"error.get":          "a source excerpt of the worktree",
	"error.list":         "errors of every session (page text, file paths)",
	"pick.list":          "what the person picked in Chrome",
	"browser.tabs":       "the person's open Chrome tabs",
	"preview.get":        "screenshots of the dev server",
	"review.files":       "the diff under review, with the person's comments",
	"review.risks":       "review notes",
	"changes":            "the diff of a session",
	"changes.diff":       "one changed file's diff of a session: the local GUI's Changes",
	"init.detect":        "reads any repository's files",
	"repo.list":          "every repository pekoe knows",
	"worktree.list":      "every worktree",
	// pekoe voice (docs/voice.md 12, 13): an agent must not make the Mac speak
	"voice.status":   "pekoe voice: whether voice is on, the backend, the queue and the sentence being said",
	"voice.mute":     "pekoe voice mute / unmute: a person's choice",
	"voice.mode":     "pekoe voice mode: which sessions are read aloud or kept quiet",
	"voice.stop":     "pekoe voice stop: stops the sentence being said",
	"voice.say":      "pekoe voice test: makes the Mac say any sentence",
	"voice.focus":    "the TUI says what it shows: decides which session is not narrated",
	"voice.log":      "what was said: session names and the start of agents' text",
	"voice.backends": "runs the configured backends' version / check / voices outside any sandbox",
	// the TUI's bookkeeping: no use to an agent
	"daemon.status":    "pid, port and socket (the TUI and `pekoe daemon`)",
	"session.resize":   "the TUI's pane size",
	"session.seen":     "the TUI's unread marks",
	"session.progress": "setup progress of the TUI's new-session view",
	"attention.next":   "the TUI's jump to the next waiting session",
	"review.next":      "the TUI's jump to the next review",
	"review.start":     "the TUI enters review",
	"review.end":       "the TUI leaves review",
	"pr.seen":          "the TUI's unread marks",
	"term.caps":        "the TUI's terminal capabilities",
	"tapi.resize":      "the TUI's pane size",
}

// agentEvents: the events a connection without the human token receives
// (`pekoe new` follows session.progress and session.updated). Others carry
// other sessions' clipboard (term.passthrough), picks, errors or review
// text.
var agentEvents = []string{
	"session.created", "session.updated", "session.removed", "session.progress",
	"session.waiting", "session.done", "session.output",
	"report.posted", // the same as session.updated's report, in full
}

func agentEvent(ev string) bool {
	for _, e := range agentEvents {
		if ev == e {
			return true
		}
	}
	return false
}

// ErrHumanOnly refuses a human-only operation to an agent (also used by
// `pekoe update`, which refuses before it reaches pekoed).
var ErrHumanOnly = errors.New("only a person can do this: use the pekoe TUI, or run pekoe from your own terminal (agents cannot answer prompts, press keys or run commands through pekoe)")

// loadOrCreateHumanToken keeps one token per data directory, so clients
// that read it once stay valid across daemon restarts.
func loadOrCreateHumanToken() (string, error) {
	f := paths.HumanTokenFile()
	if b, err := os.ReadFile(f); err == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 32 {
			_ = os.Chmod(f, 0o600)
			return t, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	t := hex.EncodeToString(buf)
	_ = os.Remove(f) // a fresh file, so it is created 0600 (not an old mode, not a link)
	w, err := os.OpenFile(f, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := w.WriteString(t + "\n"); err != nil {
		w.Close()
		return "", err
	}
	return t, w.Close()
}

func (d *Daemon) isHuman(token string) bool {
	return d.humanToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(d.humanToken)) == 1
}

// authorize checks a request that came in over the unix socket.
func (d *Daemon) authorize(req Request, who *Caller) error {
	if d.isHuman(req.Token) {
		return nil
	}
	if _, ok := agentMethods[req.Method]; !ok {
		if _, known := d.handlers[req.Method]; !known {
			return nil // Call answers "unknown method"
		}
		return fmt.Errorf("%s: %w", req.Method, ErrHumanOnly)
	}
	if req.Method == "session.send" {
		if err := d.authorizeSend(req.Params); err != nil {
			d.recordRefusedSend(who, req.Params, err)
			return err
		}
	}
	return nil
}

// hAgentNew is session.new without the human token: only in a repository
// pekoe already knows (repo.list: one with a session, a remembered one, or
// one with a repos/<id>.toml), at the directory pekoe knows it by.
// Registering a new repository is a person's decision: pekoed runs git
// there (worktree add checks files out), and a repository an agent made
// itself could name filter or merge drivers in its own config, which run
// outside any sandbox where none is available. A repository's id comes from
// its origin URL, which an agent's own clone can copy, so the directory has
// to match too; the session is then made from the known directory, not
// from the path the agent passed (which could be a link it retargets).
//
// The agent it starts is limited too (agentMayStart): the prompt is the
// caller's, so an agent that gets no sandbox from pekoe would run the
// caller's words outside the sandbox the caller is in.
func (d *Daemon) hAgentNew(who *Caller, p newP) (any, error) {
	// the prompt goes into the new agent's input box when its agent takes
	// it by paste ([agents.<name>] prompt = "paste"); refused for every
	// agent, so it does not hang on how the command line one is read
	if shellBang(p.Prompt) {
		log.Printf("session.new from %s refused: the prompt starts with '!'", who.ID())
		return nil, errShellPrompt
	}
	if p.Repo == "" {
		return d.hNew(p) // "repo path required"
	}
	repo, err := resolveRepo(p.Repo)
	if err != nil {
		return nil, err
	}
	for _, k := range d.knownRepos() {
		if k.ID == repo.ID && k.Dir != "" && realpath(k.Dir) == realpath(repo.Dir) {
			if err := d.agentMayStart(who, newAgentName(p.Agent, repo)); err != nil {
				return nil, err
			}
			p.Repo = k.Dir
			return d.hNew(p)
		}
	}
	return nil, fmt.Errorf("session.new in %s, a repository pekoe does not know yet (start its first session yourself, from the TUI or your own terminal): %w", repo.Dir, ErrHumanOnly)
}

// agentMayStart: without the human token, session.new starts only an agent
// pekoe puts in its sandbox (a Claude Code command whose [agents.<name>]
// sandbox is not false: agentSandboxed), or the agent the
// caller itself runs (no more than the caller can already do). An agent
// name pekoe does not know is left to hNew ("unknown agent").
func (d *Daemon) agentMayStart(who *Caller, name string) error {
	ag, ok := d.cfg().Agents[name]
	if !ok || agentSandboxed(ag) {
		return nil
	}
	if mine := d.callerAgent(who); mine != "" && mine == name {
		return nil
	}
	return fmt.Errorf("session.new with agent %q: pekoe does not sandbox that agent (only a Claude Code agent with sandbox on gets one), so an agent may start it only when it runs that agent itself; start that session from the TUI or your own terminal: %w", name, ErrHumanOnly)
}

// agentSandboxed: withAgentSandbox gives the agent pekoe's sandbox settings.
func agentSandboxed(ag config.Agent) bool { return ag.SandboxOn() && isClaude(ag.Command) }

// callerAgent is the agent name of the session (or tapi) whose window the
// caller runs in ("" when none).
func (d *Daemon) callerAgent(who *Caller) string {
	switch slug := who.Pane(); slug {
	case "":
		return ""
	case TapiSlug:
		return d.cfg().Tapi.Agent
	default:
		if s, err := d.snapshot(slug); err == nil {
			return s.Agent
		}
		return ""
	}
}

// authorizeSend: sending text stays open to agents (a hub agent hands work
// to its sessions), but only into an agent's input box, and not while it
// shows a permission menu, which would take the text's first character as
// its choice: with or without submit, by the hooks' state or the screen
// (promptUp, the test hSend applies to every submit). send(p, true) checks
// the prompt again right before typing; a dialog can still come up in the
// few milliseconds between that check and the keys, so text that starts
// with a digit, which would pick a menu entry right away, is refused too.
// Other windows (dev, run) are shells.
func (d *Daemon) authorizeSend(raw json.RawMessage) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	raw, err := d.normalizeSlugParam(raw)
	if err != nil {
		return err
	}
	var p sendP
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("bad params: %w", err)
	}
	if win(p.Window) != engine.WinAgent {
		return fmt.Errorf("session.send to the %s window: %w", p.Window, ErrHumanOnly)
	}
	s, err := d.snapshot(p.Slug)
	if err != nil {
		return err
	}
	if d.promptUp(p.Slug, s.State, s.WaitKind) {
		return promptUpErr(p.Slug, errPromptUpTUI)
	}
	if t := strings.TrimLeft(engine.CleanText(p.Text), " \t\n"); t != "" && t[0] >= '0' && t[0] <= '9' {
		return errDigitSend
	}
	return nil
}

// errDigitSend: see authorizeSend.
var errDigitSend = errors.New("session.send without the human token: text may not start with a digit (in a permission menu it would pick a choice); start it with a word")

// shellBang reports whether text, as typed (CleanText) and past leading
// white space, starts with '!'. A '!' typed first into Claude Code's empty
// input box (and opencode's) switches it to its shell mode: the rest of the
// line runs as a command in that agent's directory, outside what its own
// turn decided and without a permission prompt. A person may do that (the
// shell mode of `pekoe send`); an agent without the human token may not
// make another session (or itself, or tapi) run a command that way. Leading
// spaces are refused too: what the box does with them is the agent's, and
// no hub instruction needs them.
func shellBang(text string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(engine.CleanText(text), unicode.IsSpace), "!")
}

// errShellSend / errShellPrompt: see shellBang. send(p, true) and
// hAgentNew refuse them.
var (
	errShellSend   = errors.New("session.send without the human token: text may not start with '!' (an agent's input box would run the rest as a shell command); start it with a word")
	errShellPrompt = errors.New("session.new without the human token: the prompt may not start with '!' (an agent's input box would run the rest as a shell command); start it with a word")
)
