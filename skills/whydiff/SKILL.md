---
name: whydiff
description: Generate an interactive review map for a git diff so the reviewer can follow the MEANING of a change — its architectural and logical decisions — without reading every file an LLM touched: causal story, cause-grouped changes, diff-marked flow and schema diagrams, standards/tests/ops reports, blast radius, all with drill-down to code. Use when the user asks to build a change map, review a diff/PR visually, or understand what recent changes do and why.
---

# whydiff: generate a review map for a diff

You are building a `review-map.json` (contract: `${CLAUDE_PLUGIN_ROOT}/schema/review-map.schema.json`)
and rendering it to a self-contained HTML page.

**What the map is for.** The reviewer must be able to follow the *meaning* of the
change — which architectural and logical decisions were made, and why — without
reading every file the LLM touched. So: decisions and causal structure first,
code lazily behind a click; every claim traceable to a real line of the diff.

## Inputs

- **Target repo**: the current working directory unless the user names another path.
- **Diff source** (from the user's request):
  - nothing specified → working tree vs HEAD (staged + unstaged + untracked);
  - a revision or range (`HEAD~3`, `main..feature`, a SHA) → pass it as `--ref`;
  - a PR number/URL → `gh pr diff <n>` for the diff text; use `--ref` with the PR's
    merge-base range when the branch is checked out locally, otherwise warn that
    file drill-down may not match the working tree.
- **Mode words** — never a ref: `full` / `sections:<ids>` (which optional passes to
  run up front, step 3), `headless` (a host delivers the map; skip step 6),
  `lang:<code>` (the report language, below) and `translate:<code>` (translate the
  map already in `.whydiff/` instead of analyzing — see "Translate an existing map").
- **Report language**: a `lang:<code>` argument (a BCP-47 tag: `lang:ru`, `lang:de`,
  `lang:pt-BR`) wins: the user or the host chose it. Otherwise the language the user
  converses in. If unclear, use English.
  This becomes `meta.lang` and governs ALL human-readable text in the map.
  Code identifiers, paths, and code fragments always stay as-is.

## Working directory

Create `<repo>/.whydiff/` for intermediate and output files. The manifest excludes
this directory, so the map never reviews the run's own artifacts even in a repo
whose `.gitignore` does not cover it — but suggest adding `.whydiff/` anyway so the
files stay out of the user's commits (do not edit `.gitignore` without a go-ahead).

## Translate an existing map (`translate:<code>`)

No analysis runs: the map is already there, and only its reader-facing text is
translated into a catalog beside it (`.whydiff/translations/<code>.json`). The map
itself is never rewritten; the report gets a language switch.

1. `${CLAUDE_PLUGIN_ROOT}/bin/whydiff translate extract <repo>/.whydiff/review-map.json --lang <code>`
   — prints the IN and OUT paths, or that the translation is already complete (then
   skip to 4). If there is no map yet, say so and stop.
2. Spawn `whydiff:translator` once with `IN: <in path>`, `OUT: <out path>`,
   `TARGET_LANGUAGE: <code>`.
3. `${CLAUDE_PLUGIN_ROOT}/bin/whydiff translate apply <repo>/.whydiff/review-map.json --lang <code>`
4. Deliver as in step 6 (serve, or `headless`: stop). The language menu in the
   report's title bar switches between the original and every translation.

## Pipeline

### 1. Deterministic data

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff gather --repo <repo> [--ref <spec>]
```

One bundled command creates `.whydiff/`, writes `manifest.json` and `diff.patch`,
logs the `run_start`/`deterministic_done` timing events, and prints a per-file
summary. Run it as a SINGLE command (do not re-expand it into a shell chain) — the
plugin's own scripts are auto-approved, so this step needs no permission prompt.

**An empty diff ends the run.** When gather prints `Nothing to review: …` and exits
non-zero, relay that line to the user (it names the range to compare instead, e.g. a
clean branch against its base) and STOP. Do not spawn passes, and never validate,
assemble or serve a `review-map.json` already in `.whydiff/`: it is an earlier run's.

Every pipeline run is timed (events land in `.whydiff/timing.jsonl`). This is
measurement ONLY — never skip or shorten an analysis step to make the numbers look
better. `${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing log <event>` remains available for the later per-stage marks
(`briefing_done`, and each pass), and `whydiff timing report` writes the summary.

For working-tree mode also capture untracked file contents (they are absent from
the patch): list them from the manifest (`isNew: true`) — agents will Read them
directly from the repo.

### 2. Read and understand

Read the full diff yourself. If the diff adds or changes documentation/spec files,
read them completely — they are the best source of "why". Skim `git -C <repo> log
--oneline -10` for context. You need this understanding to brief the agents and to
merge their output critically.

While reading, prepare two speed inputs for the agents:

- **BRIEFING** — one line per changed file: `path — what changed and why (your
  read)`. Agents start from your briefing instead of cold discovery; they still
  verify against the diff, but they stop re-deriving what you already know.
- **SKIP list** — generated/vendored files (lockfiles, dist/build output, large
  snapshots/fixtures). They stay in the manifest and get a `plumbing`-role group,
  but agents must not read their hunks.

Also check for a prebuilt code graph: if `<repo>/graphify-out/` or an
understand-anything knowledge graph exists, pass its path as `GRAPH:` — agents
consult it before exploratory grepping.

### 3. Parallel analysis passes

You are done reading: `${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing log briefing_done --repo <repo>`.

**Core by default; the rest are lazy.** A default run spawns only the three CORE
agents — `classifier`, `diagrammer` and `illustrator` — which give the reviewer the
Code map, Diagrams (the `illustrator`'s plain-language storyboard first) and Ops
(env). The four OPTIONAL passes — `summariser`,
`standards-reviewer`, `tests-analyst`, `story-writer` — are NOT spawned by default:
their tabs render as a one-line explanation with a **Generate** button that runs
that pass on demand (served mode), and `whydiff merge` records which passes ran in the
map's `generated` list. The `summariser` writes the **Summary** (the map's `story`,
a plain-language causal walkthrough); the classifier no longer authors it, so a
default run leaves `story` empty and the Summary tab lazy. Spawn the optional
passes up front ONLY when the user asked for a **full** report (words like "full",
"everything", "all sections", or a `--full`/`full` argument to the skill). When in
doubt, run core and say the rest are one click away.

**A subset of optional passes: `sections:<ids>`.** When the skill is invoked with a
`sections:<comma-list>` argument (e.g. `sections:story,standards`), spawn exactly the
named optional passes alongside core — no more, no fewer — and leave the rest lazy.
`full` is the shorthand for all four; a bare `sections:` with no valid id is a
core-only run. The ids map to the optional agents:

| id | optional agent | section |
|---|---|---|
| `story` | `whydiff:summariser` | Summary |
| `standards` | `whydiff:standards-reviewer` | Standards (+ blast radius) |
| `tests` | `whydiff:tests-analyst` | Tests |
| `stories` | `whydiff:story-writer` | User stories |

Spawn the chosen agents IN ONE MESSAGE (they are independent), logging
`${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing log agents_spawned --repo <repo>` right before the spawn message and
`${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing log agents_done --repo <repo>` in your first tool call after they all
return. **Never skip `agents_done`** — without it the timing report cannot
separate agent time from your own, and 80% of the run becomes unattributable.

**Every agent writes its own output file; you never retype an agent's answer.**
Each returns one confirmation line, and `whydiff merge` reads the files. Retyping a
150 KB answer into a file costs more wall-clock than the entire merge.

| Agent | Tier | Writes (`OUT:`) | Contents |
|---|---|---|---|
| `whydiff:classifier` | core | `.whydiff/classifier.json` | `intent`, `attentionFiles`, `groups`, `files`, `edges`, `ops` |
| `whydiff:diagrammer` | core | `.whydiff/diagrammer.json` | `diagrams` |
| `whydiff:illustrator` | core | `.whydiff/illustrator.json` | `storyboard` |
| `whydiff:summariser` | full only | `.whydiff/story.json` | `story` |
| `whydiff:standards-reviewer` | full only | `.whydiff/standards.json` | `standards`, `blastRadius` |
| `whydiff:tests-analyst` | full only | `.whydiff/tests.json` | `tests` |
| `whydiff:story-writer` | full only | `.whydiff/stories.json` | `userStories` |

Each agent prompt MUST include:
- `REPO: <absolute repo path>`
- `OUT: <repo>/.whydiff/<name>.json` — where it writes its JSON (absolute path)
- `DIFF: <repo>/.whydiff/diff.patch`
- `MANIFEST: <repo>/.whydiff/manifest.json`
- `REPORT_LANGUAGE: <lang>` (e.g. `ru`, `en`)
- `BRIEFING:` — your per-file one-liners from step 2 (this is the main speed lever:
  agents verify instead of re-discovering)
- `SKIP:` — generated/vendored paths whose hunks must not be read
- `GROUPS:` (classifier only) — the group ids you decided on, with `name`, `role`
  and `why` for each. Shards then emit `{id, files}` instead of re-authoring the
  same group three times, and cannot describe one group three different ways.
- `GRAPH: <path>` — only if a prebuilt code graph exists (see step 2); note that
  the graph predates the diff, so on any conflict the diff wins

**Large diffs (> ~30 substantive files): shard the classifier, and let the script
decide the split.** A classifier's wall-clock is set by how many bytes it writes
and nothing else — measured at 102–119 bytes/sec across three shards of one run.
Splitting by service area produced a 17× imbalance there (5 KB against 86 KB) and
the whole run waited on the big one.

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff shards --repo <repo> [--ref <spec>] \
  --budget 300 --skip <comma-separated SKIP paths>
```

It writes `.whydiff/shards.json`: balanced file lists plus a per-shard time
estimate. Spawn one classifier per shard, in the same message, each with:

- `SCOPE:` — that shard's file list, verbatim from `shards.json`
- `OUT: <repo>/.whydiff/classifier-<id>.json` — the id from the plan

Filenames must start with `classifier`; `whydiff merge` picks up every
`classifier*.json`. Each shard covers `files` plus group membership and `edges`
for its scope, and skips `intent`/`story`/`ops`.

If the plan warns that even `--max-shards` does not fit the budget, the input is
too big rather than the split wrong: extend `SKIP:` or narrow the diff. Say so in
the final summary instead of silently taking longer.

You do NOT merge the shards by hand — `whydiff merge` unifies groups, keeps only edges
whose both ends survived, and holds every file to one group. The other agents
are never sharded.

### 4. Write the narrative, then merge by script

The only things you author here are what no agent supplies on a default run: the
map's `meta`, the group metadata you decided in step 3 (`groups`), and any
correction to the classifier's output. Write `<repo>/.whydiff/narrative.json`:

```json
{
  "meta": { "lang": "ru", "ref": "working tree (main)", "title": "short feature name" },
  "intent": "one paragraph: what + why + what could break",
  "groups": [{ "id": "…", "name": "…", "role": "read", "tag": "…", "why": "…" }],
  "attentionFiles": 8,
  "embedFull": ["path/a.ts", "path/b.ts"],
  "skip": ["path/to/generated.json"],
  "ops": { … },
  "strings": { "unclassifiedGroup": "…", "unclassified": "…" }
}
```

`meta.project`, `meta.generatedAt` and `stats` are filled in for you. On an
unsharded run the classifier already wrote `intent`/`ops`, so omit them here
unless you are correcting it — `meta` is what only you can supply. The Summary
(`story`) is a lazy pass now (`summariser`); do not author it here. `ops` is
optional — omitted, the shards' `ops` are concatenated.

- `groups` carries the same list you passed to the shards as `GROUPS:` — metadata
  only, no `files`. **Required whenever you passed `GROUPS:`**: the classifier then
  emits `{ "id", "files" }` only, so this is the sole source of every group's
  `name`/`role`/`why` — leave it out and `whydiff merge` refuses the map. A group nobody
  assigned a file to is dropped.
- `skip` is your `SKIP:` list. Those files get no code fragment; everything else
  gets one lifted from the patch.
- `strings` supplies the report-language wording for the fallback group
  `whydiff merge` creates if some diff file was described by no pass; omit it for an
  English report.

Nothing else goes in this file. Do not copy `files`, `edges`, `diagrams`,
`standards`, `tests`, group membership, or code lines into it — all of that is
already on disk or derived from the patch.

Then merge:

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff merge --repo <repo> [--ref <spec>]
```

It re-collects the manifest from git (files can appear mid-run), takes
`add`/`del`/`isNew` from git and each file's `frag`/`preview` from the patch rather
than from the model, unifies the shards, validates, logs `map_written`, and refuses
to write a map that would not validate.
Its warnings are worth reading: a file described by no pass, or described by two
shards, usually means the `SCOPE:` split was wrong.

You have read the diff — so review the result critically, in ONE pass with a fixed
goal: fix agent claims the diff contradicts, drop diagrams that do not show a flow
change. Nothing else — do not re-read files you already read or polish wording.
Fix the agent's own file and re-run `whydiff merge` (preferred: it re-validates), or
edit `review-map.json` in place. Then, whether or not you changed anything:

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing log review_done --repo <repo>
```

### 5. Validate — only after a hand edit

`whydiff merge` refuses to write a map that fails the structural checks OR disagrees
with git, so a map it wrote is already valid. Run the validator **only if you edited
`review-map.json` in place** after the last merge:

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff validate <repo>/.whydiff/review-map.json --repo <repo> [--ref <spec>]
```

(whydiff validate and whydiff assemble log their own timing events automatically.)

Fix every reported error and re-run until clean. Never hand-wave a failure: the
whole point is that completeness is enforced deterministically.

Then re-attach any review discussion from a previous run of this map — always, even
on a first run, when it prints one line and does nothing:

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff rebind --repo <repo>
```

A journal of questions, plans and agreed tasks (`.whydiff/review.log.jsonl`) outlives
the map it discusses. Regenerating moves the places those remarks were attached to,
so this decides per anchor whether its place still exists: moved → rebound, gone →
kept and marked `stale` with its original text, back again → revived. **Nothing is
dropped**, and if it reports anything stale, say so in the final summary: the user
had a remark on something that is no longer in the report.

### 6. Deliver — serve the live report (default)

**`headless` argument → skip this whole step.** When the skill is invoked with
`headless` (by `whydiff run`, the desktop app, CI), the caller validates,
assembles and serves the map itself. Stop once `whydiff rebind` has run: do not start
`whydiff serve`, do not assemble, do not `open` anything. Reply with one line naming
`<repo>/.whydiff/review-map.json`. Starting the server there is the worst thing
the run can do: it never exits, so `claude -p` waits for the shell's ten-minute
timeout with the map already done.

The first `${CLAUDE_PLUGIN_ROOT}/bin/whydiff` call of a plugin version downloads its
binary once (a few MB, checked against the release's checksums); it carries the
viewer and the diagram renderer, so nothing else needs installing.

**Serve it. This is the default way to hand the map over — not a static file.**
The report only earns its keep live: the reviewer selects anything and asks about
it, instructs a change, weighs options, and — because a default run builds only the
core — clicks **Generate** on the Summary, standards, tests and user-story tabs to
add those passes on demand. A static file can do NONE of that: its Generate buttons and ask
panel are inert. So unless the user explicitly wants a file to keep or an artifact
to publish, serve — do not assemble.

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff serve <repo>/.whydiff/review-map.json \
  --repo <repo> [--port 7777]
```

`whydiff serve` opens the map in the default browser and prints the
`http://127.0.0.1:<port>/` URL as its **last** line (pass `--no-open` to suppress it — for
CI, or a host that loads the URL itself). Point the user at that URL; do not bury it under a
summary. The server injects a per-run token and answers from the page by calling
`claude -p` in the repo (read-only).
Anchors: a user-story card, a Summary block (⌘/Ctrl-click several for one question
about the set), a diagram (Alt-click one node), or any text selection. Every remark
is appended to the review journal at `<repo>/.whydiff/review.log.jsonl` and reloaded
on the next serve, so it is not lost when the tab closes. To read that journal from a
terminal: `${CLAUDE_PLUGIN_ROOT}/bin/whydiff review <repo>/.whydiff`.

The same panel has an **Instruct** mode: the user says what should change at the
anchored place, and the reply is a plan (files, what proves it done, blast radius,
open questions) they agree to or turn down. Agreeing opens a task in the journal.
Nothing runs and nothing is edited — the CLI is spawned with a read-only tool
allowlist, and the tasks are a queue this session drains when the user asks.

On a problem the map itself reported — a standards `warn`, a test gap, a story that
is not `delivered` — a third mode, **Options**, asks for two or three ways to deal
with it that differ in kind: fix the symptom, fix the invariant, or leave the
behaviour alone and pin it with a test. Each option carries cost, risk, blast radius
and the criterion it would be judged by; the one the user chooses becomes the task.

Agreed tasks and unanswered questions collect in a **Tasks** tab (served copy only):
`blocking N` in the header, `decided d/t` for the findings the map reported, grouped
by where each problem came from, every card linking back to its place in the report. Its *Copy the queue as a prompt* button produces the
handoff to paste into a session — when the user does that, work the tasks one at a
time against the acceptance criterion each one carries, and do not call anything
verified yourself.

When the user wants that queue done, there are two ways, and they do the same work
in different places:
- `/whydiff-work` (a separate skill in this plugin) — in this session, one task at a
  time, against the criterion each task carries;
- `whydiff serve --work` — from the report itself: each agreed task gets a *do it in a
  worktree* button, the agent works a throwaway copy of the tree, and the resulting
  patch reaches the real tree only when the user applies it. Mention this only if
  they ask for it: it spends tokens per task and lets an agent edit files (in the
  worktree), so it must be their choice.

Three things to tell the user plainly when you start it: the ask UI exists **only**
on this served copy — the file on disk and the published artifact are unchanged
and show no ask controls; every question and every plan spends tokens through the
CLI; and an agreed task is a queue entry, not work in progress.

### 6b. Static export — only when asked

When the user wants a file to keep or an artifact to publish rather than an
interactive session, assemble a self-contained HTML:

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff assemble <repo>/.whydiff/review-map.json \
  --repo <repo> --out <repo>/.whydiff/<date>-<slug>.html
```

`open` it locally and, if artifact publishing is available, publish it. It is a
snapshot: the ask/instruct panel and the Generate buttons are inert (a published
artifact's CSP blocks every outgoing request), so any optional section not generated
before export stays a placeholder — generate what they want included first, on the
served copy, then export.

Generate the timing report (do this on any run):

```bash
${CLAUDE_PLUGIN_ROOT}/bin/whydiff timing report --repo <repo>
```

Finish with a SHORT handoff in the report language — **do not transcribe the report
into chat**: the whole analysis is in the map (that is the point of building it), and a
wall of terminal text buries the one thing that matters, the URL. Keep it to a few lines:

- one sentence on what the diff is;
- one line: how many files need careful reading, and whether the map flagged anything
  that blocks (a parse error, a secret that must not ship, broken local setup) — name the
  tab, do not paste the findings;
- one line pointing at `.whydiff/timing-report.md` (total time + slowest phase).

`whydiff serve` already opened the map in the browser and printed the URL as its **last** line;
end your handoff by pointing there, not by re-explaining the report.

## Quality bar (from the project principles)

1. Groups are **reviewer roles** (`read`, `verify-pattern`, `context`, `ops`,
   `spec`, `plumbing`), not file types.
2. Every edge is a labeled triple — an unlabeled arrow carries no information.
3. The story is a causal chain; each `link` says WHY the next block exists.
4. Diagrams only where control/data flow changes; one graph with diff marking,
   never two side-by-side versions. Exception that is REQUIRED, not optional:
   schema-changing migrations get an `er-diff` (tables/columns before/after).
5. Empty ops sections are information ("no env changes") — never omit `ops`.
6. Completeness is proven by `whydiff validate`, not asserted.
7. Every user story carries a verdict (`delivered`/`partial`/`broken`/`regressed`)
   backed by the diff. A story without one is documentation, not review. An empty
   `stories` list is a real answer for a refactor — never pad it.
