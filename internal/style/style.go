// Package style is the person's style for the agents: rules that may
// differ by person or repository (how a PR body reads, whether to add CI,
// how to measure), kept apart from the bundled skills, which pekoed
// overwrites on every start. The person writes them in Markdown under
// named slots:
//
//	~/.config/pekoe/style.md              every repository
//	~/.config/pekoe/repos/<repo-id>.md    one repository
//
// The slots are pekoe's (slots.toml, embedded); each file sets some of them
// with "## <name>" and the text below it. They are layered: the default,
// then style.md, then the repository's file; a slot set in a later layer
// replaces the earlier text whole (nothing is appended).
//
// pekoed reads the files (`pekoe style`, style.get): the agents' sandbox
// hides the config directory. Nothing is read from inside a repository, so
// an agent cannot set its own rules. The text is given to the agents as
// instructions only; pekoed decides nothing by it.
package style

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Slot is one entry of slots.toml.
type Slot struct {
	Name        string `toml:"name" json:"name"`
	Description string `toml:"description" json:"description"`
	Default     string `toml:"default" json:"default"`
}

//go:embed slots.toml
var slotsTOML string

var all = mustLoad(slotsTOML)

func mustLoad(s string) []Slot {
	var f struct {
		Slot []Slot `toml:"slot"`
	}
	if _, err := toml.Decode(s, &f); err != nil {
		panic("slots.toml: " + err.Error())
	}
	return f.Slot
}

// Slots is every slot in the order of slots.toml.
func Slots() []Slot { return slices.Clone(all) }

// ByName finds a slot (names are lower case; name is matched as written).
func ByName(name string) (Slot, bool) {
	for _, s := range all {
		if s.Name == name {
			return s, true
		}
	}
	return Slot{}, false
}

// Names are the slots' names, in order.
func Names() []string {
	ns := make([]string, len(all))
	for i, s := range all {
		ns[i] = s.Name
	}
	return ns
}

// MaxSize is the largest file read (64 KiB): the text goes into an
// agent's context, and a style is a few paragraphs.
const MaxSize = 64 << 10

// Problem is one thing wrong in a style file. Line is 0 for the file as a
// whole; Fatal means nothing in the file is used.
type Problem struct {
	Line  int
	Msg   string
	Fatal bool
}

func (p Problem) String() string {
	if p.Line == 0 {
		return p.Msg
	}
	return fmt.Sprintf("line %d: %s", p.Line, p.Msg)
}

var headingRe = regexp.MustCompile(`^ {0,3}##(?:[ \t]+(.*?))?[ \t]*$`)

// heading is the name of a "## name" line (lower-cased, a closing run of
// # dropped), ok false for any other line ("###" included).
func heading(line string) (name string, ok bool) {
	m := headingRe.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	name = m[1]
	// a closing run of # counts only after a space, as in CommonMark
	// ("## ci ##" is ci, "## c#" is c#)
	if t := strings.TrimRight(name, "#"); t == "" || strings.HasSuffix(t, " ") || strings.HasSuffix(t, "\t") {
		name = t
	}
	return strings.ToLower(strings.TrimSpace(name)), true
}

// fence is the code fence a line opens or closes ("```", "~~~~" …), "" for
// none. Headings inside a fence are text.
func fence(line string) string {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 {
		return ""
	}
	for _, c := range []string{"`", "~"} {
		n := len(t) - len(strings.TrimLeft(t, c))
		if n >= 3 {
			return strings.Repeat(c, n)
		}
	}
	return ""
}

// Parse reads a style file: the text of each known slot it sets, and what
// is wrong with it (a heading with no name or an unknown one, a slot set
// twice, text outside any slot). Those parts are ignored; the rest is used.
// A file that is too large or not UTF-8 is fatal: none of it is used.
func Parse(b []byte) (map[string]string, []Problem) {
	if len(b) > MaxSize {
		return nil, []Problem{{Msg: fmt.Sprintf("larger than %d KiB: not used", MaxSize>>10), Fatal: true}}
	}
	if !utf8.Valid(b) {
		return nil, []Problem{{Msg: "not UTF-8 text: not used", Fatal: true}}
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.TrimPrefix(s, "\uFEFF")
	lines := strings.Split(s, "\n")

	out := map[string]string{}
	var probs []Problem
	first := map[string]int{} // slot → line of its heading
	var (
		cur      string // the slot being read ("" before the first, or skipped)
		skipping bool   // under an unknown or repeated heading
		body     []string
		open     string // the fence we are in
		outside  bool   // text outside any slot already reported
	)
	flush := func() {
		if cur != "" {
			out[cur] = trimBlank(body)
		}
		cur, body, skipping = "", nil, false
	}
	for i, line := range lines {
		n := i + 1
		if open == "" {
			if name, ok := heading(line); ok {
				flush()
				switch _, known := ByName(name); {
				case name == "":
					probs = append(probs, Problem{Line: n, Msg: `"##" without a slot name: the text below it is ignored`})
					skipping = true
				case !known:
					probs = append(probs, Problem{Line: n, Msg: fmt.Sprintf("unknown slot %q (one of %s): the text below it is ignored", name, strings.Join(Names(), " | "))})
					skipping = true
				case first[name] != 0:
					probs = append(probs, Problem{Line: n, Msg: fmt.Sprintf("slot %q again (first at line %d): this one is ignored", name, first[name])})
					skipping = true
				default:
					first[name] = n
					cur = name
				}
				continue
			}
		}
		if f := fence(line); f != "" {
			switch {
			case open == "":
				open = f
			case f[0] == open[0] && len(f) >= len(open) && strings.TrimSpace(strings.TrimLeft(line, " ")) == f:
				open = ""
			}
		}
		switch {
		case cur != "":
			body = append(body, line)
		case !skipping && !outside && strings.TrimSpace(line) != "":
			probs = append(probs, Problem{Line: n, Msg: `text outside any slot (before the first "## <slot>"): ignored`})
			outside = true
		}
	}
	flush()
	return out, probs
}

// trimBlank joins lines without the blank ones at either end (indentation
// of the first line is kept: it may be code).
func trimBlank(ls []string) string {
	for len(ls) > 0 && strings.TrimSpace(ls[0]) == "" {
		ls = ls[1:]
	}
	for len(ls) > 0 && strings.TrimSpace(ls[len(ls)-1]) == "" {
		ls = ls[:len(ls)-1]
	}
	for i, l := range ls {
		ls[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(ls, "\n")
}

// ReadFile reads a style file, at most MaxSize+1 bytes (so Parse can tell
// it is too large without reading all of it). A missing file is
// fs.ErrNotExist.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	return io.ReadAll(io.LimitReader(f, MaxSize+1))
}

// Check lists what is wrong with a style file's contents (`pekoe config
// check`); nil when nothing is.
func Check(b []byte) []Problem {
	_, ps := Parse(b)
	return ps
}

// Layer is one file in the order they are layered: Label names it in the
// output ("style.md", "repos/<repo-id>.md").
type Layer struct {
	Label string
	Path  string
}

// Source labels of a slot nobody set.
const SourceDefault = "default"

// Entry is one slot as layered.
type Entry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Text        string `json:"text"`
	Source      string `json:"source"` // "default", or the layer's label
}

// Result is every slot, layered, and what was wrong on the way (a file
// that could not be read, an unknown slot …), each as "<label>: <problem>".
type Result struct {
	Slots    []Entry  `json:"slots"`
	Warnings []string `json:"warnings"`
}

// Resolve layers the files over the defaults, in the order given: a slot
// a later file sets replaces the earlier text whole. A missing file is
// skipped quietly; one that cannot be read, or is too large, is skipped
// with a warning.
func Resolve(layers ...Layer) Result {
	res := Result{Warnings: []string{}}
	for _, s := range all {
		res.Slots = append(res.Slots, Entry{Name: s.Name, Description: s.Description, Text: s.Default, Source: SourceDefault})
	}
	for _, l := range layers {
		b, err := ReadFile(l.Path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: cannot be read: %v (not used)", l.Label, err))
			continue
		}
		set, ps := Parse(b)
		for _, p := range ps {
			res.Warnings = append(res.Warnings, l.Label+": "+p.String())
		}
		for i := range res.Slots {
			if t, ok := set[res.Slots[i].Name]; ok {
				res.Slots[i].Text, res.Slots[i].Source = t, l.Label
			}
		}
	}
	return res
}
