package main

// pekoe config: the way into config.toml. The file is the only source of
// the settings; these commands open, check and print it. They work on the
// file directly, never through pekoed: ~/.config/pekoe is out of an agent's
// sandbox on purpose, and a request to pekoed would be a way around that.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"pekoe/internal/config"
	"pekoe/internal/paths"
	"pekoe/internal/style"
)

func cmdConfig(args []string) error {
	sub, name := "", "config"
	if len(args) > 0 && !isFlag(args[0]) {
		sub, args = args[0], args[1:]
		name = "config " + sub
	}
	if _, ok := specs[name]; !ok {
		name = "config" // unknown subcommand: --help still answers
	}
	_, pos, err := parseCmd(name, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &usageError{use: specs[name].use, msg: "unexpected argument " + pos[0]}
	}
	path := paths.GlobalConfig()
	switch sub {
	case "edit":
		return editConfig(path, os.Stdin, os.Stdout, runEditor)
	case "check":
		return checkConfig(path, os.Stdout)
	case "show":
		return showConfig(os.Stdout)
	case "path":
		if jsonOut {
			_, err := os.Stat(path)
			printJSON(map[string]any{"path": path, "exists": err == nil, "repos": paths.ReposConfigDir()})
			return nil
		}
		fmt.Println(path)
		return nil
	case "":
		return &usageError{use: specs["config"].use, msg: "subcommand required"}
	}
	return &usageError{use: specs["config"].use, msg: "unknown subcommand " + sub}
}

// runEditor opens file in $EDITOR (vi when unset). $EDITOR may carry
// arguments ("code -w"), so it goes through the shell, the file as $1.
func runEditor(file string) error {
	ed := strings.TrimSpace(os.Getenv("EDITOR"))
	if ed == "" {
		ed = "vi"
	}
	cmd := exec.Command("/bin/sh", "-c", ed+` "$1"`, "sh", file)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", ed, err)
	}
	return nil
}

// editConfig is visudo for config.toml: the editor works on a copy next to
// it, the copy is checked when the editor closes, and only then does it
// replace config.toml (in one rename: pekoed and the TUI, which read it
// for changes, never see half a file). With problems it asks: edit again,
// save anyway or quit without saving. A missing config.toml starts from
// config.Template and is created even when left as it is.
func editConfig(path string, in io.Reader, out io.Writer, edit func(string) error) error {
	// a config.toml linked from dotfiles stays a link: the file it points
	// at is the one replaced
	target := path
	if t, err := filepath.EvalSymlinks(path); err == nil {
		target = t
	}
	if err := paths.Ensure(filepath.Dir(target)); err != nil {
		return err
	}
	orig, err := os.ReadFile(target)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	perm := paths.FilePerm
	if fi, err := os.Stat(target); err == nil {
		perm = fi.Mode().Perm()
	}
	start := orig
	if !exists {
		start = []byte(config.Template)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".config-*.toml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			os.Remove(tmpName)
		}
	}()
	_, err = tmp.Write(start)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	rd := bufio.NewReader(in)
	var b []byte
editing:
	for {
		if err := edit(tmpName); err != nil {
			return err
		}
		if b, err = os.ReadFile(tmpName); err != nil {
			return err
		}
		if exists && bytes.Equal(b, orig) {
			fmt.Fprintln(out, "no changes:", path)
			return nil
		}
		ps := config.Check(b)
		if len(ps) == 0 {
			break
		}
		fmt.Fprintf(out, "%s has %s:\n", path, problemCount(len(ps)))
		printProblems(out, ps)
		if ps[0].Fatal {
			fmt.Fprintln(out, "saved like this, pekoe cannot read it: a running pekoed keeps its settings, a new one does not start, the TUI uses the defaults")
		}
		fmt.Fprint(out, "(e)dit again, (s)ave anyway, (q)uit without saving? [e] ")
		line, rerr := rd.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "s", "save":
			break editing
		case "q", "quit":
			fmt.Fprintln(out, "not saved; config.toml is as it was")
			return nil
		case "", "e", "edit":
			if rerr != nil { // no answer coming (stdin closed): keep the edit
				keep = true
				return fmt.Errorf("not saved; your edit is in %s", tmpName)
			}
		default:
			fmt.Fprintln(out, "editing again")
		}
	}
	if now, err := os.ReadFile(target); err == nil && (!exists || !bytes.Equal(now, orig)) {
		// changed while the editor was open (another edit, a dotfiles sync)
		fmt.Fprintf(out, "%s changed while you were editing. Overwrite it? [y/N] ", path)
		line, _ := rd.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			keep = true
			return fmt.Errorf("not saved; your edit is in %s", tmpName)
		}
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	keep = true // renamed: nothing left to remove
	fmt.Fprintln(out, "saved", path)
	fmt.Fprintln(out, appliesNote(orig, b))
	return nil
}

// appliesNote says when the saved settings take effect: pekoed (and the
// TUI through it) reads config.toml again within a second; a few settings
// wait for a restart (config.RestartNeeded, against the file as it was).
func appliesNote(before, after []byte) string {
	next, err := config.ParseGlobal(after)
	if err != nil {
		return "pekoed keeps the settings it runs with until the file reads"
	}
	note := "a running pekoed and TUI take it up within a second"
	if prev, err := config.ParseGlobal(before); err == nil {
		if r := config.RestartNeeded(prev, next); len(r) > 0 {
			note += "; " + strings.Join(r, ", ") + " apply after pekoe daemon restart"
		}
	}
	return note
}

func printProblems(out io.Writer, ps []config.Problem) {
	for _, p := range ps {
		fmt.Fprintln(out, "  "+p.String())
	}
}

func problemCount(n int) string {
	return fmt.Sprintf("%d problem%s", n, plural(n))
}

// checkConfig lists what is wrong in config.toml, in each repository's
// repos/<repo-id>.toml and in the style files (style.md, repos/*.md);
// problems make it fail.
func checkConfig(path string, out io.Writer) error {
	type problem struct {
		Key   string `json:"key,omitempty"`
		Msg   string `json:"message"`
		Fatal bool   `json:"fatal,omitempty"`
	}
	list := func(ps []config.Problem) []problem {
		l := []problem{}
		for _, p := range ps {
			l = append(l, problem{p.Key, p.Msg, p.Fatal})
		}
		return l
	}
	exists := true
	var ps []config.Problem
	switch b, err := os.ReadFile(path); {
	case errors.Is(err, fs.ErrNotExist):
		exists = false
	case err != nil:
		return err
	default:
		ps = config.Check(b)
	}
	repos, err := checkRepoConfigs(paths.ReposConfigDir())
	if err != nil {
		return err
	}
	styles, err := checkStyles(paths.StyleFile(), paths.ReposConfigDir())
	if err != nil {
		return err
	}
	total := len(ps)
	for _, r := range repos {
		total += len(r.problems)
	}
	for _, r := range styles {
		total += len(r.problems)
	}
	if jsonOut {
		type repoOut struct {
			Path     string    `json:"path"`
			Problems []problem `json:"problems"`
		}
		ro := []repoOut{}
		for _, r := range repos {
			ro = append(ro, repoOut{r.path, list(r.problems)})
		}
		so := []repoOut{}
		for _, r := range styles {
			so = append(so, repoOut{r.path, list(r.problems)})
		}
		printJSON(map[string]any{"path": path, "exists": exists, "problems": list(ps), "repos": ro, "style": so})
	} else {
		switch {
		case !exists:
			fmt.Fprintln(out, "no config.toml: every setting is at its default ("+path+")")
		case len(ps) == 0:
			fmt.Fprintln(out, "ok:", path)
		default:
			fmt.Fprintf(out, "%s has %s:\n", path, problemCount(len(ps)))
			printProblems(out, ps)
		}
		for _, r := range append(repos, styles...) {
			if len(r.problems) == 0 {
				fmt.Fprintln(out, "ok:", r.path)
				continue
			}
			fmt.Fprintf(out, "%s has %s:\n", r.path, problemCount(len(r.problems)))
			printProblems(out, r.problems)
		}
	}
	if total > 0 {
		if len(repos) == 0 && len(styles) == 0 {
			return fmt.Errorf("%s in %s", problemCount(total), path)
		}
		return fmt.Errorf("%s in the config files", problemCount(total))
	}
	return nil
}

type repoCheck struct {
	path     string
	problems []config.Problem
}

// checkRepoConfigs checks every repos/*.toml in dir (none when dir is
// missing), in name order.
func checkRepoConfigs(dir string) ([]repoCheck, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []repoCheck
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".toml") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			out = append(out, repoCheck{p, []config.Problem{{Msg: "cannot be read: " + err.Error(), Fatal: true}}})
			continue
		}
		out = append(out, repoCheck{p, config.CheckRepo(b)})
	}
	return out, nil
}

// checkStyles checks the style files (internal/style): style.md, then
// every repos/*.md in name order. Missing ones are left out.
func checkStyles(global, reposDir string) ([]repoCheck, error) {
	files := []string{global}
	es, err := os.ReadDir(reposDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range es {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			files = append(files, filepath.Join(reposDir, e.Name()))
		}
	}
	var out []repoCheck
	for _, p := range files {
		b, err := style.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			out = append(out, repoCheck{p, []config.Problem{{Msg: "cannot be read: " + err.Error(), Fatal: true}}})
			continue
		}
		var ps []config.Problem
		for _, sp := range style.Check(b) {
			key := ""
			if sp.Line > 0 {
				key = fmt.Sprintf("line %d", sp.Line)
			}
			ps = append(ps, config.Problem{Key: key, Msg: sp.Msg, Fatal: sp.Fatal})
		}
		out = append(out, repoCheck{p, ps})
	}
	return out, nil
}

// showConfig prints the settings in use: config.toml with the defaults
// filled in and secrets hidden.
func showConfig(out io.Writer) error {
	// LoadGlobal reads an unreadable file (an agent's sandbox) as no file:
	// show must not print the defaults as the settings in use
	if _, err := os.ReadFile(paths.GlobalConfig()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	b, err := config.EncodeTOML(config.Effective(g))
	if err != nil {
		return err
	}
	if jsonOut {
		var v map[string]any
		if _, err := toml.Decode(string(b), &v); err != nil {
			return err
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	fmt.Fprintf(out, "# the settings in use: %s with the defaults filled in\n# (a value pekoe config check warns about is shown as written, but pekoe falls back as the warning says)\n\n", paths.GlobalConfig())
	_, err = out.Write(b)
	return err
}
