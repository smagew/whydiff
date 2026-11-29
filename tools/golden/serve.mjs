#!/usr/bin/env node
// Captures golden behaviour of scripts/serve.mjs (Node) for internal/serve:
//   node tools/golden/serve.mjs
// A scenario is a fixture (a map, a repo — optionally a git repo with uncommitted changes),
// a stubbed `claude` whose replies are fixed rules, and a list of HTTP steps. The Node server
// is driven through every step; what each step answered (status, content type, body), every
// argv the CLI was spawned with (the prompts, the tool allowlist and deny list, the cwd), the
// server's log and the files it left behind are written to internal/serve/testdata/<name>/.
// The Go test replays the same scenario against the Go server and compares.
//
// What varies between runs is masked on both sides, each for a reason:
//  - the scenario's own directory (a fresh temp dir per run; also its realpath),
//  - the os temp dir holding --work worktrees, and their random suffix,
//  - opaque ids (n_/t_/ev_ + 6 random hex digits), timestamps, the token, the port,
//  - the assembled page body is compared by its own golden suite (internal/assemble), so here
//    it is reduced to a hash of its masked text, and assemble's "(N KB" to "(<N> KB".
import { readFileSync, writeFileSync, mkdirSync, rmSync, mkdtempSync, existsSync, readdirSync, chmodSync, realpathSync, statSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { tmpdir } from 'node:os'
import { spawn, execFileSync } from 'node:child_process'
import { request } from 'node:http'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const outRoot = join(root, 'internal', 'serve', 'testdata')

const F = '```'
const ev = (o) => JSON.stringify(o)
const delta = (text) => ev({ type: 'stream_event', event: { type: 'content_block_delta', delta: { type: 'text_delta', text } } })
const result = (text) => ev({ type: 'result', subtype: 'success', result: text })

// ── the fixture map ──────────────────────────────────────────────────────────────
const baseMap = () => {
  const rm = JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))
  for (const f of Object.values(rm.files)) delete f.embedFull
  const paths = Object.keys(rm.files)
  rm.userStories = {
    summary: 'Serve-test summary.',
    stories: [{ actor: 'caller', story: 'I get a clear error when I exceed the limit.', status: 'partial', why: 'guard added', files: [paths[0]], covered: false }],
  }
  return rm
}

// ── stub replies: the first rule whose `match` is in the prompt answers ──────────
const askRule = {
  match: '',
  lines: [
    ev({ type: 'system', subtype: 'init' }),
    ev({ type: 'assistant', message: { content: [{ type: 'tool_use', name: 'Read', input: { file_path: '@REPO@/src/middleware/rateLimit.ts' } }] } }),
    ev({ type: 'assistant', message: { content: [{ type: 'tool_use', name: 'Grep', input: { pattern: 'payout', path: '@REPO@/src' } }, { type: 'text', text: '  Looking at the limiter.  ' }] } }),
    ev({ type: 'assistant', message: { content: [{ type: 'tool_use', name: 'Bash', input: { command: 'x'.repeat(100) } }, { type: 'tool_use', name: 'Glob', input: { pattern: '**/*.ts' } }, { type: 'tool_use', name: 'WebFetch', input: {} }] } }),
    'not json at all',
    delta('STUB '), delta('ANSWER'),
    result('STUB **ANSWER** with `inline` code\n\n- first\n- second'),
  ],
}
const plan = { spec: 'Settle refunds for unshipped orders.', acceptance: { type: 'story', key: 'I get a clear error when I exceed the limit' }, files: ['src/middleware/rateLimit.ts'], risks: ['payout worker'], questions: [] }
const planRule = {
  match: 'Produce a PLAN',
  lines: [delta('STUB PLAN: guard the path.'), delta('\n\n'), delta(F + 'json\n' + JSON.stringify(plan) + '\n' + F),
    result('STUB PLAN: guard the path.\n\n' + F + 'json\n' + JSON.stringify(plan) + '\n' + F + '  \n')],
}
const options = { variants: [
  { kind: 'local', what: 'Guard the unshipped path at the call site.', cost: 'an hour', risk: 'none', blast: [], acceptance: { type: 'test', name: 'test_guard_at_call_site' } },
  { kind: 'cheap', what: 'invented kind, must be dropped', acceptance: { type: 'manual', what: 'x' } },
  { kind: 'root', what: '  Move settlement into the refund path.  ', cost: 'a day', risk: 'the payout worker', blast: ['worker/src/payouts.ts'] },
  { kind: 'local', what: 'duplicate kind, must be dropped', acceptance: { type: 'manual', what: 'x' } },
  { kind: 'document', what: 'Pin it.', acceptance: { type: 'finding', key: 'nonsense that matches nothing' } },
], noFixNeeded: 'ignored when there are variants' }
const optionsRule = {
  match: 'Give TWO or THREE options',
  lines: [ev({ type: 'assistant', message: { content: [{ type: 'text', text: 'STUB OPTIONS: the guard runs too late.' }] } }),
    result('STUB OPTIONS: the guard runs too late.\n\n' + F + 'json\n' + JSON.stringify(options) + '\n' + F)],
}
const emptyOptionsRule = {
  match: 'The finding to answer: EMPTY',
  lines: [result('Nothing to say.\n' + F + 'json\n{"variants": [], "noFixNeeded": "   "}\n' + F)],
}
const storiesRule = {
  match: 'run on demand to add ONE section',
  lines: [delta('{'), result(F + 'json\n' + JSON.stringify({ userStories: { summary: 'Generated summary.', stories: [{ actor: 'operator', story: 'I can roll the limiter back.', status: 'delivered', why: 'env flag', files: ['src/config.ts'], covered: true }] }, extra: 'dropped' }) + '\n' + F)],
}
const noAnswerRule = { match: 'NOANSWER', lines: [], stderr: 'boom: the stub failed on purpose\n', exit: 3 }
const translateRule = { match: 'TARGET_LANGUAGE:', translate: true }

const scenarios = []

// ── 1. the read-only server: every endpoint that does not need --work ────────────
scenarios.push({
  name: 'live',
  git: false,
  repoFiles: { 'src/middleware/rateLimit.ts': 'export const limit = 1\n', 'README.md': '# repo\n' },
  serveArgs: [],
  rules: [planRule, emptyOptionsRule, optionsRule, storiesRule, noAnswerRule, translateRule, askRule],
  steps: [
    { method: 'GET', path: '/' },
    { method: 'GET', path: '/index.html?x=1' },
    { method: 'GET', path: '/nope' },
    { method: 'GET', path: '/api/ping', token: 'none' },
    { method: 'GET', path: '/api/ping', token: 'bad' },
    { method: 'GET', path: '/api/ping' },
    { method: 'GET', path: '/api/threads' },
    { method: 'GET', path: '/api/review' },
    { method: 'GET', path: '/api/ask' },
    { method: 'POST', path: '/api/ask', raw: '{"question": "x"}}' },
    { method: 'POST', path: '/api/ask', body: { question: '   ' } },
    { method: 'POST', path: '/api/ask', body: { anchorKey: 'story:0', anchor: { kind: 'story', key: 'story:0', label: 'caller: I get a clear error', context: 'partial', quote: 'the "quote"', files: ['a.ts', 'b.ts'], lang: 'German' }, question: 'Why is this partial? $(touch pwned) `rm -rf x` \'q\'' } },
    { method: 'POST', path: '/api/ask', body: { anchorKey: 'story:0', anchor: { kind: 'story', key: 'story:0' }, question: 'And a follow-up, long enough to be cut in the log line at seventy characters exactly?' } },
    { method: 'POST', path: '/api/ask', body: { question: 'no anchor at all' } },
    { method: 'POST', path: '/api/ask', body: { anchorKey: 'finding:1', question: 'NOANSWER please' } },
    { method: 'POST', path: '/api/instruct', body: { anchorKey: 'story:0', anchor: { kind: 'story', key: 'story:0', label: 'caller' }, instruction: 'Make refunds settle for unshipped orders.' } },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'story:0', anchor: { kind: 'story', key: 'story:0', label: 'caller' }, spec: '  Settle refunds.  ', acceptance: { type: 'test', name: 'test_settle' } } },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'story:0', spec: 'no acceptance here' } },
    { method: 'POST', path: '/api/propose', body: { anchorKey: 'gap:0', anchor: { kind: 'gap', key: 'gap:0', label: 'nothing covers the unshipped path' } } },
    { method: 'POST', path: '/api/propose', body: { anchorKey: 'gap:1', finding: 'EMPTY' } },
    { method: 'POST', path: '/api/propose', body: {} },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'gap:0', anchor: { kind: 'gap', key: 'gap:0' }, origin: 'proposal', finding: 'gap:0', from: 'n_000000', spec: 'Guard it.', acceptance: { type: 'test', name: 'test_guard_at_call_site' } } },
    { method: 'POST', path: '/api/task-state', body: { taskId: '@TASK0@', state: 'in_progress' } },
    { method: 'POST', path: '/api/task-state', body: { taskId: '@TASK0@', state: 'verified' } },
    { method: 'POST', path: '/api/task-state', body: { taskId: '@TASK1@', state: 'declined', reason: 'not now' } },
    { method: 'POST', path: '/api/note', body: { anchorKey: 'file:README.md', kind: 'note', text: '  a remark  ' } },
    { method: 'POST', path: '/api/note', body: { anchor: { kind: 'story', key: 'story:0' }, text: 'not now', replyTo: 'n_ffffff' } },
    { method: 'POST', path: '/api/open', body: { path: 'README.md' } },
    { method: 'POST', path: '/api/open', body: { path: '../outside.txt' } },
    { method: 'POST', path: '/api/open', body: { path: '/etc/hosts' } },
    { method: 'POST', path: '/api/open', body: { path: 'gone.ts' } },
    { method: 'POST', path: '/api/open', body: { path: 42 } },
    { method: 'POST', path: '/api/work', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/apply', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/generate', body: { section: 'nope' } },
    { method: 'POST', path: '/api/generate', body: { section: 'stories' } },
    { method: 'GET', path: '/api/review' },
    { method: 'POST', path: '/api/translate', body: { lang: 'EN!' } },
    { method: 'POST', path: '/api/translate', body: { lang: 'en' } },
    { method: 'GET', path: '/' },
    { method: 'POST', path: '/api/unknown', body: {} },
  ],
  files: ['review.log.jsonl', 'review.json', 'review-map.json', 'opened.txt'],
})

// ── 3. translate: one batch (Russian has a built-in interface, and the map is trimmed to
// fewer strings than one batch holds). Several batches run three at a time and are merged in
// the order they come back — in Node as here — so the catalog's key order is only
// deterministic with one; internal/serve/serve_test.go covers several batches.
scenarios.push({
  name: 'translate',
  git: false,
  repoFiles: { 'README.md': '# repo\n' },
  serveArgs: [],
  trim: true,
  rules: [{ match: 'TARGET_LANGUAGE: fr', lines: [result('no json here')] }, translateRule, askRule],
  steps: [
    { method: 'POST', path: '/api/translate', body: { lang: 'ru' } },
    { method: 'GET', path: '/' },
    { method: 'POST', path: '/api/translate', body: { lang: 'ru' } },
    { method: 'POST', path: '/api/translate', body: { lang: 'fr' } },
    { method: 'GET', path: '/' },
  ],
  files: ['translations/ru.json', 'translations/fr.json'],
})

// ── 2. --work: a task worked in a throwaway worktree, applied, refused, re-run ────
scenarios.push({
  name: 'work',
  git: true,
  repoFiles: { 'src/a.ts': 'export const a = 1\n', 'src/b.ts': 'export const b = 2\n' },
  dirty: { 'src/a.ts': 'export const a = 10 // uncommitted\n', 'notes.txt': 'untracked\n' },
  serveArgs: ['--work'],
  rules: [
    { match: 'THE TASK\nchange nothing', lines: [result('Looked; nothing needed changing.')] },
    { match: 'THE TASK\nedit b', lines: [ev({ type: 'assistant', message: { content: [{ type: 'tool_use', name: 'Edit', input: { file_path: 'src/b.ts' } }] } }), result('Changed b.')], write: [{ path: 'src/b.ts', content: 'export const b = 3\n' }, { path: 'src/new.ts', content: 'export const n = 1\n' }] },
    askRule,
  ],
  steps: [
    { method: 'POST', path: '/api/work', body: { taskId: 't_nonexist' } },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'story:0', anchor: { kind: 'story', key: 'story:0', label: 'caller', files: ['src/b.ts'] }, spec: 'edit b', acceptance: { type: 'manual', what: 'b is 3' } } },
    { method: 'POST', path: '/api/apply', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/work', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/work', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/apply', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/apply', body: { taskId: '@TASK0@' } },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'story:0', spec: 'change nothing', acceptance: { type: 'manual', what: 'n/a' } } },
    { method: 'POST', path: '/api/work', body: { taskId: '@TASK1@' } },
    { method: 'POST', path: '/api/task', body: { anchorKey: 'story:0', spec: 'edit b', acceptance: { type: 'manual', what: 'b is 3' } } },
    { method: 'POST', path: '/api/work', body: { taskId: '@TASK2@' } },
    { write: 'src/new.ts', content: 'export const n = 99 // moved on\n' },
    { method: 'POST', path: '/api/apply', body: { taskId: '@TASK2@' } },
  ],
  files: ['review.log.jsonl', 'review.json', 'tasks/@TASK0@.patch', 'repo/src/b.ts', 'repo/src/new.ts', 'repo/src/a.ts'],
})

// ── the Node stub (the Go test binary plays the same part) ────────────────────────
const STUB = `#!/usr/bin/env node
const fs = require('fs'), path = require('path')
const args = process.argv.slice(2)
const prompt = args[args.indexOf('-p') + 1] || ''
fs.appendFileSync(process.env.WHYDIFF_STUB_LOG, JSON.stringify({ argv: args, cwd: process.cwd() }) + '\\n')
const rules = JSON.parse(fs.readFileSync(process.env.WHYDIFF_STUB_RULES, 'utf8'))
const r = rules.find(r => prompt.includes(r.match))
for (const w of r.write || []) fs.writeFileSync(path.join(process.cwd(), w.path), w.content)
let lines = (r.lines || []).map(l => l.split('@REPO@').join(process.env.WHYDIFF_STUB_REPO))
if (r.translate) {
  const m = /STRINGS:\\n\`\`\`json\\n([\\s\\S]*?)\\n\`\`\`\\n/.exec(prompt)
  const o = JSON.parse(m[1])
  for (const k of Object.keys(o)) o[k] = '«' + o[k] + '»'
  lines = [JSON.stringify({ type: 'result', result: '\`\`\`json\\n' + JSON.stringify(o) + '\\n\`\`\`' })]
}
process.stdout.write(lines.map(l => l + '\\n').join(''))
if (r.stderr) process.stderr.write(r.stderr)
process.exitCode = r.exit || 0
`
const OPENER = `#!/bin/sh\necho "$1" >> "$WHYDIFF_OPEN_LOG"\n`

// ── masking, shared with the Go test (internal/serve/parity_test.go mirrors it) ───
const maskWith = (work, tmp) => (s) => {
  let out = String(s)
  for (const p of [...new Set([realpathSync(work), work])].sort((a, b) => b.length - a.length)) out = out.split(p).join('<WORK>')
  out = out.replace(/[^\s"'(]*whydiff-work-[a-z]+_[0-9a-f]{6}-[0-9a-f]{6}/g, '<WORKTREE>')
  for (const p of [...new Set([realpathSync(tmp), tmp])].sort((a, b) => b.length - a.length)) out = out.split(p).join('<TMP>')
  return out
    .replace(/\b(n|t|ev)_[0-9a-f]{6}\b/g, '<ID>')
    .replace(/\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z/g, '<AT>')
    .replace(/\b[0-9a-f]{40}\b/g, '<SHA>')
    .replace(/detached HEAD [0-9a-f]+/g, 'detached HEAD <SHA>')
    .replace(/branch refs\/heads\/\S+/g, 'branch <BRANCH>')
    .replace(/[0-9a-f]{32}/g, '<TOKEN>')
    .replace(/127\.0\.0\.1:\d+/g, '127.0.0.1:<PORT>')
    .replace(/\(\d+ KB,/g, '(<N> KB,')
}
const bundleMask = (html) => {
  for (const [p, m] of [[join(root, 'node_modules', 'mermaid', 'dist', 'mermaid.min.js'), '@@MERMAID@@'], [join(root, 'node_modules', '@highlightjs', 'cdn-assets', 'highlight.min.js'), '@@HLJS@@']]) {
    html = html.split('<script>\n' + readFileSync(p, 'utf8').replace(/<\/script/g, '<\\/script') + '\n</script>').join(m)
  }
  const v = JSON.parse(readFileSync(join(root, '.claude-plugin', 'plugin.json'), 'utf8')).version
  return html.replace(`<span class="fs-ver">whydiff ${v}</span>`, '<span class="fs-ver">whydiff @@VERSION@@</span>')
}
// The page: its wrapper verbatim (token masked), the assembled body as a hash.
const pageShape = (html) => {
  const a = html.indexOf('<body>\n') + 7, b = html.lastIndexOf('\n</body></html>')
  if (a < 7 || b < a) return html
  return html.slice(0, a) + `<BODY sha256=${createHash('sha256').update(bundleMask(html.slice(a, b))).digest('base64')}>` + html.slice(b)
}

// ── run ──────────────────────────────────────────────────────────────────────────
const sleep = (ms) => new Promise(r => setTimeout(r, ms))
// node:http rather than fetch: the goldens are captured with the Node the core goldens use
// (17, whose JSON.parse messages internal/core reproduces), which has no fetch.
const fetch = (url, { method = 'GET', headers = {}, body } = {}) => new Promise((ok, no) => {
  const req = request(url, { method, headers }, (res) => {
    let b = ''
    res.setEncoding('utf8')
    res.on('data', d => { b += d })
    res.on('end', () => ok({ status: res.statusCode, headers: { get: (k) => res.headers[k.toLowerCase()] ?? null }, text: async () => b }))
  })
  req.on('error', no)
  if (body !== undefined) req.write(body)
  req.end()
})
rmSync(outRoot, { recursive: true, force: true })
for (const sc of scenarios) {
  const dir = join(outRoot, sc.name)
  mkdirSync(dir, { recursive: true })
  const map = baseMap()
  if (sc.trim) {
    for (const k of ['storyboard', 'standards', 'tests', 'ops', 'blastRadius', 'userStories']) delete map[k]
    map.story = map.story.slice(0, 3)
    map.diagrams = map.diagrams.slice(0, 1)
  }
  const scenarioFile = { ...sc, map }
  writeFileSync(join(dir, 'scenario.json'), JSON.stringify(scenarioFile, null, 1) + '\n')

  const work = mkdtempSync(join(tmpdir(), 'wd-golden-serve-'))
  const repo = join(work, 'repo')
  for (const [p, c] of Object.entries(sc.repoFiles)) { mkdirSync(dirname(join(repo, p)), { recursive: true }); writeFileSync(join(repo, p), c) }
  if (sc.git) {
    const g = (...a) => execFileSync('git', ['-C', repo, ...a], { stdio: 'pipe' })
    g('init', '-q'); g('-c', 'user.email=t@t', '-c', 'user.name=t', 'add', '-A'); g('-c', 'user.email=t@t', '-c', 'user.name=t', 'commit', '-qm', 'init')
    for (const [p, c] of Object.entries(sc.dirty || {})) writeFileSync(join(repo, p), c)
  }
  const mapPath = join(work, 'review-map.json')
  writeFileSync(mapPath, JSON.stringify(scenarioFile.map))
  const stub = join(work, 'fake-claude'); writeFileSync(stub, STUB); chmodSync(stub, 0o755)
  const opener = join(work, 'opener.sh'); writeFileSync(opener, OPENER); chmodSync(opener, 0o755)
  writeFileSync(join(work, 'rules.json'), JSON.stringify(sc.rules))
  const stubLog = join(work, 'stub.log')
  writeFileSync(stubLog, '')
  const port = 7400 + (process.pid % 300)
  const env = { ...process.env, WHYDIFF_STUB_LOG: stubLog, WHYDIFF_STUB_RULES: join(work, 'rules.json'), WHYDIFF_STUB_REPO: repo, WHYDIFF_OPEN_CMD: opener, WHYDIFF_OPEN_LOG: join(work, 'opened.txt') }
  const proc = spawn(process.execPath, [join(root, 'scripts', 'serve.mjs'), mapPath, '--repo', repo, '--port', String(port), '--claude-cmd', stub, '--no-open', ...sc.serveArgs], { env, stdio: ['ignore', 'pipe', 'pipe'] })
  let log = '', errLog = ''
  proc.stdout.on('data', d => { log += d })
  proc.stderr.on('data', d => { errLog += d })
  const base = `http://127.0.0.1:${port}`
  for (let i = 0; i < 200 && !/whydiff review map:/.test(log); i++) await sleep(50)
  const page = await (await fetch(base + '/')).text()
  const token = /"token":"([0-9a-f]+)"/.exec(page)[1]
  const mask = maskWith(work, tmpdir())

  const tasks = []
  const results = []
  for (const st of sc.steps) {
    if (st.write) { writeFileSync(join(repo, st.write), st.content); results.push({ write: st.write }); continue }
    const before = readFileSync(stubLog, 'utf8').length
    const headers = {}
    if (st.token !== 'none') headers['x-whydiff-token'] = st.token === 'bad' ? 'deadbeef' : token
    let body
    if (st.method === 'POST') {
      headers['content-type'] = 'application/json'
      body = st.raw ?? JSON.stringify(st.body).replace(/@TASK(\d)@/g, (_, i) => tasks[+i])
    }
    const r = await fetch(base + st.path, { method: st.method, headers, body })
    let text = await r.text()
    if ((r.headers.get('content-type') || '').startsWith('text/html')) text = pageShape(text)
    const calls = readFileSync(stubLog, 'utf8').slice(before).split('\n').filter(Boolean).map(l => {
      const j = JSON.parse(l)
      return mask(JSON.stringify({ argv: j.argv, cwd: j.cwd }))
    }).sort()
    try { const j = JSON.parse(text); if (j.task?.taskId) tasks.push(j.task.taskId) } catch {}
    results.push({ status: r.status, type: r.headers.get('content-type'), cacheControl: r.headers.get('cache-control'), accel: r.headers.get('x-accel-buffering'), body: mask(text), calls })
  }
  await sleep(300) // the detached opener
  const files = {}
  for (const f of sc.files) {
    const real = f.replace(/@TASK(\d)@/g, (_, i) => tasks[+i])
    const p = join(work, real)
    files[f] = existsSync(p) ? mask(readFileSync(p, 'utf8')) : null
  }
  const worktrees = sc.git ? mask(execFileSync('git', ['-C', repo, 'worktree', 'list', '--porcelain'], { encoding: 'utf8' })) : null
  const finalLog = log
  proc.kill('SIGINT')
  await new Promise(r => proc.on('close', r))
  writeFileSync(join(dir, 'expected.json'), JSON.stringify({ steps: results, log: mask(finalLog), stderr: mask(errLog), files, worktrees }, null, 1) + '\n')
  console.log(`${sc.name}: ${results.length} steps`)
  rmSync(work, { recursive: true, force: true })
}
