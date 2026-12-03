package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// spec declares what a subcommand accepts. Anything else starting with "-"
// is refused before the command does anything (a typo or --help must never
// fall through to `daemon stop`, `rm`, `land` …).
type spec struct {
	use   string   // usage, without the leading "usage: "
	bools []string // --name
	vals  []string // --name VALUE / --name=VALUE
	multi []string // of vals: may be given more than once (multiVal)
}

// usageError ends a command before it acts: help (exit 0, usage on stdout)
// or a bad flag (exit 2, message and usage on stderr).
type usageError struct {
	use  string
	msg  string
	help bool
}

func (e *usageError) Error() string {
	if e.help {
		return "usage: " + e.use
	}
	return e.msg + "\nusage: " + e.use
}

// exitUsage reports a usageError and exits; other errors return false.
func exitUsage(err error) bool {
	var ue *usageError
	if !errors.As(err, &ue) {
		return false
	}
	if ue.help {
		fmt.Println("usage: " + ue.use)
		os.Exit(0)
	}
	fmt.Fprintln(os.Stderr, "pekoe: "+ue.msg)
	fmt.Fprintln(os.Stderr, "usage: "+ue.use)
	os.Exit(2)
	return true
}

// helpRequested: err asks for the usage (-h/--help).
func helpRequested(err error) bool {
	var ue *usageError
	return errors.As(err, &ue) && ue.help
}

func helpErr(use string) error { return &usageError{use: use, help: true} }

// isFlag: "--x" and "-x" are flags; "-" (stdin), "- text" and "-1" are not.
func isFlag(a string) bool {
	if strings.HasPrefix(a, "--") {
		return true
	}
	if len(a) < 2 || a[0] != '-' {
		return false
	}
	c := a[1]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// parse reads --name / --name VALUE / --name=VALUE as declared in sp, and
// returns the rest as positional arguments; "--" ends the flags. -h/--help
// anywhere before "--" asks for the usage.
func (sp spec) parse(args []string) (map[string]string, []string, error) {
	is := func(list []string, k string) bool {
		for _, x := range list {
			if x == k {
				return true
			}
		}
		return false
	}
	bad := func(format string, a ...any) error {
		return &usageError{use: sp.use, msg: fmt.Sprintf(format, a...)}
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return nil, nil, helpErr(sp.use)
		}
	}
	f := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !isFlag(a) {
			pos = append(pos, a)
			continue
		}
		if !strings.HasPrefix(a, "--") {
			return nil, nil, bad("unknown flag %s", a)
		}
		k, v, hasV := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		switch {
		case is(sp.bools, k):
			if hasV {
				return nil, nil, bad("--%s takes no value", k)
			}
			f[k] = "true"
		case is(sp.vals, k):
			if !hasV {
				if i+1 >= len(args) {
					return nil, nil, bad("--%s needs a value", k)
				}
				i++
				v = args[i]
			}
			if v == "" {
				return nil, nil, bad("--%s needs a value", k)
			}
			if prev, ok := f[k]; ok && is(sp.multi, k) {
				v = prev + "\n" + v
			}
			f[k] = v
		default:
			return nil, nil, bad("unknown flag --%s", k)
		}
	}
	return f, pos, nil
}

// multiVal is every value of a flag declared in multi.
func multiVal(f map[string]string, k string) []string {
	if f[k] == "" {
		return nil
	}
	return strings.Split(f[k], "\n")
}

// Every subcommand's flags. `--json` is global (stripped in main, before or
// after the subcommand) and so is not listed here.
var specs = map[string]spec{
	"init":      {use: "pekoe init [<dir>] [--yes] [--overwrite] [--print] [--no-open]", bools: []string{"yes", "overwrite", "print", "no-open"}},
	"new":       {use: "pekoe new <branch> [--repo R] [--from gh#N] [--agent codex] [--model M] [--effort E] [--base REF] [--after SLUG]... [--hold] [--prompt TEXT] [--request ID]", bools: []string{"wait", "hold"}, vals: []string{"repo", "from", "agent", "model", "effort", "prompt", "base", "request", "after"}, multi: []string{"after"}},
	"open":      {use: "pekoe open [<worktree>] [--resume|--new] [--agent NAME]", bools: []string{"resume", "new"}, vals: []string{"agent"}},
	"adopt":     {use: "pekoe adopt [<path>] [--yes]", bools: []string{"yes"}},
	"ls":        {use: "pekoe ls [--all|--repo R] [--json]", bools: []string{"all"}, vals: []string{"repo"}},
	"issues":    {use: "pekoe issues [<N>] [--repo R] [--all|--label L] [--refresh] [--json]", bools: []string{"all", "mine", "refresh"}, vals: []string{"repo", "label"}},
	"conflicts": {use: "pekoe conflicts [--repo R] [--reads] [--json] · pekoe conflicts --log [--days N] [--repo R] [--json]", bools: []string{"reads", "log"}, vals: []string{"repo", "days"}},
	"cleanup":   {use: "pekoe cleanup [--all|--repo R] [--stale 72h] [--json]   what could be removed (landed, merged, stopped for long) · pekoe cleanup --rm <slug>... | --rm --landed [--force] [--yes]", bools: []string{"all", "rm", "landed", "force", "yes"}, vals: []string{"repo", "stale"}},
	"send":      {use: "pekoe send <slug> <text> [--no-enter]   (text '-' reads stdin; -- before text that starts with -)", bools: []string{"no-enter"}},
	"event":     {use: "pekoe event <Hook>   (called by Claude Code hooks, JSON on stdin)"},
	"review":    {use: "pekoe review [<slug> | gh#N [--repo R]]", vals: []string{"repo"}},
	"land":      {use: "pekoe land <slug>   rebase → test → gh pr create"},
	"rm":        {use: "pekoe rm <slug> [--force] [--yes]", bools: []string{"force", "yes"}},
	"dev":       {use: "pekoe dev <slug>   toggle the dev server on the session's port · pekoe dev --log [<slug>] [--lines N]   the end of its log", bools: []string{"log"}, vals: []string{"lines"}},
	"undo":      {use: "pekoe undo <slug> [n]"},
	"answer":    {use: "pekoe answer <slug> allow|deny|always"},
	"attach":    {use: "pekoe attach <slug> [agent|review|dev]"},
	"hooks":     {use: "pekoe hooks install|uninstall|status [--yes]", bools: []string{"yes"}},
	"skills":    {use: "pekoe skills install|uninstall|status [--yes] [--json]   link pekoe's Claude Code skills from ~/.claude/skills", bools: []string{"yes"}},
	"ext":       {use: "pekoe ext   port + token for the Chrome extension"},
	"mcp":       {use: "pekoe mcp   MCP server for agents (stdio)"},
	"web":       {use: "pekoe web [--json]   phone web UI on the tailnet: state, URL, login link"},
	"gui":       {use: "pekoe gui [--no-open|--status|--revoke|--stop] [--json]   the local GUI in this Mac's browser (127.0.0.1)", bools: []string{"no-open", "status", "revoke", "stop"}},
	"report":    {use: "pekoe report <summary> --status done|blocked|progress|review [--evidence URL|PATH]... [--verdict pending|pass|fail --reviewed-sha SHA]   (summary '-' reads stdin; run by the session's agent)", vals: []string{"status", "evidence", "verdict", "reviewed-sha"}, multi: []string{"evidence"}},
	"reports":   {use: "pekoe reports [<slug>] [--limit N] [--json]   the sessions' reports, newest first", vals: []string{"limit"}},
	"wait":      {use: "pekoe wait [--mine] [--slug S,…] [--on report,inbox,ci,…] [--since CURSOR] [--timeout 30m] [--json]   until something happens to sessions", bools: []string{"mine"}, vals: []string{"slug", "on", "since", "timeout"}},
	"ask-human": {use: "pekoe ask-human <question> [--kind decision|approve|login|fyi] [--option TEXT]... [--recommend N|TEXT] [--decided N|TEXT] [--about SLUG] [--context TEXT|-] [--link URL]... [--wait [--timeout 30m]]   ask a person (run by an agent); pekoe ask-human --wait <id> waits for an earlier one",
		bools: []string{"wait"}, vals: []string{"kind", "option", "recommend", "decided", "about", "context", "link", "timeout"}, multi: []string{"option", "link"}},
	"inbox":          {use: "pekoe inbox [<id>] [--all] [--mine] [--json]   the questions agents asked a person (open ones; --all: answered too)", bools: []string{"all", "mine"}},
	"inbox answer":   {use: "pekoe inbox answer <id> [<choice>] [--note TEXT] [--rev N]   answer (a person only; choice from 1, or none of the options with --note alone; --rev: the rev you looked at)", vals: []string{"note", "rev"}},
	"inbox withdraw": {use: "pekoe inbox withdraw <id> [--note TEXT]   take back your own question (the agent that asked)", vals: []string{"note"}},
	"inbox dismiss":  {use: "pekoe inbox dismiss <id> [--note TEXT]   close a question without an answer (a person only)", vals: []string{"note"}},

	"ledger":        {use: "pekoe ledger [<id>] [--all] [--json]   what a person asked tapi chat for (open ones, and the newest 10 pekoe closed itself in the last 24h, cut short; <id>: one whole; --all: closed too)", bools: []string{"all"}},
	"ledger done":   {use: "pekoe ledger done <id> [--evidence URL|PATH]... [--note TEXT]   the request is done (tapi chat)", vals: []string{"evidence", "note"}, multi: []string{"evidence"}},
	"ledger drop":   {use: "pekoe ledger drop <id> --note TEXT   not doing it, and why (tapi chat)", vals: []string{"note"}},
	"ledger close":  {use: "pekoe ledger close <id> --as done|dropped|chat [--evidence URL|PATH]... [--note TEXT]   (tapi chat; chat: it was no request)", vals: []string{"as", "evidence", "note"}, multi: []string{"evidence"}},
	"ledger link":   {use: "pekoe ledger link <id> <slug>   tie a session to the request (tapi chat)"},
	"ledger keep":   {use: "pekoe ledger keep [<id>]   it is a request: keep this turn's input open, or open again one pekoed closed as chat (tapi chat)"},
	"ledger reopen": {use: "pekoe ledger reopen <id>   open a closed request again (a person only)"},
	"ledger rm":     {use: "pekoe ledger rm <id> [--yes]   delete a request (a person only)", bools: []string{"yes"}},

	"repo":        {use: "pekoe repo forget <name|repo-id|path> [--config] [--yes]   make pekoe forget a repository"},
	"repo forget": {use: "pekoe repo forget <name|repo-id|path> [--config] [--yes]   drop a repository from what pekoe knows (a person only; not while it has sessions; --config: delete repos/<repo-id>.toml too). The repository, worktrees and branches are kept", bools: []string{"config", "yes"}},

	"stats": {use: "pekoe stats [--days N] [--repo R] [--json]   PRs merged and tokens used, by local date and repository (default: the last 7 days)", vals: []string{"days", "repo"}},

	"daemon":         {use: "pekoe daemon start|stop|restart|status"},
	"daemon start":   {use: "pekoe daemon start"},
	"daemon restart": {use: "pekoe daemon restart   stop, wait, start again (e.g. after make install; agents keep running)"},
	"daemon status":  {use: "pekoe daemon status [--json]"},
	"daemon run":     {use: "pekoe daemon run   (foreground; normally started for you)"},
	"daemon stop":    {use: "pekoe daemon stop [--kill-agents [--yes]]", bools: []string{"kill-agents", "yes"}},

	"tapi":       {use: "pekoe tapi [status|reset] [--json]   tapi chat (TUI: t)"},
	"tapi reset": {use: "pekoe tapi reset [--yes]   end tapi chat and forget its conversation", bools: []string{"yes"}},

	"config":       {use: "pekoe config edit|check|show|path   config.toml: open it in $EDITOR, check it, print the settings in use, its path"},
	"config edit":  {use: "pekoe config edit   open config.toml in $EDITOR (vi); checked when the editor closes"},
	"config check": {use: "pekoe config check [--json]   syntax, unknown keys and values pekoe does not take"},
	"config show":  {use: "pekoe config show [--json]   the settings in use, defaults filled in (secrets hidden)"},
	"config path":  {use: "pekoe config path [--json]   where config.toml is"},

	"style": {use: "pekoe style [<slot>] [--repo R] [--json]   the person's style for the agents: ~/.config/pekoe/style.md and repos/<repo-id>.md layered over the defaults, by slot, with where each came from", vals: []string{"repo"}},
	"tip":   {use: "pekoe tip [<id>] [--list] [--doc PATH] [--json]   a tip about pekoe (the next one not shown yet)", bools: []string{"list"}, vals: []string{"doc"}},

	"voice":             {use: "pekoe voice [on|off|mute|unmute|stop|test|backends|log|mode] [--json]   tapi says state changes aloud (macOS): whether it is on, the backend, mute, the queue"},
	"voice status":      {use: "pekoe voice [status] [--json]   whether voice is on, the backend, mute (till when), the focused session, the sessions' own modes, the queue, what is being said"},
	"voice on":          {use: "pekoe voice on   set [voice] enable = true in config.toml (a person only; not in an agent's window)"},
	"voice off":         {use: "pekoe voice off   set [voice] enable = false in config.toml (a person only; not in an agent's window)"},
	"voice mute":        {use: "pekoe voice mute [--for 30m] [--json]   mute voice (until pekoe voice unmute without --for); stops what is said and empties the queue", vals: []string{"for"}},
	"voice unmute":      {use: "pekoe voice unmute [--json]   end the mute"},
	"voice mode":        {use: "pekoe voice mode <slug> read|narrate|mute|auto [--json]   how one session speaks, over the focus / background default (auto: back to the default); kept until pekoe rm"},
	"voice stop":        {use: "pekoe voice stop   stop the sentence being said (the queue is kept)"},
	"voice test":        {use: "pekoe voice test \"<sentence>\" [--voice tapi|reader] [--lang ja|en] [--json]   say a sentence as it is, even while muted (not while voice is off); waits until it is said or fails", vals: []string{"voice", "lang"}},
	"voice backends":    {use: "pekoe voice backends [--json]   the bundled say and [voice.backends]: path, version, check, voices; pekoe-voice-* in pekoed's PATH as candidates (never run)"},
	"voice log":         {use: "pekoe voice log [-n 50] [--json]   what voice said (or did not, and why), newest first", vals: []string{"n"}},
	"voice-backend-say": {use: "pekoe voice-backend-say version|check|voices|synth --voice NAME --lang ja|en --out PATH   (the bundled speech backend, run by pekoed; text on stdin)", vals: []string{"voice", "lang", "out"}},

	"update": {use: "pekoe update [--check] [--version vX.Y.Z] [--no-web] [--force] [--allow-unverified] [--yes]   replace pekoe with a GitHub release (--check: only look)", bools: []string{"check", "yes", "force", "no-web", "allow-unverified"}, vals: []string{"version"}},
}

// parseCmd parses args against the named spec.
func parseCmd(name string, args []string) (map[string]string, []string, error) {
	sp, ok := specs[name]
	if !ok {
		panic("no flag spec for " + name)
	}
	return sp.parse(args)
}

// splitGlobal takes the global flags (--json) out of the arguments, wherever
// they are, up to a "--".
func splitGlobal(args []string) (rest []string, json bool) {
	for i, a := range args {
		if a == "--" {
			return append(rest, args[i:]...), json
		}
		if a == "--json" {
			json = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, json
}
