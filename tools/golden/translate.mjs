#!/usr/bin/env node
// Captures golden outputs of scripts/translate.mjs (Node) for internal/translate:
//   node tools/golden/translate.mjs
// For each case: the plan (todo.json text), the strings sent (in.json text), a reply with
// taken and refused entries, and the catalog written after merging it (both from empty and on
// top of an existing catalog), plus parseReply on tricky replies.
import { readFileSync, writeFileSync, mkdirSync, mkdtempSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { tmpdir } from 'node:os'
import { fileURLToPath } from 'node:url'
import { plan, mergeReply, parseReply, writeCatalog, readCatalog, promptFor, chunks, catalogPath } from '../../scripts/translate.mjs'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const out = join(root, 'internal', 'translate', 'testdata')
mkdirSync(out, { recursive: true })
const map = JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))

// A reply for a plan: translate most, and refuse some on purpose — a dropped <code> span, a
// dropped {0} placeholder, an empty string, a non-string — so both branches are pinned.
function reply(p) {
  const r = {}
  p.items.forEach(({ k, text }, i) => {
    if (i % 7 === 3) r[k] = text.replace(/<code>[\s\S]*?<\/code>/g, 'X').replace(/\{\d+\}/g, '') + ' (lost)'
    else if (i % 11 === 5) r[k] = '   '
    else if (i % 13 === 6) r[k] = 42
    else r[k] = '«' + text + '»'
  })
  r.zzz = 'a key that is in no plan'
  return r
}

const cases = []
for (const lang of ['de', 'ru']) {
  const dir = mkdtempSync(join(tmpdir(), 'wd-tr-'))
  const empty = readCatalog(dir, lang)
  const p = plan(map, empty)
  const todo = JSON.stringify(p, null, 2)
  const inJson = JSON.stringify(Object.fromEntries(p.items.map(({ k, text }) => [k, text])), null, 1)
  const rep = reply(p)
  const cat = readCatalog(dir, lang)
  const counts = mergeReply(cat, p, rep)
  writeCatalog(dir, cat)
  const catalog = readFileSync(catalogPath(dir, lang), 'utf8')
  // A second run on top of the written catalog: only what was refused-but-not-kept and new
  // labels remain; then merge a reply again.
  const map2 = JSON.parse(JSON.stringify(map))
  map2.intent = map2.intent + ' Regenerated.'
  map2.groups[0].why = 'A regenerated reason with <code>newCall()</code>.'
  const cat2 = readCatalog(dir, lang)
  const p2 = plan(map2, cat2)
  const todo2 = JSON.stringify(p2, null, 2)
  const rep2 = Object.fromEntries(p2.items.map(({ k, text }) => [k, '2:' + text]))
  const counts2 = mergeReply(cat2, p2, rep2)
  writeCatalog(dir, cat2)
  const catalog2 = readFileSync(catalogPath(dir, lang), 'utf8')
  cases.push({ lang, map2, todo, inJson, reply: rep, counts, catalog, todo2, reply2: rep2, counts2, catalog2, prompt: promptFor(lang, chunks(p.items)[0] || []) })
}

const replies = [
  'Here you go:\n```json\n{"s0": "a"}\n```',
  '```json\n{"s0": "first"}\n```\nand again\n```json\n{"s0": "second"}\n```',
  '```\n{"s1": "no lang tag"}\n```',
  '{"s2": "bare object"}',
  '```json\n[1, 2]\n```',
  '```json\n{"bad": \n```\n{"s3": "fallback to the reply itself? no — whole text is not JSON"}',
  '  {"s4": "padded"}  \n',
  'nothing here',
]
const parsed = replies.map((r) => ({ reply: r, out: parseReply(r) }))
writeFileSync(join(out, 'golden.json'), JSON.stringify({ cases, parsed }, null, 1) + '\n')
console.log(`wrote ${cases.length} translate cases and ${parsed.length} parseReply cases`)
