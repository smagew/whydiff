#!/usr/bin/env node
// Captures golden outputs of templates/viewer-logic.mjs, run by Node, so the Go side (goja,
// internal/jsl) can be held to exactly the same results. Re-run after changing viewer-logic.mjs:
//   node tools/golden/viewer-logic.mjs
import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'
import * as L from '../../templates/viewer-logic.mjs'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const out = join(root, 'internal', 'jsl', 'testdata')
mkdirSync(out, { recursive: true })

const rm = JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))
const strings = L.translatableStrings(rm)
// A catalog that translates every other string (upper-cased), keeping code spans intact.
const catalog = {}
strings.forEach(({ id, text }, i) => { if (i % 2 === 0) catalog[id] = { src: text, text: text.replace(/(^|<\/code>)([^<]*)/g, (_, a, b) => a + b.toUpperCase()) } })

const cases = {
  translatableStrings: { args: [rm], out: strings },
  applyTranslation: { args: [rm, catalog], out: L.applyTranslation(rm, catalog) },
  untranslated: { args: [rm, catalog], out: L.untranslated(rm, catalog) },
  normalizeMap: { args: [rm], out: L.normalizeMap(JSON.parse(JSON.stringify(rm))) },
  buildFileTree: { args: [Object.keys(rm.files)], out: L.buildFileTree(Object.keys(rm.files)) },
  acceptTranslation: { args: ['use <code>retry()</code> here', 'используй <code>retry()</code> тут'], out: L.acceptTranslation('use <code>retry()</code> here', 'используй <code>retry()</code> тут') },
}
if (rm.storyboard) cases.storyboardMermaid = { args: [rm.storyboard], out: L.storyboardMermaid(rm.storyboard) }
writeFileSync(join(out, 'golden.json'), JSON.stringify(cases, null, 1) + '\n')
console.log(`wrote ${Object.keys(cases).length} cases to ${join(out, 'golden.json')}`)
