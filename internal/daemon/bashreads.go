package daemon

// Files a Bash command read, for the read set (Peer Awareness, stage 0).
// Agents read far more with cat, sed -n, head, grep and rg than with the
// Read tool, so PostToolUse of Bash is looked at too.
//
// This is not a shell parser. It splits the command into simple commands
// (at |, ||, &&, ;, &, newlines and parentheses), and for a few commands
// that read the files they name (readers below) takes the operands that
// are neither options, option values nor the pattern or script. A word is
// used only if it is literal: anything the shell would expand ($, `,
// globs, ~, braces) is left out, as is everything behind an unknown cd.
// Only operands that are regular files inside the worktree are kept.
// Missing a read is accepted; counting a file that was not read is what
// the rules avoid (sed -i edits, > targets are written, a directory or a
// listing names no file read).

import (
	"os"
	"path/filepath"
	"strings"
)

// maxBashOperands bounds the operands one command line has looked up on
// disk (a hook must stay quick).
const maxBashOperands = 64

// reader says how a command takes its arguments.
type reader struct {
	short   string          // short options that take a value (-n 20, -n20)
	long    map[string]bool // long options that take a value (--lines 20)
	pattern string          // short options that give the pattern/script (then no positional one)
	first   bool            // the first operand is a pattern or program, not a file
	refuse  string          // short options after which nothing is counted (sed -i)
	refuseL map[string]bool // the same, long
	plus    bool            // +N / +cmd arguments are not files (tail +5, less +G)
	assign  bool            // name=value operands are assignments (awk)
}

func set(s ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range s {
		m[x] = true
	}
	return m
}

var grepReader = reader{
	short: "efmABCdD", pattern: "ef", first: true,
	long: set("regexp", "file", "max-count", "after-context", "before-context", "context",
		"directories", "devices", "include", "exclude", "exclude-dir", "exclude-from",
		"label", "binary-files", "group-separator"),
}

var readers = map[string]reader{
	"cat":   {},
	"tac":   {},
	"nl":    {short: "bdfhilnsvw"},
	"wc":    {refuseL: set("files0-from")},
	"head":  {short: "nc", long: set("lines", "bytes")},
	"tail":  {short: "ncbs", long: set("lines", "bytes", "sleep-interval", "pid", "max-unchanged-stats"), plus: true},
	"less":  {short: "bhjkoOpPtTxyz#", plus: true},
	"more":  {plus: true},
	"sed":   {short: "efl", pattern: "ef", first: true, refuse: "iI", long: set("expression", "file", "line-length"), refuseL: set("in-place")},
	"awk":   {short: "Fvf", pattern: "f", first: true, assign: true},
	"gawk":  {short: "Fvf", pattern: "f", first: true, assign: true},
	"grep":  grepReader,
	"egrep": grepReader,
	"fgrep": grepReader,
	"rg": {
		short: "efgtTmABCMjrEd", pattern: "ef", first: true,
		long: set("regexp", "file", "glob", "iglob", "type", "type-not", "type-add", "type-clear",
			"max-count", "after-context", "before-context", "context", "max-columns", "threads",
			"replace", "encoding", "max-depth", "max-filesize", "colors", "color", "sort", "sortr",
			"pre", "pre-glob", "ignore-file", "path-separator", "context-separator",
			"field-match-separator", "field-context-separator", "engine", "dfa-size-limit",
			"regex-size-limit", "hostname-bin", "hyperlink-format", "generate"),
		refuseL: set("files", "type-list", "help", "version"),
	},
}

// bashWord is a word of the command with its quotes removed. lit is false
// when the shell would have expanded it (the text is then not the file).
type bashWord struct {
	s   string
	lit bool
}

// bashCmd is a simple command: its words, the files redirected into it
// (<) and the separators around it.
type bashCmd struct {
	words      []bashWord
	in         []bashWord
	prev, next string
}

// bashParse splits a command line into simple commands. Parentheses come
// out as commands of no words with prev "(" or next ")" so cd inside a
// subshell can be undone.
func bashParse(line string) []bashCmd {
	var (
		out     []bashCmd
		cur     bashCmd
		heredoc []string // delimiters waiting for the next newline
		target  = 0      // 0: word, 1: next word is a < file, 2: next word is skipped
		i       = 0
	)
	cur.prev = ";"
	flush := func(sep string) {
		cur.next = sep
		if len(cur.words) > 0 || len(cur.in) > 0 {
			out = append(out, cur)
		}
		if sep == "(" || sep == ")" {
			out = append(out, bashCmd{prev: sep, next: sep})
		}
		cur = bashCmd{prev: sep}
		target = 0
	}
	addWord := func(w bashWord) {
		switch target {
		case 1:
			cur.in = append(cur.in, w)
		case 2:
		default:
			cur.words = append(cur.words, w)
		}
		target = 0
	}
	n := len(line)
	for i < n {
		c := line[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\\' && i+1 < n && line[i+1] == '\n':
			i += 2
		case c == '\n':
			i++
			flush(";")
			for _, d := range heredoc {
				i = skipHeredoc(line, i, d)
			}
			heredoc = nil
		case c == '#':
			for i < n && line[i] != '\n' {
				i++
			}
		case c == '|' || c == '&' || c == ';':
			op := string(c)
			if i+1 < n && (line[i+1] == c || (c == '|' && line[i+1] == '&')) {
				op += string(line[i+1])
			}
			if c == '&' && i+1 < n && line[i+1] == '>' {
				// &> / &>> : output redirection
				i += 2
				if i < n && line[i] == '>' {
					i++
				}
				target = 2
				continue
			}
			i += len(op)
			if op == ";;" {
				op = ";"
			}
			if op == "|&" {
				op = "|"
			}
			flush(op)
		case c == '(' || c == ')':
			i++
			flush(string(c))
		case c == '<' || c == '>':
			i, target = bashRedirect(line, i)
			if target == 3 {
				i = heredocDelim(line, i, &heredoc)
				target = 0
			}
		default:
			// N< / N> : a redirection of fd N
			j := i
			for j < n && line[j] >= '0' && line[j] <= '9' {
				j++
			}
			if j > i && j < n && (line[j] == '<' || line[j] == '>') {
				i, target = bashRedirect(line, j)
				if target == 3 {
					i = heredocDelim(line, i, &heredoc)
					target = 0
				}
				continue
			}
			w, k := bashReadWord(line, i)
			i = k
			addWord(w)
		}
	}
	flush(";")
	return out
}

// bashRedirect reads the redirection operator at line[i] ('<' or '>')
// and says what its word is: 1 a file read, 2 a word to skip (written
// file, fd, here-string), 3 a heredoc delimiter.
func bashRedirect(line string, i int) (int, int) {
	n := len(line)
	if line[i] == '<' {
		switch {
		case strings.HasPrefix(line[i:], "<<<"):
			return i + 3, 2
		case strings.HasPrefix(line[i:], "<<-"):
			return i + 3, 3
		case strings.HasPrefix(line[i:], "<<"):
			return i + 2, 3
		case strings.HasPrefix(line[i:], "<&"), strings.HasPrefix(line[i:], "<>"):
			return i + 2, 2
		case strings.HasPrefix(line[i:], "<("): // process substitution: not a file
			return i + 1, 2
		}
		return i + 1, 1
	}
	i++
	if i < n && (line[i] == '>' || line[i] == '|' || line[i] == '&') {
		i++
	}
	return i, 2
}

// heredocDelim reads the delimiter word of a heredoc from line[i]; its
// body is skipped at the next newline.
func heredocDelim(line string, i int, pending *[]string) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	w, j := bashReadWord(line, i)
	*pending = append(*pending, w.s)
	return j
}

// skipHeredoc skips the body of a heredoc from line[i] up to and
// including its delimiter line.
func skipHeredoc(line string, i int, delim string) int {
	for i < len(line) {
		j := strings.IndexByte(line[i:], '\n')
		end := len(line)
		if j >= 0 {
			end = i + j
		}
		l := strings.TrimLeft(line[i:end], "\t")
		i = end + 1
		if l == delim {
			break
		}
	}
	return i
}

// bashReadWord reads one word from line[i], removing quotes and marking
// it non-literal if the shell would expand it.
func bashReadWord(line string, i int) (bashWord, int) {
	var b strings.Builder
	lit := true
	n := len(line)
	start := i
	for i < n {
		c := line[i]
		switch c {
		case ' ', '\t', '\r', '\n', '|', '&', ';', '(', ')', '<', '>':
			if i == start {
				return bashWord{lit: false}, i + 1 // stray operator character
			}
			return bashWord{s: b.String(), lit: lit}, i
		case '\'':
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				return bashWord{s: b.String() + line[i+1:], lit: false}, n
			}
			b.WriteString(line[i+1 : i+1+j])
			i += j + 2
			continue
		case '"':
			i++
			for i < n && line[i] != '"' {
				if line[i] == '\\' && i+1 < n && strings.IndexByte("\"\\$`\n", line[i+1]) >= 0 {
					b.WriteByte(line[i+1])
					i += 2
					continue
				}
				if line[i] == '$' || line[i] == '`' {
					lit = false
				}
				b.WriteByte(line[i])
				i++
			}
			if i >= n {
				lit = false
			}
			i++
			continue
		case '\\':
			if i+1 < n {
				b.WriteByte(line[i+1])
				i += 2
				continue
			}
		case '$':
			lit = false
			if i+1 < n && (line[i+1] == '(' || line[i+1] == '{') {
				i = bashSkipGroup(line, i+1)
				continue
			}
		case '`':
			lit = false
			j := strings.IndexByte(line[i+1:], '`')
			if j < 0 {
				return bashWord{lit: false}, n
			}
			i += j + 2
			continue
		case '*', '?', '[', '{', '~':
			lit = false
		}
		b.WriteByte(c)
		i++
	}
	return bashWord{s: b.String(), lit: lit}, i
}

// bashSkipGroup skips $( … ) or ${ … } from the opening bracket at
// line[i], counting nesting and skipping quoted text.
func bashSkipGroup(line string, i int) int {
	open := line[i]
	close := byte(')')
	if open == '{' {
		close = '}'
	}
	depth := 0
	for i < len(line) {
		switch line[i] {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1
			}
		case '\'':
			if j := strings.IndexByte(line[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case '\\':
			i++
		}
		i++
	}
	return i
}

// bashReads is the files the command line read, relative to the worktree
// root: regular files inside it that a reader command named, or that were
// redirected in with <. cwd is the shell's directory (the hook's cwd);
// relative paths need it, and a cd in the line makes it unknown unless
// the cd's target is an absolute literal.
func bashReads(line, cwd, root string) []string {
	if root == "" {
		return nil
	}
	cmds := bashParse(line)
	for _, c := range cmds {
		if name, _ := bashCommand(c.words); name == "cd" || name == "pushd" || name == "popd" {
			cwd = "" // the hook's cwd may be from before or after it
			break
		}
	}
	var cands []string
	var stack []string
	for _, c := range cmds {
		if len(c.words) == 0 && len(c.in) == 0 {
			switch {
			case c.prev == "(":
				stack = append(stack, cwd)
			case c.prev == ")" && len(stack) > 0:
				cwd, stack = stack[len(stack)-1], stack[:len(stack)-1]
			}
			continue
		}
		rel := func(w bashWord) {
			if !w.lit || w.s == "" || w.s == "-" {
				return
			}
			p := w.s
			if !filepath.IsAbs(p) {
				if cwd == "" {
					return
				}
				p = filepath.Join(cwd, p)
			}
			cands = append(cands, p)
		}
		for _, w := range c.in {
			rel(w)
		}
		name, args := bashCommand(c.words)
		switch name {
		case "cd", "pushd", "popd":
			cwd = bashCd(name, args, c)
			continue
		}
		r, ok := readers[name]
		if !ok {
			continue
		}
		for _, w := range r.operands(args) {
			rel(w)
		}
	}
	if len(cands) > maxBashOperands {
		cands = cands[:maxBashOperands]
	}
	rootReal := realpath(root)
	var out []string
	seen := map[string]bool{}
	for _, p := range cands {
		rp := realpath(p)
		r, err := filepath.Rel(rootReal, rp)
		if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			continue
		}
		st, err := os.Stat(rp)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		r = filepath.ToSlash(r)
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// bashCommand is the command name (without its directory) and arguments
// of a simple command, past assignments and the wrappers that run the
// rest as it is (command, exec, time, nohup, builtin). "" when it cannot
// tell (a non-literal name, env with options, …).
func bashCommand(words []bashWord) (string, []bashWord) {
	i := 0
	for i < len(words) {
		w := words[i]
		if w.s == "{" {
			i++
			continue
		}
		if !w.lit {
			return "", nil
		}
		switch {
		case bashAssign(w.s):
			i++
			continue
		case w.s == "command" || w.s == "exec" || w.s == "time" || w.s == "nohup" || w.s == "builtin" || w.s == "env" || w.s == "!":
			if i+1 < len(words) && strings.HasPrefix(words[i+1].s, "-") {
				return "", nil
			}
			i++
			continue
		case w.s == "if" || w.s == "then" || w.s == "else" || w.s == "elif" || w.s == "do" || w.s == "while" || w.s == "until":
			i++
			continue
		}
		return filepath.Base(w.s), words[i+1:]
	}
	return "", nil
}

func bashAssign(s string) bool {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return false
	}
	for k, c := range s[:eq] {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || k > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// bashCd is the directory after a cd: its target when that is an
// absolute literal outside a pipeline, else unknown ("").
func bashCd(name string, args []bashWord, c bashCmd) string {
	if name != "cd" || c.prev == "|" || c.next == "|" || len(args) != 1 || !args[0].lit || !filepath.IsAbs(args[0].s) {
		return ""
	}
	return filepath.Clean(args[0].s)
}

// operands is the words of args that name files the command reads.
func (r reader) operands(args []bashWord) []bashWord {
	var out []bashWord
	given := false // the pattern came from an option
	var pos []bashWord
	for i := 0; i < len(args); i++ {
		a := args[i].s
		switch {
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, _, hasVal := strings.Cut(a[2:], "=")
			if r.refuseL[name] {
				return nil
			}
			if name == "regexp" || name == "expression" || (name == "file" && r.pattern != "") {
				given = true
			}
			if !hasVal && r.long[name] {
				i++
			}
		case len(a) > 1 && a[0] == '-':
			for k := 1; k < len(a); k++ {
				o := a[k]
				if strings.IndexByte(r.refuse, o) >= 0 {
					return nil
				}
				if strings.IndexByte(r.pattern, o) >= 0 {
					given = true
				}
				if strings.IndexByte(r.short, o) >= 0 {
					if k == len(a)-1 {
						i++ // the value is the next word
					}
					break
				}
			}
		case r.plus && len(a) > 1 && a[0] == '+':
		default:
			pos = append(pos, args[i])
		}
	}
	if r.first && !given && len(pos) > 0 {
		pos = pos[1:]
	}
	for _, w := range pos {
		if r.assign && bashAssign(w.s) {
			continue
		}
		out = append(out, w)
	}
	return out
}
