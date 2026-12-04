package mascot

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"pekoe/internal/config"
	"pekoe/internal/state"
	"pekoe/internal/theme"
)

func plain(o Options) *Renderer { o.NoColor = true; return New(o) }

func TestSextantMatchesSprite(t *testing.T) {
	top := []int{32, 60, 60, 60, 16}
	bottom := []int{2, 15, 15, 15, 1}
	sp := spec.Sprites["pearl3"]
	for i, v := range top {
		if got := Sextant(v); got != sp[0][i].G {
			t.Errorf("top %d: Sextant(%d)=%q sprite=%q", i, v, got, sp[0][i].G)
		}
	}
	for i, v := range bottom {
		if got := Sextant(v); got != sp[2][i].G {
			t.Errorf("bottom %d: Sextant(%d)=%q sprite=%q", i, v, got, sp[2][i].G)
		}
	}
	for v, want := range map[int]string{0: " ", 21: "▌", 42: "▐", 63: "█", 1: "\U0001FB00", 62: "\U0001FB3B"} {
		if got := Sextant(v); got != want {
			t.Errorf("Sextant(%d)=%q want %q", v, got, want)
		}
	}
}

func TestShapes(t *testing.T) {
	cases := []struct {
		o    Options
		eyes string
		want []string
	}{
		{Options{Shape: "round"}, "◉ ◉", []string{"🬞🬹🬹🬹🬏", "█◉ ◉█", "🬁🬎🬎🬎🬀"}},
		{Options{Shape: "block"}, "◉ ◉", []string{"▗▄▄▄▖", "▐◉ ◉▌", "▝▀▀▀▘"}},
		{Options{Glyphs: "ascii"}, "o o", []string{".---.", "|o o|", "'---'"}},
	}
	for _, c := range cases {
		got := plain(c.o).Big(c.eyes)
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%+v: got\n%s\nwant\n%s", c.o, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
	if got := plain(Options{}).Line("◕ ◕"); got != "▐◕ ◕▌" {
		t.Errorf("line=%q", got)
	}
	if got := plain(Options{Glyphs: "ascii"}).Line("0 0"); got != "(0 0)" {
		t.Errorf("ascii line=%q", got)
	}
}

func TestEyesAndCells(t *testing.T) {
	r := plain(Options{})
	want := map[Mood][2]string{Error: {"⨯ ⨯", "⨯"}, Wait: {"◕ ◕", "◕"}, Work: {"◉ ◉", "◉"}, Done: {"^ ^", "◉"}, Idle: {"∙ ∙", "∙"}, Sleep: {"- -", "◦"}}
	for m, w := range want {
		if r.Eyes(m) != w[0] || r.CellGlyph(m) != w[1] {
			t.Errorf("%s: eyes=%q cell=%q", m, r.Eyes(m), r.CellGlyph(m))
		}
	}
	// narrow, a former setting, draws as the default (the default glyphs
	// have no ambiguous-width eyes any more)
	n := plain(Options{Glyphs: "narrow"})
	for _, m := range Moods {
		if n.Eyes(m) != r.Eyes(m) || n.CellGlyph(m) != r.CellGlyph(m) || n.ASCII() {
			t.Errorf("narrow %s: eyes=%q cell=%q", m, n.Eyes(m), n.CellGlyph(m))
		}
	}
	if n.Pearl() != r.Pearl() || n.Peek() != r.Peek() || n.ReactionEyes(PRCIFailed, 0) != r.ReactionEyes(PRCIFailed, 0) {
		t.Errorf("narrow: pearl=%q peek=%q", n.Pearl(), n.Peek())
	}
	a := plain(Options{Glyphs: "ascii"})
	for _, m := range Moods {
		for _, s := range []string{a.Eyes(m), a.CellGlyph(m)} {
			for _, c := range s {
				if c > 127 {
					t.Errorf("%s: non-ascii %q", m, s)
				}
			}
		}
	}
}

func TestColorOverride(t *testing.T) {
	r := New(Options{Colors: map[string]string{"body": "#010203"}})
	if r.pal.Bd != "#010203" || r.pal.Hi != PaletteDark.Hi {
		t.Fatalf("pal=%+v", r.pal)
	}
	if New(Options{Light: true}).pal != PaletteLight {
		t.Fatal("light palette")
	}
}

// Banner is tapi alone: the 3-line face and its text, nothing around it.
func TestBanner(t *testing.T) {
	r := plain(Options{Shape: "round"})
	got := r.Banner("◉ ◉", []string{"pekoe", "", "x", "4th"})
	want := []string{"🬞🬹🬹🬹🬏    pekoe", "█◉ ◉█", "🬁🬎🬎🬎🬀    x", "         4th"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := r.Banner("◉ ◉", nil); strings.Join(got, "\n") != strings.Join(r.Big("◉ ◉"), "\n") {
		t.Errorf("no text: %q", got)
	}
}

// An old config may still set colors.tea (the cup's tea): ignored, no error.
func TestOldTeaColorIgnored(t *testing.T) {
	r := New(Options{Colors: map[string]string{"tea": "#000000"}})
	if r.pal != PaletteDark {
		t.Fatalf("pal=%+v", r.pal)
	}
}

func sess(slug string, st state.State, since time.Time) *state.Session {
	return &state.Session{Slug: slug, Branch: slug, State: st, StateSince: since}
}

func TestAggregate(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	active := now
	cases := []struct {
		name   string
		ss     []*state.Session
		seen   map[string]time.Time
		active time.Time
		mood   Mood
		speech string
	}{
		{"none", nil, nil, active, Idle, "no sessions"},
		{"working", []*state.Session{sess("a", state.Running, ago(time.Second)), sess("b", state.Running, ago(time.Second)), sess("c", state.Running, ago(time.Second))}, nil, active, Work, "3 working"},
		{"wait beats work", []*state.Session{sess("a", state.Running, ago(time.Second)), sess("fix-ci", state.Waiting, ago(time.Second))}, nil, active, Wait, "fix-ci needs you"},
		{"two waits", []*state.Session{sess("a", state.Waiting, ago(time.Second)), sess("b", state.Waiting, ago(time.Second))}, nil, active, Wait, "2 need you"},
		{"error wins", []*state.Session{sess("auth-refactor", state.Failed, ago(time.Hour)), sess("b", state.Waiting, ago(time.Second))}, nil, active, Error, "auth-refactor failed"},
		{"seen error is idle", []*state.Session{sess("a", state.Failed, ago(time.Minute))}, map[string]time.Time{"a": now}, active, Idle, "idle"},
		{"fresh done", []*state.Session{sess("a", state.Done, ago(2*time.Second))}, nil, active, Done, "a done"},
		{"done fades", []*state.Session{sess("a", state.Done, ago(11*time.Second))}, nil, active, Idle, "idle"},
		{"seen done", []*state.Session{sess("a", state.Done, ago(2*time.Second))}, map[string]time.Time{"a": now}, active, Idle, "idle"},
		{"sleep", []*state.Session{sess("a", state.Idle, ago(4*time.Minute))}, nil, ago(4 * time.Minute), Sleep, "all quiet"},
		{"key wakes", []*state.Session{sess("a", state.Idle, ago(4*time.Minute))}, nil, ago(time.Second), Idle, "idle"},
		{"recent idle", []*state.Session{sess("a", state.Idle, ago(time.Minute))}, nil, ago(4 * time.Minute), Idle, "idle"},
		{"landed ignored", []*state.Session{sess("a", state.Landed, ago(time.Second))}, nil, active, Idle, "no sessions"},
	}
	for _, c := range cases {
		s := Aggregate(c.ss, c.seen, now, c.active, 3*time.Minute)
		if s.Mood != c.mood || s.Speech() != c.speech {
			t.Errorf("%s: mood=%s speech=%q, want %s %q", c.name, s.Mood, s.Speech(), c.mood, c.speech)
		}
	}
	// [mascot] sleep_after
	ss := []*state.Session{sess("a", state.Idle, ago(time.Minute))}
	if s := Aggregate(ss, nil, now, ago(time.Minute), 30*time.Second); s.Mood != Sleep {
		t.Errorf("sleep_after 30s: %s", s.Mood)
	}
	if s := Aggregate(ss, nil, now, ago(time.Minute), 10*time.Minute); s.Mood != Idle {
		t.Errorf("sleep_after 10m: %s", s.Mood)
	}
}

func TestRowMoodKeepsDoneUntilSeen(t *testing.T) {
	s := sess("a", state.Done, time.Now().Add(-time.Hour))
	if RowMood(s, time.Time{}) != Done {
		t.Fatal("unseen done dot should stay green")
	}
	if RowMood(s, time.Now()) != Idle {
		t.Fatal("seen done dot returns to idle")
	}
}

func TestDetectShape(t *testing.T) {
	keys := []string{"TERM_PROGRAM", "TERM", "GHOSTTY_RESOURCES_DIR", "KITTY_WINDOW_ID", "WEZTERM_PANE",
		"VTE_VERSION", "KONSOLE_VERSION", "ALACRITTY_WINDOW_ID"}
	for _, c := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unknown terminal", nil, "block"},
		{"xterm", map[string]string{"TERM": "xterm-256color", "XTERM_VERSION": "XTerm(390)"}, "block"},
		{"ghostty", map[string]string{"TERM_PROGRAM": "ghostty"}, "round"},
		{"Rex", map[string]string{"TERM_PROGRAM": "rex", "TERM": "xterm-256color"}, "round"},
		{"Rex (capitalized)", map[string]string{"TERM_PROGRAM": "Rex"}, "round"},
		{"foot", map[string]string{"TERM": "foot"}, "round"},
		{"GNOME Terminal (VTE 0.76)", map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "7600"}, "round"},
		{"VTE 0.60", map[string]string{"VTE_VERSION": "6000"}, "round"},
		{"VTE 0.58", map[string]string{"VTE_VERSION": "5802"}, "block"},
		{"VTE_VERSION garbage", map[string]string{"VTE_VERSION": "x"}, "block"},
		{"Konsole 24.08", map[string]string{"TERM": "xterm-256color", "KONSOLE_VERSION": "240802"}, "round"},
		{"Konsole 22.04", map[string]string{"KONSOLE_VERSION": "220400"}, "round"},
		{"Konsole 21.12", map[string]string{"KONSOLE_VERSION": "211203"}, "block"},
		{"Alacritty", map[string]string{"TERM": "alacritty", "ALACRITTY_WINDOW_ID": "1"}, "round"},
		{"Alacritty without its terminfo", map[string]string{"TERM": "xterm-256color", "ALACRITTY_WINDOW_ID": "94371"}, "round"},
		{"Alacritty over ssh", map[string]string{"TERM": "alacritty"}, "round"},
		{"VTE inside tmux", map[string]string{"TERM": "tmux-256color", "TERM_PROGRAM": "tmux", "VTE_VERSION": "7600"}, "round"},
		{"Konsole inside tmux", map[string]string{"TERM_PROGRAM": "tmux", "KONSOLE_VERSION": "240802"}, "round"},
		{"inherited VTE_VERSION in VS Code", map[string]string{"TERM_PROGRAM": "vscode", "VTE_VERSION": "7600"}, "block"},
		{"inherited ALACRITTY_WINDOW_ID in Apple Terminal", map[string]string{"TERM_PROGRAM": "Apple_Terminal", "ALACRITTY_WINDOW_ID": "1"}, "block"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, k := range keys {
				t.Setenv(k, "")
			}
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			if got := DetectShape("auto"); got != c.want {
				t.Fatalf("DetectShape(auto) = %s, want %s", got, c.want)
			}
			if DetectShape("block") != "block" || DetectShape("round") != "round" {
				t.Fatal("config wins over detection")
			}
		})
	}
}

// Ghostty widens a symbol followed by a space, so no eye may touch one.
func TestNoSpaceAfterEyes(t *testing.T) {
	r := New(Options{Shape: "round"})
	r.noColor = false
	faces := append([]string{r.Line("◉ ◉"), r.Line("◕ ◕")}, r.Big("⨯ ⨯")...)
	for _, f := range faces {
		if p := ansi.Strip(f); strings.Contains(p, " ") {
			t.Errorf("space in face %q", p)
		}
	}
}

// With no color to paint (a pipe, NO_COLOR) the eye gap stays a space:
// a bare '█' would black out the eyes.
func TestEyeGapWithoutColor(t *testing.T) {
	prev := lipgloss.ColorProfile()
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
	lipgloss.SetColorProfile(termenv.Ascii)
	for _, g := range []string{"unicode", "narrow"} {
		r := New(Options{Shape: "round", Glyphs: g})
		eyes := r.Eyes(Work)
		if mid := ansi.Strip(r.Big(eyes)[1]); !strings.Contains(mid, eyes) {
			t.Errorf("%s: middle row %q, want eyes %q with a space gap", g, mid, eyes)
		}
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	if r := New(Options{Shape: "round"}); r.noColor {
		t.Error("TrueColor profile should paint")
	}
}

// FitBanner never returns a row wider than width or more rows than height;
// with no limit it is Banner itself.
func TestFitBanner(t *testing.T) {
	text := []string{"pekoe v0.1.0", "agents in worktrees", "", "1 session alive"}
	for _, g := range []string{"unicode", "narrow", "ascii"} {
		r := plain(Options{Glyphs: g})
		eyes := r.Eyes(Work)
		if got, want := r.FitBanner(eyes, text, 0, 0), r.Banner(eyes, text); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: no limit should be Banner", g)
		}
		for width := 1; width <= 60; width++ {
			for _, height := range []int{0, 2, 3, 4, 7} {
				rows := r.FitBanner(eyes, text, width, height)
				if height > 0 && len(rows) > height {
					t.Errorf("%s %dx%d: %d rows", g, width, height, len(rows))
				}
				for i, l := range rows {
					if ansi.StringWidth(l) > width {
						t.Errorf("%s %dx%d row %d: width %d: %q", g, width, height, i, ansi.StringWidth(l), l)
					}
				}
			}
		}
	}
}

// A pane as tall as tapi keeps the top text rows instead of dropping them all.
func TestFitBannerShortKeepsText(t *testing.T) {
	text := []string{"pekoe v0.1.0", "agents in worktrees", "", "1 session alive"}
	r := plain(Options{})
	eyes := r.Eyes(Work)
	for _, width := range []int{0, 60} {
		rows := r.FitBanner(eyes, text, width, 3)
		if len(rows) != 3 {
			t.Fatalf("width %d: %d rows, want 3", width, len(rows))
		}
		for i, want := range text[:2] {
			if !strings.Contains(rows[i], want) {
				t.Errorf("width %d row %d: %q, want %q", width, i, rows[i], want)
			}
		}
	}
	// a narrow pane still clips the kept rows
	if rows := r.FitBanner(eyes, text, 18, 3); !strings.Contains(rows[0], "…") {
		t.Errorf("narrow: %q, want a clipped first row", rows[0])
	}
}

// Without theme colors in Options, the accents are the default theme's
// state colors (theme.Look: run ok, wait warn, done secondary, fail err, idle dim).
func TestDefaultAccentsAreThemeDefaults(t *testing.T) {
	t.Setenv("PEKOE_COLOR", "truecolor")
	th := theme.Load(&config.Theme{})
	r := New(Options{})
	for mood, role := range map[Mood]theme.Role{Work: theme.Ok, Wait: theme.Warn, Done: theme.Secondary,
		Error: theme.Err, Idle: theme.Dim, Sleep: theme.Dim} {
		if got, want := r.Color(mood), th.Color(role); got != want {
			t.Errorf("%s: %v, want theme %s %v", mood, got, role, want)
		}
	}
	// Options win over the defaults
	r = New(Options{Work: lipgloss.Color("2"), Done: lipgloss.Color("6")})
	if r.Color(Work) != lipgloss.Color("2") || r.Color(Done) != lipgloss.Color("6") {
		t.Errorf("Options accents ignored: work %v done %v", r.Color(Work), r.Color(Done))
	}
	// work and done share the 1-cell ● so their colors must differ
	if r.Color(Work) == r.Color(Done) || New(Options{}).Color(Work) == New(Options{}).Color(Done) {
		t.Error("work and done must not share a color")
	}
}

// WithTheme takes the accents from the theme's roles, overrides included,
// and goes colorless in none mode.
func TestWithTheme(t *testing.T) {
	t.Setenv("PEKOE_COLOR", "ansi")
	th := theme.Load(&config.Theme{ANSI: map[string]int{"ok": 10}})
	r := New(Options{}.WithTheme(th))
	for mood, want := range map[Mood]string{Work: "10", Wait: "3", Done: "6", Error: "1", Idle: "8"} {
		if got := r.Color(mood); got != lipgloss.Color(want) {
			t.Errorf("ansi %s: %v, want %s", mood, got, want)
		}
	}
	t.Setenv("PEKOE_COLOR", "none")
	r = New(Options{}.WithTheme(theme.Load(&config.Theme{})))
	if out := r.Cell(Work) + r.Line(r.Eyes(Done)); strings.Contains(out, "\x1b[") {
		t.Errorf("none mode still paints: %q", out)
	}
}

// mascot.glyphs = "narrow" is still read (no error) and does nothing: it
// is auto (docs/ambiguous-width.md「設定の形と移行」); ascii and auto keep
// what they did
func TestDetectGlyphs(t *testing.T) {
	for _, c := range []struct{ cfg, icons, want string }{
		{"narrow", "unicode", "unicode"},
		{"narrow", "ascii", "ascii"},
		{"unicode", "ascii", "unicode"},
		{"ascii", "nerd", "ascii"},
		{"auto", "ascii", "ascii"},
		{"auto", "nerd", "unicode"},
		{"", "unicode", "unicode"},
	} {
		if got := DetectGlyphs(c.cfg, c.icons, false); got != c.want {
			t.Errorf("DetectGlyphs(%q, %q) = %q, want %q", c.cfg, c.icons, got, c.want)
		}
	}
	// the wide table ([theme] ambiguous): auto (and narrow, read as auto)
	// falls to ascii, an explicit choice stays
	for _, c := range []struct{ cfg, want string }{
		{"auto", "ascii"}, {"", "ascii"}, {"narrow", "ascii"}, {"unicode", "unicode"}, {"ascii", "ascii"},
	} {
		if got := DetectGlyphs(c.cfg, "nerd", true); got != c.want {
			t.Errorf("DetectGlyphs(%q, nerd, wide) = %q, want %q", c.cfg, got, c.want)
		}
	}
}
