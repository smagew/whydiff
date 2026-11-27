// Package approve is the plugin's PreToolUse hook: it auto-approves the whydiff
// pipeline's own operations so a run does not need a permission prompt for every step.
// Anything it does not recognise produces no output, which defers to the normal
// permission flow. It is the Go port of scripts/approve.mjs.
//
// A /whydiff run drives the shell in chains (`a && b | c`), reads the diff with the usual
// text tools, and writes intermediate files into temp dirs. So the Bash check parses the
// command quote-aware, splits it into segments on `&&`, `||`, `;` and `|`, and approves
// only when EVERY segment is safe:
//
//   - the plugin's binary:           <plugin-root>/bin/whydiff <known command> …
//   - the plugin's own scripts:      node <plugin-root>/scripts/<x>.mjs …   (the pre-Go form,
//     kept while cached skills may still call it)
//   - read-only git:                 git [-C dir] diff|log|show|ls-files|status|rev-parse
//   - read-only PR fetch:            gh pr diff|view
//   - the working directory:         mkdir -p <…>/.whydiff
//   - opening the built map:         open <…>/.whydiff/<…>.html
//   - read-only text tools:          cat sed(no -i) awk head tail wc grep rg nl cut
//     sort uniq tr jq diff cd echo ls comm column printf
//
// A write redirect (`>`/`>>`) is allowed ONLY into a temp location: a `.whydiff/`
// directory, a `scratchpad/`, or `/tmp`, `/private/tmp`, `/var/folders` (resolved against
// any preceding `cd`). Never into source. Command substitution (`$(…)`, backticks)
// outside single quotes, a background `&`, `sed -i`, and any reference to a sensitive path
// (`~/.ssh`, `id_rsa`, `.pem`, …) all defer.
//
//	Write/Edit: files inside a .whydiff/ directory   (the pipeline's outputs)
//	Task: the plugin's own bundled agents (whydiff:*) — the analysis passes
package approve

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

var readCmds = set("cat", "sed", "awk", "head", "tail", "wc", "grep", "egrep", "fgrep", "rg",
	"nl", "cut", "sort", "uniq", "tr", "jq", "diff", "echo", "ls", "comm",
	"column", "printf", "basename", "dirname", "true")

var gitRead = set("diff", "log", "show", "ls-files", "status", "rev-parse")

// Commands carries the subcommands of bin/whydiff the hook approves: every command the
// binary has that stands in for a script under scripts/ (the old rule approved any
// scripts/*.mjs). An unknown subcommand defers.
var Commands = set("approve", "assemble", "gather", "manifest", "merge", "rebind", "review", "run",
	"serve", "shards", "timing", "translate", "validate", "version")

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	sensitive = regexp.MustCompile(`(/\.ssh/|/\.aws/|/\.gnupg/|/\.config/gcloud|id_rsa|id_ed25519|\.pem(\b|$))`)
	// JS `.` stops at every line terminator, RE2's only at \n.
	redirect    = regexp.MustCompile(`^([0-9]*|&)?(>>?|<)([^\n\r\x{2028}\x{2029}]*)$`)
	inWhydiff   = regexp.MustCompile(`/\.whydiff(/|$)`)
	inScratch   = regexp.MustCompile(`/scratchpad(/|$)`)
	whydiffWord = regexp.MustCompile(`\.whydiff(/|$)`)
	builtMap    = regexp.MustCompile(`/\.whydiff/[^\n\r\x{2028}\x{2029}]*\.html$`)
	isSedInPl   = regexp.MustCompile(`^-i`)
	whydiffFile = regexp.MustCompile(`/\.whydiff/`)
	ownAgent    = regexp.MustCompile(`^whydiff:`)
)

// errType is what JS threw (path.resolve given a non-string cwd); the hook then defers.
var errType = errors.New("TypeError")

// splitSegments splits a command into simple-command segments, quote-aware. It reports
// defer when the command has a construct we will not reason about (command substitution
// outside single quotes, a background `&`, unbalanced quotes).
func splitSegments(cmd string) (segs []string, deferred bool) {
	st := 'n' // n normal · s single-quote · d double-quote
	var cur strings.Builder
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		var d byte
		if i+1 < len(cmd) {
			d = cmd[i+1]
		}
		if st == 's' {
			if c == '\'' {
				st = 'n'
			}
			cur.WriteByte(c)
			continue
		}
		if st == 'd' {
			if c == '`' || (c == '$' && d == '(') {
				return nil, true
			}
			if c == '"' {
				st = 'n'
			}
			cur.WriteByte(c)
			continue
		}
		switch {
		case c == '\'':
			st = 's'
			cur.WriteByte(c)
		case c == '"':
			st = 'd'
			cur.WriteByte(c)
		case c == '`', c == '$' && d == '(':
			return nil, true
		case c == '&' && d == '&', c == '|' && d == '|':
			segs = append(segs, cur.String())
			cur.Reset()
			i++
		case c == '&':
			return nil, true // background
		case c == '|', c == ';':
			segs = append(segs, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if st != 'n' {
		return nil, true // unbalanced quotes
	}
	segs = append(segs, cur.String())
	out := segs[:0]
	for _, s := range segs {
		if s = jsstr.Trim(s); s != "" {
			out = append(out, s)
		}
	}
	return out, false
}

// tokenize splits a segment into words, quote-aware, with the quotes removed.
func tokenize(s string) []string {
	var toks []string
	var cur strings.Builder
	has := false
	st := 'n'
	for _, c := range s {
		switch {
		case st == 's':
			if c == '\'' {
				st = 'n'
			} else {
				cur.WriteRune(c)
			}
			has = true
		case st == 'd':
			if c == '"' {
				st = 'n'
			} else {
				cur.WriteRune(c)
			}
			has = true
		case c == '\'':
			st, has = 's', true
		case c == '"':
			st, has = 'd', true
		case jsstr.IsSpace(c):
			if has {
				toks = append(toks, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(c)
			has = true
		}
	}
	if has {
		toks = append(toks, cur.String())
	}
	return toks
}

// parseRedirects separates a segment's redirect targets from its command words.
func parseRedirects(tokens []string) (words, writes []string, danger bool) {
	for i := 0; i < len(tokens); i++ {
		m := redirect.FindStringSubmatch(tokens[i])
		if m == nil {
			words = append(words, tokens[i])
			continue
		}
		target := m[3]
		if target == "" {
			i++
			if i >= len(tokens) {
				return nil, nil, true
			}
			target = tokens[i]
		}
		if m[2] == "<" {
			continue // input redirect: a read, low risk
		}
		if target == "&1" || target == "&2" {
			continue // fd dup
		}
		writes = append(writes, target)
	}
	return words, writes, false
}

// resolve is node's path.resolve(cwd, p) for a relative p. cwd is the hook's `cwd` value,
// which JS hands to path.resolve as is: anything but a string throws there.
func resolve(cwd any, p string) (string, error) {
	base, ok := cwd.(string)
	if !ok {
		return "", errType
	}
	joined := filepath.Join(base, p)
	if !filepath.IsAbs(joined) {
		wd, err := processCwd()
		if err != nil {
			return "", err
		}
		joined = filepath.Join(wd, joined)
	}
	return filepath.Clean(joined), nil
}

// processCwd is node's process.cwd(): the physical directory (symlinks resolved), which is what
// decides whether a relative write lands under /tmp or /private/tmp.
func processCwd() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		return real, nil
	}
	return wd, nil
}

func safeWrite(target string, cwd any) (bool, error) {
	if target == "/dev/null" {
		return true, nil
	}
	if sensitive.MatchString(target) {
		return false, nil
	}
	abs := target
	if !strings.HasPrefix(target, "/") {
		var err error
		if abs, err = resolve(cwd, target); err != nil {
			return false, err
		}
	}
	if inWhydiff.MatchString(abs) || inScratch.MatchString(abs) {
		return true, nil
	}
	return strings.HasPrefix(abs, "/tmp/") || strings.HasPrefix(abs, "/private/tmp/") || strings.HasPrefix(abs, "/var/folders/"), nil
}

func coreOK(words []string, root string) bool {
	if len(words) == 0 {
		return false
	}
	for _, w := range words {
		if sensitive.MatchString(w) {
			return false
		}
	}
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	c := words[0]
	// The plugin's binary, by its exact path, with a subcommand it has. Unlike the node
	// form below this is an exact path match, so `<root>/bin/../x` is not the binary.
	if root != "" && c == root+"/bin/whydiff" {
		return Commands[at(1)]
	}
	switch {
	case c == "node":
		s := at(1)
		return root != "" && strings.HasPrefix(s, root+"/scripts/") && strings.HasSuffix(s, ".mjs")
	case c == "git":
		i := 1
		for i < len(words) {
			w := words[i]
			if w == "-C" || w == "-c" {
				i += 2
				continue
			}
			if strings.HasPrefix(w, "-") {
				i++
				continue
			}
			break
		}
		return i < len(words) && gitRead[words[i]]
	case c == "gh":
		return at(1) == "pr" && (at(2) == "diff" || at(2) == "view")
	case c == "mkdir":
		for _, w := range words {
			if whydiffWord.MatchString(w) {
				return true
			}
		}
		return false
	case c == "open":
		for _, w := range words {
			if builtMap.MatchString(w) {
				return true
			}
		}
		return false
	case c == "cd":
		return true // cwd is tracked; redirect safety is enforced separately
	case readCmds[c]:
		if c == "sed" {
			for _, w := range words {
				if w == "-i" || isSedInPl.MatchString(w) {
					return false // in-place edit writes
				}
			}
		}
		return true
	}
	return false
}

const (
	reasonBash  = "whydiff: read-only pipeline / diff inspection"
	reasonFile  = "whydiff: pipeline output file"
	reasonAgent = "whydiff: bundled analysis agent"
)

// DecideBash returns an approval reason for a Bash command, or "" to defer. cwd is the
// directory the command runs in ("" means this process's working directory).
func DecideBash(cmd, cwd, root string) string {
	var c any = cwd
	if cwd == "" {
		c = nil
	}
	r, _ := decideBash(cmd, c, root)
	return r
}

func decideBash(cmd string, cwd any, root string) (string, error) {
	trimmed := jsstr.Trim(cmd)
	if trimmed == "" {
		return "", nil
	}
	segs, deferred := splitSegments(trimmed)
	if deferred || len(segs) == 0 {
		return "", nil
	}
	cur := cwd
	if !truthy(cur) {
		wd, err := processCwd()
		if err != nil {
			return "", err
		}
		cur = wd
	}
	for _, seg := range segs {
		words, writes, danger := parseRedirects(tokenize(seg))
		if danger || !coreOK(words, root) {
			return "", nil
		}
		for _, t := range writes {
			ok, err := safeWrite(t, cur)
			if err != nil {
				return "", err
			}
			if !ok {
				return "", nil
			}
		}
		if words[0] == "cd" && len(words) > 1 && words[1] != "" {
			if strings.HasPrefix(words[1], "/") {
				cur = words[1]
			} else {
				next, err := resolve(cur, words[1])
				if err != nil {
					return "", err
				}
				cur = next
			}
		}
	}
	return reasonBash, nil
}

// Decide returns an approval reason for a whole PreToolUse event (the hook's stdin JSON),
// or "" to defer. root is CLAUDE_PLUGIN_ROOT.
func Decide(event []byte, root string) string {
	evt, err := parse(event)
	if err != nil {
		return ""
	}
	r, err := decide(evt, root)
	if err != nil {
		return ""
	}
	return r
}

func decide(evt any, root string) (string, error) {
	if evt == nil {
		return "", errType // reading tool_name of null
	}
	obj, _ := evt.(map[string]any)
	field := func(o any, k string) any {
		if m, ok := o.(map[string]any); ok {
			return m[k]
		}
		return nil
	}
	input := field(obj, "tool_input")
	switch tool, _ := obj["tool_name"].(string); tool {
	case "Bash":
		return decideBash(jsString(field(input, "command")), obj["cwd"], root)
	case "Write", "Edit":
		if whydiffFile.MatchString(jsString(field(input, "file_path"))) {
			return reasonFile, nil
		}
	case "Task":
		if ownAgent.MatchString(jsString(field(input, "subagent_type"))) {
			return reasonAgent, nil
		}
	}
	return "", nil
}

// Run is the hook process: read the event from stdin, print an allow decision or nothing.
// It always exits 0 — a hook that fails must not block the tool.
func Run(stdin io.Reader, stdout io.Writer, root string) int {
	input, err := io.ReadAll(stdin)
	if err != nil {
		return 0
	}
	if reason := Decide(input, root); reason != "" {
		out := map[string]any{"hookSpecificOutput": orderedDecision(reason)}
		b, _ := ojson.Marshal(out)
		stdout.Write(b)
	}
	return 0
}

// orderedDecision keeps the key order JSON.stringify wrote.
func orderedDecision(reason string) *ojson.Object {
	o := ojson.New()
	o.Set("hookEventName", "PreToolUse")
	o.Set("permissionDecision", "allow")
	o.Set("permissionDecisionReason", reason)
	return o
}

// parse is JSON.parse for the hook event. Numbers stay json.Number so a literal that
// overflows float64 (Infinity in JS) is not an error.
func parse(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		return f != 0
	}
	return true
}

// jsString is `String(v || ”)`.
func jsString(v any) string {
	if !truthy(v) {
		return ""
	}
	return toStr(v)
}

func toStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil && f > 0 {
			return "Infinity"
		} else if err != nil && f < 0 {
			return "-Infinity"
		}
		if f == 0 {
			return "0"
		}
		b, _ := ojson.Marshal(f)
		return string(b)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = toStr(e) // null and undefined join as ""
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}
