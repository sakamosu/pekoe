package style

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSlotsList(t *testing.T) {
	if got := Names(); !reflect.DeepEqual(got, []string{"pr-body", "ci", "measure", "notes"}) {
		t.Fatalf("slots: %v", got)
	}
	for _, s := range Slots() {
		if s.Description == "" || strings.Contains(s.Description, "\n") {
			t.Errorf("%s: a description is one line: %q", s.Name, s.Description)
		}
		if s.Name != strings.ToLower(s.Name) || strings.ContainsAny(s.Name, " \t#") {
			t.Errorf("%s: a name is lower case, without spaces or #", s.Name)
		}
	}
}

func TestParse(t *testing.T) {
	src := "\uFEFF## PR-Body\r\n\r\nTitle in English.\r\n\r\n### Body\r\n- why\r\n\r\n## ci ##\n  no new workflows   \n\n## measure\n"
	got, ps := Parse([]byte(src))
	want := map[string]string{
		"pr-body": "Title in English.\n\n### Body\n- why",
		"ci":      "  no new workflows",
		"measure": "", // set, empty: replaces the default with nothing
	}
	if !reflect.DeepEqual(got, want) || len(ps) != 0 {
		t.Fatalf("got %q, problems %v", got, ps)
	}
}

func TestParseProblems(t *testing.T) {
	src := strings.Join([]string{
		"# My style",    // 1: outside
		"more outside",  // 2: reported once
		"## notes",      // 3
		"keep it short", // 4
		"```md",         // 5
		"## ci",         // 6: in a fence: text
		"```",           // 7
		"## sytle",      // 8: unknown
		"ignored",       // 9
		"## notes",      // 10: again
		"also ignored",  // 11
		"##",            // 12: no name
		"ignored too",   // 13
		"## c#",         // 14: unknown "c#" (closing # needs a space)
	}, "\n")
	got, ps := Parse([]byte(src))
	if want := map[string]string{"notes": "keep it short\n```md\n## ci\n```"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	var lines []int
	for _, p := range ps {
		lines = append(lines, p.Line)
		if p.Fatal {
			t.Errorf("not fatal: %v", p)
		}
	}
	if !reflect.DeepEqual(lines, []int{1, 8, 10, 12, 14}) {
		t.Fatalf("problems: %v", ps)
	}
	for i, want := range []string{"outside any slot", `unknown slot "sytle"`, `"notes" again (first at line 3)`, "without a slot name", `unknown slot "c#"`} {
		if !strings.Contains(ps[i].Msg, want) {
			t.Errorf("problem %d: %q, want %q", i, ps[i].Msg, want)
		}
	}
}

func TestParseFatal(t *testing.T) {
	for name, b := range map[string][]byte{
		"too large": []byte("## notes\n" + strings.Repeat("x", MaxSize)),
		"not utf-8": []byte("## notes\n\xff\xfe"),
	} {
		got, ps := Parse(b)
		if len(got) != 0 || len(ps) != 1 || !ps[0].Fatal {
			t.Errorf("%s: %q %v", name, got, ps)
		}
	}
	if got, ps := Parse(nil); len(got) != 0 || len(ps) != 0 {
		t.Errorf("empty file: %q %v", got, ps)
	}
}

func write(t *testing.T, dir, name, s string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func entries(r Result) map[string][2]string {
	m := map[string][2]string{}
	for _, e := range r.Slots {
		m[e.Name] = [2]string{e.Text, e.Source}
	}
	return m
}

// The repository's file wins a slot whole; style.md fills the rest; the
// default is left where neither sets it.
func TestResolveLayers(t *testing.T) {
	dir := t.TempDir()
	g := write(t, dir, "style.md", "## pr-body\nglobal body\n\n## ci\nglobal ci\n")
	r := write(t, dir, "repo.md", "## ci\nrepo ci\n")
	res := Resolve(Layer{"style.md", g}, Layer{"repos/x.md", r})
	want := map[string][2]string{
		"pr-body": {"global body", "style.md"},
		"ci":      {"repo ci", "repos/x.md"}, // not "global ci\nrepo ci"
		"measure": {"", SourceDefault},
		"notes":   {"", SourceDefault},
	}
	if got := entries(res); !reflect.DeepEqual(got, want) || len(res.Warnings) != 0 {
		t.Fatalf("got %v, warnings %v", got, res.Warnings)
	}
	if res.Slots[0].Description == "" {
		t.Error("description missing")
	}
	// the order is slots.toml's
	for i, n := range Names() {
		if res.Slots[i].Name != n {
			t.Fatalf("order: %v", res.Slots)
		}
	}
}

// Missing files are the defaults, quietly; a file that cannot be used is
// skipped with a warning and the other layers still apply.
func TestResolveMissingAndBroken(t *testing.T) {
	dir := t.TempDir()
	res := Resolve(Layer{"style.md", filepath.Join(dir, "none.md")}, Layer{"repos/x.md", filepath.Join(dir, "nor.md")})
	for _, e := range res.Slots {
		if e.Source != SourceDefault {
			t.Fatalf("no files: %+v", e)
		}
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("missing files warn: %v", res.Warnings)
	}

	g := write(t, dir, "style.md", "## notes\nglobal\n## nope\nx\n")
	big := write(t, dir, "big.md", "## notes\n"+strings.Repeat("y", MaxSize))
	res = Resolve(Layer{"style.md", g}, Layer{"repos/x.md", big})
	if got := entries(res)["notes"]; got != [2]string{"global", "style.md"} {
		t.Fatalf("notes: %v", got)
	}
	if len(res.Warnings) != 2 || !strings.HasPrefix(res.Warnings[0], `style.md: line 3: unknown slot "nope"`) || !strings.HasPrefix(res.Warnings[1], "repos/x.md: larger than 64 KiB") {
		t.Fatalf("warnings: %q", res.Warnings)
	}

	// a directory where the file goes cannot be read
	os.Mkdir(filepath.Join(dir, "d.md"), 0o700)
	res = Resolve(Layer{"style.md", filepath.Join(dir, "d.md")})
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "cannot be read") {
		t.Fatalf("directory: %q", res.Warnings)
	}
}
