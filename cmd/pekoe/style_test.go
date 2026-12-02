package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// pekoe style asks pekoed (style.get) with the slot, --repo and the current
// directory, and prints each slot as Markdown with where it came from.
func TestStyleCommand(t *testing.T) {
	fd := startFakeDaemon(t)
	fd.results = map[string]any{"style.get": map[string]any{
		"repo_id": "github.com_o_app",
		"slots": []map[string]any{
			{"name": "pr-body", "description": "how to write a PR", "text": "Japanese body", "source": "style.md"},
			{"name": "ci", "description": "CI", "text": "", "source": "repos/github.com_o_app.md"},
			{"name": "notes", "description": "anything else", "text": "", "source": "default"},
		},
		"warnings": []string{`style.md: line 9: unknown slot "x": the text below it is ignored`},
	}}
	stdout, stderr, err := captureErr(t, func() error { return dispatch("style", "--repo", "app") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<!-- repository github.com_o_app: repos/github.com_o_app.md over style.md over the defaults -->",
		"## pr-body\n<!-- from style.md: how to write a PR -->\nJapanese body\n",
		"## ci\n<!-- from repos/github.com_o_app.md: CI -->\n(set empty)\n",
		"## notes\n<!-- from default: anything else -->\n(not set)\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stderr, `pekoe: style: style.md: line 9: unknown slot "x"`) {
		t.Errorf("stderr: %q", stderr)
	}
	var p map[string]string
	json.Unmarshal(fd.params["style.get"], &p)
	if p["repo"] != "app" || p["cwd"] == "" || p["slot"] != "" {
		t.Fatalf("params: %v", p)
	}

	if _, err := capture(t, func() error { return dispatch("style", "ci") }); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(fd.params["style.get"], &p)
	if p["slot"] != "ci" || p["repo"] != "" {
		t.Fatalf("params: %v", p)
	}
	if _, err := capture(t, func() error { return dispatch("style", "ci", "notes") }); err == nil {
		t.Fatal("two slots accepted")
	}
}
