package serve

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
)

// Read-only by construction: this server answers and plans, it never edits. The allowlist
// is what makes that a property of the process rather than a promise in a prompt — anything
// else the model reaches for is refused, and in print mode there is nobody to ask for
// permission.
const readOnlyTools = "Read,Grep,Glob"

// An allowlist only pre-approves; it does not take anything away — a first live run showed
// the "read-only" answer path happily shelling out to ls and grep. What makes read-only a
// property of the process is the deny list: the editing tools, the shell, and subagents
// (which would otherwise be the way around it).
const denyWrites = "Edit,Write,NotebookEdit,Bash,Task,Agent"

// Only the worker gets these, and only inside a throwaway worktree: editing is the job there,
// and the shell is what lets it run the test its criterion names.
const writeTools = "Read,Grep,Glob,Edit,Write,Bash"

// event is one thing the CLI reported while it worked: {kind:'step'|'delta'|'text', text}.
type event struct{ Kind, Text string }

func (e event) obj() *review.Obj { return review.NewObj("kind", e.Kind, "text", e.Text) }

type runOpts struct {
	cwd     string
	tools   string
	noDeny  bool // the worker: no deny list at all
	timeout time.Duration
	model   string
}

// stepText is a one-line summary of what the model is doing, so the wait shows progress
// instead of a spinner. Tool inputs are trimmed to the one field worth reading.
func (s *Server) stepText(name string, input any) string {
	rel := func(p any) string {
		return strings.Replace(str(or(p, "")), s.repo+"/", "", 1)
	}
	switch name {
	case "Read":
		return "read " + rel(get(input, "file_path"))
	case "Grep":
		t := "grep " + str(or(get(input, "pattern"), ""))
		if p := get(input, "path"); truthy(p) {
			t += " in " + rel(p)
		}
		return t
	case "Glob":
		return "glob " + str(or(get(input, "pattern"), ""))
	case "Bash":
		return "run " + jsstr.Slice(str(or(get(input, "command"), "")), 0, 80)
	}
	return name
}

// run spawns `claude -p` and streams its own event log, so the page can show the work in
// progress and then collapse it. on receives each event as it is read. The prompt is passed
// as an argv entry — exec runs the program directly, never through a shell.
func (s *Server) run(prompt string, on func(event), o runOpts) (string, error) {
	if o.cwd == "" {
		o.cwd = s.repo
	}
	if o.tools == "" {
		o.tools = readOnlyTools
	}
	if o.timeout == 0 {
		o.timeout = s.timeout
	}
	argv := []string{"-p", prompt}
	if o.model != "" {
		argv = append(argv, "--model", o.model)
	}
	argv = append(argv, "--allowedTools", o.tools)
	if !o.noDeny {
		argv = append(argv, "--disallowedTools", denyWrites)
	}
	argv = append(argv, "--output-format", "stream-json", "--include-partial-messages", "--verbose")
	cmd := exec.Command(s.claudeCmd, argv...)
	cmd.Dir = o.cwd
	// stdin closed: the CLI otherwise waits 3s for piped input on every ask.
	cmd.Stdin = nil
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s failed to start: %s", s.claudeCmd, spawnMessage(s.claudeCmd, err))
	}

	var mu sync.Mutex
	final, lastText := "", ""
	// Events read after run returned (a timed-out process still flushing) go nowhere: the
	// caller has already answered the request.
	returned := false
	defer func() { mu.Lock(); returned = true; mu.Unlock() }()
	deliver := on
	on = func(e event) {
		mu.Lock()
		gone := returned
		mu.Unlock()
		if !gone {
			deliver(e)
		}
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		r := bufio.NewReaderSize(stdout, 1<<16)
		for {
			// Only complete lines are read, as the Node split on '\n' kept the tail for later:
			// a last line with no newline is never parsed.
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSuffix(line, "\n")
			if jsstr.Trim(line) == "" {
				continue
			}
			j, perr := review.Parse([]byte(line))
			if perr != nil {
				continue
			}
			switch typ := get(j, "type"); {
			case strictEq(typ, "assistant"):
				content, _ := or(get(get(j, "message"), "content"), []any{}).([]any)
				for _, c := range content {
					switch {
					case strictEq(get(c, "type"), "tool_use"):
						in := get(c, "input")
						if nullish(in) {
							in = review.NewObj()
						}
						on(event{"step", s.stepText(str(get(c, "name")), in)})
					case strictEq(get(c, "type"), "text"):
						// Interim prose ("I'll read the file") is part of the trace, not the
						// answer — the final answer is the `result` field below.
						if t, ok := get(c, "text").(string); ok && jsstr.Trim(t) != "" {
							mu.Lock()
							lastText = jsstr.Trim(t)
							lt := lastText
							mu.Unlock()
							on(event{"text", lt})
						}
					}
				}
			case strictEq(typ, "stream_event"):
				ev := get(j, "event")
				if strictEq(get(ev, "type"), "content_block_delta") && strictEq(get(get(ev, "delta"), "type"), "text_delta") {
					on(event{"delta", str(get(get(ev, "delta"), "text"))})
				}
			case strictEq(typ, "result"):
				res := get(j, "result")
				if nullish(res) {
					res = ""
				}
				mu.Lock()
				final = jsstr.Trim(str(res))
				mu.Unlock()
			}
		}
	}()
	waited := make(chan error, 1)
	go func() {
		<-readDone
		waited <- cmd.Wait()
	}()
	timer := time.NewTimer(o.timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		cmd.Process.Kill()
		return "", fmt.Errorf("timed out after %ss", core.NumberToString(core.Round(o.timeout.Seconds())))
	case werr := <-waited:
		mu.Lock()
		answer := final
		if answer == "" {
			answer = lastText
		}
		mu.Unlock()
		if answer == "" {
			msg := fmt.Sprintf("%s exited %s with no answer", s.claudeCmd, exitCode(werr))
			if e := errBuf.String(); e != "" {
				msg += " — " + jsstr.Slice(e, 0, 400)
			}
			return "", errors.New(msg)
		}
		return answer, nil
	}
}

// exitCode is what Node's 'close' event reports: the exit code, or null when a signal ended
// the process.
func exitCode(err error) string {
	if err == nil {
		return "0"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if c := ee.ExitCode(); c >= 0 {
			return fmt.Sprint(c)
		}
		return "null"
	}
	return "null"
}

// spawnMessage is Node's spawn error message ("spawn claude ENOENT") for a program that could
// not be started.
func spawnMessage(cmd string, err error) string {
	if errors.Is(err, exec.ErrNotFound) || strings.Contains(err.Error(), "no such file") {
		return "spawn " + cmd + " ENOENT"
	}
	if strings.Contains(err.Error(), "permission denied") {
		return "spawn " + cmd + " EACCES"
	}
	return err.Error()
}
