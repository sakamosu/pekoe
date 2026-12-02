package main

import (
	"fmt"
	"io"
	"os"

	"pekoe/internal/daemon"
	"pekoe/internal/style"
)

// cmdStyle prints the person's style (internal/style): style.md and
// repos/<repo-id>.md layered over the built-in defaults, each slot with
// where its text came from. pekoed reads the files (style.get): the
// agents' sandbox hides the config directory, and the agents are the
// readers. Without --repo the repository is the calling session's (none in
// tapi chat), or the current directory's outside every pekoe window.
func cmdStyle(args []string) error {
	f, pos, err := parseCmd("style", args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return &usageError{use: specs["style"].use, msg: "unexpected argument " + pos[1]}
	}
	if f["repo"] == "true" { // --repo with no value
		return fmt.Errorf("--repo needs a repo-id, a short name or a path")
	}
	p := map[string]any{"repo": f["repo"], "cwd": cwd()}
	if len(pos) == 1 {
		p["slot"] = pos[0]
	}
	cl := connect()
	defer cl.Close()
	var r daemon.StyleR
	if err := cl.Call("style.get", p, &r); err != nil {
		return err
	}
	if jsonOut {
		printJSON(r)
		return nil
	}
	for _, w := range r.Warnings {
		fmt.Fprintln(os.Stderr, "pekoe: style:", w)
	}
	printStyle(os.Stdout, r)
	return nil
}

// printStyle writes the layered style as Markdown: a "## <slot>" heading
// per slot, a line saying where the text came from and what the slot is
// for, then the text.
func printStyle(w io.Writer, r daemon.StyleR) {
	if r.RepoID == "" {
		fmt.Fprintln(w, "<!-- no repository: style.md and the defaults only -->")
	} else {
		fmt.Fprintf(w, "<!-- repository %s: repos/%s.md over style.md over the defaults -->\n", r.RepoID, r.RepoID)
	}
	for _, e := range r.Slots {
		fmt.Fprintf(w, "\n## %s\n<!-- from %s: %s -->\n", e.Name, e.Source, e.Description)
		switch {
		case e.Text != "":
			fmt.Fprintln(w, e.Text)
		case e.Source == style.SourceDefault:
			fmt.Fprintln(w, "(not set)")
		default:
			fmt.Fprintln(w, "(set empty)")
		}
	}
}
