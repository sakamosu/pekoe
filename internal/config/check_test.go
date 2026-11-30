package config

import (
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func problems(ps []Problem) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.String())
	}
	return strings.Join(out, "\n")
}

func TestCheckClean(t *testing.T) {
	for _, src := range []string{"", Template, `
animate = false
[http]
port = 47778
[theme]
mode = "truecolor"
icons = "unicode"
ambiguous = "wide"
[theme.colors]
primary = "#ff87da"
dim = "#888"
[mascot]
palette = "E"
[mascot.colors]
bd = "#e4c49a"
[review]
surface = "tui"
[orchestrator]
notify = "Quiet"
[cleanup]
stale_after = "36h30m"
[tapi]
agent = "claude-ask"
[agents.claude-ask]
command = "claude --permission-mode plan"
[agents.codex]
allow = "y"
[agents.claude]
model = "claude-opus-5-5"
effort = "medium"
[agents.big]
command = "claude"
model = "claude-opus-5-5[1m]"
[web]
enable = true
allow_users = ["you@github"]
state_dir = "~/ts"
auth_key = "tskey-x"
`} {
		if ps := Check([]byte(src)); len(ps) != 0 {
			t.Errorf("problems in a good file:\n%s\n---\n%s", problems(ps), src)
		}
	}
}

// mascot.glyphs = "narrow" still reads (the TUI draws it as unicode), but
// config check says it is no longer needed and points at [theme] ambiguous
// (docs/ambiguous-width.md「設定の形と移行」).
func TestCheckGlyphsNarrowNoLongerNeeded(t *testing.T) {
	g, err := ParseGlobal([]byte("[mascot]\nglyphs = \"narrow\"\n"))
	if err != nil || g.Mascot.Glyphs != "narrow" {
		t.Fatalf("narrow must still read: %v %+v", err, g.Mascot)
	}
	ps := Check([]byte("[mascot]\nglyphs = \"narrow\"\n"))
	if len(ps) != 1 || ps[0].Fatal || ps[0].Key != "mascot.glyphs" {
		t.Fatalf("got %+v", ps)
	}
	for _, want := range []string{`"narrow" is no longer needed`, "remove it", `[theme] ambiguous = "wide"`} {
		if !strings.Contains(ps[0].Msg, want) {
			t.Errorf("missing %q in %q", want, ps[0].Msg)
		}
	}
	for _, v := range []string{"auto", "unicode", "ascii"} {
		if ps := Check([]byte("[mascot]\nglyphs = \"" + v + "\"\n")); len(ps) != 0 {
			t.Errorf("glyphs = %q: %s", v, problems(ps))
		}
	}
}

func TestCheckSyntax(t *testing.T) {
	ps := Check([]byte("[theme]\nmode = \"ansi\"\nicons = nerd\n"))
	if len(ps) != 1 || !ps[0].Fatal || !strings.HasPrefix(ps[0].Msg, "syntax error: line 3") {
		t.Fatalf("got %+v", ps)
	}
	ps = Check([]byte("[theme]\nmode = 1\n"))
	if len(ps) != 1 || !ps[0].Fatal || !strings.HasPrefix(ps[0].Msg, "cannot be read: ") {
		t.Fatalf("got %+v", ps)
	}
}

func TestCheckFindsMistakes(t *testing.T) {
	src := `
animat = true
[http]
port = 70000
[theme]
mode = "256"
icons = "emoji"
ambiguous = "double"
[theme.colors]
primary = "pink"
[theme.ansi]
dim = 300
[mascot]
shape = "square"
glyphs = "wide"
palette = "blue"
[mascot.colors]
nose = "#000000"
eye = "black"
[review]
surface = "vim"
[orchestrator]
notify = "loud"
deliver = "always"
max_running = -1
[cleanup]
stale_after = "3 days"
[tapi]
agent = "gemini"
[agents.mine]
prompt = "stdin"
[agents.claude]
sandbx = false
effort = "huge"
model = "opus 5"
[agents.codex]
model = "o3"
[web]
enable = true
state_dir = "rel/dir"
`
	got := problems(Check([]byte(src)))
	for _, want := range []string{
		"animat: unknown key",
		"agents.claude.sandbx: unknown key",
		"http.port: 70000 is not a port",
		`theme.mode: "256" is not one of auto | truecolor | ansi | none`,
		`theme.icons: "emoji"`,
		`theme.ambiguous: "double" is not one of auto | narrow | wide`,
		`theme.colors.primary: "pink" is not a color`,
		"theme.ansi.dim: 300",
		`mascot.shape: "square"`,
		`mascot.glyphs: "wide"`,
		`mascot.palette: "blue"`,
		"mascot.colors.nose: unknown color",
		`mascot.colors.eye: "black" is not a color`,
		`review.surface: "vim" is not one of nvim | tui (the built-in tui surface is used)`,
		`orchestrator.notify: "loud"`,
		`orchestrator.deliver: "always" is not one of off | idle`,
		"orchestrator.max_running: -1 is below 0",
		`cleanup.stale_after: "3 days" is not a positive Go duration`,
		`tapi.agent: "gemini" is not in [agents.*] (claude, codex, mine, opencode)`,
		`agents.mine.prompt: "stdin"`,
		"agents.mine.command: missing",
		`agents.claude.effort: "huge" is not one of low | medium | high | xhigh | max`,
		`agents.claude.model: "opus 5" is not a model name`,
		`agents.codex: model and effort are only passed to Claude Code`,
		"web.allow_users: empty while enable = true",
		`web.state_dir: "rel/dir" must be an absolute path`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

// Effective spells out the defaults and hides the auth key; the result
// reads back as a valid config.toml.
func TestEffective(t *testing.T) {
	g, err := ParseGlobal([]byte("[web]\nauth_key = \"tskey-secret\"\n[agents.mine]\ncommand = \"x\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncodeTOML(Effective(g))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	if strings.Contains(out, "tskey-secret") || !strings.Contains(out, `auth_key = "(hidden)"`) {
		t.Errorf("auth key not hidden:\n%s", out)
	}
	for _, want := range []string{"animate = true", `stale_after = "72h"`, `notify = "escalate"`, `surface = "nvim"`, "port = 47777", `prefix = "ctrl+q"`, "[agents.mine]", "[agents.claude]"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if ps := Check(b); len(ps) != 0 {
		t.Errorf("show's output does not check clean:\n%s\n---\n%s", problems(ps), out)
	}
	if g.Web.AuthKey != "tskey-secret" || g.Animate != nil {
		t.Error("Effective changed its argument")
	}
	var back Global
	if _, err := toml.Decode(out, &back); err != nil {
		t.Fatal(err)
	}
}

func TestFmtDur(t *testing.T) {
	for d, want := range map[string]string{"72h": "72h", "36h30m": "36h30m", "90s": "1m30s", "2m": "2m", "30s": "30s"} {
		if got := fmtDur(mustDur(t, d)); got != want {
			t.Errorf("fmtDur(%s) = %s, want %s", d, got, want)
		}
	}
}

func mustDur(t *testing.T, s string) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRestartNeeded(t *testing.T) {
	run, _ := ParseGlobal([]byte("[http]\nport = 5000\n"))
	next, _ := ParseGlobal([]byte("[http]\nport = 5001\n[sandbox]\nenable = false\n[theme]\nmode = \"ansi\"\n[web]\nallow_users = [\"a@b\"]\n"))
	if got := strings.Join(RestartNeeded(run, next), ","); got != "http.port,web,sandbox" {
		t.Errorf("RestartNeeded = %s", got)
	}
	if got := strings.Join(RestartKeys(run, next), ","); got != "http.port,web.allow_users,sandbox.enable" {
		t.Errorf("RestartKeys = %s", got)
	}
	k := KeepRunning(run, next)
	if k.HTTP.Port != 5000 || !k.Sandbox.On() || len(k.Web.AllowUsers) != 0 || k.Theme.Mode != "ansi" {
		t.Errorf("KeepRunning: %+v", k)
	}
	same, _ := ParseGlobal([]byte("[http]\nport = 5000\n[cleanup]\nstale_after = \"1h\"\n"))
	if r := RestartNeeded(run, same); r != nil {
		t.Errorf("live settings need a restart: %v", r)
	}
	if r := RestartKeys(run, same); r != nil {
		t.Errorf("live settings wait for a restart: %v", r)
	}
}

// [notify], [mascot] sleep_after and [pr] poll_every: the default when
// unset or unreadable, the minimum below it; check names both cases
func TestDurations(t *testing.T) {
	g, err := ParseGlobal(nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.Notify.Blink() != 30*time.Second || g.Notify.OS() != 2*time.Minute || g.Notify.Toast() != 5*time.Second || g.Mascot.Sleep() != 3*time.Minute || g.PR.Poll() != time.Minute {
		t.Fatalf("defaults: %v %v %v %v %v", g.Notify.Blink(), g.Notify.OS(), g.Notify.Toast(), g.Mascot.Sleep(), g.PR.Poll())
	}
	src := "[notify]\nblink_after = \"10s\"\nos_after = \"1s\"\ntoast_for = \"soon\"\n[mascot]\nsleep_after = \"10m\"\n[pr]\npoll_every = \"5s\"\n"
	if g, err = ParseGlobal([]byte(src)); err != nil {
		t.Fatal(err)
	}
	if g.Notify.Blink() != 10*time.Second || g.Notify.OS() != 10*time.Second || g.Notify.Toast() != 5*time.Second || g.Mascot.Sleep() != 10*time.Minute || g.PR.Poll() != 30*time.Second {
		t.Fatalf("set: %v %v %v %v %v", g.Notify.Blink(), g.Notify.OS(), g.Notify.Toast(), g.Mascot.Sleep(), g.PR.Poll())
	}
	got := problems(Check([]byte(src)))
	for _, want := range []string{
		"notify.os_after: 1s is below the minimum 10s (10s is used)",
		`notify.toast_for: "soon" is not a positive Go duration like 30s or 2m (5s is used)`,
		"pr.poll_every: 5s is below the minimum 30s (30s is used)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "blink_after") || strings.Contains(got, "sleep_after") {
		t.Errorf("good values flagged:\n%s", got)
	}
	b, _ := EncodeTOML(Effective(g))
	for _, want := range []string{`blink_after = "10s"`, `os_after = "10s"`, `toast_for = "5s"`, `sleep_after = "10m"`, `poll_every = "30s"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("show lacks %q", want)
		}
	}
}

// [web] confirm_tapi_send: unset is true, false reads as false, check knows
// the key, show spells it out, and a change applies without a restart.
func TestConfirmTapiSend(t *testing.T) {
	def, err := ParseGlobal(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !def.Web.ConfirmTapiSendOn() {
		t.Error("unset: want true")
	}
	src := "[web]\nconfirm_tapi_send = false\n"
	off, err := ParseGlobal([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if off.Web.ConfirmTapiSendOn() {
		t.Error("confirm_tapi_send = false: want false")
	}
	if ps := Check([]byte(src)); len(ps) != 0 {
		t.Errorf("check: %s", problems(ps))
	}
	b, _ := EncodeTOML(Effective(def))
	if !strings.Contains(string(b), "confirm_tapi_send = true") {
		t.Errorf("show: no confirm_tapi_send = true in\n%s", b)
	}
	if r := RestartNeeded(def, off); r != nil {
		t.Errorf("confirm_tapi_send needs a restart: %v", r)
	}
	if k := KeepRunning(def, off); k.Web.ConfirmTapiSendOn() {
		t.Error("KeepRunning did not take confirm_tapi_send up")
	}
	// the rest of [web] still waits for a restart, and keeps its value
	both, _ := ParseGlobal([]byte("[web]\nconfirm_tapi_send = false\nhostname = \"x\"\n"))
	if r := strings.Join(RestartNeeded(def, both), ","); r != "web" {
		t.Errorf("RestartNeeded = %s", r)
	}
	if r := strings.Join(RestartKeys(def, both), ","); r != "web.hostname" {
		t.Errorf("RestartKeys = %s", r)
	}
	if k := KeepRunning(def, both); k.Web.Hostname == "x" || k.Web.ConfirmTapiSendOn() {
		t.Errorf("KeepRunning: %+v", k.Web)
	}
}

// [orchestrator] inbox_popup: unset is true, false reads as false, check
// knows the key, show spells it out, and it needs no restart.
func TestInboxPopup(t *testing.T) {
	def, err := ParseGlobal(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !def.Orchestrator.InboxPopupOn() {
		t.Error("unset: want true")
	}
	src := "[orchestrator]\ninbox_popup = false\n"
	off, err := ParseGlobal([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if off.Orchestrator.InboxPopupOn() {
		t.Error("inbox_popup = false: want false")
	}
	if ps := Check([]byte(src)); len(ps) != 0 {
		t.Errorf("check: %s", problems(ps))
	}
	b, _ := EncodeTOML(Effective(def))
	if !strings.Contains(string(b), "inbox_popup = true") {
		t.Errorf("show: no inbox_popup = true in\n%s", b)
	}
	if r := RestartNeeded(def, off); r != nil {
		t.Errorf("inbox_popup needs a restart: %v", r)
	}
}

// [orchestrator] deliver: unset is off, "idle" (any case) is on, check
// refuses anything else, show spells it out, and it needs no restart.
func TestDeliver(t *testing.T) {
	def, err := ParseGlobal(nil)
	if err != nil {
		t.Fatal(err)
	}
	if def.Orchestrator.DeliverIdle() {
		t.Error("unset: want off")
	}
	b, _ := EncodeTOML(Effective(def))
	if !strings.Contains(string(b), `deliver = "off"`) {
		t.Errorf("show: no deliver = \"off\" in\n%s", b)
	}
	src := "[orchestrator]\ndeliver = \"Idle\"\n"
	on, err := ParseGlobal([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if !on.Orchestrator.DeliverIdle() {
		t.Error(`deliver = "Idle": want on`)
	}
	if ps := Check([]byte(src)); len(ps) != 0 {
		t.Errorf("check: %s", problems(ps))
	}
	b, _ = EncodeTOML(Effective(on))
	if !strings.Contains(string(b), `deliver = "idle"`) {
		t.Errorf("show: no deliver = \"idle\" in\n%s", b)
	}
	if r := RestartNeeded(def, on); r != nil {
		t.Errorf("deliver needs a restart: %v", r)
	}
}

// [watch] of a repository: the values in use and what CheckRepo says.
func TestWatchSettings(t *testing.T) {
	var w Watch
	if w.Interval() != DefaultWatchEvery || w.PerPoll() != 1 || w.Running() != 2 || strings.Join(w.LabelList(), ",") != "agent-ready" {
		t.Fatalf("defaults: %v %d %d %v", w.Interval(), w.PerPoll(), w.Running(), w.LabelList())
	}
	w = Watch{Labels: []string{" ai ", "", "ai", "agent-ready"}, Every: "30s", MaxPerPoll: 3, MaxRunning: -1}
	if w.Interval() != MinWatchEvery || w.PerPoll() != 3 || w.Running() != 2 || strings.Join(w.LabelList(), ",") != "ai,agent-ready" {
		t.Fatalf("set: %v %d %d %v", w.Interval(), w.PerPoll(), w.Running(), w.LabelList())
	}

	if ps := CheckRepo([]byte("agent = \"claude\"\n[watch]\nenable = true\nlabels = [\"agent-ready\", \"ai\"]\nevery = \"10m\"\nmax_per_poll = 2\nmax_running = 4\n")); len(ps) != 0 {
		t.Fatalf("good: %v", ps)
	}
	ps := CheckRepo([]byte("[watch]\nenable = true\nlabels = [\"a,b\", \"\", \"x\", \"x\"]\nevery = \"soon\"\nmax_per_poll = 0\nmax_running = 0\nlabel = \"y\"\n[merge]\nmethod = \"fast\"\n"))
	var got []string
	for _, p := range ps {
		got = append(got, p.String())
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{"watch.label: unknown key", `watch.labels: "a,b" has a comma`, "watch.labels: an empty label", `watch.labels: "x" is listed twice`,
		`watch.every: "soon" is not a positive Go duration`, "watch.max_per_poll: 0 is below 1", "watch.max_running: 0 is below 1", `merge.method: "fast"`} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in\n%s", want, all)
		}
	}
	if ps := CheckRepo([]byte("[watch\n")); len(ps) != 1 || !ps[0].Fatal {
		t.Fatalf("syntax: %v", ps)
	}
	if ps := CheckRepo([]byte("[watch]\nlabels = [\"\"]\n")); len(ps) != 2 {
		t.Fatalf("no label left: %v", ps)
	}
}

// [review] required of a repository: unset is true, and false with no
// test hook is warned about.
func TestCheckRepoReviewRequired(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		r    Review
		want bool
	}{{Review{}, true}, {Review{Required: &yes}, true}, {Review{Required: &no}, false}} {
		if c.r.RequiredOn() != c.want {
			t.Errorf("%+v: %v", c.r, c.r.RequiredOn())
		}
	}
	for src, want := range map[string]string{
		"[review]\nrequired = false\n":                           "review.required: false while [hooks] test is empty",
		"[hooks]\ntest = \" \"\n[review]\nrequired = false\n":    "review.required: false while [hooks] test is empty",
		"[hooks]\ntest = \"true\"\n[review]\nrequired = false\n": "",
		"[review]\nrequired = true\n":                            "",
		"[review]\ngatekeeper = \"x\"\n":                         "",
	} {
		ps := CheckRepo([]byte(src))
		switch {
		case want == "" && len(ps) != 0, want != "" && (len(ps) != 1 || ps[0].Fatal || !strings.HasPrefix(ps[0].String(), want)):
			t.Errorf("%q: %v", src, ps)
		}
	}
	if ps := CheckRepo([]byte("[review]\nrequired = \"no\"\n")); len(ps) != 1 || !ps[0].Fatal {
		t.Errorf("not a bool: %v", ps)
	}
}
