package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A trackpad shaken over [4] sends hundreds of wheel notches a second, more
// than pekoe can handle one by one: a notch is a tmux process (3 to 5 ms,
// more on a busy machine) and a Bubble Tea Update + View (2 ms over a full
// screen). Handled one by one they pile up, and the pane goes on scrolling
// up and down for seconds after the fingers have left. So the notches are
// merged in two places, one behind the other:
//
//   - wheelFilter, before Update: the notches that come within wheelGap of
//     one already handled are counted instead of drawn
//   - ptyWheel, before tmux: the notches that come while a send is under way
//     go together in the next one
//
// In both, a notch the other way throws away the ones not sent yet. A wheel
// turned slowly is not merged: each notch goes as it comes.

const (
	// wheelGap is how long after a notch the next ones are held.
	wheelGap = 8 * time.Millisecond
	// wheelBatch bounds the notches of one send (tmux takes 16 KB a command).
	wheelBatch = 64
)

func isWheel(ev tea.MouseMsg) bool {
	return ev.Action == tea.MouseActionPress && (ev.Button == tea.MouseButtonWheelUp || ev.Button == tea.MouseButtonWheelDown)
}

func sideways(ev tea.MouseMsg) bool {
	return ev.Button == tea.MouseButtonWheelLeft || ev.Button == tea.MouseButtonWheelRight
}

// wheelFlushMsg: wheelGap has passed since a notch was handled.
type wheelFlushMsg struct{}

// wheelHold is the notches held before Update.
type wheelHold struct {
	ticking bool // a wheelFlushMsg is on its way
	ev      tea.MouseMsg
	n       int // held notches, all like ev
	times   int // the notches the event being handled stands for (0: one)
}

// wheelFilter holds back the notches over a pty that come while a
// wheelFlushMsg is on its way (a tea.WithFilter hook: what it returns nil
// for costs neither an Update nor a View). Whatever else comes goes on to
// Update, which handles the held notches first.
func (m *model) wheelFilter(msg tea.Msg) tea.Msg {
	h := m.wheel
	switch msg := msg.(type) {
	case wheelFlushMsg:
		if h.n == 0 || m.tour != nil {
			h.n, h.ticking = 0, false
			return nil
		}
	case tea.MouseMsg:
		if sideways(msg) && m.wheelOverPty(msg) {
			return nil // a shaken trackpad's other axis: no pty gets it (sgrMouse)
		}
		if !h.ticking || !isWheel(msg) || !m.wheelOverPty(msg) {
			return msg
		}
		other := h.ev
		other.Button, other.Type = msg.Button, msg.Type
		switch {
		case h.n == 0:
			h.ev, h.n = msg, 1
		case h.ev == msg:
			h.n++
		case other == msg: // the other way
			h.ev, h.n = msg, 1
		default: // elsewhere, or with another modifier
			return msg
		}
		return nil
	}
	return msg
}

// wheelOverPty: ev is over a pty that is being typed into and takes the
// wheel, so ptyMouse would send it there.
func (m *model) wheelOverPty(ev tea.MouseMsg) bool {
	if !m.typing || m.modal != nil || m.tour != nil || m.review != nil {
		return false
	}
	x0, y0 := m.agentOrigin()
	aw, ah := m.agentSize()
	if x, y := ev.X-x0, ev.Y-y0; x < 0 || y < 0 || x >= aw || y >= ah {
		return false
	}
	p := m.shownPty()
	return p.shown && p.sc != nil && !p.sc.Dead && (p.sc.MouseAny || p.sc.AltScreen)
}

// wheelRelease handles the held notches, as one event that stands for all
// of them.
func (m *model) wheelRelease() tea.Cmd {
	h := m.wheel
	if h == nil || h.n == 0 {
		return nil
	}
	ev, n := h.ev, h.n
	h.n = 0
	h.times = n
	_, cmd := m.route(ev)
	h.times = 0
	return cmd
}

// wheelTimes is how many notches the event being handled stands for.
func (m *model) wheelTimes() int {
	if m.wheel == nil {
		return 1
	}
	return max(m.wheel.times, 1)
}

// wheelTick sends the wheelFlushMsg that ends the hold after a notch.
func (m *model) wheelTick() tea.Cmd {
	m.wheel.ticking = true
	return after(wheelGap, func(time.Time) tea.Msg { return wheelFlushMsg{} })
}

// wheelRun is a place in the ptyOrder that sends wheel notches. It takes
// further ones until it has sent them all or another write has queued
// behind it (ptyOrder.wheel is then no longer this run).
type wheelRun struct {
	key string // the pty, and where over it, with which modifiers
	up  bool
	n   int // notches not sent yet
}

// ptyWheel writes n notches to the pty, in order with every other write.
// key tells which notches may be merged; notches makes the "keys" call of n
// of them. Its errors are dropped, as in ptyKeys.
func (m *model) ptyWheel(p pty, key string, up bool, n int, notches func(up bool, n int) map[string]any) tea.Cmd {
	if p.call == nil {
		return nil
	}
	if m.order == nil {
		m.order = &ptyOrder{}
	}
	o := m.order
	o.mu.Lock()
	if w := o.wheel; w != nil && w.key == key {
		if w.up == up {
			w.n += n
		} else {
			w.up, w.n = up, n
		}
		o.mu.Unlock()
		return nil
	}
	w := &wheelRun{key: key, up: up, n: n}
	prev, done := o.takeLocked()
	o.wheel = w
	o.mu.Unlock()
	call := p.call
	return func() tea.Msg {
		waitPrev(prev)
		for {
			o.mu.Lock()
			k, up := min(w.n, wheelBatch), w.up
			w.n -= k
			if k == 0 && o.wheel == w {
				o.wheel = nil
			}
			o.mu.Unlock()
			if k == 0 {
				break
			}
			_ = call("keys", notches(up, k))
		}
		close(done)
		return nil
	}
}

// ptyWheelMouse sends ev, a notch at (x, line) of the pty, to a program
// that asked for the mouse.
func (m *model) ptyWheelMouse(p pty, ev tea.MouseMsg, x, line int) tea.Cmd {
	hex := func(up bool) []string {
		e := ev
		e.Button = tea.MouseButtonWheelDown
		if up {
			e.Button = tea.MouseButtonWheelUp
		}
		return sgrMouse(e, x, line)
	}
	key := p.fitID + "\x00" + strings.Join(hex(true), "")
	return m.ptyWheel(p, key, ev.Button == tea.MouseButtonWheelUp, m.wheelTimes(), func(up bool, n int) map[string]any {
		return map[string]any{"hex": slices.Repeat(hex(up), n)}
	})
}

// ptyWheelKeys sends a notch as Up / Down to a full-screen program that did
// not ask for the mouse.
func (m *model) ptyWheelKeys(p pty, up bool) tea.Cmd {
	return m.ptyWheel(p, fmt.Sprintf("%s\x00keys", p.fitID), up, m.wheelTimes(), func(up bool, n int) map[string]any {
		k := "Down"
		if up {
			k = "Up"
		}
		return map[string]any{"keys": slices.Repeat([]string{k}, n)}
	})
}
