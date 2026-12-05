package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"pekoe/internal/daemon"
	"pekoe/internal/state"
)

// stdoutOf runs fn and returns what it printed.
func stdoutOf(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	err := fn()
	w.Close()
	os.Stdout = old
	var b bytes.Buffer
	io.Copy(&b, r)
	if err != nil {
		t.Fatalf("%v\n%s", err, b.String())
	}
	return b.String()
}

// pekoe conflicts asks for the relations only with --reads, and prints
// them under the forecast.
func TestConflictsReads(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	fd := startFakeDaemon(t)
	fd.results = map[string]any{"conflicts.list": []daemon.ConflictPair{
		{RepoID: "r", A: "a", B: "b", Status: "overlap", Files: []string{"x.go"}},
		{RepoID: "r", A: "a", B: "b", Status: "read", Files: []string{"f.txt"}},
		{RepoID: "r", A: "b", B: "main", Status: "base", Files: []string{"g.go"}, Changed: []string{"h.go"}},
	}}
	out := stdoutOf(t, func() error { return cmdConflicts(nil) })
	var p map[string]any
	json.Unmarshal(fd.params["conflicts.list"], &p)
	if p["reads"] != false {
		t.Fatalf("params without --reads: %v", p)
	}
	out = stdoutOf(t, func() error { return cmdConflicts([]string{"--reads"}) })
	json.Unmarshal(fd.params["conflicts.list"], &p)
	if p["reads"] != true {
		t.Fatalf("params with --reads: %v", p)
	}
	for _, want := range []string{"overlap", "a ↔ b  x.go", "read  a ← b  f.txt", "base  b ← main moved  g.go (read) · h.go (changed here too)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// pekoe conflicts --log prints the counts conflicts.log sums up.
func TestConflictsLog(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	fd := startFakeDaemon(t)
	fd.results = map[string]any{"conflicts.log": state.PeerLogSummary{
		Kinds:   map[string]int{state.PeerReadPeer: 3, state.PeerReadBase: 1},
		Files:   []state.Count{{Name: "internal/tips/tips.toml", N: 3}, {Name: "f.txt", N: 1}},
		Days:    []state.Count{{Name: "2026-12-03", N: 4}},
		Lands:   state.LandSummary{OK: 2, Test: 1},
		Chances: state.ChanceSummary{Pairs: 2, BaseMoves: 5},
	}}
	out := stdoutOf(t, func() error { return cmdConflicts([]string{"--log", "--days", "7"}) })
	var p map[string]any
	json.Unmarshal(fd.params["conflicts.log"], &p)
	if p["days"] != float64(7) {
		t.Fatalf("params: %v", p)
	}
	for _, want := range []string{"read_peer 3", "read_base 1", "conflict 0", "ok 2", "tests failed 1", "3  internal/tips/tips.toml", "2026-12-03  4"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "no relation") {
		t.Fatalf("no-relation note with relations:\n%s", out)
	}
	if !strings.Contains(out, "sessions open at once 2 · base moved under one 5") {
		t.Fatalf("no chances in:\n%s", out)
	}

	// no relation: whether there was a chance for one
	fd.results["conflicts.log"] = state.PeerLogSummary{Kinds: map[string]int{}, Chances: state.ChanceSummary{Pairs: 1}}
	if out := stdoutOf(t, func() error { return cmdConflicts([]string{"--log"}) }); !strings.Contains(out, "no relation in those chances") {
		t.Fatalf("no relation with a chance:\n%s", out)
	}
	fd.results["conflicts.log"] = state.PeerLogSummary{Kinds: map[string]int{}}
	if out := stdoutOf(t, func() error { return cmdConflicts([]string{"--log"}) }); !strings.Contains(out, "no chance for one") {
		t.Fatalf("no relation without a chance:\n%s", out)
	}

	if err := cmdConflicts([]string{"--days", "7"}); err == nil {
		t.Fatal("--days without --log was taken")
	}
	if err := cmdConflicts([]string{"--log", "--days", "0"}); err == nil {
		t.Fatal("--days 0 was taken")
	}
}
