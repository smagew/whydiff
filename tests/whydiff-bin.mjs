// The whydiff Go binary for the test suites: `assemble` and `serve` run in Go now, so the
// viewer tests exercise the HTML the shipped binary produces, not the retired Node scripts.
//
//   import { whydiff, assemble } from './whydiff-bin.mjs'
//   assemble([mapPath, '--out', htmlPath], { stdio: 'ignore' })
//   spawn(whydiff(), ['serve', '--no-open', mapPath, ...])
//
// WHYDIFF_BIN points at a prebuilt binary. Otherwise the binary is built once into a temp path
// keyed by this checkout — `go build` relinks only when a source changed, so after the first
// suite every other one pays nothing. The browser bundles the binary embeds are copied from
// node_modules first when missing (what `make bundles` does), or diagrams would render as text.
import { execFileSync } from 'node:child_process'
import { appendFileSync, copyFileSync, existsSync, mkdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { createHash, randomBytes } from 'node:crypto'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
let bin = null

export function whydiff () {
  if (bin) return bin
  if (process.env.WHYDIFF_BIN) return (bin = process.env.WHYDIFF_BIN)
  for (const [from, to] of [
    [join(root, 'node_modules', 'mermaid', 'dist', 'mermaid.min.js'), join(root, 'bundles', 'mermaid.min.js')],
    [join(root, 'node_modules', '@highlightjs', 'cdn-assets', 'highlight.min.js'), join(root, 'bundles', 'highlight.min.js')],
  ]) if (!existsSync(to) && existsSync(from)) copyFileSync(from, to)
  const key = createHash('sha1').update(root).digest('hex').slice(0, 10)
  const out = join(tmpdir(), `whydiff-test-${key}`, process.platform === 'win32' ? 'whydiff.exe' : 'whydiff')
  execFileSync('go', ['build', '-buildvcs=false', '-o', out, './cmd/whydiff'], { cwd: root, stdio: ['ignore', 'ignore', 'inherit'] })
  return (bin = out)
}

// assemble runs `whydiff assemble <args>` with execFileSync's options (stdio etc.).
export const assemble = (args, opts = { stdio: 'inherit' }) => execFileSync(whydiff(), ['assemble', ...args], opts)

// appendEvents writes review-journal events for a test's setup the way the server stamps them
// (an id, the time, the author "reviewer" unless one is named, a noteId on a note) and appends
// them to <dir>/review.log.jsonl in one write. Unlike the server it does not validate: a test
// writes only events it knows the journal accepts.
export function appendEvents (dir, events) {
  const id = (prefix) => `${prefix}_${randomBytes(3).toString('hex')}`
  const lines = (Array.isArray(events) ? events : [events]).map((e) => {
    const ev = { id: id('ev'), at: new Date().toISOString(), by: 'reviewer', ...e }
    if (ev.type === 'note.added' && !ev.noteId) ev.noteId = id('n')
    return JSON.stringify(ev) + '\n'
  })
  mkdirSync(dir, { recursive: true })
  appendFileSync(join(dir, 'review.log.jsonl'), lines.join(''))
}

// readReview projects <dir>'s journal with `whydiff review --json`: { state: { notes, tasks, … } }.
export function readReview (dir) {
  const out = execFileSync(whydiff(), ['review', dir, '--json', '--map', join(dir, 'no-such-map.json')], { encoding: 'utf8' })
  return { state: JSON.parse(out) }
}
