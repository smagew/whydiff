package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/golden"
	"github.com/smagew/whydiff/internal/ojson"
)

// The deterministic commands (gather, manifest, shards, validate, timing, merge) are held to
// internal/core/testdata/scenarios.json: each scenario's steps (build a repo, run a command)
// and what the command printed and wrote. The outputs were captured from the Node scripts
// (scripts/gather.mjs, manifest.mjs, shards.mjs, validate.mjs, timing.mjs, merge.mjs) before
// their removal; they are now the Go binary's regression baseline. The binary replays the steps
// and must produce the same exit code, stdout, stderr and files. After a deliberate change,
// `WHYDIFF_UPDATE_GOLDEN=1 go test ./cmd/whydiff` rewrites the outputs that differ (see
// internal/golden).

type coreStep struct {
	Write     string   `json:"write"`
	B64       string   `json:"b64"`
	Rm        string   `json:"rm"`
	Mv        []string `json:"mv"`
	Git       []string `json:"git"`
	GitDiffTo string   `json:"gitDiffTo"`
	Args      []string `json:"args"`
	Run       string   `json:"run"`
	Capture   []string `json:"capture"`
	Out       *coreOut `json:"out"`
}

type coreOut struct {
	Code   int                `json:"code"`
	Stdout string             `json:"stdout"`
	Stderr string             `json:"stderr"`
	Files  map[string]*string `json:"files"`
}

var (
	coreBinOnce sync.Once
	coreBin     string
	coreBinErr  error
)

// coreBinary builds this command once per test run.
func coreBinary(t *testing.T) string {
	t.Helper()
	coreBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "whydiff-bin-")
		if err != nil {
			coreBinErr = err
			return
		}
		coreBin = filepath.Join(dir, "whydiff")
		out, err := exec.Command("go", "build", "-o", coreBin, ".").CombinedOutput()
		if err != nil {
			coreBinErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if coreBinErr != nil {
		t.Fatal(coreBinErr)
	}
	return coreBin
}

func coreScenarios(t *testing.T) map[string][]coreStep {
	t.Helper()
	b, err := os.ReadFile("../../internal/core/testdata/scenarios.json")
	if err != nil {
		t.Fatal(err)
	}
	var s map[string][]coreStep
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// coreEnv is the environment both Node and Go ran under: one locale (it sets the manifest's
// collation order) and no user git config.
func coreEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "LANG", "LC_ALL", "LC_MESSAGES", "HOME", "GIT_CONFIG_NOSYSTEM":
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8", "GIT_CONFIG_NOSYSTEM=1", "HOME="+os.TempDir())
}

// replayCore runs a scenario's steps with the Go binary and returns each run step's output, in
// order. The repo directory gets a unique base name so <REPONAME> normalisation is safe.
func replayCore(t *testing.T, steps []coreStep) []*coreOut {
	t.Helper()
	bin := coreBinary(t)
	repo, err := os.MkdirTemp("", "whydiff-golden-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(repo) })
	env := coreEnv()
	norm := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, repo, "<REPO>"), filepath.Base(repo), "<REPONAME>")
	}
	gitRun := func(args ...string) []byte {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	var outs []*coreOut
	for _, st := range steps {
		switch {
		case st.GitDiffTo != "":
			os.WriteFile(filepath.Join(repo, st.GitDiffTo), gitRun(st.Args...), 0o666)
		case st.Write != "":
			p := filepath.Join(repo, st.Write)
			os.MkdirAll(filepath.Dir(p), 0o777)
			b, _ := base64.StdEncoding.DecodeString(st.B64)
			if err := os.WriteFile(p, b, 0o666); err != nil {
				t.Fatal(err)
			}
		case st.Rm != "":
			os.RemoveAll(filepath.Join(repo, st.Rm))
		case len(st.Mv) == 2:
			os.MkdirAll(filepath.Dir(filepath.Join(repo, st.Mv[1])), 0o777)
			if err := os.Rename(filepath.Join(repo, st.Mv[0]), filepath.Join(repo, st.Mv[1])); err != nil {
				t.Fatal(err)
			}
		case len(st.Git) > 0:
			gitRun(st.Git...)
		case st.Run != "":
			args := []string{st.Run}
			for _, a := range st.Args {
				args = append(args, strings.ReplaceAll(a, "<REPO>", repo))
			}
			cmd := exec.Command(bin, args...)
			cmd.Env, cmd.Dir = env, repo
			var so, se bytes.Buffer
			cmd.Stdout, cmd.Stderr = &so, &se
			err := cmd.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			out := &coreOut{Code: code, Stdout: norm(so.String()), Stderr: norm(se.String()), Files: map[string]*string{}}
			for _, c := range st.Capture {
				b, err := os.ReadFile(filepath.Join(repo, c))
				if err != nil {
					out.Files[c] = nil
					continue
				}
				s := core.DecodeUTF8(b) // the capture read files as text: readFileSync(p, 'utf8')
				if strings.HasSuffix(c, ".jsonl") {
					s = coreStripT(t, s)
				}
				s = norm(s)
				out.Files[c] = &s
			}
			outs = append(outs, out)
		}
	}
	return outs
}

// coreStripT drops the wall-clock stamp from timing.jsonl lines, as the capture did.
func coreStripT(t *testing.T, s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l == "" {
			continue
		}
		var e struct {
			Event json.RawMessage `json:"event"`
			Meta  json.RawMessage `json:"meta"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("timing.jsonl line %q: %v", l, err)
		}
		lines = append(lines, `{"event":`+string(e.Event)+`,"meta":`+string(e.Meta)+`}`)
	}
	return strings.Join(lines, "\n")
}

// sameOut reports whether a run's output is the golden's.
func sameOut(got, want *coreOut) bool {
	if got.Code != want.Code || got.Stdout != want.Stdout || got.Stderr != want.Stderr {
		return false
	}
	for f, w := range want.Files {
		g := got.Files[f]
		if (w == nil) != (g == nil) || w != nil && *w != *g {
			return false
		}
	}
	return true
}

func TestCoreCommandGoldens(t *testing.T) {
	update := golden.Update(t)
	fresh := map[string][]*coreOut{} // update mode: scenario -> each run's Go output when it differs (nil = same)
	for name, steps := range coreScenarios(t) {
		t.Run(name, func(t *testing.T) {
			outs := replayCore(t, steps)
			k := 0
			for _, st := range steps {
				if st.Run == "" {
					continue
				}
				got, want := outs[k], st.Out
				k++
				if update {
					if sameOut(got, want) {
						got = nil
					}
					fresh[name] = append(fresh[name], got)
					continue
				}
				label := fmt.Sprintf("run %d: %s %s", k, st.Run, strings.Join(st.Args, " "))
				if got.Code != want.Code {
					t.Errorf("%s: exit %d, golden %d\nstderr: %s", label, got.Code, want.Code, got.Stderr)
				}
				coreDiffText(t, label+" stdout", got.Stdout, want.Stdout)
				coreDiffText(t, label+" stderr", got.Stderr, want.Stderr)
				for f, w := range want.Files {
					g := got.Files[f]
					switch {
					case w == nil && g == nil:
					case w == nil || g == nil:
						t.Errorf("%s: %s exists=%v, golden exists=%v", label, f, g != nil, w != nil)
					default:
						coreDiffText(t, label+" "+f, *g, *w)
					}
				}
			}
		})
	}
	if update {
		updateCoreScenarios(t, fresh)
	}
}

// updateCoreScenarios writes the Go outputs that differ into scenarios.json, each in place of
// its run step's "out", keeping the file's key order and format. Captured files keep the
// order the step lists them in.
func updateCoreScenarios(t *testing.T, fresh map[string][]*coreOut) {
	t.Helper()
	p := "../../internal/core/testdata/scenarios.json"
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	root, err := core.ParseJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	for _, name := range core.Keys(root) {
		outs := fresh[name]
		steps := core.ArrayCopy(core.Prop(root, name))
		k := 0
		for i, st := range steps {
			if core.Prop(st, "run") == core.Undefined {
				continue
			}
			if k < len(outs) && outs[k] != nil {
				got := outs[k]
				files := ojson.New()
				for _, c := range core.Iter(core.Prop(st, "capture")) {
					name := core.ToString(c)
					if v := got.Files[name]; v != nil {
						core.SetProp(files, name, *v)
					} else {
						core.SetProp(files, name, nil)
					}
				}
				out := ojson.New()
				core.SetProp(out, "code", float64(got.Code))
				core.SetProp(out, "stdout", got.Stdout)
				core.SetProp(out, "stderr", got.Stderr)
				core.SetProp(out, "files", files)
				o := core.Obj(st)
				core.SetProp(o, "out", out)
				steps[i] = o
				changed = true
			}
			k++
		}
		core.SetProp(core.Obj(root), name, steps)
	}
	if changed {
		golden.Write(t, p, []byte(core.Stringify(root, 1)+"\n"))
	}
}

func coreDiffText(t *testing.T, label, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(gl) || i < len(wl); i++ {
		var g, w string
		if i < len(gl) {
			g = gl[i]
		}
		if i < len(wl) {
			w = wl[i]
		}
		if g != w {
			t.Errorf("%s differs from Node at line %d:\n go:   %q\n node: %q", label, i+1, g, w)
			return
		}
	}
}
