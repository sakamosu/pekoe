package main

// hooks: install Claude Code hooks.

import (
	"fmt"
	"os"
	"strings"

	"pekoe/internal/hooks"
)

func cmdHooks(args []string) error {
	f, pos, err := parseCmd("hooks", args)
	if err != nil {
		return err
	}
	sub := "status"
	if len(pos) > 0 {
		sub = pos[0]
	}
	switch sub {
	case "status":
		fmt.Println(hooksStatusLine(hooks.State()))
		return nil
	case "install", "uninstall":
		bin, stable := hooks.Executable()
		if bin == "" {
			return fmt.Errorf("cannot find pekoe's own executable")
		}
		if !stable && sub == "install" {
			fmt.Fprintf(os.Stderr, "warning: the hooks will run %s, which an upgrade may remove; put a link to pekoe on PATH outside a versioned directory, or run `pekoe hooks install` again after upgrading\n", bin)
		}
		path, before, after, changed, err := hooks.Plan(bin, sub == "uninstall")
		if err != nil {
			return err
		}
		if !changed {
			fmt.Println("already up to date:", path)
			return nil
		}
		fmt.Printf("%s will be updated (%s pekoe hooks for %s).\n", path, map[bool]string{true: "remove", false: "add"}[sub == "uninstall"], strings.Join(hooks.Events, ", "))
		if f["yes"] == "" && !confirm("write it? (a backup is kept)") {
			return nil
		}
		backup, err := hooks.Apply(path, before, after)
		if err != nil {
			return err
		}
		if backup != "" {
			fmt.Println("backup:", backup)
		}
		fmt.Println("done:", path)
		return nil
	}
	return fmt.Errorf("usage: pekoe hooks install|uninstall|status")
}

// hooksStatusLine is `pekoe hooks status`'s answer.
func hooksStatusLine(st hooks.Status) string {
	switch {
	case len(st.Broken) > 0:
		return fmt.Sprintf("installed but broken: %s is missing · run `pekoe hooks install`", strings.Join(st.Broken, ", "))
	case len(st.Missing) == len(hooks.Events):
		return "not installed · run `pekoe hooks install`"
	case len(st.Missing) > 0:
		return fmt.Sprintf("partly installed (missing %s) · run `pekoe hooks install`", strings.Join(st.Missing, ", "))
	}
	return "installed in " + hooks.SettingsPath()
}
