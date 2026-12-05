package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"pekoe/internal/state"
)

// bashTree is a worktree with a few files, and a file outside it.
func bashTree(t *testing.T) (root, outside string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "wt")
	for _, f := range []string{"a.txt", "b.txt", "sub/c.go", "with space.txt", "it's.txt", "d/inner.txt"} {
		p := filepath.Join(root, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outside = filepath.Join(t.TempDir(), "o.txt")
	os.WriteFile(outside, []byte("o\n"), 0o644)
	return root, outside
}

func TestBashReads(t *testing.T) {
	root, outside := bashTree(t)
	sub := filepath.Join(root, "sub")
	cases := []struct {
		name, cmd, cwd string
		want           []string
	}{
		{"cat", "cat a.txt", root, []string{"a.txt"}},
		{"cat several", "cat a.txt b.txt", root, []string{"a.txt", "b.txt"}},
		{"sed -n", "sed -n '1,50p' a.txt", root, []string{"a.txt"}},
		{"sed -n -e", "sed -n -e 1p -e 2p a.txt", root, []string{"a.txt"}},
		{"sed script that names a file", "sed -n a.txt b.txt", root, []string{"b.txt"}},
		{"sed -i", "sed -i '' 's/x/y/' a.txt", root, nil},
		{"sed -i.bak", "sed -i.bak 's/x/y/' a.txt", root, nil},
		{"sed -Ei", "sed -Ei 's/x/y/' a.txt", root, nil},
		{"sed --in-place", "sed --in-place=.bak 's/x/y/' a.txt", root, nil},
		{"head -n", "head -n 20 a.txt", root, []string{"a.txt"}},
		{"head -20", "head -20 a.txt", root, []string{"a.txt"}},
		{"head -n value is a file name", "head -n b.txt a.txt", root, []string{"a.txt"}},
		{"tail -n +5", "tail -n +5 a.txt", root, []string{"a.txt"}},
		{"tail +5", "tail +5 a.txt", root, []string{"a.txt"}},
		{"nl", "nl -ba a.txt", root, []string{"a.txt"}},
		{"less", "less +G a.txt", root, []string{"a.txt"}},
		{"wc", "wc -l a.txt sub/c.go", root, []string{"a.txt", "sub/c.go"}},
		{"grep", "grep -n foo a.txt", root, []string{"a.txt"}},
		{"grep pattern is a file name", "grep a.txt b.txt", root, []string{"b.txt"}},
		{"grep -e", "grep -e foo -e bar a.txt", root, []string{"a.txt"}},
		{"grep -A 3", "grep -A 3 foo a.txt", root, []string{"a.txt"}},
		{"grep -r dir", "grep -rn foo d", root, nil},
		{"grep -r file", "grep -rn foo d/inner.txt", root, []string{"d/inner.txt"}},
		{"grep options after", "grep foo a.txt -n", root, []string{"a.txt"}},
		{"rg", "rg foo a.txt", root, []string{"a.txt"}},
		{"rg no path", "rg foo", root, nil},
		{"rg -g", "rg -g '*.go' foo sub/c.go", root, []string{"sub/c.go"}},
		{"rg --files", "rg --files a.txt", root, nil},
		{"rg --type", "rg --type go foo sub/c.go", root, []string{"sub/c.go"}},
		{"awk", "awk '{print $1}' a.txt", root, []string{"a.txt"}},
		{"awk -F -v assignment", "awk -F: -v n=1 '{print}' x=2 a.txt", root, []string{"a.txt"}},
		{"awk -f", "awk -f b.txt a.txt", root, []string{"a.txt"}},
		{"pipe", "cat a.txt | grep foo | head -5", root, []string{"a.txt"}},
		{"pipe into grep with file", "git log | grep foo b.txt", root, []string{"b.txt"}},
		{"and and semicolon", "head a.txt && tail b.txt; wc -l sub/c.go", root, []string{"a.txt", "b.txt", "sub/c.go"}},
		{"or", "cat nope.txt || cat a.txt", root, []string{"a.txt"}},
		{"newlines", "cat a.txt\ncat b.txt", root, []string{"a.txt", "b.txt"}},
		{"double quotes", `cat "with space.txt"`, root, []string{"with space.txt"}},
		{"single quotes", `cat 'with space.txt'`, root, []string{"with space.txt"}},
		{"backslash", `cat with\ space.txt`, root, []string{"with space.txt"}},
		{"quote in quotes", `cat "it's.txt"`, root, []string{"it's.txt"}},
		{"absolute", "cat " + filepath.Join(root, "a.txt"), "", []string{"a.txt"}},
		{"relative from a subdirectory", "cat c.go ../a.txt", sub, []string{"sub/c.go", "a.txt"}},
		{"relative without cwd", "cat a.txt", "", nil},
		{"outside the worktree", "cat " + outside, root, nil},
		{"dotdot out of the worktree", "cat ../wt/a.txt ../../x", root, []string{"a.txt"}},
		{"missing", "cat missing.txt", root, nil},
		{"directory", "cat d sub", root, nil},
		{"redirect out", "cat a.txt > b.txt", root, []string{"a.txt"}},
		{"redirect out without reader", "echo hi > a.txt", root, nil},
		{"append and fd", "grep foo a.txt 2>/dev/null >> b.txt 2>&1", root, []string{"a.txt"}},
		{"&>", "cat a.txt &> b.txt", root, []string{"a.txt"}},
		{"redirect in", "wc -l < a.txt", root, []string{"a.txt"}},
		{"redirect in to a loop", "while read l; do echo $l; done < a.txt", root, []string{"a.txt"}},
		{"heredoc", "cat > b.txt <<'EOF'\ncat a.txt\nEOF\ncat sub/c.go", root, []string{"sub/c.go"}},
		{"heredoc with space", "cat << EOF > b.txt\nhead a.txt\nEOF", root, nil},
		{"heredoc <<-", "cat <<-EOF\n\tcat a.txt\n\tEOF\nhead b.txt", root, []string{"b.txt"}},
		{"here-string", "grep foo <<< a.txt", root, nil},
		{"variable", "cat $F a.txt", root, []string{"a.txt"}},
		{"variable in quotes", `cat "$DIR/a.txt"`, root, nil},
		{"command substitution", "cat $(ls a.txt) b.txt", root, []string{"b.txt"}},
		{"backticks", "cat `ls` b.txt", root, []string{"b.txt"}},
		{"glob", "cat *.txt", root, nil},
		{"tilde", "cat ~/a.txt", root, nil},
		{"braces", "cat {a,b}.txt", root, nil},
		{"escaped glob is literal", `cat a.tx\?`, root, nil},
		{"other commands", "ls a.txt; vim a.txt; cp a.txt b.txt; git diff a.txt", root, nil},
		{"xargs", "echo a.txt | xargs cat", root, nil},
		{"wrapper and assignment", "LC_ALL=C command cat a.txt", root, []string{"a.txt"}},
		{"full path command", "/bin/cat a.txt", root, []string{"a.txt"}},
		{"comment", "cat a.txt # b.txt", root, []string{"a.txt"}},
		{"if then", "if grep -q x a.txt; then cat b.txt; fi", root, []string{"a.txt", "b.txt"}},
		{"cd absolute", "cd " + sub + " && cat c.go", root, []string{"sub/c.go"}},
		{"cd relative makes cwd unknown", "cd sub && cat c.go a.txt", root, nil},
		{"cd anywhere makes the start unknown", "cat a.txt; cd " + sub, root, nil},
		{"cd absolute then absolute path", "cd sub; cat " + filepath.Join(root, "b.txt"), root, []string{"b.txt"}},
		{"subshell cd is undone", "(cd /elsewhere; cat x) ; cd " + root + "; (cd " + sub + " && cat c.go); cat a.txt", root, []string{"sub/c.go", "a.txt"}},
		{"cd in a pipeline", "cd " + sub + " | cat c.go", root, nil},
		{"git -C is not counted", "git -C sub show HEAD:c.go", root, nil},
		{"duplicates once", "cat a.txt a.txt; head a.txt", root, []string{"a.txt"}},
		{"stdin dash", "cat - a.txt", root, []string{"a.txt"}},
		{"double dash", "grep -- -n a.txt", root, []string{"a.txt"}},
		{"unterminated quote", "cat 'a.txt", root, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := bashReads(c.cmd, c.cwd, root)
			if !slices.Equal(got, c.want) {
				t.Fatalf("%q in %q: got %q, want %q", c.cmd, c.cwd, got, c.want)
			}
		})
	}
}

// A long command line looks up at most maxBashOperands files.
func TestBashReadsBounded(t *testing.T) {
	root, _ := bashTree(t)
	cmd := "cat"
	for range maxBashOperands {
		cmd += " missing.txt"
	}
	if got := bashReads(cmd+" a.txt", root, root); len(got) != 0 {
		t.Fatalf("past the bound: %q", got)
	}
}

// bashEvent is a successful Bash run (PostToolUse) in cwd.
func bashEvent(t *testing.T, d *Daemon, slug, cwd, cmd string) {
	t.Helper()
	event(t, d, "PostToolUse", slug, map[string]any{"cwd": cwd, "tool_name": "Bash", "tool_input": map[string]any{"command": cmd, "description": "read"}})
}

// A file a session read with Bash and another session changes is a read
// relation: on stale, conflicts.list with reads and peer_log. A Bash that
// did not finish (PreToolUse only) and one that only writes add nothing.
func TestBashReadRelation(t *testing.T) {
	d, wa, wb := twoSessions(t)
	os.WriteFile(filepath.Join(wa, "g.txt"), []byte("g\n"), 0o644)
	event(t, d, "PreToolUse", "a", map[string]any{"cwd": wa, "tool_name": "Bash", "tool_input": map[string]any{"command": "cat g.txt"}})
	bashEvent(t, d, "a", wa, "sed -i '' 's/x/y/' f.txt; echo hi > h.txt")
	if got := readsOf(d, "a"); len(got) != 0 {
		t.Fatalf("read set before reading: %v", got)
	}
	bashEvent(t, d, "a", wa, "sed -n '1,5p' f.txt | head -3")
	if got := readsOf(d, "a"); !slices.Equal(got, []string{"f.txt"}) {
		t.Fatalf("read set: %v", got)
	}
	editLine(t, wb, 2, "from b")
	ps := listReads(t, d)
	if len(ps) != 1 || ps[0].Status != "read" || ps[0].A != "a" || ps[0].B != "b" || !slices.Equal(ps[0].Files, []string{"f.txt"}) {
		t.Fatalf("reads: %+v", ps)
	}
	if a := sessionOf(t, d, "a"); !reflect.DeepEqual(a.Stale, []state.StaleRead{{Kind: "session", Peer: "b", Files: []string{"f.txt"}}}) {
		t.Fatalf("stale: %+v", a.Stale)
	}
	sum := call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{"days": 7})
	if sum.Kinds[state.PeerReadPeer] != 1 || !reflect.DeepEqual(sum.Files, []state.Count{{Name: "f.txt", N: 1}}) {
		t.Fatalf("peer log: %+v", sum)
	}
}

// A file a session read with Bash and its base then changed is a base
// relation, recorded in peer_log as read_base (the session does not change
// the file: no write_base).
func TestBashReadBase(t *testing.T) {
	d, wa, _ := twoSessions(t)
	repo := sessionOf(t, d, "a").RepoDir
	bashEvent(t, d, "a", wa, "sed -n 1,20p f.txt")
	if got := readsOf(d, "a"); !slices.Equal(got, []string{"f.txt"}) {
		t.Fatalf("read set: %v", got)
	}
	editLine(t, repo, 11, "from main")
	commit(t, repo)
	ps := listReads(t, d)
	if !slices.ContainsFunc(ps, func(p ConflictPair) bool {
		return p.Status == "base" && p.A == "a" && p.B == "main" && slices.Equal(p.Files, []string{"f.txt"}) && len(p.Changed) == 0
	}) {
		t.Fatalf("reads: %+v", ps)
	}
	sum := call[state.PeerLogSummary](t, d, "conflicts.log", map[string]any{"days": 7})
	if sum.Kinds[state.PeerReadBase] != 1 || sum.Kinds[state.PeerWriteBase] != 0 || sum.Kinds[state.PeerReadPeer] != 0 {
		t.Fatalf("peer log: %+v", sum.Kinds)
	}
}

// Each of the usual ways to read a file puts it in the read set.
func TestBashReadForms(t *testing.T) {
	d, wa, _ := twoSessions(t)
	for _, cmd := range []string{"cat f.txt", "sed -n '1,50p' f.txt", "head -n 20 f.txt", "grep -n foo f.txt", "rg foo f.txt", "tail f.txt", "nl f.txt", "less f.txt", "awk 1 f.txt", "wc -l f.txt"} {
		d.mu.Lock()
		d.dropReadsLocked("a")
		d.mu.Unlock()
		bashEvent(t, d, "a", wa, cmd)
		if got := readsOf(d, "a"); !slices.Equal(got, []string{"f.txt"}) {
			t.Fatalf("%s: %v", cmd, got)
		}
	}
}
