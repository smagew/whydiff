#!/usr/bin/env node
// The print / PDF layout. A map assembled with a journal is loaded, print media is emulated,
// and we assert the two kinds of review annotation travel into the PDF DIFFERENTLY:
//  • QUESTIONS become an in-document link at their place → a "Questions" appendix (the print
//    keeps # links as real PDF links, or the app restores them from link locators), linked both
//    ways.
//  • NOTES are comments on a place. In the browser print fallback each note prints as a
//    footnote AT its place (not dumped in an appendix). The desktop Export-PDF path instead
//    returns a locator manifest (window.__whydiffPreparePrint forComments) and suppresses the
//    inline footnote, so the app can inject real PDF comment annotations (tested in the app).
// There must be NO combined "Notes & questions" heading. No real printing happens here.

import { readFileSync, writeFileSync, mkdtempSync } from 'node:fs'
import { execFileSync } from 'node:child_process'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { assemble } from './whydiff-bin.mjs'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const fail = (m) => { console.error(`FAIL: ${m}`); process.exit(1) }
const ok = (c, m) => { if (!c) fail(m) }

const work = mkdtempSync(join(tmpdir(), 'whydiff-print-'))
const rm = JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))
for (const f of Object.values(rm.files)) delete f.embedFull
writeFileSync(join(work, 'review-map.json'), JSON.stringify(rm))
const ev = (o) => JSON.stringify({ at: '2026-08-15T00:00:00Z', by: 'ag', ...o })
writeFileSync(join(work, 'review.log.jsonl'), [
  // A NOTE on one diagram node…
  ev({ type: 'note.added', noteId: 'n1', kind: 'note', anchor: { kind: 'diagram-node', key: 'diagram:0:auth', label: 'Request path → Auth' }, text: 'PRINT-ME: the auth gate before the limiter.' }),
  // …and a QUESTION (with its answer) on another node of the same diagram.
  ev({ type: 'note.added', noteId: 'q1', kind: 'question', anchor: { kind: 'diagram-node', key: 'diagram:0:limiter', label: 'Rate limiter' }, text: 'ASK-ME: where does the bucket state live?' }),
  ev({ type: 'note.added', noteId: 'a1', kind: 'answer', replyTo: 'q1', anchor: { kind: 'diagram-node', key: 'diagram:0:limiter', label: 'Rate limiter' }, text: 'ANSWER-ME: in Redis, keyed by user.' }),
].join('\n') + '\n')

const html = join(work, 'review-map.html')
assemble([join(work, 'review-map.json'), '--journal', work, '--out', html], { stdio: 'inherit' })

const browser = await chromium.launch()
const page = await browser.newPage({ viewport: { width: 1400, height: 1000 } })
const errors = []
page.on('pageerror', (e) => errors.push(`pageerror: ${e.message}`))
await page.goto('file://' + html)
await page.locator('#tabs .tab[data-pane="diagrams"]').click()
await page.waitForSelector('#pane-diagrams pre.mermaid > svg', { timeout: 15000 })

const disp = (sel) => page.evaluate((s) => { const e = document.querySelector(s); return e ? getComputedStyle(e).display : 'MISSING' }, sel)
const text = (sel) => page.evaluate((s) => document.querySelector(s)?.textContent || '', sel)

// The content PDF button is shown on a tab with content, and hidden on an un-generated one.
ok(await page.locator('.content-pdf').count() === 1, 'the report content should show a PDF button')
ok(await disp('.content-tools') !== 'none', 'the PDF button should be visible on a content tab (diagrams)')
await page.locator('#tabs .tab[data-pane="stories"]').click(); await page.waitForTimeout(120)  // User stories is the un-generated (lazy) pane
ok(await disp('.content-tools') === 'none', 'the PDF button should be hidden on an un-generated tab (User stories placeholder)')
await page.locator('#tabs .tab[data-pane="diagrams"]').click(); await page.waitForTimeout(120)

// Outside the desktop app (this is a plain browser), the PDF button does NOT print: real PDF
// export (notes as comments) needs the app's print engine. It stays visible, carries an "app only"
// tooltip, and on click shows a popover with a download link — never window.print().
ok(await page.locator('.content-pdf.app-only').count() === 1, 'in the browser the PDF button is marked app-only')
ok((await text('.content-pdf .cp-tip')).length > 0, 'the button carries an app-only tooltip')
const clickResult = await page.evaluate(async () => {
  let printed = false; window.print = () => { printed = true }
  document.querySelector('.content-pdf').click()
  await new Promise((r) => setTimeout(r, 50))
  return { printed, pop: !!document.querySelector('.pdf-pop'), href: document.querySelector('.pdf-pop a.pp-get')?.getAttribute('href') || '' }
})
ok(!clickResult.printed, 'the browser PDF button must NOT call window.print()')
ok(clickResult.pop, 'clicking the browser PDF button shows the get-the-app popover')
// The link must target the moving APP release (app-latest), NOT the repo-wide /releases/latest,
// which is a plugin release with no installer (the "wrong link" bug). And a stable asset name.
ok(/\/releases\/download\/app-latest\/whydiff-(mac|win|linux)-[\w.]+/.test(clickResult.href),
  `the popover must link to an app-latest installer, not the plugin release (got "${clickResult.href}")`)
ok(!/\/releases\/latest(\/|$)/.test(clickResult.href), 'must NOT use the repo-wide /releases/latest (that is the plugin, no installer)')
// The footer carries the same download CTA.
ok(await page.locator('.footstrip .fs-app').count() === 1, 'the footer shows a "download the app" link')
ok(/\/releases\/download\/app-latest\/whydiff-/.test(await page.locator('.footstrip .fs-app').getAttribute('href') || ''), 'the footer link points at an app-latest installer')

// The notes/questions are built at print time (beforeprint), not on load.
ok(['none', 'MISSING'].includes(await disp('.printnotes')), 'the questions appendix must not be visible on screen')
await page.evaluate(() => window.dispatchEvent(new Event('beforeprint')))
await page.waitForTimeout(200)

// ── QUESTIONS → a "Questions" appendix, linked to/from the place ──────────────
await page.emulateMedia({ media: 'print' })
ok(await disp('.printnotes') === 'block', 'the questions appendix must print')
const appendix = await text('.printnotes')
ok(/Questions/.test(appendix), 'the appendix is titled "Questions"')
ok(!/Notes\s*&\s*questions/i.test(appendix), 'there must be NO combined "Notes & questions" heading')
ok(appendix.includes('ASK-ME') && appendix.includes('ANSWER-ME'), 'the question and its answer travel into the appendix')
ok(!appendix.includes('PRINT-ME'), 'a NOTE must NOT be dumped into the questions appendix')

// ── NOTE → a footnote AT its place (browser fallback), not in the appendix ────
ok(await page.locator('.pn-inline-note').count() >= 1, 'a note should print as a footnote at its place')
ok((await text('.pn-inline-note')).includes('PRINT-ME'), 'the note footnote carries the note text')
// A diagram note's footnote goes BELOW the diagram (a direct child of the .diagram card), never
// into the flex .dg-head — which squeezed the notes into a narrow right column and inflated the
// header enough to break a tall diagram onto the next page (the "you broke everything" report).
ok(await page.locator('.dg-head .pn-inline-note').count() === 0, 'a diagram note footnote must NOT land in the flex .dg-head (it squeezes the header and splits the diagram)')
ok(await page.locator('.diagram > .pn-inline-note').count() >= 1, 'a diagram note footnote must sit below the diagram, as a direct child of the .diagram card')

// Every question marker links to an appendix entry that exists, and back again.
const linkOk = await page.evaluate(() => {
  const refs = [...document.querySelectorAll('.pnref a, .pn-diagram-notes a')]
  if (!refs.length) return 'no question link was placed at the annotated place'
  for (const a of refs) { const id = a.getAttribute('href').slice(1); if (!document.getElementById(id)) return `question link → #${id} has no target` }
  for (const back of document.querySelectorAll('.printnotes .pn-back')) { const id = back.getAttribute('href').slice(1); if (!document.getElementById(id)) return `back-link → #${id} has no target` }
  return 'ok'
})
ok(linkOk === 'ok', `question links broken: ${linkOk}`)

// No wasted first page: the first printed diagram must not force a page break before itself
// (only diagrams after another one start a fresh page). Chromium drops a forced break at the very
// start of the document, which hid this; WebKit — the desktop app's print engine on macOS —
// honours it and printed a blank first page. The old `:first-of-type` exemption never matched:
// the hidden .dg-tabs div comes first among the diagrams' siblings.
const breaks = await page.evaluate(() => [...document.querySelectorAll('#pane-diagrams .diagram')]
  .filter((d) => getComputedStyle(d).display !== 'none').map((d) => getComputedStyle(d).breakBefore))
ok(breaks.length >= 2, `need at least two printed diagrams to check the breaks (got ${breaks.length})`)
ok(breaks[0] !== 'page', `the first printed diagram must not force a page break before it (got ${breaks[0]}) — WebKit prints a blank first page`)
ok(breaks.slice(1).every((b) => b === 'page'), `every later diagram starts on a fresh page (got ${breaks.join(', ')})`)

// Interactive chrome drops in print.
for (const sel of ['#tabs', '.rightcol', '.footstrip', '.askpanel', '#title', '.kicker']) {
  const d = await disp(sel)
  ok(d === 'none' || d === 'MISSING', `[print] ${sel} should be hidden (got ${d})`)
}

// ── Desktop comment path: preparePrint(forComments) returns a locator manifest and
//    suppresses the inline note footnote (the app turns notes into real PDF comments) ──
await page.emulateMedia({ media: 'screen' })
await page.locator('#tabs .tab[data-pane="diagrams"]').click()
const manifest = await page.evaluate(() => window.__whydiffPreparePrint({ tab: 'diagrams', forComments: true }))
await page.waitForTimeout(300)
ok(Array.isArray(manifest) && manifest.length === 1, `the manifest should carry one annotated place (got ${JSON.stringify(manifest)?.slice(0, 120)})`)
ok(manifest[0].anchorKey === 'diagram:0:auth', 'the manifest place is the note anchor')
ok(manifest[0].notes?.[0]?.contents.includes('PRINT-ME'), 'the manifest carries the note text')
ok(manifest[0].notes?.[0]?.author === 'ag', 'the manifest carries the note author')
// The locator token MUST be letters-only. Digits lose their ToUnicode mapping in some print
// fonts and read back from the produced PDF as NUL ( ), so a token like "WDX000WDX" becomes
// "WDX\0\0\0WDX" and is never found — the exact bug that shipped zero comments. (Reproduced only
// on real Electron printToPDF, not Playwright page.pdf, so this format check is the CI guard.)
ok(manifest.every((m) => /^WDX[A-Za-z]+WDX$/.test(m.token)), `locator tokens must be letters-only (got ${JSON.stringify(manifest.map((m) => m.token))})`)
// The note is on a diagram NODE, so its locator is an SVG <text> injected into the diagram at
// the node (exact placement), not an HTML caption glyph.
ok(await page.locator('#pane-diagrams svg .wdx-loc-svg').count() >= 1, 'a diagram-node note must get an SVG locator at the node (exact placement)')
const glyphPainted = await page.evaluate(() => { const g = document.querySelector('#pane-diagrams svg .wdx-loc-svg'); const s = getComputedStyle(g); return s.display !== 'none' && s.visibility !== 'hidden' && parseFloat(s.fontSize) > 0 })
ok(glyphPainted, 'the SVG locator must be painted (so it lands in the PDF text stream)')
ok(await page.locator('.pn-inline-note').count() === 0, 'the inline note footnote must be suppressed in the comment path (the app makes a real PDF comment)')
// The comment path also marks each in-document link (question [N] ↔ its appendix entry) so the
// app can restore links an engine drops (WebKitGTK prints none). Tokens letters-only (as
// above), every token in the page, painted, and taking no room (the print layout must not move).
const linkMarks = await page.evaluate(() => {
  const links = window.__whydiffPrintLinks?.() || []
  const all = [...document.querySelectorAll('.wdx-loc')]
  const find = (t) => all.find((g) => g.textContent === t)
  const bad = []
  for (const l of links) for (const t of [l.start, l.end, l.target]) {
    const g = find(t)
    if (!/^WDL[A-Z]+$/.test(t.replace(/KLDW$|TLDW$/, ''))) bad.push(`token ${t} is not letters-only`)
    if (!g) { bad.push(`token ${t} is not in the page`); continue }
    const s = getComputedStyle(g)
    if (s.position !== 'absolute') bad.push(`${t} takes room in the layout`)
    if (s.display === 'none' || s.visibility === 'hidden' || s.opacity === '0' || !(parseFloat(s.fontSize) > 0)) bad.push(`${t} is not painted`)
  }
  return { n: links.length, scale: links.every((l) => l.scale > 1), bad }
})
ok(linkMarks.n >= 2, `the question link and its back link should both be marked (got ${linkMarks.n})`)
ok(linkMarks.scale, 'each link mark says how much taller its link text is than the glyph')
ok(!linkMarks.bad.length, `link marks: ${linkMarks.bad.join('; ')}`)

// A wide diagram must FIT the page: mermaid can lay a node out past its SVG viewBox (clipped),
// and printToPDF fires beforeprint, so the re-fit must survive that event without re-render.
await page.evaluate(() => window.__whydiffPreparePrint({ tab: 'diagrams' }))
await page.waitForTimeout(500)
await page.evaluate(() => window.dispatchEvent(new Event('beforeprint')))
await page.waitForTimeout(200)
const clipped = await page.evaluate(() => {
  let n = 0
  for (const svg of document.querySelectorAll('#pane-diagrams .mermaid-box svg')) {
    const sr = svg.getBoundingClientRect()
    n += [...svg.querySelectorAll('.node')].filter((el) => el.getBoundingClientRect().right > sr.right + 2).length
  }
  return n
})
ok(clipped === 0, `${clipped} diagram node(s) hang past the SVG edge after beforeprint — the PDF would clip them`)

if (errors.length) fail('page errors:\n' + errors.join('\n'))
await browser.close()
console.log('OK: print/PDF — questions link to a Questions appendix, notes print at their place (no combined heading), the desktop comment path returns a locator manifest + painted glyph and suppresses the footnote, chrome drops, no diagram clips')
