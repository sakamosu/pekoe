package tui

import (
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"pekoe/internal/engine"
)

// wheelPty is a pty whose calls are recorded; with gate, each call waits
// for a receive from it.
type wheelPty struct {
	mu    sync.Mutex
	calls []string
	gate  chan struct{}
	began chan struct{}
}

// describe shortens a keys call: "65;1;1x3" for three wheel-downs at 1;1,
// "Up,Up" for keys, "'a'" for a literal.
func describe(params map[string]any) string {
	if h, ok := params["hex"].([]string); ok {
		b, _ := hex.DecodeString(strings.Join(h, ""))
		seqs := strings.Split(strings.TrimPrefix(string(b), "\x1b[<"), "\x1b[<")
		for _, s := range seqs {
			if s != seqs[0] {
				return fmt.Sprintf("mixed %q", seqs)
			}
		}
		return fmt.Sprintf("%sx%d", strings.TrimSuffix(seqs[0], "M"), len(seqs))
	}
	if k, ok := params["keys"].([]string); ok {
		return strings.Join(k, ",")
	}
	return fmt.Sprintf("%q", params["literal"])
}

func (w *wheelPty) pty(id string) pty {
	return pty{fitID: id, call: func(method string, params map[string]any) error {
		if w.gate != nil {
			w.began <- struct{}{}
			<-w.gate
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.calls = append(w.calls, describe(params))
		return nil
	}}
}

func wheelEv(up bool) tea.MouseMsg {
	b := tea.MouseButtonWheelDown
	if up {
		b = tea.MouseButtonWheelUp
	}
	return tea.MouseMsg{X: 5, Y: 6, Button: b, Action: tea.MouseActionPress}
}

// run starts cmd, as Bubble Tea would; wait blocks until all have ended.
func runner() (run func(tea.Cmd), wait func()) {
	var wg sync.WaitGroup
	return func(c tea.Cmd) {
		if c == nil {
			return
		}
		wg.Add(1)
		go func() { defer wg.Done(); c() }()
	}, wg.Wait
}

// The notches that come while a send is under way go in one send; one the
// other way throws the unsent away; other writes keep their place.
func TestWheelMergesWhileSending(t *testing.T) {
	newPty := func() *wheelPty {
		return &wheelPty{gate: make(chan struct{}), began: make(chan struct{}, 100)}
	}
	for _, c := range []struct {
		name  string
		write func(m *model, p func(string) pty) []tea.Cmd // what queues while the first notch is being sent
		want  []string
	}{
		{"same way", func(m *model, p func(string) pty) []tea.Cmd {
			return []tea.Cmd{
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
			}
		}, []string{"64;2;3x1", "65;2;3x3"}},
		{"reversed twice", func(m *model, p func(string) pty) []tea.Cmd {
			return []tea.Cmd{
				m.ptyWheelMouse(p("a"), wheelEv(true), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(true), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(true), 1, 2),
			}
		}, []string{"64;2;3x1", "64;2;3x1"}},
		{"a key in between", func(m *model, p func(string) pty) []tea.Cmd {
			return []tea.Cmd{
				m.ptyWheelMouse(p("a"), wheelEv(true), 1, 2),
				m.ptySend(p("a"), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("a"), wheelEv(false), 1, 2),
			}
		}, []string{"64;2;3x1", "64;2;3x1", `"x"`, "65;2;3x2"}},
		{"another pty, place or modifier", func(m *model, p func(string) pty) []tea.Cmd {
			shift := wheelEv(false)
			shift.Shift = true
			return []tea.Cmd{
				m.ptyWheelMouse(p("b"), wheelEv(false), 1, 2),
				m.ptyWheelMouse(p("b"), wheelEv(false), 1, 3),
				m.ptyWheelMouse(p("b"), shift, 1, 3),
			}
		}, []string{"64;2;3x1", "65;2;3x1", "65;2;4x1", "69;2;4x1"}},
	} {
		w := newPty()
		m := &model{wheel: &wheelHold{}}
		run, wait := runner()
		run(m.ptyWheelMouse(w.pty("a"), wheelEv(true), 1, 2))
		<-w.began // the first notch is being sent
		for _, cmd := range c.write(m, w.pty) {
			run(cmd)
		}
		close(w.gate)
		wait()
		if got := strings.Join(w.calls, " "); got != strings.Join(c.want, " ") {
			t.Errorf("%s: sent %s, want %v", c.name, got, c.want)
		}
	}
}

// Notches that each find nothing under way go one by one, and a program
// that takes the wheel as Up / Down gets the same.
func TestWheelSlowIsNotMerged(t *testing.T) {
	w := &wheelPty{}
	m := &model{wheel: &wheelHold{}}
	for range 3 {
		m.ptyWheelMouse(w.pty("a"), wheelEv(true), 1, 2)()
	}
	m.ptyWheelKeys(w.pty("a"), true)()
	m.ptyWheelKeys(w.pty("a"), false)()
	want := "64;2;3x1 64;2;3x1 64;2;3x1 Up Down"
	if got := strings.Join(w.calls, " "); got != want {
		t.Errorf("sent %s, want %s", got, want)
	}
}

// A send carries wheelBatch notches at most; all of them go.
func TestWheelBatchBound(t *testing.T) {
	w := &wheelPty{}
	m := &model{wheel: &wheelHold{times: wheelBatch*2 + 5}}
	m.ptyWheelMouse(w.pty("a"), wheelEv(true), 1, 2)()
	want := fmt.Sprintf("64;2;3x%d 64;2;3x%d 64;2;3x5", wheelBatch, wheelBatch)
	if got := strings.Join(w.calls, " "); got != want {
		t.Errorf("sent %s, want %s", got, want)
	}
}

// runNoTimers runs cmd and drops what it returns, timers included.
func runNoTimers(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			runNoTimers(c)
		}
	}
}

// Before Update: the first notch goes through, the ones within wheelGap
// are held and come as one event, one the other way drops them, and any
// other message finds them already handled. Session and tapi chat alike.
func TestWheelFilter(t *testing.T) {
	for _, chat := range []bool{false, true} {
		m, f, _ := chatModel(t)
		method := "session.keys"
		sc := &engine.Screen{MouseAny: true, AltScreen: true, Lines: make([]string, 30), Width: 100, Height: 30}
		if chat {
			method = "tapi.keys"
			m.chat.open, m.chat.screen = true, sc
		} else {
			m.window, m.screen, m.screenOf = engine.WinAgent, sc, "api-1"
		}
		m.focus, m.typing = pAgent, true
		x0, y0 := m.agentOrigin()
		at := func(up bool) tea.MouseMsg {
			e := wheelEv(up)
			e.X, e.Y = x0+1, y0+9
			return e
		}
		sent := func() (out []string) {
			for _, p := range f.find(method) {
				var hx []string
				for _, v := range p["hex"].([]any) {
					hx = append(hx, v.(string))
				}
				out = append(out, describe(map[string]any{"hex": hx})[:2]+"x"+strings.Split(describe(map[string]any{"hex": hx}), "x")[1])
			}
			return out
		}
		// what Bubble Tea does with a message, without running the timers
		feed := func(msg tea.Msg) bool {
			msg = m.wheelFilter(msg)
			if msg == nil {
				return false
			}
			_, cmd := m.Update(msg)
			runNoTimers(cmd)
			return true
		}
		if !feed(at(true)) || !m.wheel.ticking {
			t.Fatalf("chat %v: the first notch is held, or no flush follows", chat)
		}
		for range 4 {
			if feed(at(true)) {
				t.Fatalf("chat %v: a notch within the gap reached Update", chat)
			}
		}
		feed(wheelFlushMsg{})
		if got := strings.Join(sent(), " "); got != "64x1 64x4" {
			t.Fatalf("chat %v: sent %s", chat, got)
		}
		feed(at(true))
		feed(at(true))
		feed(at(false)) // drops the two
		feed(at(false))
		feed(tea.FocusMsg{}) // any message: the held come first
		if got := strings.Join(sent(), " "); got != "64x1 64x4 65x2" {
			t.Fatalf("chat %v: after a reversal, sent %s", chat, got)
		}
		feed(at(false))
		other := at(false)
		other.Ctrl = true
		if !feed(other) { // not like the held: they go first
			t.Fatalf("chat %v: a notch with another modifier was held", chat)
		}
		if got := strings.Join(sent(), " "); got != "64x1 64x4 65x2 65x1 81x1" {
			t.Fatalf("chat %v: with a modifier, sent %s", chat, got)
		}
		side := at(true)
		side.Button = tea.MouseButtonWheelLeft
		if feed(side) || len(sent()) != 5 {
			t.Fatalf("chat %v: a sideways notch went on", chat)
		}
		if feed(wheelFlushMsg{}) || m.wheel.ticking {
			t.Fatalf("chat %v: a flush with nothing held went on", chat)
		}
		if !feed(at(true)) {
			t.Fatalf("chat %v: a notch after the gap was held", chat)
		}
		m.modal = newProgressModal(m, "api-1")
		if !feed(at(true)) {
			t.Fatalf("chat %v: a notch under a modal was held", chat)
		}
	}
}

// A flush that comes while the tour runs ends the hold.
func TestWheelFilterTour(t *testing.T) {
	m := &model{wheel: &wheelHold{ticking: true, n: 3}, tour: &tourState{}}
	if m.wheelFilter(wheelFlushMsg{}) != nil || m.wheel.ticking || m.wheel.n != 0 {
		t.Fatalf("%+v", *m.wheel)
	}
}
