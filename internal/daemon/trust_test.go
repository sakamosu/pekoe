package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"pekoe/internal/config"
	"pekoe/internal/state"
)

// A Codex agent starts with its worktree as a trusted folder (for that
// start only), before the prompt's "--", so Codex does not open on its
// trust prompt and swallow the prompt; Claude Code never gets it, and
// [agents.codex] trust = false turns it off.
func TestCodexStartTrustsWorktree(t *testing.T) {
	d, fe, repo := setup(t)
	d.Global.Agents["codex"] = config.DefaultAgents()["codex"]

	cx := call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": "feat/codex", "agent": "codex", "prompt": "do it"})
	waitCreated(t, d, cx.Slug)
	dir, err := filepath.EvalSymlinks(cx.Path)
	if err != nil {
		t.Fatal(err)
	}
	trust := " -c " + shellQuote(`projects={"`+dir+`"={trust_level="trusted"}}`)
	cmd := agentCommand(t, fe, cx.Slug)
	at, dash := strings.Index(cmd, trust), strings.Index(cmd, " -- '")
	if at < 0 || dash < 0 || at > dash {
		t.Fatalf("trust missing or after the prompt: %s", cmd)
	}
	call[any](t, d, "session.restart", map[string]any{"slug": cx.Slug})
	if cmd := agentCommand(t, fe, cx.Slug); !strings.Contains(cmd, trust) {
		t.Fatalf("restart lost the trust: %s", cmd)
	}

	cl := call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": "feat/claude", "prompt": "do it"})
	waitCreated(t, d, cl.Slug)
	if cmd := agentCommand(t, fe, cl.Slug); strings.Contains(cmd, "trust_level") {
		t.Fatalf("claude got the trust: %s", cmd)
	}

	off := false
	ag := d.Global.Agents["codex"]
	ag.Trust = &off
	d.Global.Agents["codex"] = ag
	cy := call[state.Session](t, d, "session.new", map[string]any{"repo": repo, "branch": "feat/codex-off", "agent": "codex", "prompt": "do it"})
	waitCreated(t, d, cy.Slug)
	if cmd := agentCommand(t, fe, cy.Slug); strings.Contains(cmd, "trust_level") || strings.Contains(cmd, " -c ") {
		t.Fatalf("trust = false still trusted: %s", cmd)
	}
}

// The worktree path goes through TOML and the shell: quotes, backslashes,
// spaces and $(…) stay part of the path; a symlinked path is resolved
// (Codex compares the real one).
func TestWithTrustQuoting(t *testing.T) {
	ag := config.Agent{Command: "codex"}
	base := t.TempDir()
	dir := filepath.Join(base, `a "b" \c $(touch x) 'd'`)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := withTrust("codex", ag, link)
	// what the shell hands codex as its argv
	out, err := exec.Command("sh", "-c", "printf '%s\\n' "+strings.TrimPrefix(cmd, "codex ")).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "-c\nprojects={" + tomlString(real) + `={trust_level="trusted"}}` + "\n"
	if string(out) != want {
		t.Fatalf("argv:\n%q\nwant\n%q", out, want)
	}
	// and Codex reads it back as the path
	var v struct {
		Projects map[string]struct {
			TrustLevel string `toml:"trust_level"`
		} `toml:"projects"`
	}
	if _, err := toml.Decode(strings.TrimSuffix(strings.TrimPrefix(string(out), "-c\n"), "\n"), &v); err != nil {
		t.Fatal(err)
	}
	if p, ok := v.Projects[real]; !ok || p.TrustLevel != "trusted" || len(v.Projects) != 1 {
		t.Fatalf("decoded: %+v", v)
	}
	if got := tomlString(`a "b" \c` + "\t"); got != `"a \"b\" \\c\u0009"` {
		t.Fatalf("tomlString: %s", got)
	}
	if _, err := os.Stat(filepath.Join(base, "x")); err == nil {
		t.Fatal("the path ran a command")
	}
	for _, c := range []struct {
		cmd string
		ag  config.Agent
	}{
		{"claude", config.Agent{Command: "claude"}},
		{"opencode", config.Agent{Command: "opencode"}},
		{"codex", config.Agent{Command: "codex", Trust: new(bool)}},
	} {
		if got := withTrust(c.cmd, c.ag, dir); got != c.cmd {
			t.Errorf("%s: %s", c.cmd, got)
		}
	}
	if got := withTrust("codex resume 'abc'", ag, dir); !strings.HasPrefix(got, "codex resume 'abc' -c ") {
		t.Errorf("resume: %s", got)
	}
}
