#!/usr/bin/env node
// Captures golden runs of scripts/run.mjs (the headless runner) so the Go port (`whydiff run`,
// internal/run) can be held to the same exit codes, stdout and stderr after the Node script is
// deleted. Re-run only while scripts/run.mjs still exists, and only to extend the cases:
//   node tools/golden/run.mjs
//
// The scenarios live in internal/cli/testdata/run/scenarios.json and `claude` is the shared stub
// internal/cli/testdata/run/stub.sh, so the Go test (internal/cli/run_test.go) replays exactly the
// same runs. Paths are replaced by <repo>, <stubs> and <plugin>; Node's "Command failed: <node>
// <root>/scripts/x.mjs" becomes "Command failed: whydiff x"; assemble's own "OK: …html" line is
// dropped (the assemble port has its own goldens).

import { execFileSync, spawnSync } from 'node:child_process'
import { mkdtempSync, writeFileSync, readFileSync, rmSync, existsSync, mkdirSync, copyFileSync, chmodSync, readdirSync, realpathSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const data = join(root, 'internal', 'cli', 'testdata', 'run')
const { scenarios } = JSON.parse(readFileSync(join(data, 'scenarios.json'), 'utf8'))

const stubs = mkdtempSync(join(tmpdir(), 'whydiff-runstubs-'))
for (const m of ['good', 'full', 'lang', 'sections', 'empty', 'bad', 'fail', 'crash', 'spy', 'sleep']) {
  copyFileSync(join(data, 'stub.sh'), join(stubs, `${m}.sh`)); chmodSync(join(stubs, `${m}.sh`), 0o755)
}
for (const f of ['map.json', 'map-bad.json']) copyFileSync(join(data, f), join(stubs, f))
const plugin = join(stubs, 'plugin')
const ENV = { ...process.env, HOME: stubs, LANG: 'en_US.UTF-8', LC_ALL: 'en_US.UTF-8', GIT_CONFIG_NOSYSTEM: '1', WHYDIFF_STUB_DIR: stubs }

const repos = {}
{ // main: HEAD~1..HEAD changes f.txt +1/-1, and so does the working tree
  const repo = mkdtempSync(join(tmpdir(), 'whydiff-runrepo-'))
  const git = (...a) => execFileSync('git', ['-C', repo, ...a], { env: ENV })
  git('init', '-q', '-b', 'main'); git('config', 'user.email', 't@e'); git('config', 'user.name', 'T')
  writeFileSync(join(repo, '.gitignore'), '.whydiff/\n')
  writeFileSync(join(repo, 'f.txt'), 'line1\n'); git('add', '-A'); git('commit', '-qm', 'one')
  writeFileSync(join(repo, 'f.txt'), 'line2\n'); git('add', '-A'); git('commit', '-qm', 'two')
  writeFileSync(join(repo, 'f.txt'), 'line3\n')
  repos.main = repo
}
{ // clean: a branch whose work is all committed, with an old map in .whydiff
  const repo = mkdtempSync(join(tmpdir(), 'whydiff-clean-'))
  const git = (...a) => execFileSync('git', ['-C', repo, ...a], { env: ENV })
  git('init', '-q', '-b', 'main'); git('config', 'user.email', 't@e'); git('config', 'user.name', 'T')
  writeFileSync(join(repo, 'a.txt'), 'a\n'); git('add', '-A'); git('commit', '-qm', 'base')
  git('checkout', '-qb', 'feat/x')
  writeFileSync(join(repo, 'b.txt'), 'b\n'); git('add', '-A'); git('commit', '-qm', 'one')
  writeFileSync(join(repo, 'c.txt'), 'c\n'); git('add', '-A'); git('commit', '-qm', 'two')
  mkdirSync(join(repo, '.whydiff'))
  copyFileSync(join(data, 'map.json'), join(repo, '.whydiff', 'review-map.json'))
  repos.clean = repo
}
repos.notgit = mkdtempSync(join(tmpdir(), 'whydiff-notgit-'))

const run = (args) => spawnSync(process.execPath, [join(root, 'scripts', 'run.mjs'), ...args], { encoding: 'utf8', cwd: stubs, env: ENV })

function normalize(s, repo) {
  let out = s.replace(new RegExp(`Command failed: ${escape(process.execPath)} ${escape(join(root, 'scripts'))}/([a-z-]+)\\.mjs`, 'g'), 'Command failed: whydiff $1')
  if (repo) out = out.split(repo).join('<repo>')
  out = out.split(plugin).join('<plugin>').split(realpathSync(stubs)).join('<stubs>').split(stubs).join('<stubs>')
  return out.split('\n').filter(l => !/^OK: <repo>\/\.whydiff\/review-map\.html \(/.test(l)).join('\n')
}
function escape(s) { return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') }

const out = []
for (const sc of scenarios) {
  const repo = repos[sc.repo] || ''
  if (sc.before === 'clean' || sc.before === 'seed') rmSync(join(repo, '.whydiff'), { recursive: true, force: true })
  if (sc.before === 'seed') {
    const s = run([repo, 'HEAD~1..HEAD', '--claude-cmd', join(stubs, 'good.sh'), '--plugin-dir', plugin, '--no-assemble', '--quiet'])
    if (s.status !== 0) throw new Error(`seeding failed: ${s.stderr}`)
  }
  const args = sc.args.map(a => a.replace('<repo>', repo).replace('<stubs>', stubs).replace('<plugin>', plugin))
  const r = run(args)
  const marker = join(stubs, 'claude-was-called')
  const called = existsSync(marker)
  rmSync(marker, { force: true })
  const files = repo && existsSync(join(repo, '.whydiff')) ? readdirSync(join(repo, '.whydiff')).sort() : []
  out.push({ name: sc.name, code: r.status, stdout: normalize(r.stdout, repo), stderr: normalize(r.stderr, repo), claudeCalled: called, files })
}
writeFileSync(join(data, 'golden.json'), JSON.stringify(out, null, 1) + '\n')
console.log(`wrote ${out.length} runs to ${join(data, 'golden.json')}`)
for (const d of [stubs, ...Object.values(repos)]) rmSync(d, { recursive: true, force: true })
