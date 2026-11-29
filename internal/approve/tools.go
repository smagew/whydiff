package approve

import (
	"os"
	"path"
	"strings"
)

// The per-tool checks: for every tool with a flag that writes or runs a program, the hook
// allows only flags it knows to be safe (an allowlist), never "everything but the bad
// ones". A flag it does not know defers to the normal prompt — the cost of a too-short
// list is a prompt, the cost of a too-short denylist is a hole.

func anyDynamic(ws []word) bool {
	for _, w := range ws {
		if !w.static() {
			return true
		}
	}
	return false
}

// ── git ────────────────────────────────────────────────────────────────────────

var gitRead = set("diff", "log", "show", "ls-files", "status", "rev-parse")

// Global options before the subcommand. -c, --config-env, --exec-path, --git-dir,
// --work-tree, --namespace are absent: each can make git run a program or read a
// repository the model prepared.
var gitGlobal = set("--no-pager", "-P", "--no-optional-locks", "--literal-pathspecs",
	"--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-replace-objects", "--no-advice")

// Long options of diff/log/show (diff options + revision walking + formatting). Absent on
// purpose: --output (writes a file), --ext-diff and --textconv (run configured drivers),
// --show-signature (runs gpg).
var gitDiffLong = set(
	// diff output
	"patch", "no-patch", "unified", "output-indicator-new", "output-indicator-old", "output-indicator-context",
	"raw", "patch-with-raw", "indent-heuristic", "no-indent-heuristic", "minimal", "patience", "histogram",
	"anchored", "diff-algorithm", "stat", "stat-width", "stat-name-width", "stat-graph-width", "stat-count",
	"compact-summary", "numstat", "shortstat", "dirstat", "cumulative", "dirstat-by-file", "summary",
	"patch-with-stat", "name-only", "name-status", "submodule", "color", "no-color", "color-moved",
	"no-color-moved", "color-moved-ws", "no-color-moved-ws", "word-diff", "word-diff-regex", "color-words",
	"no-renames", "renames", "rename-empty", "no-rename-empty", "check", "ws-error-highlight", "full-index",
	"binary", "abbrev", "no-abbrev", "break-rewrites", "find-renames", "find-copies", "find-copies-harder",
	"irreversible-delete", "diff-filter", "find-object", "pickaxe-all", "pickaxe-regex", "skip-to", "rotate-to",
	"relative", "no-relative", "text", "ignore-cr-at-eol", "ignore-space-at-eol", "ignore-space-change",
	"ignore-all-space", "ignore-blank-lines", "ignore-matching-lines", "inter-hunk-context", "function-context",
	"no-function-context", "exit-code", "quiet", "no-ext-diff", "no-textconv", "ignore-submodules",
	"src-prefix", "dst-prefix", "no-prefix", "default-prefix", "line-prefix", "ita-invisible-in-index",
	"ita-visible-in-index", "cached", "staged", "merge-base", "no-index", "base", "ours", "theirs",
	"combined-all-paths", "cc", "dd", "remerge-diff", "diff-merges", "no-diff-merges", "full-diff",
	// commit formatting
	"oneline", "pretty", "format", "abbrev-commit", "no-abbrev-commit", "encoding", "expand-tabs",
	"no-expand-tabs", "notes", "no-notes", "show-notes", "standard-notes", "no-standard-notes",
	"show-notes-by-default", "relative-date", "date", "parents", "children", "left-right", "graph",
	"show-linear-break", "decorate", "no-decorate", "decorate-refs", "decorate-refs-exclude",
	"clear-decorations", "source", "mailmap", "no-mailmap", "use-mailmap", "no-use-mailmap", "log-size",
	// revision walking
	"follow", "no-follow", "max-count", "skip", "since", "after", "since-as-filter", "until", "before",
	"max-age", "min-age", "author", "committer", "grep-reflog", "grep", "all-match", "invert-grep",
	"regexp-ignore-case", "basic-regexp", "extended-regexp", "fixed-strings", "perl-regexp", "remove-empty",
	"merges", "no-merges", "min-parents", "max-parents", "no-min-parents", "no-max-parents", "first-parent",
	"exclude-first-parent-only", "not", "all", "branches", "tags", "remotes", "glob", "exclude",
	"exclude-hidden", "reflog", "alternate-refs", "single-worktree", "ignore-missing", "bisect", "stdin",
	"cherry-mark", "cherry-pick", "left-only", "right-only", "cherry", "walk-reflogs", "merge", "boundary",
	"simplify-by-decoration", "show-pulls", "full-history", "dense", "sparse", "simplify-merges",
	"ancestry-path", "date-order", "author-date-order", "topo-order", "reverse", "no-walk", "do-walk",
	"count", "in-commit-order",
)

var gitStatusLong = set("short", "branch", "show-stash", "porcelain", "long", "verbose", "untracked-files",
	"ignore-submodules", "ignored", "null", "column", "no-column", "ahead-behind", "no-ahead-behind",
	"renames", "no-renames", "find-renames")

var gitLsFilesLong = set("cached", "deleted", "modified", "others", "ignored", "stage", "unmerged", "killed",
	"directory", "no-empty-directory", "eol", "exclude", "exclude-from", "exclude-per-directory",
	"exclude-standard", "error-unmatch", "with-tree", "full-name", "recurse-submodules", "abbrev", "debug",
	"deduplicate", "sparse", "format", "resolve-undo", "null")

func gitOK(ws []word, cwd cwdState) (bool, error) {
	dir, known := "", false
	if s, ok := cwd.v.(string); ok && cwd.known {
		dir, known = s, true
	}
	i := 1
	for ; i < len(ws); i++ {
		w := ws[i]
		if !w.static() {
			return false, nil
		}
		if w.s == "-C" {
			if i+1 >= len(ws) || !ws[i+1].static() || hasControl(ws[i+1].s) {
				return false, nil
			}
			i++
			switch t := ws[i].s; {
			case t == "":
			case strings.HasPrefix(t, "/"):
				dir, known = path.Clean(t), true
			case known:
				dir = path.Join(dir, t)
			}
			continue
		}
		if strings.HasPrefix(w.s, "-") {
			if !gitGlobal[w.s] {
				return false, nil
			}
			continue
		}
		break
	}
	if i >= len(ws) || !gitRead[ws[i].s] {
		return false, nil
	}
	sub := ws[i].s
	for _, w := range ws[i+1:] {
		if w.s == "--" {
			break // the rest are paths
		}
		if !w.static() {
			return false, nil
		}
		if !strings.HasPrefix(w.s, "--") {
			continue // a revision, a path, or short options (none of which writes or runs)
		}
		name, _, _ := strings.Cut(w.s[2:], "=")
		var ok bool
		switch sub {
		case "rev-parse":
			ok = true // every rev-parse option only prints
		case "status":
			ok = gitStatusLong[name]
		case "ls-files":
			ok = gitLsFilesLong[name]
		default:
			ok = gitDiffLong[name]
		}
		if !ok {
			return false, nil
		}
	}
	// Where git runs decides which repository config it reads, and a config can name a
	// program (core.pager, core.fsmonitor, diff.external, a textconv driver).
	if !known {
		return false, nil
	}
	return !writableRepo(dir), nil
}

// writableRepo finds the repository git would use from dir (walking up like git's
// discovery: a .git entry, or a bare repository's HEAD + objects/ + refs/) and reports
// whether it sits where the model can write files (a temp location or a .whydiff dir).
// No repository at all: git just fails, nothing to fear.
func writableRepo(dir string) bool {
	for d := path.Clean(dir); ; d = path.Dir(d) {
		_, gitErr := os.Lstat(path.Join(d, ".git"))
		if gitErr == nil || isBare(d) {
			return tempLocation(d + "/x")
		}
		if d == "/" || d == "." {
			return false
		}
	}
}

func isBare(d string) bool {
	h, err := os.Stat(path.Join(d, "HEAD"))
	if err != nil || h.IsDir() {
		return false
	}
	for _, sub := range []string{"objects", "refs"} {
		if st, err := os.Stat(path.Join(d, sub)); err != nil || !st.IsDir() {
			return false
		}
	}
	return true
}

// ── mkdir / open ───────────────────────────────────────────────────────────────

// mkdirOK: mkdir [-p|-v] of .whydiff directories (or dirs inside one) only, and none
// that creates a .git directory on the way.
func mkdirOK(ws []word) bool {
	n := 0
	for _, w := range ws[1:] {
		if !w.static() || hasControl(w.s) || w.s == "" {
			return false
		}
		switch w.s {
		case "-p", "-v", "-pv", "-vp", "--parents", "--verbose":
			continue
		}
		if strings.HasPrefix(w.s, "-") {
			return false
		}
		p := path.Clean(w.s)
		if !hasComponent(p, ".whydiff") || hasComponent(p, ".git") {
			return false
		}
		n++
	}
	return n > 0
}

// openOK: `open <path>/.whydiff/<name>.html` and nothing else — one argument, a file path
// (no flag, no URL, no application), normalised.
func openOK(ws []word) bool {
	if len(ws) != 2 || !ws[1].static() || hasControl(ws[1].s) {
		return false
	}
	p := ws[1].s
	if strings.HasPrefix(p, "-") || strings.Contains(p, "://") {
		return false
	}
	return builtMap.MatchString(path.Clean(p))
}

// ── sort / uniq / rg ───────────────────────────────────────────────────────────

var sortLong = set("ignore-leading-blanks", "dictionary-order", "ignore-case", "general-numeric-sort",
	"ignore-nonprinting", "month-sort", "human-numeric-sort", "numeric-sort", "random-sort", "reverse",
	"version-sort", "check", "merge", "stable", "unique", "zero-terminated", "key", "field-separator",
	"buffer-size", "parallel", "debug", "sort", "files0-from", "random-source")

// sortOK: no -o/--output (writes), -T (writes temp files there), --compress-program (runs).
func sortOK(ws []word) bool {
	if anyDynamic(ws) {
		return false
	}
	for i := 1; i < len(ws); i++ {
		s := ws[i].s
		if s == "--" {
			return true
		}
		if strings.HasPrefix(s, "--") {
			name, _, _ := strings.Cut(s[2:], "=")
			if !sortLong[name] {
				return false
			}
			continue
		}
		if !strings.HasPrefix(s, "-") || s == "-" {
			continue
		}
		for j := 1; j < len(s); j++ {
			c := s[j]
			if strings.IndexByte("bdfghiMnRrVcCmsuz", c) >= 0 {
				continue
			}
			if strings.IndexByte("ktS", c) >= 0 {
				if j == len(s)-1 {
					i++ // the value is the next word
				}
				break
			}
			return false // o, T and anything unknown
		}
	}
	return true
}

// uniqOK: uniq [INPUT [OUTPUT]] writes its second operand, so at most one operand.
func uniqOK(ws []word) bool {
	if anyDynamic(ws) {
		return false
	}
	operands := 0
	opts := true
	for i := 1; i < len(ws); i++ {
		s := ws[i].s
		switch {
		case opts && s == "--":
			opts = false
		case opts && strings.HasPrefix(s, "--"):
			name, _, _ := strings.Cut(s[2:], "=")
			switch name {
			case "count", "repeated", "all-repeated", "unique", "ignore-case", "zero-terminated", "group",
				"skip-fields", "skip-chars", "check-chars":
			default:
				return false
			}
		case opts && strings.HasPrefix(s, "-") && s != "-":
			for j := 1; j < len(s); j++ {
				c := s[j]
				if strings.IndexByte("cdDuiz", c) >= 0 {
					continue
				}
				if strings.IndexByte("fsw", c) >= 0 {
					if j == len(s)-1 {
						i++
					}
					break
				}
				return false
			}
		default:
			operands++
		}
	}
	return operands <= 1
}

// rgOK: no --pre (runs a preprocessor per file) or --hostname-bin (runs a program).
func rgOK(ws []word) bool {
	if anyDynamic(ws) {
		return false
	}
	for _, w := range ws[1:] {
		if w.s == "--" {
			break
		}
		name, _, _ := strings.Cut(w.s, "=")
		if name == "--pre" || name == "--hostname-bin" {
			return false
		}
	}
	return true
}
