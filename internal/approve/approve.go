// Package approve is the plugin's PreToolUse hook: it auto-approves the whydiff
// pipeline's own operations so a run does not need a permission prompt for every step.
// Anything it does not recognise produces no output, which defers to the normal
// permission flow. It started as the Go port of scripts/approve.mjs and is now stricter
// than it (see securityFix in approve_test.go for every case where it differs).
//
// The hook runs on EVERY Bash/Write/Edit/Task call of every session where the plugin is
// installed, not only during /whydiff, so an "allow" must be safe on its own: it may
// read, and it may write only into a temp location; it never runs a program it cannot
// name in advance.
//
// A /whydiff run drives the shell in chains (`a && b | c`), reads the diff with the usual
// text tools, and writes intermediate files into temp dirs. So the Bash check lexes the
// command the way bash does (quotes, backslashes, newlines, every unquoted > and <, see
// lex), splits it into simple commands on && || ; | and newline, and approves only when
// EVERY one is safe:
//
//   - the plugin's binary:      <plugin-root>/bin/whydiff <command> …   (exact path; every
//     command but `run`, which starts a paid nested claude run)
//   - the plugin's scripts:     node <plugin-root>/scripts/<name>.mjs …  (exact path, the
//     pre-Go form, kept while cached skills may still call it; not run.mjs)
//   - read-only git:            git [-C dir] [--no-pager] diff|log|show|ls-files|status|
//     rev-parse with only the options on a per-subcommand allowlist — no -c/--config-env,
//     --output, --ext-diff, --textconv — and never in a repository the model could have
//     written (one under a temp location or a .whydiff dir: its config can name a program)
//   - read-only PR fetch:       gh pr diff|view
//   - the working directory:    mkdir [-p] <…>/.whydiff[/…]
//   - opening the built map:    open <…>/.whydiff/<…>.html   (that one argument only)
//   - read-only text tools:     cat head tail wc grep egrep fgrep nl cut tr jq diff echo
//     ls comm column basename dirname true, and, checked flag by flag (allowlists):
//     sed (no -i, no w/W/e), awk (no system, pipes, print >), sort (no -o), uniq (one
//     operand), rg (no --pre), printf (no -v)
//
// A write redirect (> >> <>) is allowed ONLY into a temp location: a .whydiff/ or
// scratchpad/ directory, or under /tmp, /private/tmp, /var/folders — judged on the
// normalised path (.. resolved), against the cwd any preceding cd moved to, and only
// when the target is a literal (no $var, ~, glob or brace expansion, no control
// character). Command or process substitution, here-documents, $'…', a background &,
// and any reference to a sensitive path (~/.ssh, ~/.aws, id_rsa, .pem, …) all defer.
//
//	Write/Edit: files inside a .whydiff/ directory, by their normalised absolute path
//	Task: the plugin's own bundled agents (whydiff:*) — the analysis passes
package approve

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

// The text tools that only read whatever their flags; the flag-sensitive ones (sed, awk,
// sort, uniq, rg, printf) have their own checks in tools.go.
var readCmds = set("cat", "head", "tail", "wc", "grep", "egrep", "fgrep",
	"nl", "cut", "tr", "jq", "diff", "echo", "ls", "comm",
	"column", "basename", "dirname", "true")

// Commands carries the subcommands of bin/whydiff the hook approves: every command the
// binary has that the skills run. `run` is left out on purpose: it starts a nested
// `claude -p /whydiff` (a paid model run), which a session must not start unasked.
var Commands = set("approve", "assemble", "gather", "manifest", "merge", "rebind", "review",
	"serve", "shards", "timing", "translate", "validate", "version")

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	// A sensitive path: a credential store or key, as a whole path component (after /, =,
	// : or , too, so `--key=.aws/x` and a relative `.aws/credentials` count).
	sensitive  = regexp.MustCompile(`(^|[/=:,])(\.ssh|\.aws|\.gnupg|\.config/gcloud|\.config/gh|\.kube|\.docker|\.netrc|\.git-credentials|\.password-store|\.npmrc|\.pypirc)(/|$)|id_rsa|id_ed25519|id_ecdsa|id_dsa|\.credentials\.json|\.pem(\b|$)`)
	builtMap   = regexp.MustCompile(`/\.whydiff/[^\x00-\x1f]*\.html$`)
	ownAgent   = regexp.MustCompile(`^whydiff:`)
	scriptName = regexp.MustCompile(`^[A-Za-z0-9_-]+\.mjs$`)
)

// errType is what JS threw (path.resolve given a non-string cwd); the hook then defers.
var errType = errors.New("TypeError")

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

// cwdState is where the shell stands while the hook walks a chain: v is the event's cwd
// value (any JSON value, as Node handed it to path.resolve), moved by each cd that
// certainly ran; known is false once a cd went somewhere the hook cannot tell (cd, cd ~,
// cd $X, cd -) or may or may not have run.
type cwdState struct {
	v     any
	known bool
}

// abs resolves p against the state; ok=false when the cwd is unknown and p is relative.
func (c cwdState) abs(p string) (string, bool, error) {
	if strings.HasPrefix(p, "/") {
		return path.Clean(p), true, nil
	}
	if !c.known {
		return "", false, nil
	}
	r, err := resolve(c.v, p)
	return r, err == nil, err
}

func hasComponent(p, name string) bool {
	for _, part := range strings.Split(p, "/") {
		if part == name {
			return true
		}
	}
	return false
}

// tempLocation says whether an absolute, normalised path is somewhere the hook lets a
// redirect write: a .whydiff or scratchpad directory, or the system temp dirs.
func tempLocation(abs string) bool {
	dir := path.Dir(abs)
	if hasComponent(dir, ".whydiff") || hasComponent(dir, "scratchpad") {
		return true
	}
	return strings.HasPrefix(abs, "/tmp/") || strings.HasPrefix(abs, "/private/tmp/") || strings.HasPrefix(abs, "/var/folders/")
}

// isSensitive checks a value the shell will see.
func isSensitive(s string) bool { return sensitive.MatchString(s) }

// safeWrite decides whether a write redirect's target is a temp location.
func safeWrite(t word, cwd cwdState) (bool, error) {
	if !t.static() || hasControl(t.s) || t.s == "" {
		return false, nil
	}
	if t.s == "/dev/null" {
		return true, nil
	}
	if isSensitive(t.s) {
		return false, nil
	}
	p := t.s
	if !strings.HasPrefix(p, "/") && !cwd.known {
		// Where the shell stands is unknown, but a path that stays inside a .whydiff or
		// scratchpad dir of its own lands in one wherever that is.
		rel := path.Clean(p)
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return false, nil
		}
		return hasComponent(path.Dir(rel), ".whydiff") || hasComponent(path.Dir(rel), "scratchpad"), nil
	}
	abs, ok, err := cwd.abs(p)
	if err != nil || !ok {
		return false, err
	}
	if isSensitive(abs) {
		return false, nil
	}
	return tempLocation(abs), nil
}

// wordsSensitive checks every word a segment hands its command, globs expanded the way the
// shell will (so `~/.a*s/credentials` is caught by what it matches).
func wordsSensitive(ws []word, cwd cwdState) bool {
	for _, w := range ws {
		if isSensitive(w.s) || w.hasBrace() {
			return true // a brace expansion is not worth expanding by hand
		}
		if !w.hasGlob() {
			continue
		}
		pat := globPattern(w)
		if w.tilde() {
			home, err := os.UserHomeDir()
			if err != nil || !strings.HasPrefix(pat, "~/") {
				return true // ~user/…: not worth reasoning about
			}
			pat = home + pat[1:]
		}
		if !strings.HasPrefix(pat, "/") {
			base, ok := cwd.v.(string)
			if !cwd.known || !ok {
				continue // matched against an unknown dir: the pattern itself was checked
			}
			pat = filepath.Join(base, pat)
		}
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			if isSensitive(m) {
				return true
			}
		}
	}
	return false
}

// globPattern is the word as a filepath.Match pattern: quoted metacharacters escaped.
func globPattern(w word) string {
	var b strings.Builder
	for i := 0; i < len(w.s); i++ {
		c := w.s[i]
		if w.quoted[i] && strings.IndexByte(`*?[\`, c) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

func values(ws []word) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.s
	}
	return out
}

// coreOK decides one simple command (its words; redirects are checked by the caller).
func coreOK(ws []word, cwd cwdState, root string) (bool, error) {
	if len(ws) == 0 || !ws[0].static() {
		return false, nil
	}
	words := values(ws)
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	c := words[0]
	// The plugin's binary, by its exact path, with a subcommand it has — unless the plugin
	// itself sits where the model can write (then that "binary" may be anything).
	trusted := root != "" && !tempLocation(root+"/x")
	if trusted && c == root+"/bin/whydiff" {
		if !Commands[at(1)] {
			return false, nil
		}
		return pluginArgsOK(at(1), ws[2:], cwd)
	}
	switch {
	case c == "node":
		// The plugin's own script by its exact path: one name under scripts/, no ../.
		rest, ok := strings.CutPrefix(at(1), root+"/scripts/")
		if !trusted || !ok || !scriptName.MatchString(rest) || rest == "run.mjs" {
			return false, nil
		}
		return pluginArgsOK(strings.TrimSuffix(rest, ".mjs"), ws[2:], cwd)
	case c == "git":
		return gitOK(ws, cwd)
	case c == "gh":
		return at(1) == "pr" && (at(2) == "diff" || at(2) == "view"), nil
	case c == "mkdir":
		return mkdirOK(ws), nil
	case c == "open":
		return openOK(ws), nil
	case c == "cd":
		return true, nil // the cwd is tracked; redirect safety is enforced separately
	case c == "sed":
		return sedOK(ws), nil
	case c == "awk":
		return awkOK(ws), nil
	case c == "sort":
		return sortOK(ws), nil
	case c == "uniq":
		return uniqOK(ws), nil
	case c == "rg":
		return rgOK(ws), nil
	case c == "printf":
		return !strings.HasPrefix(at(1), "-v"), nil
	case readCmds[c]:
		return true, nil
	}
	return false, nil
}

// pluginArgsOK holds the plugin's own commands to the same write rule as a redirect:
// they write beside the map or journal they are given, and to --out. So --out, the map
// of assemble/serve/validate/translate and the journal dir of review must be in a temp
// location (in practice <repo>/.whydiff); --repo only ever writes <repo>/.whydiff.
func pluginArgsOK(cmd string, args []word, cwd cwdState) (bool, error) {
	for i, a := range args {
		var out word
		switch {
		case a.s == "--out":
			if i+1 >= len(args) {
				return false, nil
			}
			out = args[i+1]
		case strings.HasPrefix(a.s, "--out="):
			n := len("--out=")
			out = word{s: a.s[n:], quoted: a.quoted[n:], dollar: a.dollar}
		default:
			continue
		}
		if ok, err := safeWrite(out, cwd); err != nil || !ok {
			return false, err
		}
	}
	pos := args
	switch cmd {
	case "translate":
		if len(pos) > 0 {
			pos = pos[1:] // extract|apply
		}
	case "assemble", "serve", "validate", "review":
	default:
		return true, nil
	}
	// The commands take the first argument that does not start with -- as the path.
	for _, a := range pos {
		if strings.HasPrefix(a.s, "--") {
			continue
		}
		t := a
		if cmd == "review" { // a directory: what it writes lands inside it
			t = word{s: a.s + "/x", quoted: append(append([]bool{}, a.quoted...), false, false), dollar: a.dollar}
		}
		return safeWrite(t, cwd)
	}
	return true, nil // no path: the default is <cwd>/.whydiff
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
	segs, deferred := lex(trimmed)
	if deferred || len(segs) == 0 {
		return "", nil
	}
	cur := cwdState{v: cwd, known: true}
	if !truthy(cwd) {
		wd, err := processCwd()
		if err != nil {
			return "", err
		}
		cur.v = wd
	}
	cdSeen := false
	for _, seg := range segs {
		// After a cd, a ; or || means the next command may run whether or not the cd did.
		if cdSeen && (seg.sepBefore == ";" || seg.sepBefore == "||") {
			cur.known = false
		}
		if len(seg.words) == 0 {
			return "", nil // a bare redirect
		}
		if wordsSensitive(seg.words, cur) {
			return "", nil
		}
		ok, err := coreOK(seg.words, cur, root)
		if err != nil || !ok {
			return "", err
		}
		for _, r := range seg.redirs {
			if isSensitive(r.target.s) || hasControl(r.target.s) {
				return "", nil
			}
			if r.op == "<" {
				// An input redirect reads — except bash's /dev/tcp and /dev/udp, which
				// open a network connection.
				if c := path.Clean(r.target.s); strings.HasPrefix(c, "/dev/tcp/") || strings.HasPrefix(c, "/dev/udp/") || !r.target.static() && strings.Contains(r.target.s, "/dev/") {
					return "", nil
				}
				continue
			}
			ok, err := safeWrite(r.target, cur)
			if err != nil || !ok {
				return "", err
			}
		}
		if seg.words[0].s == "cd" {
			cdSeen = true
			var err error
			if cur, err = afterCd(seg, cur); err != nil {
				return "", err
			}
		}
	}
	return reasonBash, nil
}

// afterCd is where the shell stands after a cd segment. Only a cd that certainly ran and
// certainly succeeded before the next command moves the cwd: one reached by start, ; or
// && (not ||, which may skip it, nor |, which runs it in a subshell) and followed by &&
// or nothing. Any other cd, or one to a target the hook cannot read (none, ~, -, $X, a
// glob), makes the cwd unknown.
func afterCd(seg segment, cur cwdState) (cwdState, error) {
	certain := (seg.sepBefore == "" || seg.sepBefore == ";" || seg.sepBefore == "&&") &&
		(seg.sepAfter == "" || seg.sepAfter == "&&")
	if len(seg.words) != 2 || !certain {
		return cwdState{v: cur.v}, nil
	}
	t := seg.words[1]
	if !t.static() || t.s == "" || t.s == "-" || strings.HasPrefix(t.s, "-") || hasControl(t.s) {
		return cwdState{v: cur.v}, nil
	}
	if strings.HasPrefix(t.s, "/") {
		return cwdState{v: path.Clean(t.s), known: true}, nil
	}
	if !cur.known {
		return cur, nil
	}
	next, err := resolve(cur.v, t.s)
	if err != nil {
		return cur, err
	}
	return cwdState{v: next, known: true}, nil
}

// fileOK decides a Write/Edit path: absolute, no control character, and inside a .whydiff
// directory once normalised (so /r/.whydiff/../src/a.ts is src/a.ts).
func fileOK(p string) bool {
	if !strings.HasPrefix(p, "/") || hasControl(p) || isSensitive(p) {
		return false
	}
	return hasComponent(path.Dir(path.Clean(p)), ".whydiff")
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
		if fileOK(jsString(field(input, "file_path"))) {
			return reasonFile, nil
		}
	case "Task", "Agent": // Claude Code 2.1.x names the subagent tool Agent; older versions, Task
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
