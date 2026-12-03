package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A footer of several lines ("\n") takes that many rows at the bottom; when
// the box is too low, the last footer lines give way and the body keeps a
// row. One line is as before.
func TestBoxFooterLines(t *testing.T) {
	m := forecastModel(t, "none")
	var rows []row
	for _, s := range []string{"r1", "r2", "r3", "r4", "r5", "r6"} {
		rows = append(rows, row{Text: s})
	}
	body := func(height int, footer string) []string {
		t.Helper()
		out := m.box(30, height, boxOpt{rows: rows, footer: footer})
		if len(out) != height {
			t.Fatalf("height %d: %d lines", height, len(out))
		}
		var got []string
		for _, l := range out[1 : len(out)-1] {
			got = append(got, strings.Trim(ansi.Strip(l), " │"))
		}
		return got
	}
	same := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("body %q, want %q", got, want)
		}
	}
	same(body(6, "one"), "r1", "r2", "r3", "one")
	same(body(6, "one\ntwo"), "r1", "r2", "one", "two")
	same(body(4, "one\ntwo"), "r1", "one") // too low: two gives way
	same(body(3, "one\ntwo"), "r1")        // one row of body: no footer
}
