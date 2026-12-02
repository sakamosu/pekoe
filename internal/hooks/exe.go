package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Executable is the pekoe path the hooks name (`pekoe hooks install` and the
// MessageDisplay hook of the agents' settings): one that stays when pekoe
// is upgraded. Homebrew links $(brew --prefix)/bin/pekoe to
// Caskroom/pekoe/<ver>/bin/pekoe and removes that directory on upgrade, so
// a hook naming the resolved path fails (exit 127) from then on. In order:
//
//  1. os.Executable() as it is, symbolic links not followed (macOS gives
//     the path pekoe was started by: the link on PATH)
//  2. when that is in a versioned directory (started from the Caskroom
//     directly, or Linux, where it is resolved), `pekoe` on PATH, if it is
//     the same file and not in a versioned directory itself
//  3. the resolved path, as before; stable is false (the caller warns)
//
// A bare `pekoe` left to PATH is not used: a hook runs with the PATH of
// whatever started Claude Code (pekoed, launchd, an IDE), not the login
// shell's, so it may not find pekoe at all.
func Executable() (path string, stable bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", false
	}
	return stableExecutable(exe, exec.LookPath)
}

func stableExecutable(exe string, lookPath func(string) (string, error)) (string, bool) {
	if !Versioned(exe) {
		return exe, true
	}
	if lp, err := lookPath("pekoe"); err == nil && filepath.IsAbs(lp) && !Versioned(lp) && sameFile(lp, exe) {
		return lp, true
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, false
}

func sameFile(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}

// versionElem is a directory named for a version: 0.11.1, v1.2,
// pekoe_0.11.1_darwin_arm64 (a release archive), pekoe@1.2.3.
var versionElem = regexp.MustCompile(`^(.*[-_@])?v?[0-9]+\.[0-9]+(\.[0-9]+)*([-_+].*)?$`)

// Versioned reports whether p is under a directory that an upgrade
// replaces: a version-named one, or Homebrew's Caskroom / Cellar.
func Versioned(p string) bool {
	for _, e := range strings.Split(filepath.Dir(filepath.Clean(p)), string(filepath.Separator)) {
		if e == "Caskroom" || e == "Cellar" || versionElem.MatchString(e) {
			return true
		}
	}
	return false
}

// runnable reports whether the hook's binary (as written in the command)
// exists and can be run. A bare name is looked up on PATH.
func runnable(bin string) bool {
	if !strings.ContainsRune(bin, filepath.Separator) {
		_, err := exec.LookPath(bin)
		return err == nil
	}
	st, err := os.Stat(bin)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}
