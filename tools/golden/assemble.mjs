#!/usr/bin/env node
// Captures golden outputs of scripts/assemble.mjs (Node) for internal/assemble:
//   node tools/golden/assemble.mjs
// Each case is a directory under internal/assemble/testdata/cases/<name>/ holding the inputs
// (review-map.json, translations/, review.log.jsonl, repo/) and args.json (the command line,
// run with the case directory as cwd). The Node run's exit code, stdout and stderr go to
// expected.json; the HTML to expected.html.gz.
//
// Masks, applied identically to the Go output by the Go test:
//  - the mermaid and highlight.js bundles (`<script>\n…\n</script>`) become @@MERMAID_BUNDLE@@
//    and @@HLJS_BUNDLE@@. They are 3.7 MB of third-party bytes copied verbatim, and whether they
//    are present is a property of the build (node_modules for Node, `make bundles` for Go), not
//    of the assembler. The mask is a replacement of the EXACT inlined form, so a Go assembler
//    that escaped or framed a bundle differently would leave it unmasked and fail.
//  - the plugin version in the footer becomes @@VERSION@@, so a release bump does not
//    invalidate every golden. Its escaping is checked by the hostile case's other fields.
// Re-run after any change to templates/viewer.html, viewer-logic.mjs or storyboard-icons.json:
// the goldens embed the template.
import { readFileSync, writeFileSync, mkdirSync, rmSync, existsSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { spawnSync } from 'node:child_process'
import { gzipSync } from 'node:zlib'
import { fileURLToPath } from 'node:url'
import { appendEvents } from '../../scripts/review.mjs'
import { plan, mergeReply, readCatalog, writeCatalog } from '../../scripts/translate.mjs'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const testdata = join(root, 'internal', 'assemble', 'testdata')
const casesDir = join(testdata, 'cases')
rmSync(casesDir, { recursive: true, force: true })
mkdirSync(casesDir, { recursive: true })

const base = () => JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))
const write = (p, data) => { mkdirSync(dirname(p), { recursive: true }); writeFileSync(p, data) }
const cases = []
const addCase = (name, map, args, extra = () => {}) => {
  const dir = join(casesDir, name)
  mkdirSync(dir, { recursive: true })
  if (map !== null) write(join(dir, 'review-map.json'), typeof map === 'string' ? map : JSON.stringify(map, null, 2))
  extra(dir)
  write(join(dir, 'args.json'), JSON.stringify(args))
  cases.push({ name, dir, args })
}

// 1. The reference example, as shipped.
addCase('example', base(), ['review-map.json', '--out', 'out.html'])

// 2. With a journal: every kind of exchange the served page writes, plus a torn last line.
addCase('journal', base(), ['review-map.json', '--journal', '.', '--out', 'out.html'], (dir) => {
  const now = '2026-08-15T10:00:00.000Z'
  const anchor = { kind: 'story', key: 'story:1', label: 'The limiter', lang: 'en' }
  appendEvents(dir, [
    { type: 'note.added', noteId: 'n_aaaaaa', by: 'reviewer', kind: 'question', anchor, text: 'Why a token bucket?' },
    { type: 'note.added', by: 'claude', kind: 'answer', anchor, text: 'Bursts. See `rateLimit.ts:12`.', steps: ['read src/middleware/rateLimit.ts'], replyTo: 'n_aaaaaa' },
    { type: 'note.added', noteId: 'n_bbbbbb', by: 'reviewer', kind: 'instruction', anchor: { kind: 'finding', key: 'finding:0' }, text: 'Make the window configurable' },
    { type: 'note.added', by: 'claude', kind: 'report', anchor: { kind: 'finding', key: 'finding:0' }, text: 'Plan: </script> safe?', plan: { spec: 'configurable window', acceptance: { type: 'manual', what: 'check' }, files: ['src/config.ts'], risks: [], questions: [] }, replyTo: 'n_bbbbbb' },
    { type: 'task.opened', taskId: 't_cccccc', anchor: { kind: 'finding', key: 'finding:0' }, threadKey: 'finding:0', origin: 'reviewer', from: null, spec: 'configurable window', acceptance: { type: 'manual', what: 'check' }, state: 'open' },
    { type: 'task.state', taskId: 't_cccccc', state: 'in_progress' },
    { type: 'note.added', by: 'reviewer', kind: 'note', anchor: { kind: 'diagram-node', key: 'diagram:0:auth', label: 'Request path → Auth' }, text: 'Auth runs first   then the limiter.' },
  ], { now })
  writeFileSync(join(dir, 'review.log.jsonl'), readFileSync(join(dir, 'review.log.jsonl'), 'utf8') + '{"type":"note.add')
  rmSync(join(dir, 'review.json'), { force: true })
})

// 3. A journal directory with no log at all.
addCase('journal-empty', base(), ['review-map.json', '--journal', 'nowhere', '--out', 'out.html'])

// 4. Translations: two real catalogs (one translating diagram labels, so data-src-orig is
// baked), a catalog whose strings is null (typeof null is 'object': kept), a broken file
// (warned and skipped), and names the filter must ignore.
addCase('translations', base(), ['review-map.json', '--out', 'out.html'], (dir) => {
  const m = base()
  for (const [lang, wrap] of [['de', (t) => '«' + t + '»'], ['pt-BR', (t) => t.replace(/e/g, 'é')]]) {
    const cat = readCatalog(dir, lang)
    const p = plan(m, cat)
    mergeReply(cat, p, Object.fromEntries(p.items.map(({ k, text }) => [k, wrap(text)])))
    writeCatalog(dir, cat)
  }
  write(join(dir, 'translations', 'fr.json'), JSON.stringify({ strings: null, ui: { tab: 'x' } }))
  write(join(dir, 'translations', 'es.json'), '{"strings": {"a": 1},')
  write(join(dir, 'translations', 'it.json'), JSON.stringify(['not', 'a', 'catalog']))
  write(join(dir, 'translations', 'de.todo.json'), '{}')
  write(join(dir, 'translations', 'README.json'), '{}')
})

// 5. Full-file embeds: one plain, one with a BOM, CRLF, U+2028 and invalid UTF-8, one missing
// (degrades with a warning), one given as an absolute-looking path that does not exist.
{
  const m = base()
  const paths = Object.keys(m.files)
  m.files[paths[0]].embedFull = true
  m.files[paths[1]].embedFull = true
  m.files[paths[2]].embedFull = true
  m.fullFiles = { 'stale/entry.ts': 'kept as is' }
  addCase('embed', m, ['review-map.json', '--repo', 'repo', '--out', 'out.html'], (dir) => {
    write(join(dir, 'repo', paths[0]), '# Rate limiting\n\nSee </script> and $& and __TITLE__.\n')
    write(join(dir, 'repo', paths[1]), Buffer.concat([Buffer.from('﻿export const a = 1\r\n//   sep\n'), Buffer.from([0xff, 0xfe, 0x41, 0xc3]), Buffer.from('\n')]))
  })
  addCase('embed-no-repo', m, ['review-map.json', '--out', 'out.html'])
  // A fullFiles that is not an object: kept as is when nothing is embedded; an array silently
  // loses what is set on it; a primitive throws (the module is strict).
  addCase('fullfiles-string', { ...base(), fullFiles: 'x' }, ['review-map.json', '--out', 'out.html'])
  addCase('fullfiles-array-embed', { ...m, fullFiles: [] }, ['review-map.json', '--repo', 'repo', '--out', 'out.html'], (dir) => {
    write(join(dir, 'repo', paths[0]), 'text\n')
  })
  addCase('fullfiles-string-embed', { ...m, fullFiles: 'x' }, ['review-map.json', '--repo', 'repo', '--out', 'out.html'], (dir) => {
    write(join(dir, 'repo', paths[0]), 'text\n')
  })
}

// 6. A map drifted from the schema (warned, still assembled) — tests/viewer-degrade.mjs.
{
  const m = base()
  for (const g of m.groups) { delete g.name; delete g.role; delete g.tag; delete g.why }
  m.ops = { ...(m.ops || {}), migrations: [{ name: '0806_add_flag', note: 'adds a nullable column' }], deploy: [{ step: 'run migrate' }] }
  addCase('drift', m, ['review-map.json', '--out', 'out.html'])
}

// 7. Legacy diagram colour (tests/design.mjs): classDef/style colour lines go, the rest stays.
{
  const m = base()
  m.diagrams[0].mermaid += '\n    classDef added fill:#e2f2e6,stroke:#1a7f37,color:#14521f\n    style A fill:#ff0000,stroke:#00ff00'
    + '\n\tstyle B stroke-width:2px\n  style C color : red\r\n classDef x y\nclassDefNot kept\n\n\n\n\nA --> B   \n  \n'
  m.diagrams[1].mermaid = 'flowchart LR\n  X:::changed --> Y\n'
  addCase('legacy-colour', m, ['review-map.json', '--out', 'out.html'])
}

// 8. A storyboard and no diagrams: no mermaid bundle is inlined (only `diagrams` counts).
{
  const m = base()
  delete m.diagrams
  m.storyboard.cards[0].files = [...(m.storyboard.cards[0].files || []), ...(m.storyboard.cards[0].files || [])]
  addCase('storyboard-only', m, ['review-map.json', '--out', 'out.html'])
}

// 9. Hostile text: $-patterns, placeholders and </script> inside the map, quotes and & in
// paths, a title that is missing (falls back to ref), captions with allowed and other tags.
{
  const m = base()
  m.meta.project = 'p$&<b>__WHYDIFF_VERSION__'
  delete m.meta.title
  m.meta.ref = "main..x$' — __REVIEW_MAP_JSON__"
  m.intent = 'Ends a tag: </script><script>alert(1)</script> and $1 $$ __VIEWER_LOGIC__   '
  m.diagrams[0].title = 'T <i>x</i> & "q"'
  m.diagrams[0].caption = 'A <code>x()</code> <b>b</b> <script>no</script> <em>e</em>'
  const odd = 'a/b/c/"d&e" <x>.ts'
  m.files[odd] = { ...Object.values(m.files)[0] }
  m.groups[0].files.push(odd)
  m.diagrams[0].files = [odd, Object.keys(m.files)[0]]
  m.diagrams[1].caption = ''
  m.storyboard.title = ''
  addCase('hostile', m, ['review-map.json', '--out', 'out.html'])
}

// 10. Broken cross-references: fatal, nothing written.
{
  const m = base()
  m.groups[0].files.push('no/such/file.ts')
  addCase('integrity', m, ['review-map.json', '--out', 'out.html'])
}

// 11. The default output path (the map's own name, .json → .html).
addCase('default-out', base(), ['review-map.json'])
// 12. assemble.mjs takes the first argument not starting with -- as the map, so a flag's value
// given before the map is read as the map (here: the directory '.', which fails to read).
addCase('flag-first', base(), ['--journal', '.', 'review-map.json'])
// 13. An empty first non-flag argument is no map at all: the usage line.
addCase('usage', base(), ['--out', '', 'review-map.json'])
// 14. A map that is not JSON.
addCase('bad-json', '{"meta": {', ['review-map.json'])

// ── run Node on every case ────────────────────────────────────────────────────────
const bundle = (p) => existsSync(p) ? '<script>\n' + readFileSync(p, 'utf8').replace(/<\/script/g, '<\\/script') + '\n</script>' : null
const mermaid = bundle(join(root, 'node_modules', 'mermaid', 'dist', 'mermaid.min.js'))
const hljs = bundle(join(root, 'node_modules', '@highlightjs', 'cdn-assets', 'highlight.min.js'))
if (!mermaid || !hljs) { console.error('run npm ci first: the goldens are captured with both bundles present'); process.exit(1) }
const version = JSON.parse(readFileSync(join(root, '.claude-plugin', 'plugin.json'), 'utf8')).version
const mask = (html) => html.split(mermaid).join('@@MERMAID_BUNDLE@@').split(hljs).join('@@HLJS_BUNDLE@@')
  .replace(`<span class="fs-ver">whydiff ${version}</span>`, '<span class="fs-ver">whydiff @@VERSION@@</span>')

for (const c of cases) {
  const r = spawnSync(process.execPath, [join(root, 'scripts', 'assemble.mjs'), ...c.args], { cwd: c.dir, encoding: 'utf8' })
  // assemble.mjs's own choice of output path.
  const opt = (n) => { const i = c.args.indexOf(n); return i >= 0 ? c.args[i + 1] : null }
  const jsonArg = c.args.find(a => !a.startsWith('--'))
  const outPath = jsonArg ? join(c.dir, opt('--out') || jsonArg.replace(/\.json$/, '.html')) : null
  let html = null
  if (outPath && existsSync(outPath) && outPath !== c.dir && !outPath.endsWith('.json')) { html = readFileSync(outPath, 'utf8'); rmSync(outPath) }
  // An uncaught error prints a stack trace naming Node internals and local paths; only its
  // message line ("SyntaxError: …") is the contract, and the Go side prints the message.
  const crash = /\n\s+at /.test(r.stderr)
  const stderr = crash ? (/^\w*Error: (.*)$/m.exec(r.stderr) || [, r.stderr])[1] + '\n' : r.stderr
  writeFileSync(join(c.dir, 'expected.json'), JSON.stringify({ status: r.status, crash, stdout: r.stdout, stderr, html: html !== null }, null, 1) + '\n')
  if (html !== null) writeFileSync(join(c.dir, 'expected.html.gz'), gzipSync(mask(html), { level: 9 }))
  console.log(`${c.name}: exit ${r.status}${html ? `, ${Math.round(html.length / 1024)} KB` : ''}`)
}
