#!/usr/bin/env node
// Captures golden outputs of the Node deterministic layer (scripts/lib.mjs, schema-check.mjs and
// the gather / manifest / shards / validate / timing / merge commands) so the Go port can be held
// to exactly the same results after the Node scripts are deleted. Re-run only while the Node
// scripts still exist, and only to extend the cases:
//   node tools/golden/core.mjs
//
// A scenario is a list of steps: building a git repo (write, rm, mv, git) and running a command
// on it. The Go test (internal/core, cmd/whydiff) replays the same steps against the Go binary
// and compares each run's exit code, stdout, stderr and the files it wrote. The repo path is
// replaced by <REPO> (and its base name by <REPONAME>) so the goldens do not depend on mkdtemp.

import { execFileSync, spawnSync } from 'node:child_process'
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync, renameSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname, basename } from 'node:path'
import { fileURLToPath } from 'node:url'
import { checkSchema } from '../../scripts/schema-check.mjs'
import { validateStructure, extractFragments, collectManifest } from '../../scripts/lib.mjs'

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const outDir = join(root, 'internal', 'core', 'testdata')
mkdirSync(outDir, { recursive: true })
// Commands run under one fixed locale: localeCompare (the manifest's order) follows it.
// The collation cases below cover other locales separately.
const ENV = { ...process.env, LANG: 'en_US.UTF-8', LC_ALL: 'en_US.UTF-8', GIT_CONFIG_NOSYSTEM: '1', HOME: tmpdir() }
delete ENV.LC_MESSAGES

const b64 = (s) => Buffer.from(s).toString('base64')
const w = (path, content) => ({ write: path, b64: Buffer.isBuffer(content) ? content.toString('base64') : b64(content) })
const wj = (path, obj) => w(path, JSON.stringify(obj))
const git = (...args) => ({ git: args })
const run = (cmd, args, capture = []) => ({ run: cmd, args, capture })
const INIT = [git('init', '-q', '-b', 'main'), git('config', 'user.email', 't@example.com'), git('config', 'user.name', 't'), git('config', 'core.autocrlf', 'false')]

function normalize(s, repo) {
  if (s == null) return s
  return s.split(repo).join('<REPO>').split(basename(repo)).join('<REPONAME>')
}

const scenarios = {}

// ── manifest status, odd paths and odd file contents ──────────────────────────
{
  const body = Array.from({ length: 30 }, (_, i) => `line ${i}`).join('\n') + '\n'
  const png = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 1, 2, 3, 10, 4, 5])
  const long = 'const x = "' + 'a'.repeat(190) + '中文字符' + 'b'.repeat(3000) + '";\n'
  const invalid = Buffer.concat([Buffer.from('ok line\n'), Buffer.from([0xe2, 0x82, 0x41, 0x0a, 0x80, 0xff, 0x0a, 0xf0, 0x9f, 0x98]), Buffer.from(' tail\n')])
  const names = ['Readme.md', 'readme_b.md', '_private.ts', '-dash.ts', '.hidden', 'file10.ts', 'file2.ts', 'File3.ts', 'a.b.ts', 'a-b.ts', 'a_b.ts', 'ab.ts', 'Zeta.ts', 'émile.ts', 'zebra.ts', 'éa.ts', 'eb.ts', 'ß.ts', 'ä.ts']
  const steps = [...INIT,
    w('src/edit.ts', 'a\nb\n'), w('src/gone.ts', 'x\ny\nz\n'), w('src/old/name.ts', body),
    w('bin/logo.png', png), w('src/café.ts', 'one\n'), w('crlf.txt', 'a\r\nb\r\n'),
    ...names.map(n => w(`n/${n}`, `export const n = 1\n`)),
    git('add', '-A'), git('commit', '-qm', 'base'),
    w('src/edit.ts', 'a\nb\nc\n'), w('src/added.ts', 'new\n'), { rm: 'src/gone.ts' },
    { mv: ['src/old/name.ts', 'src/new/name.ts'] }, w('src/new/name.ts', body + 'one more\n'),
    w('bin/logo.png', Buffer.concat([png, Buffer.from([9, 9, 0])])), w('src/café.ts', 'one\ntwo\n'), w('crlf.txt', 'a\r\nb\r\nc\r\n'),
    ...names.map(n => w(`n/${n}`, `export const n = 2\nexport const m = 3\n`)),
    git('add', 'src', 'bin', 'crlf.txt', 'n'),
    // untracked: plain, non-ASCII (git quotes it in ls-files), minified, invalid UTF-8, binary
    w('untracked.md', 'u\n'), w('ünï/naïve.md', 'x\ny\n'), w('min.js', long), w('bad.txt', invalid), w('blob.bin', png),
    w('.whydiff/scratch.json', '{}'),
    run('manifest', ['--repo', '<REPO>']),
    run('manifest', ['--repo', '<REPO>', '--ref', 'HEAD']),
    run('gather', ['--repo', '<REPO>'], ['.whydiff/manifest.json', '.whydiff/diff.patch', '.whydiff/timing.jsonl']),
    run('shards', ['--repo', '<REPO>', '--out', '<REPO>/.whydiff/plan.json'], ['.whydiff/plan.json']),
    // The run's own scratch gets committed too (timing stamps removed): a range must still skip it.
    { rm: '.whydiff' }, w('.whydiff/scratch.json', '{}'), git('add', '-A'), git('commit', '-qm', 'change'),
    run('manifest', ['--repo', '<REPO>', '--ref', 'HEAD~1..HEAD']),
    run('gather', ['--repo', '<REPO>', '--ref', 'HEAD~1..HEAD'], ['.whydiff/manifest.json', '.whydiff/diff.patch']),
    run('gather', ['--repo', '<REPO>'], ['.whydiff/manifest.json']),
    run('gather', ['--repo', '<REPO>', '--ref', 'HEAD..HEAD']),
  ]
  scenarios.status = steps
}

// ── nothing to review: a branch ahead of main ────────────────────────────────
scenarios.ahead = [...INIT, w('a.txt', 'a\n'), git('add', '-A'), git('commit', '-qm', 'base'),
  git('checkout', '-qb', 'feat/x'), w('b.txt', 'b\n'), git('add', 'b.txt'), git('commit', '-qm', 'one'),
  run('gather', ['--repo', '<REPO>']),
  w('c.txt', 'c\n'), git('add', 'c.txt'), git('commit', '-qm', 'two'),
  run('gather', ['--repo', '<REPO>']),
  git('checkout', '-q', 'main'),
  run('gather', ['--repo', '<REPO>']),
]

// ── shards: tests/shards.mjs plus the edges ──────────────────────────────────
{
  const steps = [...INIT, w('seed.txt', 'x\n'), git('add', '-A'), git('commit', '-qm', 'base'), w('.whydiff/.keep', '')]
  for (let i = 0; i < 40; i++) steps.push(w(`file${String(i).padStart(2, '0')}.ts`, `export const v${i} = ${i}\n`.repeat(5)))
  steps.push(w('generated.json', 'x\n'.repeat(50000)), w('vendor.lock', 'dep\n'.repeat(500)))
  const plan = (...extra) => run('shards', ['--repo', '<REPO>', '--out', '<REPO>/.whydiff/plan.json', ...extra], ['.whydiff/plan.json'])
  steps.push(
    plan('--budget', '120', '--max-shards', '10'),
    plan('--budget', '120', '--max-shards', '10', '--skip', 'vendor.lock'),
    plan('--budget', '5', '--max-shards', '2'),
    plan('--budget', '3600'),
    plan('--budget', '40', '--max-shards', '12'),
    plan('--budget', '90.5', '--rate', '0x6e', '--skip', 'vendor.lock, generated.json ,nope'),
    plan('--budget', '120', '--skip'),
  )
  scenarios.shards = steps
}

// ── merge: tests/merge.mjs and tests/manifest-status.mjs ─────────────────────
{
  const steps = [...INIT,
    w('kept.txt', 'one\ntwo\n'), w('code.php', '<?php\nfunction old() { return 1; }\n'),
    w('docs.md', '# Title\n\nsome text\n'),
    git('add', '-A'), git('commit', '-qm', 'base'),
    w('kept.txt', 'one\ntwo\nthree\n'),
    w('code.php', ['<?php', 'const NOISE = 0;', 'function old() { return 1; }', '', ...Array.from({ length: 12 }, (_, i) => `// filler ${i}`), '', 'function interestingOne() { return DB::getOne("SELECT PrepareShutdownAfter FROM t"); }', ''].join('\n')),
    w('docs.md', '# Title\n\nsome text\nmore text\n'),
    w('fresh.txt', 'a\nb\n'), w('nobody-described.txt', 'x\n'),
    w('generated.json', JSON.stringify({ big: 'x'.repeat(500) }) + '\n'), w('orphan.txt', 'no pass covered this\n'),
    wj('.whydiff/narrative.json', {
      meta: { lang: 'en', ref: 'working tree', title: 'Merge test', generatedAt: '2026-01-02', project: 'p' },
      intent: 'A test change.',
      story: [{ label: 'Step', group: 'g1', text: 'happens', files: ['kept.txt'] }],
      groups: [{ id: 'g1', name: 'One', role: 'read', why: 'authored once, by the orchestrator' }, { id: 'unused', name: 'Nobody', role: 'context', why: 'no file assigned' }],
      attentionFiles: 1, embedFull: ['kept.txt', 'missing.txt'], skip: ['generated.json'],
    }),
    wj('.whydiff/classifier-a.json', {
      files: {
        'kept.txt': { service: 'core', role: 'edit', add: 999, del: 999, why: 'line added' },
        'gone.txt': { service: 'core', role: 'edit', why: 'not in the diff at all' },
        'code.php': { service: 'core', role: 'edit', why: 'new function', fragAnchor: 'interestingOne' },
        'docs.md': { service: 'docs', role: 'edit', why: 'a one-line append', fragAnchor: 'not there' },
        'generated.json': { service: 'other', role: 'plumbing', why: 'generated, skipped' },
        'nobody-described.txt': { service: 'core', role: 'edit', why: 'described after all', frag: [['add', 'INVENTED LINE']], preview: [['add', 'INVENTED LINE']] },
      },
      groups: [{ id: 'g1', files: ['kept.txt', 'gone.txt', 'code.php', 'docs.md', 'generated.json', 'nobody-described.txt'] }],
      edges: [['kept.txt', 'gone.txt', 'points at a dropped file'], ['code.php', 'kept.txt', 'calls'], ['code.php', 'kept.txt', 'dupe'], ['a', 'b']],
      ops: { env: [], migrations: [], deploy: [], note: 'from a' },
    }),
    wj('.whydiff/classifier-b.json', {
      files: { 'fresh.txt': { service: 'core', role: 'new', isNew: false, why: 'brand new file' }, 'kept.txt': { service: 'core', role: 'edit', why: 'claimed twice' } },
      groups: [{ id: 'g2', name: 'Two', role: 'context', why: 'context', files: ['fresh.txt', 'kept.txt'] }],
      edges: [['fresh.txt', 'kept.txt', 'real edge']],
      ops: { env: [{ name: 'A', status: 'added', note: 'n' }], migrations: [], deploy: [], note: 'from b' },
    }),
    wj('.whydiff/diagrammer.json', { diagrams: [] }),
    wj('.whydiff/standards.json', { standards: [{ severity: 'ok', finding: 'fine' }], blastRadius: [] }),
    wj('.whydiff/tests.json', { tests: { summary: 'none', fixed: [], gaps: [], files: [] } }),
    w('.whydiff/timing.jsonl', ''),
  ]
  const OUT = ['.whydiff/review-map.json', '.whydiff/timing.jsonl']
  steps.push({ gitDiffTo: '.whydiff/diff.patch', args: ['diff', 'HEAD'] })
  steps.push(run('merge', ['--repo', '<REPO>'], OUT))
  steps.push(run('validate', ['<REPO>/.whydiff/review-map.json', '--repo', '<REPO>'], ['.whydiff/timing.jsonl']))
  steps.push(run('validate', ['<REPO>/.whydiff/review-map.json'], []))
  steps.push({ rm: '.whydiff/review-map.json' })
  const base = { meta: { lang: 'en', ref: 'working tree', title: 'Merge test', generatedAt: '2026-01-02' }, intent: 'A test change.', story: [] }
  steps.push(wj('.whydiff/narrative.json', { meta: { lang: 'en' }, story: [] }), run('merge', ['--repo', '<REPO>'], OUT))
  steps.push(wj('.whydiff/narrative.json', base),
    wj('.whydiff/classifier-b.json', { files: { 'fresh.txt': { service: 'core', role: 'new', why: 'brand new file' } }, groups: [{ id: 'g2', files: ['fresh.txt'] }], edges: [] }),
    run('merge', ['--repo', '<REPO>'], OUT))
  const groups = [{ id: 'g1', name: 'One', role: 'read', why: 'w' }, { id: 'g2', name: 'Two', role: 'context', why: 'w' }]
  steps.push(wj('.whydiff/narrative.json', { ...base, groups, strings: { unclassifiedGroup: 'Sonstiges', unclassified: 'Keine Analyse.' } }),
    wj('.whydiff/classifier-b.json', {
      files: { 'fresh.txt': { service: 'core', role: 'new', why: 'brand new file' } }, groups: [{ id: 'g2', files: ['fresh.txt'] }], edges: [],
      ops: { env: [], migrations: [{ name: '0806_add_flag', note: 'adds a nullable column' }, 'plain string'], deploy: [{ step: 'run migrate', n: 3 }] },
    }),
    run('merge', ['--repo', '<REPO>'], OUT))
  steps.push(wj('.whydiff/illustrator.json', { storyboard: {
    title: 'Story', cards: [
      { id: 'u', kind: 'person', title: 'User', text: 'does a thing', status: 'same' },
      { id: 1, kind: 'service', title: 'Svc', text: 'new path', status: 'added', files: ['kept.txt', 'not-in-diff.txt'] },
    ],
    arrows: [{ from: 'u', to: 1, label: 'asks' }, { from: 'u', to: 'ghost', label: 'to nowhere' }, { from: 'x', to: 'y' }],
  } }), run('merge', ['--repo', '<REPO>'], OUT))
  steps.push(wj('.whydiff/illustrator.json', { storyboard: { cards: [
    { id: 'a', kind: 'person', title: 'A', text: 't', status: 'same' }, { id: 'b', kind: 'service', title: 'B', text: 't', status: 'same' },
  ], arrows: [] } }), run('merge', ['--repo', '<REPO>'], OUT))
  steps.push(wj('.whydiff/illustrator.json', { storyboard: { cards: [{ id: 'a', kind: 'robot', title: 'A', text: 't', status: 'added' }, { id: 'b', kind: 'service', title: 'B', text: 't', status: 'same' }], arrows: [] } }),
    run('merge', ['--repo', '<REPO>'], OUT))
  steps.push({ rm: '.whydiff/illustrator.json' })
  // A summariser's story, stories.json, a number-typed attentionFiles sum, and --out.
  steps.push(wj('.whydiff/story.json', { story: [{ label: 'S', group: 'g1', text: 't', files: ['kept.txt'] }] }),
    wj('.whydiff/stories.json', { userStories: { stories: [{ actor: 'user', story: 'As a user I can x', status: 'delivered', why: 'w', files: ['kept.txt'] }] } }),
    wj('.whydiff/narrative.json', { ...base, groups, embedFull: ['fresh.txt'] }),
    wj('.whydiff/classifier-b.json', { files: { 'fresh.txt': { service: 'core', role: 'new', why: 'n' } }, groups: [{ id: 'g2', files: ['fresh.txt'] }], edges: [], attentionFiles: 2 }),
    run('merge', ['--repo', '<REPO>', '--out', '<REPO>/.whydiff/other.json'], ['.whydiff/other.json']))
  // Broken inputs: a parse error in a pass file, and no classifier at all.
  steps.push(w('.whydiff/tests.json', '{"tests": {"summary": "x",}}'), run('merge', ['--repo', '<REPO>'], []))
  steps.push({ rm: '.whydiff/tests.json' }, { rm: '.whydiff/classifier-a.json' }, { rm: '.whydiff/classifier-b.json' }, run('merge', ['--repo', '<REPO>'], []))
  steps.push({ rm: '.whydiff/narrative.json' }, run('merge', ['--repo', '<REPO>'], []))
  scenarios.merge = steps
}

// ── merge carries git status (tests/manifest-status.mjs) ─────────────────────
{
  const body = Array.from({ length: 30 }, (_, i) => `line ${i}`).join('\n') + '\n'
  const WT = ['src/edit.ts', 'src/added.ts', 'src/gone.ts', 'src/new/name.ts', 'untracked.md']
  scenarios.mergeStatus = [...INIT,
    w('src/edit.ts', 'a\nb\n'), w('src/gone.ts', 'x\ny\nz\n'), w('src/old/name.ts', body), git('add', '-A'), git('commit', '-qm', 'base'),
    w('src/edit.ts', 'a\nb\nc\n'), w('src/added.ts', 'new\n'), { rm: 'src/gone.ts' }, { mv: ['src/old/name.ts', 'src/new/name.ts'] }, w('src/new/name.ts', body + 'one more\n'),
    w('untracked.md', 'u\n'), git('add', '-A'), git('commit', '-qm', 'change'),
    wj('.whydiff/narrative.json', { meta: { lang: 'en', generatedAt: '2026-01-02' }, intent: 'i', story: [], groups: [{ id: 'g', name: 'G', role: 'read', why: 'w' }] }),
    wj('.whydiff/classifier.json', { files: Object.fromEntries(WT.map(p => [p, { service: 'core', role: 'edit', why: 'w' }])), groups: [{ id: 'g', files: WT }], edges: [] }),
    { gitDiffTo: '.whydiff/diff.patch', args: ['diff', 'HEAD~1..HEAD'] },
    run('merge', ['--repo', '<REPO>', '--ref', 'HEAD~1..HEAD'], ['.whydiff/review-map.json']),
    run('validate', ['<REPO>/.whydiff/review-map.json', '--repo', '<REPO>'], []),
    run('validate', ['<REPO>/.whydiff/review-map.json', '--repo', '<REPO>', '--ref', 'HEAD~1..HEAD'], []),
  ]
}

// ── validate: the reference map, broken JSON, drifted maps ───────────────────
{
  const example = readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8')
  const steps = [w('map.json', example), run('validate', ['<REPO>/map.json'], [])]
  const bad = ['', ' ', '{', '{"a" 1}', '{"a":1,}', '[1,]', '[1 2]', '{"a":tru}', '{"a":nul', '01', '-', '-a', '1.', '1.a', '1e', '1e+', '"abc', '"a\nb"', '"\\x"', '"\\u12G4"', '{} x', '{}{}', '1 2', 'x', '{"a":"b"', 'é', '{"k":"😀", ]}', '[1,"2",]', 'nan', '{,}', '{"a":1 "b":2}', '﻿{}']
  bad.forEach((s, i) => steps.push(w(`bad${i}.json`, s), run('validate', [`<REPO>/bad${i}.json`], [])))
  steps.push(run('validate', ['<REPO>/missing.json'], []), run('validate', [], []), run('validate', ['--repo', '<REPO>'], []))
  const mut = (name, f) => { const c = JSON.parse(example); f(c); steps.push(w(`${name}.json`, JSON.stringify(c)), run('validate', [`<REPO>/${name}.json`], [])) }
  mut('nameless', c => { delete c.groups[0].name })
  mut('objmigration', c => { c.ops = { migrations: [{ name: 'a', note: 'b' }] } })
  mut('nocounts', c => { delete Object.values(c.files)[0].add })
  mut('halfline', c => { Object.values(c.files)[0].del = 1.5 })
  mut('shortedge', c => { c.edges[0] = ['a', 'b'] })
  mut('edgetitle', c => { c.edges[0] = [c.edges[0][0], c.edges[0][1], 7] })
  mut('pie', c => { c.diagrams[0].kind = 'pie' })
  mut('storyshape', c => { c.story = [{ text: 'no label' }] })
  mut('genid', c => { c.generated = ['nope'] })
  mut('nointent', c => { delete c.intent })
  mut('manyerrors', c => {
    c.manifest.push(['ghost.ts', 1, 0, 'g', false]); c.groups[0].files.push('ghost2.ts'); c.story.push({ label: 'x', group: 'g', text: 't', files: ['nope.ts'] })
    if (c.diagrams) { c.diagrams[0].mermaid = c.diagrams[0].mermaid + '\nclick X call whydiffOpen("not/a/file.ts")'; c.diagrams.push({ title: 'Empty', kind: 'flow', mermaid: '  ', files: ['zz.ts'] }) }
    c.standards = [{ severity: 'warn', finding: 'f', file: 'outside.ts' }]
    c.tests = { summary: 's', fixed: [], gaps: [], files: ['t.ts'] }
    c.userStories = { stories: [{ story: '  ', status: 'done', files: ['u.ts'] }, { story: 'Ünïcödé story that is quite long, longer than forty chars 😀 yes', status: 'meh' }] }
    c.storyboard = { cards: [{ id: 'a', kind: 'person', title: 'A', text: 't', status: 'same', files: ['sb.ts'] }, { id: 'a', kind: 'person', title: 'A2', text: 't', status: 'same' }], arrows: [{ from: 'a', to: 'b', label: 'L' }] }
    c.files['weird "key"'] = { service: 1 }
    c.edges.push(['x'], 'str', ['a', 'b', 'c', 'd', 'e'])
  })
  mut('oneofmany', c => { c.files[Object.keys(c.files)[0]].frag = [['add', 'x', 3], 'y', ['zz', 'q']] })
  mut('longval', c => { c.meta.lang = 'x'.repeat(100); c.meta.stats.added = 'ab'.repeat(40) })
  scenarios.validate = steps
}

// ── timing ───────────────────────────────────────────────────────────────────
{
  const t0 = 1_700_000_000_000
  const ev = (rows) => rows.map(([s, event, meta = {}]) => JSON.stringify({ t: t0 + s * 1000, event, meta })).join('\n') + '\n'
  const base = [[0, 'run_start', { ref: 'working tree' }], [0.1, 'deterministic_done'], [5, 'briefing_done'], [5.2, 'agents_spawned'], [33, 'agents_done'], [34, 'map_written']]
  const report = (name, rows, extra = []) => [w('.whydiff/timing.jsonl', ev(rows)), ...extra, run('timing', ['report', '--repo', '<REPO>'], ['.whydiff/timing-report.md'])]
  scenarios.timing = [
    ...report('review', [...base, [56, 'review_done'], [56.5, 'validate_pass', { errors: 0 }], [58.5, 'assembled']]),
    ...report('novalidate', [...base, [56, 'review_done'], [58, 'assembled']]),
    ...report('gaps', [[0, 'old'], [1, 'run_start'], [1.25, 'deterministic_done'], [2.35, 'validate_fail', { errors: 3 }], [3.45, 'validate_fail', {}], [3.55, 'validate_pass', { errors: 0 }], [200.75, 'assembled', { k: 'v', n: 2 }]],
      [w('.whydiff/diff.patch', 'x'.repeat(3000)), w('.whydiff/review-map.json', JSON.stringify({ files: { a: {}, b: {} }, groups: [1], edges: [1, 2, 3] })), w('.whydiff/z.html', 'x'.repeat(5000)), w('.whydiff/a.html', '')]),
    ...report('single', [[0, 'run_start']]),
    ...report('long', [[0, 'x'], [0.05, 'run_start'], [125.5, 'agents_done'], [3725.4, 'map_written']]),
    w('.whydiff/timing.jsonl', ''), run('timing', ['report', '--repo', '<REPO>'], []),
    { rm: '.whydiff/timing.jsonl' }, run('timing', ['report', '--repo', '<REPO>'], []),
    run('timing', ['log', 'run_start', '--repo', '<REPO>', '--meta', 'ref=working tree', 'b=2', '1=x', 'a=b=c', 'noeq', '=x'], ['.whydiff/timing.jsonl']),
    run('timing', ['log', '--repo', '<REPO>'], []),
    run('timing', ['bogus'], []),
    run('timing', [], []),
  ]
}

// Replays a scenario on a fresh repo, recording every run step's output on the step itself.
function replay(steps) {
  const repo = mkdtempSync(join(tmpdir(), 'whydiff-golden-'))
  const subst = (a) => a.split('<REPO>').join(repo)
  for (const st of steps) {
    // gitDiffTo writes `git diff` output into a file, as the Node tests do for diff.patch.
    if (st.gitDiffTo) { writeFileSync(join(repo, st.gitDiffTo), execFileSync('git', ['-C', repo, ...st.args], { env: ENV })); continue }
    if (st.write) { mkdirSync(dirname(join(repo, st.write)), { recursive: true }); writeFileSync(join(repo, st.write), Buffer.from(st.b64, 'base64')) }
    else if (st.rm) rmSync(join(repo, st.rm), { recursive: true, force: true })
    else if (st.mv) { mkdirSync(dirname(join(repo, st.mv[1])), { recursive: true }); renameSync(join(repo, st.mv[0]), join(repo, st.mv[1])) }
    else if (st.git) execFileSync('git', ['-C', repo, ...st.git], { env: ENV, stdio: 'pipe' })
    else if (st.run) {
      const p = spawnSync(process.execPath, [join(root, 'scripts', `${st.run}.mjs`), ...st.args.map(subst)], { env: ENV, encoding: 'utf8', cwd: repo })
      st.out = { code: p.status, stdout: normalize(p.stdout, repo), stderr: normalize(p.stderr, repo), files: {} }
      for (const c of st.capture) {
        const f = join(repo, c)
        let text = existsSync(f) ? readFileSync(f, 'utf8') : null
        // A timing log carries wall-clock stamps: keep the events, drop the time.
        if (text && c.endsWith('.jsonl')) text = text.split('\n').filter(Boolean).map(l => { const e = JSON.parse(l); delete e.t; return JSON.stringify(e) }).join('\n')
        st.out.files[c] = normalize(text, repo)
      }
    }
  }
  rmSync(repo, { recursive: true, force: true })
  return steps
}
for (const steps of Object.values(scenarios)) replay(steps)
writeFileSync(join(outDir, 'scenarios.json'), JSON.stringify(scenarios, null, 1) + '\n')

// ── library-level cases ──────────────────────────────────────────────────────
const lib = {}
const example = JSON.parse(readFileSync(join(root, 'examples', 'rate-limit', 'review-map.json'), 'utf8'))
lib.schemaExample = checkSchema(example)
lib.validateExample = validateStructure(example)
lib.validateNoSchema = validateStructure({ ...example, groups: [{ id: 'g', files: [] }], manifest: [['ghost', 1, 0, 'g', false]] }, { schema: false })

// Fragments from a hand-written patch: anchors, comment-heavy hunks, a CRLF line, a minified
// line clipped at 200 UTF-16 units (with a BMP character at the cut), two hunks competing.
{
  const repo = mkdtempSync(join(tmpdir(), 'whydiff-frag-'))
  const long = 'x'.repeat(198) + 'é中' + 'y'.repeat(50)
  const patch = [
    'diff --git a/a.ts b/a.ts', '--- a/a.ts', '+++ b/a.ts', '@@ -1,3 +1,4 @@', ' ctx one', '+// just a comment', '+/** doc */', ' ctx two',
    '@@ -10,3 +11,5 @@', ' ctx', '-old()', '+newer()', '+again()', ' ctx end',
    'diff --git a/b.ts b/b.ts', '@@ -1 +1,30 @@', ...Array.from({ length: 30 }, (_, i) => `+line ${i}${i === 25 ? ' ANCHOR' : ''}`),
    'diff --git a/c.txt b/c.txt', '@@ -1,2 +1,2 @@', '-a\r', '+b\r', '+' + long, ' ',
    'diff --git a/skip.ts b/skip.ts', '@@ -1 +1 @@', '-a', '+b',
    'diff --git a/d.ts b/d.ts', '@@ -1 +1,3 @@', '+   # comment', '+   ', '+  real code here  ', '\\ No newline at end of file', '+another', 'garbage line', '+after',
    'diff --git "a/q x.ts" "b/q x.ts"', '@@ -1 +1,2 @@', '+q1', '+q2',
  ].join('\n')
  writeFileSync(join(repo, 'p.patch'), patch)
  writeFileSync(join(repo, 'new.ts'), '\n\n  // header\n' + Array.from({ length: 20 }, (_, i) => `const v${i} = ${i}`).join('\n'))
  writeFileSync(join(repo, 'bin.dat'), Buffer.from([1, 2, 0, 3]))
  const paths = ['a.ts', 'b.ts', 'c.txt', 'skip.ts', 'd.ts', 'q x.ts', '"q x.ts"', 'new.ts', 'bin.dat', 'absent.ts']
  lib.fragments = { patch, newFile: readFileSync(join(repo, 'new.ts'), 'utf8'), paths, anchors: { 'b.ts': 'ANCHOR', 'a.ts': 'nowhere' }, skip: ['skip.ts'],
    out: extractFragments(repo, join(repo, 'p.patch'), paths, { anchors: { 'b.ts': 'ANCHOR', 'a.ts': 'nowhere' }, skip: ['skip.ts'] }) }
  rmSync(repo, { recursive: true, force: true })
}
writeFileSync(join(outDir, 'lib.json'), JSON.stringify(lib, null, 1) + '\n')

// ── collation: rows.sort((a, b) => a[0].localeCompare(b[0])) under several locales ──
{
  const base = ['a', 'A', 'b', 'B', '_', '-', '.', '0', '1', '9', '10', '2', 'é', 'E', 'e', 'ä', 'z', 'Z', 'ß', 'ss', '/', '~', '@', '#', ' ', 'ö', 'o', 'ñ', 'n', 'Ø', '中', 'й', 'я', 'Я', '😀', 'x_y', 'x-y', 'x.y', 'xy', 'X.y', 'x/y', 'x1y', 'x10y', '.whydiff', '__init__', '$', '+', '(', '[', '{', 'Å', 'ła', 'la', 'œ', 'oe', 'æ', 'ae', 'y', 'i', 'Y', 'č', 'š', 'ch', 'h', 'll', 'aa', 'cs']
  const set = new Set()
  for (const a of base) for (const b of base) set.add(a + b)
  for (const a of base) set.add(`src/${a}.ts`)
  const input = [...set]
  let seed = 7
  for (let i = input.length - 1; i > 0; i--) { seed = (seed * 1103515245 + 12345) & 0x7fffffff; const j = seed % (i + 1); [input[i], input[j]] = [input[j], input[i]] }
  const envs = [{}, { LANG: 'C' }, { LANG: 'en_US.UTF-8' }, { LANG: 'lt_LT.UTF-8' }, { LANG: 'de_DE.UTF-8' }, { LANG: 'fr_FR.UTF-8' }, { LANG: 'sv_SE.UTF-8' }, { LANG: 'pl_PL.UTF-8' }, { LANG: 'es_ES.UTF-8' }, { LANG: 'cs_CZ.UTF-8' }, { LANG: 'tr_TR.UTF-8' },
    { LANG: 'ru_RU.UTF-8' }, { LANG: 'ja_JP.UTF-8' }, { LANG: 'zh_CN.UTF-8' }, { LANG: 'da_DK.UTF-8' }, { LANG: 'nb_NO.UTF-8' }, { LANG: 'lv_LV.UTF-8' },
    { LANG: 'de_DE.UTF-8', LC_ALL: 'lt_LT.UTF-8' }, { LANG: 'de_DE.UTF-8', LC_MESSAGES: 'sv_SE.UTF-8' }, { LANG: 'de_DE.UTF-8', LC_COLLATE: 'sv_SE.UTF-8' }, { LANG: '' }]
  const cases = envs.map(env => {
    const e = { ...process.env }; for (const k of ['LANG', 'LC_ALL', 'LC_MESSAGES', 'LC_COLLATE']) delete e[k]
    const p = spawnSync(process.execPath, ['-e', 'let d="";process.stdin.on("data",c=>d+=c).on("end",()=>{const a=JSON.parse(d);console.log(JSON.stringify({locale:Intl.Collator().resolvedOptions().locale,sorted:a.sort((x,y)=>x.localeCompare(y))}))})'], { env: { ...e, ...env }, input: JSON.stringify(input), encoding: 'utf8', maxBuffer: 64 << 20 })
    const r = JSON.parse(p.stdout)
    // Stored as positions in `input`: the same order, a fraction of the size.
    const at = new Map(input.map((s, i) => [s, i]))
    return { env, locale: r.locale, order: r.sorted.map(s => at.get(s)) }
  })
  // Plain .sort(): UTF-16 code-unit order, which differs from Go's byte order above U+FFFF.
  const units = ['￿', '😀', '', 'z', 'Z', 'é', 'a￿b', 'a😀b']
  writeFileSync(join(outDir, 'collation.json'), JSON.stringify({ input, cases, units: { input: units, sorted: [...units].sort() } }) + '\n')
}

console.log(`wrote ${Object.keys(scenarios).length} scenarios, lib cases and collation cases to ${outDir}`)
