package review

// Parity with the Node implementation: testdata/golden.json is captured by
// tools/golden/review.mjs from scripts/review.mjs and scripts/rebind.mjs. Written text
// (review.json, the log, stdout) is compared byte for byte, because key order and escaping
// are what a JSONL journal read by humans and by the viewer is made of.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func loadGolden(t *testing.T) *Obj {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*Obj)
}

// errName is how the golden records a failure: "TypeError" for a JS TypeError, the message otherwise.
func errName(err error) string {
	var te *TypeError
	if errors.As(err, &te) {
		return "TypeError"
	}
	return err.Error()
}

func wantErr(v any) (string, bool) {
	o, ok := v.(*Obj)
	if !ok || !o.Has("error") || len(o.Keys()) != 1 {
		return "", false
	}
	return o.Str("error"), true
}

func eq(t *testing.T, what string, got, want string) {
	t.Helper()
	if got != want {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		lo := max(0, i-80)
		t.Errorf("%s differs from Node at byte %d\n got: …%.240s\nwant: …%.240s", what, i, got[lo:], want[min(lo, len(want)):])
	}
}

func stateOfJournal(t *testing.T, g *Obj, name string) *State {
	events, _ := ParseLog(g.Obj("journals").Str(name))
	s, err := Project(events)
	if err != nil {
		t.Fatalf("journal %s: %v", name, err)
	}
	return s
}

func TestProjectMatchesNode(t *testing.T) {
	g := loadGolden(t)
	rm := g.Get("rm")
	cases := g.Obj("project")
	if len(cases.Keys()) < 12 {
		t.Fatalf("golden has %d journals", len(cases.Keys()))
	}
	for _, name := range cases.Keys() {
		want := cases.Get(name)
		events, skipped := ParseLog(g.Obj("journals").Str(name))
		state, err := Project(events)
		if we, ok := wantErr(want); ok {
			if err == nil || errName(err) != we {
				t.Errorf("%s: want error %s, got %v", name, we, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		w := want.(*Obj)
		if float64(skipped) != w.Get("skipped") {
			t.Errorf("%s: skipped %d, Node %v", name, skipped, w.Get("skipped"))
		}
		eq(t, name+" state", Stringify(state, 1), w.Str("state"))
		tu, err := Turns(state)
		checkStrOrErr(t, name+" turns", tu, err, w.Get("turns"))
		cov, err := CoverageOf(rm, state)
		checkStrOrErr(t, name+" coverage", cov, err, w.Get("coverage"))
		next, err := NextTask(state)
		switch wn := w.Get("next").(type) {
		case nil:
			if err != nil || next != nil {
				t.Errorf("%s: next = %v %v, Node null", name, next, err)
			}
		case string:
			if err != nil || next == nil || next.Str("taskId") != wn {
				t.Errorf("%s: next = %v %v, Node %s", name, next, err, wn)
			}
		default:
			if err == nil {
				t.Errorf("%s: next should fail like Node", name)
			}
		}
		var th [][]any
		for _, task := range state.Tasks {
			ids := []any{}
			for _, n := range ThreadOf(state, task) {
				ids = append(ids, n.Get("noteId"))
			}
			th = append(th, ids)
		}
		if th == nil {
			th = [][]any{}
		}
		eq(t, name+" threadOf", Stringify(th, 0), w.Str("threads"))
	}
}

func checkStrOrErr(t *testing.T, what string, v any, err error, want any) {
	t.Helper()
	if we, ok := wantErr(want); ok {
		if err == nil || errName(err) != we {
			t.Errorf("%s: want error %s, got %v", what, we, err)
		}
		return
	}
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	eq(t, what, Stringify(v, 0), want.(string))
}

func TestValidateMatchesNode(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("validate").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		state := stateOfJournal(t, g, c.Str("journal"))
		errs, err := ValidateEvent(c.Get("event"), state)
		if we, ok := wantErr(c.Get("out")); ok {
			if err == nil || errName(err) != we {
				t.Errorf("%s: want error %s, got %v (%v)", name, we, err, errs)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := make([]any, len(errs))
		for i, e := range errs {
			got[i] = e
		}
		eq(t, name, Stringify(got, 0), Stringify(c.Get("out"), 0))
	}
}

func TestAppendMatchesNode(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("append").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		dir := t.TempDir()
		if pre, ok := c.Get("pre").(string); ok {
			os.WriteFile(filepath.Join(dir, ReviewLog), []byte(pre), 0o644)
		}
		mid, _ := c.Get("mid").([]any)
		for i, b := range c.Get("batches").([]any) {
			if i < len(mid) {
				if s, ok := mid[i].(string); ok {
					old, _ := os.ReadFile(filepath.Join(dir, ReviewLog))
					os.WriteFile(filepath.Join(dir, ReviewLog), append(old, s...), 0o644)
				}
			}
			b := b.(*Obj)
			var evs []*Obj
			for _, e := range b.Get("events").([]any) {
				evs = append(evs, e.(*Obj))
			}
			opts := b.Obj("opts")
			stamped, state, err := AppendEvents(dir, evs, AppendOptions{By: opts.Str("by"), Now: opts.Str("now")})
			want := c.Get("results").([]any)[i]
			if we, ok := wantErr(want); ok {
				if err == nil || errName(err) != we {
					t.Errorf("%s batch %d: want error %q, got %v", name, i, we, err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s batch %d: %v", name, i, err)
				continue
			}
			eq(t, name+" events", Stringify(stamped, 0), want.(*Obj).Str("events"))
			eq(t, name+" returned state", Stringify(state, 1), want.(*Obj).Str("state"))
		}
		read := func(f string) any {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				return nil
			}
			return string(b)
		}
		eq(t, name+" log", Stringify(read(ReviewLog), 0), Stringify(c.Get("log"), 0))
		eq(t, name+" review.json", Stringify(read(ReviewState), 0), Stringify(c.Get("stateFile"), 0))
		_, _, st, err := ReadReview(dir)
		if err != nil {
			t.Errorf("%s reread: %v", name, err)
			continue
		}
		eq(t, name+" reread", Stringify(st, 1), c.Str("reread"))
	}
}

var (
	idRe   = regexp.MustCompile(`\b(ev|n|t)_[0-9a-f]{6}\b`)
	timeRe = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z`)
)

// mask is the generator's mask(): generated ids by first appearance, fresh timestamps, the temp dir.
func mask(s, dir string) string {
	seen := map[string]string{}
	s = idRe.ReplaceAllStringFunc(s, func(m string) string {
		if _, ok := seen[m]; !ok {
			p := m[:strings.IndexByte(m, '_')]
			seen[m] = p + "_<" + itoa(len(seen)) + ">"
		}
		return seen[m]
	})
	s = timeRe.ReplaceAllString(s, "<now>")
	if dir != "" {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			s = strings.ReplaceAll(s, real, "<rdir>")
		}
		s = strings.ReplaceAll(s, dir, "<dir>")
	}
	return s
}

func itoa(i int) string { return numberToString(float64(i)) }

func TestMigrateMatchesNode(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("migrate").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		dir := t.TempDir()
		if pre, ok := c.Get("pre").(string); ok {
			os.WriteFile(filepath.Join(dir, ReviewLog), []byte(pre), 0o644)
		}
		if th, ok := c.Get("threads").(string); ok {
			os.WriteFile(filepath.Join(dir, "threads.json"), []byte(th), 0o644)
		}
		n, err := MigrateThreads(dir)
		if we, ok := wantErr(c.Get("out")); ok {
			if err == nil || errName(err) != we {
				t.Errorf("%s: want error %q, got %v", name, we, err)
			}
		} else if err != nil || float64(n) != c.Get("out") {
			t.Errorf("%s: migrated %d (%v), Node %v", name, n, err, c.Get("out"))
		}
		var log any
		if b, err := os.ReadFile(filepath.Join(dir, ReviewLog)); err == nil {
			log = mask(string(b), "")
		}
		eq(t, name+" log", Stringify(log, 0), Stringify(c.Get("log"), 0))
		if exists(filepath.Join(dir, "threads.json")) != c.Get("threadsLeft") || exists(filepath.Join(dir, "threads.migrated.json")) != c.Get("migrated") {
			t.Errorf("%s: threads.json left=%v migrated=%v, Node %v %v", name, exists(filepath.Join(dir, "threads.json")),
				exists(filepath.Join(dir, "threads.migrated.json")), c.Get("threadsLeft"), c.Get("migrated"))
		}
	}
}

func TestMapReadersMatchNode(t *testing.T) {
	g := loadGolden(t)
	maps := g.Obj("maps")
	for _, name := range g.Obj("mapOut").Keys() {
		w := g.Obj("mapOut").Obj(name)
		f, err := MapFindings(maps.Get(name))
		checkStrOrErr(t, name+" findings", f, err, w.Get("findings"))
		o, err := AnchorOffers(maps.Get(name))
		checkStrOrErr(t, name+" offers", o, err, w.Get("offers"))
	}
	for _, c := range g.Get("mapIds").([]any) {
		c := c.(*Obj)
		if got := MapID(c.Get("map")); got != c.Str("id") {
			t.Errorf("MapID(%s) = %s, Node %s", Stringify(c.Get("map"), 0), got, c.Str("id"))
		}
	}
}

func TestPlanRebindsMatchesNode(t *testing.T) {
	g := loadGolden(t)
	maps := map[string]any{"v1": g.Get("rm"), "v2": g.Get("mapV2"), "empty": NewObj(), "numericFiles": g.Obj("maps").Get("numericFiles"),
		"stringy": g.Obj("maps").Get("stringy"), "stringTests": NewObj("tests", "abc"), "nullFile": NewObj("files", NewObj("a", nil))}
	for _, key := range g.Obj("rebind").Keys() {
		m, j, _ := strings.Cut(key, "/")
		mapID := ""
		if m == "v2" {
			mapID = "m_two"
		}
		plan, err := PlanRebinds(maps[m], stateOfJournal(t, g, j), mapID)
		want := g.Obj("rebind").Get(key)
		if we, ok := wantErr(want); ok {
			if err == nil || errName(err) != we {
				t.Errorf("%s: want error %s, got %v", key, we, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", key, err)
			continue
		}
		eq(t, key+" summary", Stringify(plan.Summary, 0), want.(*Obj).Str("summary"))
		eq(t, key+" events", Stringify(plan.Events, 0), want.(*Obj).Str("events"))
	}
}

func TestCLIMatchesNode(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("cli").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			files := c.Obj("files")
			for _, f := range files.Keys() {
				os.WriteFile(filepath.Join(dir, f), []byte(files.Str(f)), 0o644)
			}
			// The two setups the generator does by hand rather than through `files`.
			switch name {
			case "defaultDir":
				os.Mkdir(filepath.Join(dir, ".whydiff"), 0o755)
				os.WriteFile(filepath.Join(dir, ".whydiff", ReviewLog), []byte(g.Obj("journals").Str("tasks")), 0o644)
			case "rebindRepo":
				os.Mkdir(filepath.Join(dir, ".whydiff"), 0o755)
				os.WriteFile(filepath.Join(dir, ".whydiff", ReviewLog), []byte(g.Obj("journals").Str("rebindPlan")), 0o644)
				os.WriteFile(filepath.Join(dir, ".whydiff", "review-map.json"), []byte(Stringify(g.Get("rm"), 0)), 0o644)
			}
			var args []string
			for _, a := range c.Get("args").([]any) {
				args = append(args, strings.ReplaceAll(a.(string), "<dir>", dir))
			}
			t.Chdir(dir)
			var stdout, stderr bytes.Buffer
			run := RunReview
			if c.Str("script") == "rebind.mjs" {
				run = RunRebind
			}
			code := run(args, &stdout, &stderr)
			if float64(code) != c.Get("code") {
				t.Errorf("exit %d, Node %v (stderr %s)", code, c.Get("code"), stderr.String())
			}
			eq(t, "stdout", mask(stdout.String(), dir), c.Str("stdout"))
			errOut := mask(stderr.String(), dir)
			if code != 0 && (strings.HasPrefix(errOut, "TypeError") || strings.HasPrefix(errOut, "SyntaxError")) {
				errOut = "<crash>"
			}
			eq(t, "stderr", errOut, c.Str("stderr"))
			var log any
			if b, err := os.ReadFile(filepath.Join(dir, ReviewLog)); err == nil {
				log = mask(string(b), dir)
			}
			eq(t, "log", Stringify(log, 0), Stringify(c.Get("log"), 0))
		})
	}
}
