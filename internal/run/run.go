// Package run is the standalone whydiff runner — produce a change map for a repo + range
// headlessly, with no interactive Claude Code session. It is the Go port of scripts/run.mjs.
//
//	whydiff run <repo> [<base..head>] [options]
//
// It drives `claude -p "/whydiff <range>"` in the repo (the plugin's approve hook lets the
// pipeline run non-interactively), then validates the produced map against the real diff
// and assembles the portable HTML. This is the headless core a desktop host or a CI job
// builds on.
//
// Options:
//
//	--plugin-dir <path>   where the whydiff plugin lives (default: $WHYDIFF_PLUGIN_ROOT, set by
//	                      the bin/whydiff launcher, else $CLAUDE_PLUGIN_ROOT, else the plugin
//	                      checkout the executable sits in)
//	--claude-cmd <cmd>    the claude binary (default: claude)
//	--timeout <ms>        kill the run after this long (default: 900000)
//	--full                generate every optional section up front
//	--sections <list>     generate only these optional sections up front (comma-separated
//	                      ids: story, standards, tests, stories). The core passes (Code map,
//	                      Diagrams, Ops) always run. Mutually exclusive with --full; omit both
//	                      for a core-only run.
//	--lang <code>         write the report in this language (BCP-47: en, ru, de…); default:
//	                      the skill's own rule (the conversation's language)
//	--progress-json       emit `@stage {"stage":…,"status":"start|done"}` lines on stderr
//	--no-assemble         skip producing the standalone review-map.html
//	--quiet               don't print per-step progress
//
// Exit 0 on a valid map; 1 on a run/validate failure; 2 on a usage error; 143 (130) when
// stopped by SIGTERM (SIGINT) — the claude run is stopped with it, not left running.
package run

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

// Steps are the pipeline steps run calls after claude: the other whydiff commands. They are
// injected so the runner does not depend on the command table (which depends on it).
type Steps struct {
	// Validate is `whydiff validate <args>`; its output goes to the process's stdout/stderr.
	Validate func(args []string) int
	// Assemble writes the portable <map>.html beside the map; its output is inherited.
	Assemble func(mapPath, repo string) error
	// TimingReport writes <repo>/.whydiff/timing-report.md, silently. Best effort.
	TimingReport func(repo string)
}

// Env is what the runner talks to.
type Env struct {
	Stdout, Stderr io.Writer
	Steps          Steps
	// Signals, when set, receives SIGTERM/SIGINT for the runner (the CLI wires
	// signal.Notify); nil means the runner installs its own handler.
	Signals chan os.Signal
}

var (
	valueOpts = map[string]bool{"--plugin-dir": true, "--claude-cmd": true, "--timeout": true, "--sections": true, "--lang": true}
	boolOpts  = map[string]bool{"--no-assemble": true, "--quiet": true, "--full": true, "--progress-json": true}
	// The optional passes a caller may ask for by id (core passes always run).
	optionalSections = []string{"story", "standards", "tests", "stories"}
	langRE           = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	// The merge step, in the old script form and the binary form the skill now uses.
	mergeRE = regexp.MustCompile(`\bmerge\.mjs\b|\bwhydiff"?\s+merge\b`)
	spaceRE = regexp.MustCompile("[" + jsstr.SpaceClass + "]+")
)

const usageLine = "usage: whydiff run <repo> [<base..head>] [--full | --sections <ids>] [--plugin-dir <path>] [--claude-cmd <cmd>] [--timeout <ms>] [--lang <code>] [--no-assemble] [--quiet]"

// exit carries a die(code, msg) out of the run.
type exit struct {
	code int
	msg  string
}

// Run executes one `whydiff run` invocation and returns its exit code.
func Run(args []string, env Env) (code int) {
	r := &runner{env: env}
	defer func() {
		if v := recover(); v != nil {
			e, ok := v.(exit)
			if !ok {
				panic(v)
			}
			fmt.Fprintln(env.Stderr, e.msg)
			if e.code == 2 {
				fmt.Fprintln(env.Stderr, usageLine)
			}
			code = e.code
		}
	}()
	return r.run(args)
}

type runner struct {
	env          Env
	quiet        bool
	progressJSON bool
}

func die(code int, msg string) { panic(exit{code, msg}) }

func (r *runner) log(s string) {
	if !r.quiet {
		fmt.Fprintln(r.env.Stderr, s)
	}
}

// stage is one structured progress line for a host UI (the desktop app renders a bar from
// these). Off by default so CLI output stays the human `· step` stream.
func (r *runner) stage(name, status string) {
	if !r.progressJSON {
		return
	}
	o := ojson.New()
	o.Set("stage", name)
	o.Set("status", status)
	b, _ := ojson.Marshal(o)
	fmt.Fprintf(r.env.Stderr, "@stage %s\n", b)
}

func (r *runner) run(argv []string) int {
	opts := map[string]string{}
	var positional []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case valueOpts[a]:
			if i+1 < len(argv) {
				i++
				opts[a] = argv[i]
			} else {
				opts[a] = ""
			}
		case boolOpts[a]:
			opts[a] = "1"
		case strings.HasPrefix(a, "--"):
			die(2, "unknown option "+a)
		default:
			positional = append(positional, a)
		}
	}

	// The optional sections requested up front, as a clean list of known ids. --full is the
	// shorthand for all of them; --sections names a subset.
	var sections []string
	if opts["--sections"] != "" {
		if opts["--full"] != "" {
			die(2, "--sections and --full are mutually exclusive")
		}
		var bad []string
		for _, s := range strings.Split(opts["--sections"], ",") {
			if s = jsstr.Trim(s); s == "" {
				continue
			}
			sections = append(sections, s)
			known := false
			for _, k := range optionalSections {
				known = known || k == s
			}
			if !known {
				bad = append(bad, s)
			}
		}
		if len(bad) > 0 {
			die(2, fmt.Sprintf("unknown section(s): %s (valid: %s)", strings.Join(bad, ", "), strings.Join(optionalSections, ", ")))
		}
	}

	// The report language, handed to the skill as the `lang:<code>` mode word. Anything
	// else is a usage error, not a silent default.
	lang := opts["--lang"]
	if lang != "" && !langRE.MatchString(lang) {
		die(2, fmt.Sprintf("--lang wants a language code such as en, ru or pt-BR (got \"%s\")", lang))
	}

	if len(positional) == 0 || positional[0] == "" {
		die(2, "a repo path is required")
	}
	repoAbs := core.Resolve(positional[0])
	if _, err := os.Stat(filepath.Join(repoAbs, ".git")); err != nil {
		die(2, "not a git repository: "+repoAbs)
	}
	// No range means the working tree vs HEAD (staged + unstaged + untracked) — the same
	// default `/whydiff` uses. A range ("HEAD~3", "main..feat", a SHA) is passed through.
	rng := ""
	if len(positional) > 1 {
		rng = positional[1]
	}
	pluginDir := opts["--plugin-dir"]
	if pluginDir == "" {
		pluginDir = defaultPluginDir()
		if pluginDir == "" {
			die(2, "--plugin-dir is required: no whydiff plugin found (set by the bin/whydiff launcher, or CLAUDE_PLUGIN_ROOT)")
		}
	}
	pluginDir = core.Resolve(pluginDir)
	claudeCmd := opts["--claude-cmd"]
	if claudeCmd == "" {
		claudeCmd = "claude"
	}
	timeout := 900000.0
	if t := opts["--timeout"]; t != "" {
		timeout = core.ParseNumber(t)
	}
	r.quiet = opts["--quiet"] != ""
	r.progressJSON = opts["--progress-json"] != ""

	label := rng
	if label == "" {
		label = "working tree"
	}
	r.log(fmt.Sprintf("whydiff: %s in %s", label, repoAbs))
	// An empty diff is decided here, by git, before a model run is paid for.
	m, err := core.CollectManifest(repoAbs, rng)
	if err != nil {
		die(1, "whydiff run failed: "+err.Error())
	}
	if len(m.Rows) == 0 {
		die(1, core.NothingToReview(repoAbs, rng))
	}

	// A map from an earlier run may sit in .whydiff; only one this run writes counts.
	mapPath := filepath.Join(repoAbs, ".whydiff", "review-map.json")
	mtime := func() time.Time {
		if st, err := os.Stat(mapPath); err == nil {
			return st.ModTime()
		}
		return time.Time{}
	}
	before := mtime()
	want := ""
	if opts["--full"] != "" {
		want = " full"
	} else if len(sections) > 0 {
		want = " sections:" + strings.Join(sections, ",")
	}
	prompt := "/whydiff"
	if rng != "" {
		prompt += " " + rng
	}
	prompt += want
	if lang != "" {
		prompt += " lang:" + lang
	}
	// `headless`: this runner (and the desktop app through it) delivers the map, so the
	// skill must stop once it is written. Without it the skill serves — and claude -p then
	// blocks on a server that never exits until the shell's 10-min timeout.
	prompt += " headless"
	if err := r.pipeline(claudeCmd, prompt, pluginDir, repoAbs, timeout); err != nil {
		var e exit
		if errors.As(err, &e) {
			die(e.code, e.msg)
		}
		die(1, "whydiff run failed: "+err.Error())
	}

	if _, err := os.Stat(mapPath); err != nil {
		die(1, "the run finished but produced no .whydiff/review-map.json")
	}
	if !mtime().After(before) {
		die(1, "the run finished but did not write a new .whydiff/review-map.json (the one there is from an earlier run)")
	}

	// Prove the map matches the real diff, not just that it is well-formed. The pipeline
	// validates internally too; re-checking here is the runner's contract.
	vargs := []string{mapPath, "--repo", repoAbs}
	if rng != "" {
		vargs = append(vargs, "--ref", rng)
	}
	if code := r.env.Steps.Validate(vargs); code != 0 {
		die(1, "whydiff run failed: Command failed: whydiff validate "+strings.Join(vargs, " "))
	}

	// The portable, shareable artifact (mermaid inlined) — what a host would hand on.
	if opts["--no-assemble"] == "" {
		r.stage("assemble", "start")
		if err := r.env.Steps.Assemble(mapPath, repoAbs); err != nil {
			die(1, "whydiff run failed: "+err.Error())
		}
		r.stage("assemble", "done")
	}

	// A headless skill stops before its own report step, so write the timing summary here.
	// Best effort: measurement must never fail a run that produced a good map.
	if _, err := os.Stat(filepath.Join(repoAbs, ".whydiff", "timing.jsonl")); err == nil && r.env.Steps.TimingReport != nil {
		func() {
			defer func() { recover() }()
			r.env.Steps.TimingReport(repoAbs)
		}()
	}

	raw, err := os.ReadFile(mapPath)
	if err != nil {
		die(1, "whydiff run failed: "+core.NodeFSError(err, mapPath))
	}
	mv, err := core.ParseJSON(raw)
	if err != nil {
		die(1, "whydiff run failed: "+err.Error())
	}
	html := strings.TrimSuffix(mapPath, ".json") + ".html"
	fmt.Fprintf(r.env.Stdout, "OK: %d files, %s groups, %s diagrams\n", keyCount(core.Or(core.Prop(mv, "files"), ojson.New())),
		core.ToString(core.Prop(core.Or(core.Prop(mv, "groups"), []any{}), "length")),
		core.ToString(core.Prop(core.Or(core.Prop(mv, "diagrams"), []any{}), "length")))
	fmt.Fprintf(r.env.Stdout, "  map  %s\n", mapPath)
	if opts["--no-assemble"] == "" {
		fmt.Fprintf(r.env.Stdout, "  html %s\n", html)
	}
	return 0
}

// keyCount is Object.keys(v).length.
func keyCount(v any) int {
	switch x := v.(type) {
	case *ojson.Object:
		return x.Len()
	case []any:
		return len(x)
	case string:
		return jsstr.Len(x)
	}
	return 0
}

// defaultPluginDir is where the plugin is when --plugin-dir is not given: the launcher's
// root (it exports WHYDIFF_PLUGIN_ROOT), Claude Code's CLAUDE_PLUGIN_ROOT, or a plugin
// checkout holding the executable (bin/whydiff-local of a development checkout).
func defaultPluginDir() string {
	for _, k := range []string{"WHYDIFF_PLUGIN_ROOT", "CLAUDE_PLUGIN_ROOT"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	for d := filepath.Dir(exe); ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".claude-plugin", "plugin.json")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// jsRound is Math.round.
func jsRound(x float64) float64 { return math.Floor(x + 0.5) }

// pipeline drives the run through `claude -p`, streaming JSON so the user sees which pass
// is running rather than a silent wait on something that spends money. The plugin's own
// hook is what makes the pipeline's tool calls run without a prompt; nothing here bypasses
// permissions.
func (r *runner) pipeline(claudeCmd, prompt, pluginDir, repo string, timeoutMs float64) error {
	cmd := exec.Command(claudeCmd, "-p", prompt, "--plugin-dir", pluginDir, "--output-format", "stream-json", "--verbose")
	cmd.Dir = repo
	setGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	startErr := cmd.Start()
	r.stage("prepare", "start")
	if startErr != nil {
		return fmt.Errorf("%s failed to start: %s (is Claude Code installed?)", claudeCmd, spawnError(claudeCmd, startErr))
	}

	// setTimeout's delay: NaN, below 1 or above 2^31-1 ms fire at once (1 ms).
	delay := timeoutMs
	if delay != delay || delay < 1 || delay > 2147483647 {
		delay = 1
	}
	timer := time.NewTimer(time.Duration(delay * float64(time.Millisecond)))
	defer timer.Stop()

	sigs := r.env.Signals
	if sigs == nil {
		sigs = make(chan os.Signal, 2)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
		defer signal.Stop(sigs)
	}

	type outcome struct {
		result  *string
		isError bool
		werr    error
	}
	done := make(chan outcome, 1)
	go func() {
		var o outcome
		// Preparation (gather + reading the diff) runs before the first pass is spawned;
		// close it out when the first agent Task appears. inflight maps a tool_use id to the
		// stage it started, so its tool_result closes that stage.
		prepareDone := false
		inflight := map[string]string{}
		br := bufio.NewReader(stdout)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				break // a last line without its newline is not an event (as in Node)
			}
			line = strings.TrimSuffix(line, "\n")
			if jsstr.Trim(line) == "" {
				continue
			}
			j, perr := core.ParseJSON([]byte(line))
			if perr != nil {
				continue
			}
			switch core.Prop(j, "type") {
			case "assistant":
				content, _ := core.Or(core.Prop(core.Prop(j, "message"), "content"), []any{}).([]any)
				for _, c := range content {
					if core.Prop(c, "type") != "tool_use" {
						continue
					}
					in := core.Prop(c, "input")
					hint := core.Or(core.Or(core.Or(core.Or(core.Prop(in, "subagent_type"), core.Prop(in, "description")), core.Prop(in, "command")), core.Prop(in, "file_path")), "")
					name := core.ToString(core.Prop(c, "name"))
					msg := "  · " + name
					if core.Truthy(hint) {
						h := spaceRE.ReplaceAllString(core.ToString(hint), " ")
						msg += " " + jsstr.Slice(h, 0, 70)
					}
					r.log(msg)
					// A pass (a Task subagent) or the merge step — the stages a host UI shows.
					st := ""
					if name == "Task" || name == "Agent" { // Agent in Claude Code 2.1.x, Task before
						st = strings.TrimPrefix(core.ToString(core.Or(core.Prop(in, "subagent_type"), "analyze")), "whydiff:")
					} else if name == "Bash" && mergeRE.MatchString(core.ToString(core.Or(core.Prop(in, "command"), ""))) {
						st = "merge"
					}
					if st != "" {
						if !prepareDone {
							r.stage("prepare", "done")
							prepareDone = true
						}
						r.stage(st, "start")
						if id := core.Prop(c, "id"); core.Truthy(id) {
							inflight[core.ToString(id)] = st
						}
					}
				}
			case "user":
				// Tool results close the stage that opened them (agents run in parallel, so
				// several can be in flight at once).
				content, _ := core.Or(core.Prop(core.Prop(j, "message"), "content"), []any{}).([]any)
				for _, c := range content {
					if core.Prop(c, "type") != "tool_result" {
						continue
					}
					id := core.ToString(core.Prop(c, "tool_use_id"))
					if st, ok := inflight[id]; ok {
						r.stage(st, "done")
						delete(inflight, id)
					}
				}
			case "result":
				res := core.Prop(j, "result")
				s := ""
				if !core.Nullish(res) {
					s = core.ToString(res)
				}
				o.result = &s
				o.isError = core.Truthy(core.Prop(j, "is_error")) || core.Prop(j, "subtype") != "success"
			}
		}
		o.werr = cmd.Wait()
		done <- o
	}()

	var o outcome
	select {
	case o = <-done:
	case <-timer.C:
		killGroup(cmd)
		return fmt.Errorf("timed out after %ss", core.NumberToString(jsRound(timeoutMs/1000)))
	case s := <-sigs:
		// Stopped by the host (the desktop app's Cancel) or Ctrl-C: stop the claude run with
		// us rather than leave it spending tokens, then exit with the signal's code.
		termGroup(cmd)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			killGroup(cmd)
		}
		code := 143
		if s == syscall.SIGINT {
			code = 130
		}
		return exit{code, "whydiff run cancelled"}
	}
	werr := o.werr
	code := "0"
	if werr != nil {
		var ee *exec.ExitError
		if errors.As(werr, &ee) && ee.ExitCode() >= 0 {
			code = fmt.Sprint(ee.ExitCode())
		} else {
			code = "null" // killed by a signal
		}
	}
	if code != "0" || o.isError {
		msg := "the run failed"
		if o.result != nil && *o.result != "" {
			msg += ": " + jsstr.Slice(*o.result, 0, 300)
		} else {
			msg += " (exit " + code + ")"
		}
		if e := errBuf.String(); e != "" {
			msg += " — " + jsstr.Slice(e, 0, 200)
		}
		return errors.New(msg)
	}
	return nil
}

func (e exit) Error() string { return e.msg }

// spawnError is Node's message for a child that could not start: "spawn <cmd> ENOENT".
func spawnError(cmd string, err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return "spawn " + cmd + " ENOENT"
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EACCES):
		return "spawn " + cmd + " EACCES"
	}
	return err.Error()
}
