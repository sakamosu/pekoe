// Package config loads ~/.config/pekoe/config.toml (global) and
// ~/.config/pekoe/repos/<repo-id>.toml (per repository).
// pekoe knows nothing about package managers at runtime: hooks are plain
// shell command lists with {{var}} substitution (design: ただのシェル).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"pekoe/internal/paths"
	"pekoe/internal/voice/backend"
)

type Worktree struct {
	Copy  []string `toml:"copy"`
	Clone []string `toml:"clone"`
	Base  string   `toml:"base"` // base branch, default: origin HEAD or main
}

type Hooks struct {
	Setup    []string `toml:"setup"`
	Dev      string   `toml:"dev"`
	Test     string   `toml:"test"`
	Teardown []string `toml:"teardown"`
	// DevStop runs when pekoe stops the dev hook (pekoe dev, rm, x, pekoed
	// stopping its agents) and when the hook ends by itself, in the same
	// sandbox and environment as dev:
	// what dev started outside its own process (make down, docker compose
	// down). teardown is for the worktree and runs on rm and after a merge.
	DevStop string `toml:"dev_stop"`
}

type Review struct {
	// Gatekeeper is a read-only agent command that receives the diff on stdin
	// and prints "path:line: text" lines. Empty disables it.
	Gatekeeper string `toml:"gatekeeper"`
	// Required: a PR needs an independent review's pass to be mergeable
	// (daemon/merge.go). Default true; false asks for none, but one that
	// was asked for and is pending or failed still holds the merge.
	Required *bool `toml:"required"`
}

// RequiredOn: required, unset is true.
func (r Review) RequiredOn() bool { return r.Required == nil || *r.Required }

type Repo struct {
	Worktree Worktree          `toml:"worktree"`
	Hooks    Hooks             `toml:"hooks"`
	Env      map[string]string `toml:"env"`
	Review   Review            `toml:"review"`
	Merge    Merge             `toml:"merge"`
	Watch    Watch             `toml:"watch"`
	Agent    string            `toml:"agent"`
}

// Watch is [watch] of a repository: issue watch mode (daemon/watch.go,
// docs/orchestration.md「issue 監視モード」). While enable is true pekoed
// lists the repository's open issues with one of Labels every Every and
// starts a session (as pekoe new --from gh#N) for each new one, at most
// MaxPerPoll a round and while fewer than MaxRunning of the sessions it
// started this way are working. Off by default.
type Watch struct {
	Enable     bool     `toml:"enable"`
	Labels     []string `toml:"labels"`       // default DefaultWatchLabels
	Every      string   `toml:"every"`        // a Go duration, DefaultWatchEvery, at least MinWatchEvery
	MaxPerPoll int      `toml:"max_per_poll"` // default DefaultWatchPerPoll
	MaxRunning int      `toml:"max_running"`  // default DefaultWatchRunning
}

// The defaults of [watch].
const (
	DefaultWatchEvery   = 5 * time.Minute
	MinWatchEvery       = time.Minute
	DefaultWatchPerPoll = 1
	DefaultWatchRunning = 2
)

// DefaultWatchLabels are the labels watched when labels is unset or empty.
var DefaultWatchLabels = []string{"agent-ready"}

// LabelList is labels as used: trimmed, empty ones and repeats dropped,
// DefaultWatchLabels when none is left.
func (w Watch) LabelList() []string {
	var out []string
	for _, l := range w.Labels {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return slices.Clone(DefaultWatchLabels)
	}
	return out
}

// Interval is every as a duration.
func (w Watch) Interval() time.Duration {
	return durSetting(w.Every, DefaultWatchEvery, MinWatchEvery)
}

// PerPoll is max_per_poll as used: the default when unset or below 1.
func (w Watch) PerPoll() int {
	if w.MaxPerPoll >= 1 {
		return w.MaxPerPoll
	}
	return DefaultWatchPerPoll
}

// Running is max_running as used: the default when unset or below 1.
func (w Watch) Running() int {
	if w.MaxRunning >= 1 {
		return w.MaxRunning
	}
	return DefaultWatchRunning
}

// Merge is [merge] of a repository: how pekoed merges a PR when a person
// answers "merge" to the merge evidence in the inbox.
type Merge struct {
	Method string `toml:"method"` // merge (default) | squash | rebase
}

// MergeMethods are the methods gh pr merge takes (--merge, --squash, --rebase).
var MergeMethods = []string{"merge", "squash", "rebase"}

// MergeMethod is the method in use: merge when unset, an error when it is
// none of MergeMethods.
func (m Merge) MergeMethod() (string, error) {
	if m.Method == "" {
		return "merge", nil
	}
	for _, x := range MergeMethods {
		if m.Method == x {
			return x, nil
		}
	}
	return "", fmt.Errorf("[merge] method must be merge, squash or rebase (got %q)", m.Method)
}

type Agent struct {
	Command string `toml:"command"` // e.g. "claude"
	Resume  string `toml:"resume"`  // e.g. "claude --resume {{session_id}}"
	Prompt  string `toml:"prompt"`  // how to pass an initial prompt: "arg" | "paste"
	Allow   string `toml:"allow"`   // keys answering a permission prompt with yes
	Always  string `toml:"always"`
	Deny    string `toml:"deny"`
	Hooks   bool   `toml:"hooks"` // agent reports state through `pekoe event`
	// Sandbox: Claude Code agents get pekoe's sandbox settings (--settings:
	// the sandbox on, pekoe's tokens and config unreadable). Default true;
	// ignored for other agents.
	Sandbox *bool `toml:"sandbox"`
	// Model / Effort: what a Claude Code agent is started with (--model,
	// --effort) on every start: new, resume, restart, tapi. Unset leaves it
	// to Claude Code's default, ~/.claude/settings.json "model", which
	// /model in any session rewrites. Ignored for other agents.
	Model  string `toml:"model"`  // "claude-opus-5-5", or an alias such as "opus"
	Effort string `toml:"effort"` // low | medium | high | xhigh | max
	// Trust: Codex agents are started with their worktree as a trusted
	// folder (-c projects={"<worktree>"={trust_level="trusted"}}), for that
	// start only, so Codex does not ask first. Default true; ignored for
	// other agents.
	Trust *bool `toml:"trust"`
}

// Efforts are the levels --effort takes.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

var modelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`)

// ValidModel: a model name or alias as --model takes it ("opus",
// "claude-opus-5-5", "claude-opus-5-5[1m]", a Bedrock id).
func ValidModel(m string) bool { return modelRe.MatchString(m) }

// ValidEffort: one of Efforts.
func ValidEffort(e string) bool { return slices.Contains(Efforts, e) }

// IsClaude: the command starts Claude Code (model and effort only go to it).
func IsClaude(command string) bool {
	f := strings.Fields(command)
	return len(f) > 0 && filepath.Base(f[0]) == "claude"
}

// ModelArgs are the flags that pin a Claude Code agent's model and effort:
// model / effort override the agent's own when not empty; invalid values
// are left out (pekoe config check names them). nil for other agents.
func (a Agent) ModelArgs(model, effort string) []string {
	if !IsClaude(a.Command) {
		return nil
	}
	if model == "" {
		model = a.Model
	}
	if effort == "" {
		effort = a.Effort
	}
	var out []string
	if ValidModel(model) {
		out = append(out, "--model", model)
	}
	if ValidEffort(effort) {
		out = append(out, "--effort", effort)
	}
	return out
}

// SandboxOn: unset means on.
func (a Agent) SandboxOn() bool { return a.Sandbox == nil || *a.Sandbox }

// IsCodex: the command starts Codex (the worktree's trust only goes to it).
func IsCodex(command string) bool {
	f := strings.Fields(command)
	return len(f) > 0 && filepath.Base(f[0]) == "codex"
}

// TrustOn: a Codex agent gets its worktree as a trusted folder on start.
func (a Agent) TrustOn() bool { return IsCodex(a.Command) && (a.Trust == nil || *a.Trust) }

type Theme struct {
	Mode  string `toml:"mode"`  // truecolor | ansi | none | auto
	Icons string `toml:"icons"` // nerd | unicode | ascii
	// Ambiguous is how the terminal counts East Asian Ambiguous glyphs:
	// auto (measured) | narrow (one cell) | wide (two cells: the wide
	// table, internal/ambiguous). docs/ambiguous-width.md
	Ambiguous string            `toml:"ambiguous"`
	Colors    map[string]string `toml:"colors"`
	ANSI      map[string]int    `toml:"ansi"`
}

// Mascot is [mascot]: tapi, the pearl (docs/mascot.md).
type Mascot struct {
	Shape   string            `toml:"shape"`   // auto | round | block
	Glyphs  string            `toml:"glyphs"`  // auto | unicode | ascii (narrow: read, no longer needed)
	Palette string            `toml:"palette"` // dark (D) | light (E)
	Colors  map[string]string `toml:"colors"`  // hi bd sh eye
	Splash  *bool             `toml:"splash"`
	// SleepAfter: every session idle and no key pressed for this long, and
	// tapi falls asleep (a Go duration; DefaultSleepAfter, at least MinSleepAfter)
	SleepAfter string `toml:"sleep_after"`
}

// Sleep is sleep_after as a duration.
func (m Mascot) Sleep() time.Duration {
	return durSetting(m.SleepAfter, DefaultSleepAfter, MinSleepAfter)
}

func (m Mascot) SplashOn() bool { return m.Splash == nil || *m.Splash }

// LightPalette: palette = "light" | "E".
func (m Mascot) LightPalette() bool {
	p := strings.ToLower(m.Palette)
	return p == "light" || p == "e"
}

// Web is [web]: the phone UI that pekoed serves on the tailnet through an
// embedded tsnet node (docs/web.md). Off by default; while off, tsnet is
// never started.
type Web struct {
	Enable   bool   `toml:"enable"`
	Hostname string `toml:"hostname"` // tailnet machine name, default "pekoe"
	// AllowUsers are Tailscale login names (WhoIs UserProfile.LoginName,
	// e.g. "you@github"). Empty refuses to start: nobody would get in.
	AllowUsers []string `toml:"allow_users"`
	// AllowDevices optionally narrows to these machine names (as in the
	// admin console, e.g. "iphone-15"). Empty: any device of AllowUsers.
	AllowDevices []string `toml:"allow_devices"`
	StateDir     string   `toml:"state_dir"` // tsnet state, default <data>/tsnet
	AuthKey      string   `toml:"auth_key"`  // first join only; TS_AUTHKEY works too
	// ConfirmTapiSend: a send to tapi from the web UI goes through a confirm
	// sheet with the whole text (default true). false sends at once; the
	// other guards (allow_devices, the send log) stay. Taken up without a
	// restart (reload.go).
	ConfirmTapiSend *bool `toml:"confirm_tapi_send"`
}

// ConfirmTapiSendOn: confirm_tapi_send, unset is true.
func (w Web) ConfirmTapiSendOn() bool { return w.ConfirmTapiSend == nil || *w.ConfirmTapiSend }

// GUI is [gui]: the local GUI, the web UI served to this Mac's own browser
// on 127.0.0.1 (docs/gui.md). Nothing listens until `pekoe gui` asks for
// it; Enable (default true) only says that it may.
type GUI struct {
	Enable *bool `toml:"enable"`
	// Port on 127.0.0.1; 0 (the default) takes a free one each time the
	// GUI starts listening. Read when it starts listening (the first
	// `pekoe gui`, or the first after `pekoe gui --stop`).
	Port int `toml:"port"`
	// SessionTTL: a browser's session token lapses after this long with no
	// action of a person (a Go duration, default 12h). An open tab's polling
	// is no action.
	SessionTTL string `toml:"session_ttl"`
	// Browser is the application `pekoe gui` opens the page with (macOS
	// `open -a`); empty is the default browser.
	Browser string `toml:"browser"`
}

// On: enable, unset is true.
func (g GUI) On() bool { return g.Enable == nil || *g.Enable }

// DefaultGUISessionTTL is how long a GUI session token lasts unused.
const DefaultGUISessionTTL = 12 * time.Hour

// TTL is session_ttl as a duration (DefaultGUISessionTTL when unset or not
// a positive duration).
func (g GUI) TTL() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(g.SessionTTL)); err == nil && d > 0 {
		return d
	}
	return DefaultGUISessionTTL
}

// Tapi is [tapi]: the tapi chat agent (docs/tapi-chat.md).
type Tapi struct {
	Agent string `toml:"agent"` // a name in [agents.*], default "claude"
}

// Orchestrator is [orchestrator]: tapi as the orchestrator
// (docs/orchestration.md). Notify is how the TUI tells you that tapi or an
// agent's question in the inbox waits for you: "escalate" (the default:
// the same steps as a session's wait — a toast, the bar's speech blinking
// after 30 s, an OS notification after 2 min while the terminal is not
// focused) or "quiet" (as before tapi orchestrated: tapi's wait only in the
// bar, below a session's, and one message line per new question). Any
// other value is "escalate". InboxPopup (on by default) puts a new
// question an agent waits on in front as the answer dialog, one at a time
// and only while nothing else is open and nobody is typing; skipped, it
// stays in the inbox and does not come up again. Off with notify = "quiet"
// too. Deliver is "off" (the default) or "idle": pekoed types one line
// summing up tapi's changes (reports, inbox answers, failed, waiting, ci)
// into tapi's input box when it is free (daemon/deliver.go).
//
// MaxRunning caps the sessions pekoed lets work at once (creating, running,
// waiting; sessions pekoe made, not the repository's own checkout). A
// session.new beyond it is queued and starts, oldest first, when one stops
// working (daemon/queue.go). 0 (the default) or less: no cap.
type Orchestrator struct {
	Notify     string `toml:"notify"`
	InboxPopup *bool  `toml:"inbox_popup"`
	Deliver    string `toml:"deliver"`
	MaxRunning int    `toml:"max_running"`
}

// DeliverIdle: deliver = "idle" (anything else is off).
func (o Orchestrator) DeliverIdle() bool {
	return strings.EqualFold(strings.TrimSpace(o.Deliver), "idle")
}

// Cap is max_running in use: 0 is no cap (unset, 0 or below 0).
func (o Orchestrator) Cap() int { return max(o.MaxRunning, 0) }

// InboxPopupOn: inbox_popup, unset is true.
func (o Orchestrator) InboxPopupOn() bool { return o.InboxPopup == nil || *o.InboxPopup }

// Notify is [notify]: when the TUI tells you that something waits for you
// (docs/mascot.md). A session's wait (and, unless [orchestrator] notify is
// "quiet", tapi's wait and the inbox's questions) shows a toast for
// toast_for, makes the bar's speech blink after blink_after and becomes an
// OS notification after os_after while the terminal is not focused. PR
// reactions show for toast_for too. Go durations; empty or unreadable is
// the default, below the minimum is the minimum.
type Notify struct {
	BlinkAfter string `toml:"blink_after"`
	OSAfter    string `toml:"os_after"`
	ToastFor   string `toml:"toast_for"`
}

// The defaults and minimums of the durations in config.toml.
const (
	DefaultBlinkAfter = 30 * time.Second
	MinBlinkAfter     = time.Second
	DefaultOSAfter    = 2 * time.Minute
	MinOSAfter        = 10 * time.Second
	DefaultToastFor   = 5 * time.Second
	MinToastFor       = time.Second
	DefaultSleepAfter = 3 * time.Minute
	MinSleepAfter     = 10 * time.Second
	// [pr] poll_every: each open PR is asked about (gh pr view) at most
	// this often. Below 30 s it would mostly spend the GitHub API's rate
	// limit (the polling itself runs every 15 s).
	DefaultPRPollEvery = time.Minute
	MinPRPollEvery     = 30 * time.Second
)

func (n Notify) Blink() time.Duration {
	return durSetting(n.BlinkAfter, DefaultBlinkAfter, MinBlinkAfter)
}

func (n Notify) OS() time.Duration { return durSetting(n.OSAfter, DefaultOSAfter, MinOSAfter) }

func (n Notify) Toast() time.Duration {
	return durSetting(n.ToastFor, DefaultToastFor, MinToastFor)
}

// PR is [pr]: pekoed's polling of the sessions' PRs (daemon/pr.go).
type PR struct {
	PollEvery string `toml:"poll_every"`
}

func (p PR) Poll() time.Duration {
	return durSetting(p.PollEvery, DefaultPRPollEvery, MinPRPollEvery)
}

// durSetting reads a Go duration from config.toml: def when empty or not
// a positive duration, min when below it.
func durSetting(s string, def, min time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil || d <= 0 {
		return def
	}
	return max(d, min)
}

// QuietNotify: notify = "quiet".
func (o Orchestrator) QuietNotify() bool { return strings.EqualFold(o.Notify, "quiet") }

// Cleanup is [cleanup]: the candidates of `pekoe cleanup` (daemon/cleanup.go).
// stale_after is how long a stopped session (done, idle, failed …) has not
// moved before it is listed as stale: a Go duration ("72h", "36h30m").
// Empty or unreadable: DefaultStaleAfter.
type Cleanup struct {
	StaleAfter string `toml:"stale_after"`
}

// DefaultStaleAfter: three days. A session left done on Friday evening and
// picked up on Monday morning (about 63 hours) is not listed; one nobody
// touched for a working week is.
const DefaultStaleAfter = 72 * time.Hour

// Stale is stale_after as a duration (DefaultStaleAfter when unset or not
// a positive duration).
func (c Cleanup) Stale() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(c.StaleAfter)); err == nil && d > 0 {
		return d
	}
	return DefaultStaleAfter
}

// Tips is [tips]: one feature at a time in the TUI's empty main pane and
// in tapi chat's greeting (internal/tips). On by default.
type Tips struct {
	Enable *bool `toml:"enable"`
}

// Sandbox is [sandbox]: pekoed runs the commands that come from a worktree
// (an agent can write them: [hooks] test / setup / dev / dev_stop / teardown and the
// gatekeeper) in a sandbox that cannot read pekoe's tokens
// (internal/sandbox), and every git pekoed runs (gitx.SetSandbox). On by
// default; where no sandbox works, those commands are not run (git runs
// without one). enable = false runs them as they are.
type Sandbox struct {
	Enable *bool `toml:"enable"`
}

func (s Sandbox) On() bool { return s.Enable == nil || *s.Enable }

// Voice is [voice]: tapi says state changes aloud (docs/voice.md). Off by
// default: while off pekoed runs no backend and plays nothing. Every key
// applies without a restart.
type Voice struct {
	Enable bool   `toml:"enable"`
	Lang   string `toml:"lang"` // auto | ja | en
	// Backend and Fallback name the bundled "say" or a [voice.backends]
	// entry (PATH is never searched). Fallback unset is "say"; "" is none.
	Backend  string  `toml:"backend"`
	Fallback *string `toml:"fallback"`
	// SynthTimeout is how long an external backend may take for one
	// sentence (a Go duration, 1s-20s, default 10s; not the bundled say).
	SynthTimeout   string            `toml:"synth_timeout"`
	FocusMode      string            `toml:"focus_mode"`      // read | narrate | mute
	BackgroundMode string            `toml:"background_mode"` // read | narrate | mute
	Read           VoiceRead         `toml:"read"`
	Phrases        map[string]string `toml:"phrases"`
	Backends       map[string]string `toml:"backends"` // name → absolute (or ~/) path
	Say            VoiceSay          `toml:"say"`
}

// VoiceRead is [voice.read]: how much of an assistant message read says.
type VoiceRead struct {
	MaxSentences int `toml:"max_sentences" json:"max_sentences"` // 1-50, default 5
	// MaxTurnSentences is how many sentences of one turn are read
	// (docs/voice.md 6.2).
	MaxTurnSentences int      `toml:"max_turn_sentences" json:"max_turn_sentences"` // 1-100, default 10
	Skip             []string `toml:"skip" json:"skip"`                             // code | table | url | path
}

// VoiceSay is [voice.say]: the bundled say backend's voice by language
// ("" is the default: Kyoko or the first ja_JP voice; the system's voice).
type VoiceSay struct {
	JA string `toml:"ja" json:"ja"`
	EN string `toml:"en" json:"en"`
}

// Voice defaults and limits.
const (
	DefaultVoiceBackend       = "say"
	DefaultVoiceMaxSentences  = 5
	MaxVoiceSentences         = 50
	DefaultVoiceTurnSentences = 10
	MaxVoiceTurnSentences     = 100

	// [voice] synth_timeout. The upper limit keeps a sentence that times
	// out, and then is said with the fallback, within the queue's 30 seconds
	// (docs/voice.md 8 Q6).
	DefaultVoiceSynthTimeout = backend.ExternalSynthTimeout
	MinVoiceSynthTimeout     = time.Second
	MaxVoiceSynthTimeout     = 20 * time.Second
)

// VoiceModes are what focus_mode and background_mode take.
var VoiceModes = []string{"read", "narrate", "mute"}

// VoiceSkips are what [voice.read] skip takes.
var VoiceSkips = []string{"code", "table", "url", "path"}

// LangSetting is lang as used: auto for unset or a value pekoe does not
// take.
func (v Voice) LangSetting() string {
	switch v.Lang {
	case "ja", "en":
		return v.Lang
	}
	return "auto"
}

// BackendName is backend as used ("say" when unset).
func (v Voice) BackendName() string {
	// trimmed as pekoe config check trims it (and FallbackName)
	if b := strings.TrimSpace(v.Backend); b != "" {
		return b
	}
	return DefaultVoiceBackend
}

// FallbackName is fallback as used: "say" when unset, "" for none.
func (v Voice) FallbackName() string {
	if v.Fallback == nil {
		return DefaultVoiceBackend
	}
	return strings.TrimSpace(*v.Fallback)
}

// SynthTime is synth_timeout as used: the default when unset, unreadable or
// out of range.
func (v Voice) SynthTime() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(v.SynthTimeout))
	if err != nil || d < MinVoiceSynthTimeout || d > MaxVoiceSynthTimeout {
		return DefaultVoiceSynthTimeout
	}
	return d
}

func voiceMode(m, def string) string {
	if slices.Contains(VoiceModes, m) {
		return m
	}
	return def
}

// Focus is focus_mode as used (read by default).
func (v Voice) Focus() string { return voiceMode(v.FocusMode, "read") }

// Background is background_mode as used (narrate by default).
func (v Voice) Background() string { return voiceMode(v.BackgroundMode, "narrate") }

// MaxSentences is [voice.read] max_sentences as used.
func (v Voice) MaxSentences() int {
	if n := v.Read.MaxSentences; n >= 1 && n <= MaxVoiceSentences {
		return n
	}
	return DefaultVoiceMaxSentences
}

// MaxTurnSentences is [voice.read] max_turn_sentences as used.
func (v Voice) MaxTurnSentences() int {
	if n := v.Read.MaxTurnSentences; n >= 1 && n <= MaxVoiceTurnSentences {
		return n
	}
	return DefaultVoiceTurnSentences
}

type Global struct {
	HTTP struct {
		Port int `toml:"port"`
	} `toml:"http"`
	Web  Web `toml:"web"`
	GUI  GUI `toml:"gui"`
	Keys struct {
		Prefix string            `toml:"prefix"`
		Map    map[string]string `toml:"map"`
	} `toml:"keys"`
	Theme  Theme            `toml:"theme"`
	Mascot Mascot           `toml:"mascot"`
	Agents map[string]Agent `toml:"agents"`
	Review struct {
		Surface string `toml:"surface"` // nvim | tui
	} `toml:"review"`
	Ports struct {
		Base int `toml:"base"`
	} `toml:"ports"`
	Tapi    Tapi    `toml:"tapi"`
	Tips    Tips    `toml:"tips"`
	Sandbox Sandbox `toml:"sandbox"`
	Animate *bool   `toml:"animate"`
	Picks   struct {
		AutoSend *bool `toml:"auto_send"`
	} `toml:"picks"`

	Orchestrator Orchestrator `toml:"orchestrator"`
	Notify       Notify       `toml:"notify"`
	Cleanup      Cleanup      `toml:"cleanup"`
	PR           PR           `toml:"pr"`
	Voice        Voice        `toml:"voice"`
}

func DefaultAgents() map[string]Agent {
	return map[string]Agent{
		"claude": {
			Command: "claude",
			Resume:  "claude --resume {{session_id}}",
			Prompt:  "arg",
			Allow:   "1", Always: "2", Deny: "Escape",
			Hooks: true,
		},
		"codex": {
			Command: "codex", Prompt: "arg",
			Allow: "y", Always: "a", Deny: "n",
		},
		"opencode": {
			Command: "opencode", Prompt: "paste",
			Allow: "y", Always: "a", Deny: "n",
		},
	}
}

func LoadGlobal() (*Global, error) {
	g, _, err := ReadGlobal()
	return g, err
}

// ReadGlobal is LoadGlobal that also returns the bytes it read (nil when
// there is no file): what a reload compares the file with next time.
func ReadGlobal() (*Global, []byte, error) {
	b, err := os.ReadFile(paths.GlobalConfig())
	if err != nil {
		b = nil // missing (or unreadable, as before): the defaults
	}
	g, err := ParseGlobal(b)
	if err != nil {
		return nil, b, fmt.Errorf("%s: %w", paths.GlobalConfig(), err)
	}
	return g, b, nil
}

// ParseGlobal reads config.toml's contents and fills in the defaults.
func ParseGlobal(b []byte) (*Global, error) {
	g := &Global{}
	if _, err := toml.Decode(string(b), g); err != nil {
		return nil, err
	}
	if g.HTTP.Port == 0 {
		g.HTTP.Port = 47777
	}
	if g.Web.Hostname == "" {
		g.Web.Hostname = "pekoe"
	}
	if g.Web.StateDir == "" {
		g.Web.StateDir = paths.WebStateDir()
	} else if rest, ok := strings.CutPrefix(g.Web.StateDir, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			g.Web.StateDir = filepath.Join(h, rest)
		}
	}
	if g.Ports.Base == 0 {
		g.Ports.Base = 3001
	}
	g.Keys.Prefix, _ = PrefixKey(g.Keys.Prefix) // config check tells what is not taken
	agents := DefaultAgents()
	for k, v := range g.Agents {
		d := agents[k]
		if v.Command != "" {
			d.Command = v.Command
		}
		if v.Resume != "" {
			d.Resume = v.Resume
		}
		if v.Prompt != "" {
			d.Prompt = v.Prompt
		}
		if v.Allow != "" {
			d.Allow = v.Allow
		}
		if v.Always != "" {
			d.Always = v.Always
		}
		if v.Deny != "" {
			d.Deny = v.Deny
		}
		d.Hooks = d.Hooks || v.Hooks
		if v.Sandbox != nil {
			d.Sandbox = v.Sandbox
		}
		if v.Model != "" {
			d.Model = v.Model
		}
		if v.Effort != "" {
			d.Effort = v.Effort
		}
		if v.Trust != nil {
			d.Trust = v.Trust
		}
		agents[k] = d
	}
	g.Agents = agents
	if g.Tapi.Agent == "" {
		g.Tapi.Agent = "claude"
	}
	if g.Review.Surface == "" {
		g.Review.Surface = "nvim"
	}
	return g, nil
}

func (g *Global) AnimateOn() bool  { return g.Animate == nil || *g.Animate }
func (g *Global) AutoSendOn() bool { return g.Picks.AutoSend == nil || *g.Picks.AutoSend }

// Sections are the top-level names of config.toml ([web], [tips] …, and
// the bare key animate), as Global declares them.
func Sections() []string {
	t := reflect.TypeOf(Global{})
	out := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

func (g *Global) TipsOn() bool { return g.Tips.Enable == nil || *g.Tips.Enable }

// LoadRepo reads the per-repo config. A missing file is not an error.
func LoadRepo(repoID string) (*Repo, bool, error) {
	r := &Repo{}
	b, err := os.ReadFile(paths.RepoConfig(repoID))
	if os.IsNotExist(err) {
		return r, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if _, err := toml.Decode(string(b), r); err != nil {
		return nil, true, fmt.Errorf("%s: %w", paths.RepoConfig(repoID), err)
	}
	return r, true, nil
}

// Vars are the five template variables: slug, branch, port, path, repo.
type Vars struct {
	Slug, Branch, Path, Repo string
	Port                     int
	Extra                    map[string]string
}

// Expand fills in the values as they are: for [env] values and display.
// Commands that go to a shell use ExpandShell.
func (v Vars) Expand(s string) string { return v.expand(s, func(x string) string { return x }) }

// ExpandShell fills in the values for a command line run by sh -c. A value
// may hold characters the shell treats specially ($, `, ;, spaces …), so a
// value with any of them is put in single quotes; plain values (the usual
// feat/x, /Users/me/worktrees/app/feat-x) are left as they are.
//
// The placeholder must not be inside quotes of the command's own:
// "app_{{branch}}" would become "app_'x$(…)'", and the $(…) runs since the
// single quotes are literal inside double quotes. pekoe quotes when needed,
// so write app_{{branch}}. session.new also refuses branch names with shell
// characters (gitx.CheckBranchName); a path ({{path}}) may still have them.
func (v Vars) ExpandShell(s string) string { return v.expand(s, ShellQuoteIfNeeded) }

func (v Vars) expand(s string, q func(string) string) string {
	r := strings.NewReplacer(
		"{{slug}}", q(v.Slug),
		"{{branch}}", q(v.Branch),
		"{{port}}", fmt.Sprint(v.Port),
		"{{path}}", q(v.Path),
		"{{repo}}", q(v.Repo),
	)
	s = r.Replace(s)
	for k, val := range v.Extra {
		s = strings.ReplaceAll(s, "{{"+k+"}}", q(val))
	}
	return s
}

// ShellQuoteIfNeeded returns s unchanged when every byte is one the shell
// reads literally, and s in single quotes otherwise.
func ShellQuoteIfNeeded(s string) string {
	if s != "" && strings.Trim(s, shellSafe) == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const shellSafe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-"

// EnvList expands [env] into KEY=VALUE pairs, sorted for determinism.
func (r *Repo) EnvList(v Vars) []string {
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+v.Expand(r.Env[k]))
	}
	return out
}

// DescribeHooks says what the repository config file at path holds as far
// as `[hooks] <key>` goes, for an error that found the key empty: whether
// the file is there, parses, has a [hooks] table and which keys that table
// has. A missing key then reads as a wrong path, a file not saved, or a
// table written over, without opening the file.
func DescribeHooks(path, key string) string {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "the file does not exist (pekoe init writes a draft)"
	}
	if err != nil {
		return "the file cannot be read: " + err.Error()
	}
	var m map[string]any
	if _, err := toml.Decode(string(b), &m); err != nil {
		return "the file does not parse, so pekoe reads no settings from it: " + err.Error()
	}
	if len(m) == 0 {
		return fmt.Sprintf("the file is there (%d bytes) but sets nothing", len(b))
	}
	tables := sortedKeys(m)
	h, ok := m["hooks"]
	if !ok {
		return fmt.Sprintf("the file has no [hooks] table (it has: %s)", strings.Join(tables, ", "))
	}
	hm, ok := h.(map[string]any)
	if !ok {
		return "hooks in the file is not a table"
	}
	if v, ok := hm[key]; ok {
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			return fmt.Sprintf("[hooks] %s is there but empty", key)
		}
		if _, isStr := v.(string); !isStr {
			return fmt.Sprintf("[hooks] %s is not a string", key)
		}
	}
	if len(hm) == 0 {
		return "the file's [hooks] table is empty"
	}
	return fmt.Sprintf("the file's [hooks] has %s, no %s", strings.Join(sortedKeys(hm), ", "), key)
}
