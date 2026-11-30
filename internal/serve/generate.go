package serve

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
	"github.com/smagew/whydiff/internal/translate"
)

// ── generating an optional section on demand ────────────────────────────────────
// The core run builds the Code map/Diagrams/Ops(env). The other passes are lazy: clicking
// Generate runs that pass's own agent against the same diff, read-only, and folds its keys
// into the map. Read-only by construction (same allowlist as ask/plan) — this writes only the
// report's own JSON in .whydiff, never the repo.

type section struct {
	agent string
	keys  []string
}

// Sections is the SECTIONS table: a lazy section = one agents/<name>.md + one entry here.
var Sections = map[string]section{
	"story":     {"summariser", []string{"story"}},
	"standards": {"standards-reviewer", []string{"standards", "blastRadius"}},
	"tests":     {"tests-analyst", []string{"tests"}},
	"stories":   {"story-writer", []string{"userStories"}},
	// Diagrams are a core pass, but they can be re-run on demand: when the generated mermaid
	// doesn't parse, the viewer offers "Regenerate diagrams", which re-runs the diagrammer
	// through this same endpoint and replaces the map's diagrams.
	"diagrams": {"diagrammer", []string{"diagrams"}},
}

var frontmatter = regexp.MustCompile(`^---(?s:.)*?\n---\n`)

func (s *Server) buildSectionPrompt(name, lang string) string {
	sec := Sections[name]
	// The agent's own instructions carry its expertise; strip the frontmatter and override
	// its "write to a file" protocol — here it prints, read-only.
	md := jsstr.Trim(frontmatter.ReplaceAllLiteralString(string(whydiff.File("agents/"+sec.agent+".md")), ""))
	keyList := make([]string, len(sec.keys))
	for i, k := range sec.keys {
		keyList[i] = `"` + k + `": …`
	}
	return `You are the whydiff "` + sec.agent + `" analysis pass, run on demand to add ONE section to an existing review map.

Follow these pass instructions:
"""
` + md + `
"""

Grounding for THIS run:
REPO: ` + s.repo + `
DIFF: ` + filepath.Join(s.reviewDir, "diff.patch") + `
MANIFEST: ` + filepath.Join(s.reviewDir, "manifest.json") + `
MAP (the report so far, for context only): ` + s.mapPath + `
REPORT_LANGUAGE: ` + str(or(lang, "en")) + `

Read the diff and whatever code you need, then produce your result.

OUTPUT CONTRACT — this OVERRIDES any instruction above about writing to a file (` + bt + `OUT:` + bt + `). You have read-only tools and MUST NOT write anything. Reply with NOTHING but one fenced json block, nothing before or after it:
` + fence + `json
{ ` + strings.Join(keyList, ", ") + ` }
` + fence + `
Use exactly these top-level keys (` + strings.Join(sec.keys, ", ") + `), each shaped as the pass documents and the schema requires. No prose, no other fenced blocks.`
}

// readMapValue is JSON.parse(readFileSync(mapPath, 'utf8')) in the journal's value model,
// with V8's message on a parse failure.
func (s *Server) readMapValue() (any, []byte, error) {
	data, err := os.ReadFile(s.mapPath)
	if err != nil {
		return nil, nil, errors.New(core.NodeFSError(err, s.mapPath))
	}
	if _, err := core.ParseJSON(data); err != nil {
		return nil, nil, err
	}
	v, err := review.Parse(data)
	return v, data, err
}

func (s *Server) generateSection(w http.ResponseWriter, payload any) {
	name := str(or(get(payload, "section"), ""))
	sec, ok := Sections[name]
	if !ok {
		writeJSON(w, 400, review.NewObj("error", "unknown section: "+name))
		return
	}
	lang := "en"
	if m, _, err := s.readMapValue(); err == nil {
		lang = str(or(get(get(m, "meta"), "lang"), "en"))
	}
	st := startStream(w)
	s.inFlight.Add(1)
	defer func() { s.inFlight.Add(-1); st.end() }()
	s.logf("  + generate %s\n", name)
	err := func() error {
		// Forward the pass's tool steps, and — once — the moment it stops reading and starts
		// writing its answer (first text/delta). That read→write transition is the real signal
		// the viewer uses to advance its progress bar past the exploration phase.
		wrote := false
		reply, err := s.run(s.buildSectionPrompt(name, lang), func(ev event) {
			if ev.Kind == "step" {
				st.emit(ev.obj())
			} else if !wrote && (ev.Kind == "text" || ev.Kind == "delta") {
				wrote = true
				st.emit(review.NewObj("kind", "phase", "phase", "writing"))
			}
		}, runOpts{timeout: s.genTimeout})
		if err != nil {
			return err
		}
		_, raw := tailJSON(reply)
		if !isObject(raw) {
			return errors.New("the pass returned no JSON block")
		}
		patch := review.NewObj()
		for _, k := range sec.keys {
			if v := get(raw, k); !nullish(v) {
				patch.Set(k, v)
			}
		}
		if len(patch.Keys()) == 0 {
			return fmt.Errorf("the pass returned none of: %s", strings.Join(sec.keys, ", "))
		}
		m, _, err := s.readMapValue()
		if err != nil {
			return err
		}
		mo, ok := m.(*review.Obj)
		if !ok {
			return errors.New("the map is not a JSON object")
		}
		for _, k := range patch.Keys() {
			mo.Set(k, patch.Get(k))
		}
		gen := []any{}
		seen := map[string]bool{}
		prev, _ := mo.Get("generated").([]any)
		for _, g := range append(append([]any{}, prev...), name) {
			if k := review.Stringify(g, 0); !seen[k] {
				seen[k] = true
				gen = append(gen, g)
			}
		}
		mo.Set("generated", gen)
		if err := os.WriteFile(s.mapPath, []byte(review.Stringify(mo, 2)), 0o666); err != nil {
			return err
		}
		if err := s.rebuildPage(); err != nil {
			return err
		}
		s.logf("  ✓ generated %s (%s)\n", name, strings.Join(patch.Keys(), ", "))
		return nil
	}()
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "timed out") {
			msg += " — this pass reads the whole diff; restart the server with --gen-timeout <ms> to allow more time"
		}
		s.logf("  ✗ generate %s: %s\n", name, err.Error())
		st.emit(review.NewObj("kind", "error", "error", msg))
		return
	}
	st.emit(review.NewObj("kind", "done", "section", name))
}

// ── translating the report on demand ───────────────────────────────────────────
// Only when the reader asks (the language menu's Translate), never as part of a run: it is a
// paid model call. The strings go out in batches of translate.Chunk, a few at a time, each a
// read-only call with no repo access needed (the text is in the prompt). Each batch is saved
// as it lands, so a stopped run resumes where it ended and an update after a Generate sends
// only the new text. The map itself is never touched.
const translateParallel = 3

func (s *Server) translateReport(w http.ResponseWriter, payload any) {
	lang := str(or(get(payload, "lang"), ""))
	if !translate.LangRE.MatchString(lang) {
		writeJSON(w, 400, review.NewObj("error", "lang wants a language code such as de, ru or pt-BR"))
		return
	}
	m, raw, err := s.readMapValue()
	if err != nil {
		writeJSON(w, 500, review.NewObj("error", err.Error()))
		return
	}
	if str(or(get(get(m, "meta"), "lang"), "en")) == lang && strictEq(or(get(get(m, "meta"), "lang"), "en"), lang) {
		writeJSON(w, 400, review.NewObj("error", "the report is already in "+lang))
		return
	}
	cat := translate.ReadCatalog(s.reviewDir, lang)
	p, err := translate.MakePlan(raw, cat)
	if err != nil {
		writeJSON(w, 500, review.NewObj("error", err.Error()))
		return
	}
	st := startStream(w)
	s.inFlight.Add(1)
	defer func() { s.inFlight.Add(-1); st.end() }()
	s.logf("  + translate %s (%d strings)\n", lang, len(p.Items))
	batches := translate.Chunks(p.Items, translate.Chunk)
	var mu sync.Mutex
	done, taken, refused, failed := 0, 0, 0, 0
	st.emit(review.NewObj("kind", "progress", "done", 0, "total", len(batches)))
	queue := make(chan []translate.Item, len(batches))
	for _, b := range batches {
		queue <- b
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(translateParallel, len(batches)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range queue {
				err := func() error {
					out, err := s.run(translate.PromptFor(lang, b), func(event) {}, runOpts{tools: "Read", timeout: s.genTimeout, model: "sonnet"})
					if err != nil {
						return err
					}
					reply := translate.ParseReply(out)
					if reply == nil {
						return errors.New("the reply held no JSON object")
					}
					mu.Lock()
					defer mu.Unlock()
					t, r, err := translate.MergeReply(cat, p, reply)
					if err != nil {
						return err
					}
					taken += t
					refused += r
					return translate.WriteCatalog(s.reviewDir, cat)
				}()
				mu.Lock()
				if err != nil {
					failed++
					s.logf("  ! translate batch: %s\n", err.Error())
				}
				done++
				st.emit(review.NewObj("kind", "progress", "done", done, "total", len(batches)))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	err = func() error {
		if taken == 0 && len(p.Items) > 0 {
			if failed > 0 {
				return errors.New("every batch failed — see the server log")
			}
			return errors.New("nothing came back translated")
		}
		if err := translate.WriteCatalog(s.reviewDir, cat); err != nil {
			return err
		}
		return s.rebuildPage()
	}()
	if err != nil {
		s.logf("  ✗ translate %s: %s\n", lang, err.Error())
		st.emit(review.NewObj("kind", "error", "error", err.Error()))
		return
	}
	line := fmt.Sprintf("  ✓ translated %s: %d strings", lang, taken)
	if refused > 0 {
		line += fmt.Sprintf(", %d kept in the original", refused)
	}
	if failed > 0 {
		line += fmt.Sprintf(", %d batch(es) failed", failed)
	}
	s.logf("%s\n", line)
	st.emit(review.NewObj("kind", "done", "lang", lang, "taken", taken, "refused", refused, "failedBatches", failed))
}
