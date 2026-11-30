package review

// testdata/golden.json was captured from scripts/review.mjs and scripts/rebind.mjs before their
// removal; it is now the Go port's regression baseline. Written text (review.json, the log,
// stdout) is compared byte for byte, because key order and escaping are what a JSONL journal
// read by humans and by the viewer is made of. After a deliberate change,
// `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/review` writes Go's results into the entries
// that differ (see internal/golden); the inputs (journals, maps, events) stay as they are.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smagew/whydiff/internal/golden"
)

const goldenPath = "testdata/golden.json"

// goldenFile is golden.json for one test. In update mode put replaces an entry whose Go value
// differs, and the file is written back when the test ends.
type goldenFile struct {
	*Obj
	update, dirty bool
}

func loadGolden(t *testing.T) *goldenFile {
	t.Helper()
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	g := &goldenFile{Obj: v.(*Obj), update: golden.Update(t)}
	t.Cleanup(func() {
		if g.dirty {
			golden.Write(t, goldenPath, []byte(Stringify(g.Obj, 1)+"\n"))
		}
	})
	return g
}

// put stores fresh through set when it differs from cur (compared as JSON).
func (g *goldenFile) put(cur, fresh any, set func(any)) {
	if Stringify(cur, 0) != Stringify(fresh, 0) {
		set(fresh)
		g.dirty = true
	}
}

// putKey is put for o[key].
func (g *goldenFile) putKey(o *Obj, key string, fresh any) {
	g.put(o.Get(key), fresh, func(v any) { o.Set(key, v) })
}

// errName is how the golden records a failure: "TypeError" for a JS TypeError, the message otherwise.
func errName(err error) string {
	var te *TypeError
	if errors.As(err, &te) {
		return "TypeError"
	}
	return err.Error()
}

// errVal is a failure as the golden records it.
func errVal(err error) *Obj { return NewObj("error", errName(err)) }

// strOrErr is a result as the golden records it: compact JSON text, or the failure.
func strOrErr(v any, err error) any {
	if err != nil {
		return errVal(err)
	}
	return Stringify(v, 0)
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
		t.Errorf("%s differs from the golden at byte %d\n got: …%.240s\nwant: …%.240s", what, i, got[lo:], want[min(lo, len(want)):])
	}
}

func stateOfJournal(t *testing.T, g *goldenFile, name string) *State {
	events, _ := ParseLog(g.Obj.Obj("journals").Str(name))
	s, err := Project(events)
	if err != nil {
		t.Fatalf("journal %s: %v", name, err)
	}
	return s
}

func TestProjectGolden(t *testing.T) {
	g := loadGolden(t)
	rm := g.Get("rm")
	cases := g.Obj.Obj("project")
	if len(cases.Keys()) < 12 {
		t.Fatalf("golden has %d journals", len(cases.Keys()))
	}
	for _, name := range cases.Keys() {
		want := cases.Get(name)
		events, skipped := ParseLog(g.Obj.Obj("journals").Str(name))
		state, err := Project(events)
		if g.update {
			var fresh any
			if err != nil {
				fresh = errVal(err)
			} else {
				tu, terr := Turns(state)
				cov, cerr := CoverageOf(rm, state)
				var nextV any
				switch next, nerr := NextTask(state); {
				case nerr != nil:
					nextV = errVal(nerr)
				case next != nil:
					nextV = next.Str("taskId")
				}
				fresh = NewObj("skipped", float64(skipped), "state", Stringify(state, 1), "turns", strOrErr(tu, terr),
					"coverage", strOrErr(cov, cerr), "next", nextV, "threads", Stringify(threadsOf(state), 0))
			}
			g.putKey(cases, name, fresh)
			continue
		}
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
			t.Errorf("%s: skipped %d, golden %v", name, skipped, w.Get("skipped"))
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
				t.Errorf("%s: next = %v %v, golden null", name, next, err)
			}
		case string:
			if err != nil || next == nil || next.Str("taskId") != wn {
				t.Errorf("%s: next = %v %v, golden %s", name, next, err, wn)
			}
		default:
			if err == nil {
				t.Errorf("%s: next should fail as the golden records", name)
			}
		}
		eq(t, name+" threadOf", Stringify(threadsOf(state), 0), w.Str("threads"))
	}
}

// threadsOf is each task's thread, as note ids.
func threadsOf(state *State) [][]any {
	th := [][]any{}
	for _, task := range state.Tasks {
		ids := []any{}
		for _, n := range ThreadOf(state, task) {
			ids = append(ids, n.Get("noteId"))
		}
		th = append(th, ids)
	}
	return th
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

func TestValidateGolden(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("validate").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		state := stateOfJournal(t, g, c.Str("journal"))
		errs, err := ValidateEvent(c.Get("event"), state)
		got := make([]any, len(errs))
		for i, e := range errs {
			got[i] = e
		}
		if g.update {
			if err != nil {
				g.putKey(c, "out", errVal(err))
			} else {
				g.putKey(c, "out", got)
			}
			continue
		}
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
		eq(t, name, Stringify(got, 0), Stringify(c.Get("out"), 0))
	}
}

func TestAppendGolden(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("append").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		dir := linkedTempDir(t)
		if pre, ok := c.Get("pre").(string); ok {
			os.WriteFile(filepath.Join(dir, ReviewLog), []byte(pre), 0o644)
		}
		mid, _ := c.Get("mid").([]any)
		results := c.Get("results").([]any)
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
			want := results[i]
			if g.update {
				var fresh any
				if err != nil {
					fresh = errVal(err)
				} else {
					fresh = NewObj("events", Stringify(stamped, 0), "state", Stringify(state, 1))
				}
				g.put(want, fresh, func(v any) { results[i] = v })
				continue
			}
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
		_, _, st, rerr := ReadReview(dir)
		if g.update {
			g.putKey(c, "log", read(ReviewLog))
			g.putKey(c, "stateFile", read(ReviewState))
			if rerr != nil {
				g.putKey(c, "reread", errVal(rerr))
			} else {
				g.putKey(c, "reread", Stringify(st, 1))
			}
			continue
		}
		eq(t, name+" log", Stringify(read(ReviewLog), 0), Stringify(c.Get("log"), 0))
		eq(t, name+" review.json", Stringify(read(ReviewState), 0), Stringify(c.Get("stateFile"), 0))
		if rerr != nil {
			t.Errorf("%s reread: %v", name, rerr)
			continue
		}
		eq(t, name+" reread", Stringify(st, 1), c.Str("reread"))
	}
}

var (
	idRe   = regexp.MustCompile(`\b(ev|n|t)_[0-9a-f]{6}\b`)
	timeRe = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z`)
)

// mask hides what changes from run to run: generated ids (numbered by first appearance), fresh
// timestamps, the temp dir.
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

// linkedTempDir is a temp dir reached through a symlink, on every OS. The goldens tell the path
// as given (<dir>) from the symlink-resolved one Node's process.cwd() reports (<rdir>); macOS's
// temp dir is a symlink by itself (/var → /private/var), Linux's is not, and without a link the
// two collapse into one and the goldens fail there (they did, in CI).
func linkedTempDir(t *testing.T) string {
	t.Helper()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	return link
}

func TestMigrateGolden(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("migrate").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		dir := linkedTempDir(t)
		if pre, ok := c.Get("pre").(string); ok {
			os.WriteFile(filepath.Join(dir, ReviewLog), []byte(pre), 0o644)
		}
		if th, ok := c.Get("threads").(string); ok {
			os.WriteFile(filepath.Join(dir, "threads.json"), []byte(th), 0o644)
		}
		n, err := MigrateThreads(dir)
		var log any
		if b, err := os.ReadFile(filepath.Join(dir, ReviewLog)); err == nil {
			log = mask(string(b), "")
		}
		left, migrated := exists(filepath.Join(dir, "threads.json")), exists(filepath.Join(dir, "threads.migrated.json"))
		if g.update {
			if err != nil {
				g.putKey(c, "out", errVal(err))
			} else {
				g.putKey(c, "out", float64(n))
			}
			g.putKey(c, "log", log)
			g.putKey(c, "threadsLeft", left)
			g.putKey(c, "migrated", migrated)
			continue
		}
		if we, ok := wantErr(c.Get("out")); ok {
			if err == nil || errName(err) != we {
				t.Errorf("%s: want error %q, got %v", name, we, err)
			}
		} else if err != nil || float64(n) != c.Get("out") {
			t.Errorf("%s: migrated %d (%v), golden %v", name, n, err, c.Get("out"))
		}
		eq(t, name+" log", Stringify(log, 0), Stringify(c.Get("log"), 0))
		if left != c.Get("threadsLeft") || migrated != c.Get("migrated") {
			t.Errorf("%s: threads.json left=%v migrated=%v, golden %v %v", name, left, migrated, c.Get("threadsLeft"), c.Get("migrated"))
		}
	}
}

func TestMapReadersGolden(t *testing.T) {
	g := loadGolden(t)
	maps := g.Obj.Obj("maps")
	for _, name := range g.Obj.Obj("mapOut").Keys() {
		w := g.Obj.Obj("mapOut").Obj(name)
		f, ferr := MapFindings(maps.Get(name))
		o, oerr := AnchorOffers(maps.Get(name))
		if g.update {
			g.putKey(w, "findings", strOrErr(f, ferr))
			g.putKey(w, "offers", strOrErr(o, oerr))
			continue
		}
		checkStrOrErr(t, name+" findings", f, ferr, w.Get("findings"))
		checkStrOrErr(t, name+" offers", o, oerr, w.Get("offers"))
	}
	for _, c := range g.Get("mapIds").([]any) {
		c := c.(*Obj)
		got := MapID(c.Get("map"))
		if g.update {
			g.putKey(c, "id", got)
			continue
		}
		if got != c.Str("id") {
			t.Errorf("MapID(%s) = %s, golden %s", Stringify(c.Get("map"), 0), got, c.Str("id"))
		}
	}
}

func TestPlanRebindsGolden(t *testing.T) {
	g := loadGolden(t)
	maps := map[string]any{"v1": g.Get("rm"), "v2": g.Get("mapV2"), "empty": NewObj(), "numericFiles": g.Obj.Obj("maps").Get("numericFiles"),
		"stringy": g.Obj.Obj("maps").Get("stringy"), "stringTests": NewObj("tests", "abc"), "nullFile": NewObj("files", NewObj("a", nil))}
	rebind := g.Obj.Obj("rebind")
	for _, key := range rebind.Keys() {
		m, j, _ := strings.Cut(key, "/")
		mapID := ""
		if m == "v2" {
			mapID = "m_two"
		}
		plan, err := PlanRebinds(maps[m], stateOfJournal(t, g, j), mapID)
		want := rebind.Get(key)
		if g.update {
			if err != nil {
				g.putKey(rebind, key, errVal(err))
			} else {
				g.putKey(rebind, key, NewObj("summary", Stringify(plan.Summary, 0), "events", Stringify(plan.Events, 0)))
			}
			continue
		}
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

func TestCLIGolden(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Get("cli").([]any) {
		c := c.(*Obj)
		name := c.Str("name")
		t.Run(name, func(t *testing.T) {
			dir := linkedTempDir(t)
			files := c.Obj("files")
			for _, f := range files.Keys() {
				os.WriteFile(filepath.Join(dir, f), []byte(files.Str(f)), 0o644)
			}
			// The two setups done by hand rather than through `files`.
			switch name {
			case "defaultDir":
				os.Mkdir(filepath.Join(dir, ".whydiff"), 0o755)
				os.WriteFile(filepath.Join(dir, ".whydiff", ReviewLog), []byte(g.Obj.Obj("journals").Str("tasks")), 0o644)
			case "rebindRepo":
				os.Mkdir(filepath.Join(dir, ".whydiff"), 0o755)
				os.WriteFile(filepath.Join(dir, ".whydiff", ReviewLog), []byte(g.Obj.Obj("journals").Str("rebindPlan")), 0o644)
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
			errOut := mask(stderr.String(), dir)
			if code != 0 && (strings.HasPrefix(errOut, "TypeError") || strings.HasPrefix(errOut, "SyntaxError")) {
				errOut = "<crash>"
			}
			var log any
			if b, err := os.ReadFile(filepath.Join(dir, ReviewLog)); err == nil {
				log = mask(string(b), dir)
			}
			if g.update {
				g.putKey(c, "code", float64(code))
				g.putKey(c, "stdout", mask(stdout.String(), dir))
				g.putKey(c, "stderr", errOut)
				g.putKey(c, "log", log)
				return
			}
			if float64(code) != c.Get("code") {
				t.Errorf("exit %d, golden %v (stderr %s)", code, c.Get("code"), stderr.String())
			}
			eq(t, "stdout", mask(stdout.String(), dir), c.Str("stdout"))
			eq(t, "stderr", errOut, c.Str("stderr"))
			eq(t, "log", Stringify(log, 0), Stringify(c.Get("log"), 0))
		})
	}
}
