package hooks

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeBin writes an executable file at p (making its directories).
func fakeBin(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// brewLayout is Homebrew's cask: the binary in Caskroom/pekoe/<ver>/bin and
// a link to it in <prefix>/bin.
func brewLayout(t *testing.T) (link, real string) {
	t.Helper()
	// resolved: macOS's temporary directory is under the /var link
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real = fakeBin(t, filepath.Join(prefix, "Caskroom", "pekoe", "0.11.1", "bin", "pekoe"))
	link = filepath.Join(prefix, "bin", "pekoe")
	os.MkdirAll(filepath.Dir(link), 0o755)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	return link, real
}

func noPath(string) (string, error) { return "", errors.New("not found") }

// The hooks name the link pekoe was started by, or the link on PATH when
// started from the versioned directory; the versioned path only when
// neither is there, and then as unstable.
func TestStableExecutable(t *testing.T) {
	link, real := brewLayout(t)
	other := fakeBin(t, filepath.Join(t.TempDir(), "bin", "pekoe"))
	for _, c := range []struct {
		name       string
		exe        string
		lookPath   func(string) (string, error)
		want       string
		wantStable bool
	}{
		{"started by the link", link, noPath, link, true},
		{"started from the Caskroom, link on PATH", real, func(string) (string, error) { return link, nil }, link, true},
		{"started from the Caskroom, nothing on PATH", real, noPath, real, false},
		{"started from the Caskroom, another pekoe on PATH", real, func(string) (string, error) { return other, nil }, real, false},
		{"started from the Caskroom, PATH has the Caskroom", real, func(string) (string, error) { return real, nil }, real, false},
		{"started from the Caskroom, relative PATH entry", real, func(string) (string, error) { return "bin/pekoe", nil }, real, false},
		{"a plain install", other, noPath, other, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, stable := stableExecutable(c.exe, c.lookPath)
			if got != c.want || stable != c.wantStable {
				t.Fatalf("stableExecutable(%s) = %s, %v; want %s, %v", c.exe, got, stable, c.want, c.wantStable)
			}
		})
	}
}

func TestVersioned(t *testing.T) {
	for p, want := range map[string]bool{
		"/opt/homebrew/bin/pekoe":                               false,
		"/opt/homebrew/Caskroom/pekoe/0.11.1/bin/pekoe":         true,
		"/home/linuxbrew/.linuxbrew/Cellar/pekoe/1.0/bin/pekoe": true,
		"/Users/me/.local/bin/pekoe":                            false,
		"/Users/me/opt/pekoe_0.11.1_darwin_arm64/bin/pekoe":     true,
		"/Users/me/opt/pekoe-v1.2.3/pekoe":                      true,
		"/usr/local/bin/pekoe":                                  false,
		"/Users/me/go/bin/pekoe":                                false,
		"/Users/me/python3/bin/pekoe":                           false,
	} {
		if got := Versioned(p); got != want {
			t.Errorf("Versioned(%s) = %v, want %v", p, got, want)
		}
	}
}

// Hooks naming a pekoe that an upgrade removed are installed but broken,
// not installed.
func TestStateBroken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	_, real := brewLayout(t)
	path, before, after, _, err := Plan(real, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(path, before, after); err != nil {
		t.Fatal(err)
	}
	if st := State(); !st.OK() || !Installed() {
		t.Fatalf("state before the upgrade: %+v", st)
	}
	// brew upgrade: the old version's directory goes, the link moves on
	os.RemoveAll(filepath.Dir(filepath.Dir(real)))
	st := State()
	if st.OK() || Installed() {
		t.Fatal("hooks with a removed binary are reported installed")
	}
	if len(st.Missing) != 0 || !reflect.DeepEqual(st.Broken, []string{real}) {
		t.Fatalf("state after the upgrade: %+v, want Broken [%s]", st, real)
	}

	// not executable is broken too
	plain := filepath.Join(t.TempDir(), "pekoe")
	os.WriteFile(plain, nil, 0o644)
	path, before, after, _, _ = Plan(plain, false)
	Apply(path, before, after)
	if st := State(); !reflect.DeepEqual(st.Broken, []string{plain}) {
		t.Fatalf("state with a non-executable binary: %+v", st)
	}

	os.Remove(filepath.Join(dir, "settings.json"))
	if st := State(); len(st.Missing) != len(Events) || len(st.Broken) != 0 {
		t.Fatalf("state without settings: %+v", st)
	}
}

// Installing again from another path replaces pekoe's hooks (the old path
// goes), one per event, and leaves the state OK.
func TestInstallReplacesOldPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	link, real := brewLayout(t)
	for _, bin := range []string{real, link} {
		path, before, after, _, err := Plan(bin, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(path, before, after); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	s := string(b)
	if strings.Contains(s, "Caskroom") {
		t.Fatalf("the old path is left:\n%s", s)
	}
	for _, ev := range Events {
		if n := strings.Count(s, Command(link, ev)+`"`); n != 1 {
			t.Fatalf("%s hook installed %d times:\n%s", ev, n, s)
		}
	}
	if !Installed() {
		t.Fatal("Installed() false after reinstall")
	}
}
