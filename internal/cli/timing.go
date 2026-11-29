package cli

// Timing instrumentation for the /whydiff pipeline.
//
//   whydiff timing log <event> [--repo <path>] [--meta k=v ...]   append an event
//   whydiff timing report [--repo <path>]                          write timing-report.md
//
// Events go to <repo>/.whydiff/timing.jsonl with a binary-side timestamp, so
// wall-clock math never depends on the model. `report` summarizes the LAST run
// (everything after the most recent run_start) into a markdown file the user
// can share when discussing performance.
//
// Measurement only: this must never change what the pipeline analyzes.

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/ojson"
)

func init() {
	commands["timing"] = command{run: runTiming, help: "log a timing event, or write the timing report of the last run"}
}

func runTiming(args []string) int {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	repo := core.Resolve(core.OptOr(args, "--repo", "."))
	dir := filepath.Join(repo, ".whydiff")

	if cmd == "log" {
		if len(args) < 2 || strings.HasPrefix(args[1], "--") {
			core.Warn("usage: whydiff timing log <event> [--repo <path>] [--meta k=v ...]")
			return 1
		}
		event := args[1]
		meta := ojson.New()
		for i := 0; i < len(args); i++ {
			if args[i] != "--meta" {
				continue
			}
			for j := i + 1; j < len(args) && !strings.HasPrefix(args[j], "--"); j++ {
				if eq := strings.Index(args[j], "="); eq > 0 {
					core.SetProp(meta, args[j][:eq], args[j][eq+1:])
				}
			}
		}
		core.LogTiming(dir, event, meta, true)
		core.Log("logged: " + event)
		return 0
	}

	if cmd != "report" {
		core.Warn("usage: whydiff timing log|report [--repo <path>]")
		return 1
	}
	return timingReport(dir)
}

// tEvent is one parsed timing.jsonl line.
type tEvent struct {
	v any // the whole line's value
}

func (e tEvent) name() any { return core.Prop(e.v, "event") }

// t is the event's timestamp the way `e.t` behaves in arithmetic: a number, null as 0, and
// undefined when absent (which the report's checks tell apart).
func (e tEvent) t() (float64, bool) {
	switch x := core.Prop(e.v, "t").(type) {
	case float64:
		return x, true
	case nil:
		return 0, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		return core.ParseNumber(x), true
	default:
		if x == core.Undefined {
			return math.NaN(), false
		}
		return math.NaN(), true
	}
}

func (e tEvent) tv() float64 { t, _ := e.t(); return t }

func timingReport(dir string) int {
	logPath := filepath.Join(dir, "timing.jsonl")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if _, statErr := os.Stat(logPath); statErr != nil {
			core.Warn("no timing log at " + logPath)
			return 1
		}
		core.Warn(core.NodeFSError(err, logPath))
		return 1
	}
	var all []tEvent
	for _, l := range strings.Split(core.DecodeUTF8(raw), "\n") {
		if l == "" {
			continue
		}
		v, err := core.ParseJSON([]byte(l))
		if err != nil {
			core.Warn("SyntaxError: " + err.Error())
			return 1
		}
		all = append(all, tEvent{v})
	}
	lastStart := -1
	for i, e := range all {
		if core.StrictEq(e.name(), "run_start") {
			lastStart = i
		}
	}
	events := all[max(lastStart, 0):]
	if len(events) == 0 {
		core.Warn("timing log is empty")
		return 1
	}

	n := core.NumberToString
	fmtMs := func(ms float64) string {
		if ms >= 60000 {
			return fmt.Sprintf("%sm %ss", n(math.Floor(ms/60000)), n(core.Round(math.Mod(ms, 60000)/1000)))
		}
		return core.ToFixed(ms/1000, 1) + "s"
	}
	total := events[len(events)-1].tv() - events[0].tv()
	metaStr := func(m any) string {
		var parts []string
		for _, e := range core.Entries(core.Or(m, ojson.New())) {
			parts = append(parts, e.K+"="+core.ToString(e.V))
		}
		return strings.Join(parts, " ")
	}
	pct := func(part float64) string { return n(core.Round(part / total * 100)) }

	var lines []string
	add := func(s string) { lines = append(lines, s) }
	add("# whydiff timing report")
	add("")
	add("- run started: " + isoString(events[0].tv()))
	add("- total wall-clock: **" + fmtMs(total) + "**")
	if m0 := core.Prop(events[0].v, "meta"); core.Truthy(m0) && len(core.Keys(m0)) > 0 {
		add("- run meta: " + metaStr(m0))
	}
	add("")
	add("## Timeline (each step = time since the previous event)")
	add("")
	add("| # | event | step took | share | meta |")
	add("|---|---|---|---|---|")
	for i, e := range events {
		delta := 0.0
		if i > 0 {
			delta = e.tv() - events[i-1].tv()
		}
		share := "—"
		if core.Truthy(total) {
			share = pct(delta) + "%"
		}
		took, sh := fmtMs(delta), share
		if i == 0 {
			took, sh = "—", "—"
		}
		add(fmt.Sprintf("| %d | %s | %s | %s | %s |", i, core.ToString(e.name()), took, sh, metaStr(core.Prop(e.v, "meta"))))
	}
	add("")

	// Aggregates for the phases we know about.
	at := func(name string) (float64, bool) {
		for _, e := range events {
			if core.StrictEq(e.name(), name) {
				return e.t()
			}
		}
		return 0, false
	}
	type phase struct {
		name     string
		ms       float64
		measured bool
	}
	span := func(name, a, b string) phase {
		ta, oka := at(a)
		tb, okb := at(b)
		if oka && okb {
			return phase{name, tb - ta, true}
		}
		return phase{name: name}
	}
	agg := []phase{
		span("Deterministic data (manifest + diff)", "run_start", "deterministic_done"),
		span("Main model: read diff, build briefing", "deterministic_done", "briefing_done"),
		span("Parallel agents (wall-clock of slowest)", "agents_spawned", "agents_done"),
		span("Merge into review-map.json (whydiff merge + fixes)", "agents_done", "map_written"),
	}
	// The model's own review of the merged map (fix contradicted claims, drop diagrams
	// that show no flow change). Logged by the skill as `review_done`; before that
	// event existed this time was silently billed to "Validation + fixes".
	mapWritten, hasMap := at("map_written")
	reviewed, hasReview := at("review_done")
	if hasMap && hasReview {
		agg = append(agg, phase{"Main model: review the merged map", reviewed - mapWritten, true})
	}
	afterMerge, hasAfter := reviewed, hasReview
	if !hasReview {
		afterMerge, hasAfter = mapWritten, hasMap
	}
	var validates []tEvent
	for _, e := range events {
		name := e.name()
		if (core.StrictEq(name, "validate_pass") || core.StrictEq(name, "validate_fail")) && (!hasAfter || e.tv() >= afterMerge) {
			validates = append(validates, e)
		}
	}
	lastValidate, hasValidate := 0.0, false
	if len(validates) > 0 {
		lastValidate, hasValidate = validates[len(validates)-1].t()
	}
	if hasAfter && hasValidate {
		agg = append(agg, phase{"Validation + fixes", lastValidate - afterMerge, true})
	}
	if assembled, ok := at("assembled"); ok {
		from, hasFrom := lastValidate, hasValidate
		if !hasValidate {
			from, hasFrom = afterMerge, hasAfter
		}
		if hasFrom {
			agg = append(agg, phase{"Assemble HTML", assembled - from, true})
		}
	}
	add("## Phase summary")
	add("")
	add("| phase | duration | share of total |")
	add("|---|---|---|")
	attributed := 0.0
	var missing []string
	for _, p := range agg {
		if !p.measured {
			missing = append(missing, p.name)
			add(fmt.Sprintf("| %s | not measured | — |", p.name))
			continue
		}
		attributed += p.ms
		add(fmt.Sprintf("| %s | %s | %s%% |", p.name, fmtMs(p.ms), pct(p.ms)))
	}
	add("")
	// A phase whose boundary event was never logged used to vanish from this table,
	// which silently understated the run. Say what is unaccounted for instead.
	if gap := total - attributed; gap > 1000 {
		s := fmt.Sprintf("Unattributed: **%s** (%s%% of the run)", fmtMs(gap), pct(gap))
		if len(missing) > 0 {
			s += " — no boundary event for: " + strings.Join(missing, ", ") + "."
		} else {
			s += "."
		}
		add(s)
		add("")
	}
	if len(validates) > 0 {
		parts := make([]string, len(validates))
		for i, v := range validates {
			e := core.Prop(core.Prop(v.v, "meta"), "errors")
			if core.Nullish(e) {
				e = "?"
			}
			parts[i] = core.ToString(e) + " errors"
		}
		add(fmt.Sprintf("Validation iterations: %d (%s)", len(validates), strings.Join(parts, " → ")))
		add("")
	}

	// Artifact sizes, straight from disk — no model estimates.
	add("## Artifacts")
	add("")
	kb := func(p string) string {
		st, err := os.Stat(p)
		if err != nil {
			return "n/a"
		}
		return n(core.Round(float64(st.Size())/1024)) + " KB"
	}
	add("- diff.patch: " + kb(filepath.Join(dir, "diff.patch")))
	add("- review-map.json: " + kb(filepath.Join(dir, "review-map.json")))
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".html") {
				add("- " + e.Name() + ": " + kb(filepath.Join(dir, e.Name())))
			}
		}
	}
	if rm, err := core.ReadJSONFile(filepath.Join(dir, "review-map.json")); err == nil && !core.Nullish(rm) {
		ln := func(v any) string { return core.ToString(core.Prop(v, "length")) }
		add(fmt.Sprintf("- map contents: %d files, %s groups, %s diagrams, %s standards findings, %s edges",
			len(core.Keys(core.Or(core.Prop(rm, "files"), ojson.New()))),
			ln(core.Or(core.Prop(rm, "groups"), []any{})),
			ln(core.Or(core.Prop(rm, "diagrams"), []any{})),
			ln(core.Or(core.Prop(rm, "standards"), []any{})),
			ln(core.Or(core.Prop(rm, "edges"), []any{}))))
	}
	add("")

	out := filepath.Join(dir, "timing-report.md")
	if err := os.WriteFile(out, []byte(core.ToUTF8Output(strings.Join(lines, "\n"))), 0o666); err != nil {
		core.Warn(err.Error())
		return 1
	}
	core.Log(fmt.Sprintf("OK: %s (total %s, %d events)", out, fmtMs(total), len(events)))
	return 0
}

// isoString is new Date(t).toISOString().
func isoString(t float64) string {
	return time.UnixMilli(int64(t)).UTC().Format("2006-01-02T15:04:05.000Z")
}
