package main

// Plans how to split the classifier pass across shards so the SLOWEST shard fits
// a wall-clock budget.
//
//   whydiff shards --repo <path> [--ref <spec>] [--budget <sec>] [--skip a,b]
//
// Why a command: a classifier's wall-clock is set by how many bytes it writes, and
// nothing else. Measured across the three shards of one instrumented run, all
// three produced 102–119 bytes/sec — so time is predictable from output volume,
// and splitting by "service area" (the old advice) produced a 17x imbalance:
// 5 KB in one shard against 86 KB in another, with the run waiting on the latter.
//
// The estimate is a planning heuristic calibrated on that run, not a law. Output
// per file turned out to be roughly constant and almost independent of how many
// lines changed — a 128k-line generated JSON gets a one-line description just like
// a 3-line config edit. So the model is: every file costs a base, and every
// file a reviewer will actually read costs a lot more.

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

func init() {
	commands["shards"] = command{run: runShards, help: "plan the classifier shards so the slowest fits a time budget"}
}

type shardFile struct {
	path        string
	lines       float64
	substantive bool
	weight      float64
}

type shardBin struct {
	id       string
	hasID    bool
	files    []string
	estBytes float64
	estSecs  float64
}

func runShards(args []string) int {
	// opt(name, dflt): the next argument when name is present — JS reads undefined (NaN as a
	// number, "undefined" as a string) when name is the last argument.
	optD := func(name string) (string, bool, bool) {
		for i, a := range args {
			if a == name {
				if i+1 < len(args) {
					return args[i+1], true, true
				}
				return "", true, false
			}
		}
		return "", false, false
	}
	num := func(name string, dflt float64) float64 {
		v, present, has := optD(name)
		switch {
		case !present:
			return dflt
		case !has:
			return math.NaN()
		}
		return core.ParseNumber(v)
	}

	repo := core.Resolve(core.OptOr(args, "--repo", "."))
	ref := core.OptOr(args, "--ref", "")
	budget := num("--budget", 300)                   // seconds allowed for the slowest shard
	rate := num("--rate", 110)                       // bytes/sec of generated output (measured)
	perFile := num("--per-file", 300)                // JSON scaffolding + a one-line why
	perSubstantive := num("--per-substantive", 1600) // a file that gets a real explanation
	maxLines := num("--max-lines", 2000)             // above this a file is generated in practice
	maxShards := num("--max-shards", 6)
	skipArg := ""
	if v, present, has := optD("--skip"); present {
		skipArg = v
		if !has {
			skipArg = "undefined"
		}
	}
	skip := map[string]bool{}
	var skipOrder []string
	for _, s := range strings.Split(skipArg, ",") {
		if s = jsstr.Trim(s); s != "" && !skip[s] {
			skip[s] = true
			skipOrder = append(skipOrder, s)
		}
	}
	outPath := filepath.Join(repo, core.Workdir, "shards.json")
	if v, _, has := optD("--out"); has {
		outPath = v
	}

	m, err := core.CollectManifest(repo, ref)
	if err != nil {
		core.Warn(err.Error())
		return 1
	}
	targetBytes := core.Round(budget * rate)

	weighed := make([]shardFile, len(m.Rows))
	for i, r := range m.Rows {
		lines := r.Add + r.Del
		sub := !skip[r.Path] && lines > 0 && lines <= maxLines
		w := perFile
		if sub {
			w += perSubstantive
		}
		weighed[i] = shardFile{r.Path, lines, sub, w}
	}
	// b.weight - a.weight || a.path.localeCompare(b.path)
	shardsSort(weighed, func(a, b shardFile) float64 {
		if d := b.weight - a.weight; d != 0 && !math.IsNaN(d) {
			return d
		}
		return float64(core.LocaleCompare(a.path, b.path))
	})

	totalBytes := 0.0
	for _, f := range weighed {
		totalBytes += f.weight
	}
	ids := "abcdefghij"

	// Longest-processing-time first: hand each file to the lightest shard so far.
	pack := func(n float64) ([]*shardBin, error) {
		length := 0
		if n > 0 && !math.IsNaN(n) {
			length = int(math.Min(n, 1<<20)) // ToLength truncates
		}
		bins := make([]*shardBin, length)
		for i := range bins {
			b := &shardBin{files: []string{}}
			if i < len(ids) {
				b.id, b.hasID = ids[i:i+1], true
			}
			bins[i] = b
		}
		for _, f := range weighed {
			if len(bins) == 0 {
				return nil, fmt.Errorf("TypeError: Reduce of empty array with no initial value")
			}
			lightest := bins[0]
			for _, b := range bins[1:] {
				if b.estBytes < lightest.estBytes {
					lightest = b
				}
			}
			lightest.files = append(lightest.files, f.path)
			lightest.estBytes += f.weight
		}
		return bins, nil
	}
	maxOf := func(bins []*shardBin, f func(*shardBin) float64) float64 {
		m := math.Inf(-1) // Math.max() of nothing
		for _, b := range bins {
			m = core.MaxJS(m, f(b))
		}
		return m
	}

	// The ideal count can still overflow once real files are packed into it (a single
	// heavy file cannot be split), so add shards until it fits or we run out.
	count := core.MinJS(maxShards, core.MaxJS(1, math.Ceil(totalBytes/targetBytes)))
	shards, err := pack(count)
	if err != nil {
		core.Warn(err.Error())
		return 1
	}
	for maxOf(shards, func(b *shardBin) float64 { return b.estBytes }) > targetBytes && count < maxShards {
		count++
		if shards, err = pack(count); err != nil {
			core.Warn(err.Error())
			return 1
		}
	}
	for _, s := range shards {
		core.SortUTF16(s.files)
		s.estSecs = core.Round(s.estBytes / rate)
	}

	slowest := maxOf(shards, func(b *shardBin) float64 { return b.estSecs })
	substantive := 0
	for _, f := range weighed {
		if f.substantive {
			substantive++
		}
	}
	skipped := 0
	for _, p := range skipOrder {
		for _, r := range m.Rows {
			if r.Path == p {
				skipped++
				break
			}
		}
	}
	shardsJS := make([]any, len(shards))
	for i, s := range shards {
		o := ojson.New()
		if s.hasID {
			core.SetProp(o, "id", s.id)
		}
		files := make([]any, len(s.files))
		for k, f := range s.files {
			files[k] = f
		}
		core.SetProp(o, "files", files)
		core.SetProp(o, "estBytes", s.estBytes)
		core.SetProp(o, "estSeconds", s.estSecs)
		shardsJS[i] = o
	}
	refLabel := ref
	if refLabel == "" {
		refLabel = "working tree"
	}
	plan := core.Meta(
		"repo", repo, "ref", refLabel,
		"rate", rate, "budgetSeconds", budget, "targetBytes", targetBytes,
		"files", float64(len(weighed)),
		"substantiveFiles", float64(substantive),
		"skipped", float64(skipped),
		"totalBytes", totalBytes, "shardCount", count,
		"estSlowestSeconds", slowest,
		"shards", shardsJS,
	)
	if err := os.WriteFile(outPath, []byte(core.Stringify(plan, 1)), 0o666); err != nil {
		core.Warn(err.Error())
		return 1
	}

	n := core.NumberToString
	fmtS := func(s float64) string {
		return n(math.Floor(s/60)) + "m" + shardsPad(n(math.Mod(s, 60)), 2, "0") + "s"
	}
	core.Log("OK: " + outPath)
	core.Log(fmt.Sprintf("%d files (%d substantive) → %s shard(s), est. slowest %s of %s budget", len(weighed), substantive, n(count), fmtS(slowest), fmtS(budget)))
	for _, s := range shards {
		id := "undefined"
		if s.hasID {
			id = s.id
		}
		core.Log(fmt.Sprintf("  %s: %s files, est. %s KB / %s", id, shardsPad(fmt.Sprint(len(s.files)), 3, " "), shardsPad(n(core.Round(s.estBytes/1024)), 3, " "), fmtS(s.estSecs)))
	}
	if slowest > budget {
		core.Warn(fmt.Sprintf("\nwarning: even %s shards do not fit the %s budget (est. %s).", n(count), fmtS(budget), fmtS(slowest)))
		core.Warn("Raise --max-shards, or cut the input: more paths in --skip, or a narrower diff.")
	}
	return 0
}

// padStart is String.prototype.padStart for the ASCII the numbers here print as.
func shardsPad(s string, n int, pad string) string {
	for jsstr.Len(s) < n {
		s = pad + s
	}
	return s
}

// shardsSort sorts with a JS comparator (negative = a first), stably like V8.
func shardsSort[T any](s []T, cmp func(a, b T) float64) {
	sort.SliceStable(s, func(i, j int) bool { return cmp(s[i], s[j]) < 0 })
}
