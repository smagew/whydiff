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
import { copyFileSync, existsSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { createHash } from 'node:crypto'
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
  execFileSync('go', ['build', '-o', out, './cmd/whydiff'], { cwd: root, stdio: ['ignore', 'ignore', 'inherit'] })
  return (bin = out)
}

// assemble runs `whydiff assemble <args>` with execFileSync's options (stdio etc.).
//
// WHYDIFF_PARITY=1 (while scripts/assemble.mjs still exists) also runs the Node assembler on the
// same arguments and fails on any byte of difference — every map a suite builds becomes a parity
// case: `WHYDIFF_PARITY=1 npm test`.
export const assemble = (args, opts = { stdio: 'inherit' }) => {
  const out = execFileSync(whydiff(), ['assemble', ...args], opts)
  const node = join(root, 'scripts', 'assemble.mjs')
  const i = args.indexOf('--out')
  if (process.env.WHYDIFF_PARITY === '1' && existsSync(node) && i >= 0) {
    const ref = args[i + 1] + '.node.html'
    const nodeArgs = [...args]
    nodeArgs[i + 1] = ref
    execFileSync(process.execPath, [node, ...nodeArgs], { stdio: 'ignore' })
    if (!readFileSync(args[i + 1]).equals(readFileSync(ref))) throw new Error(`parity: Go and Node assembled ${args[0]} differently (${args[i + 1]} vs ${ref})`)
    console.log(`parity: ${args[0]} assembled byte-identical by Go and Node`)
  }
  return out
}
