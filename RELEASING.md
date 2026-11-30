# Releasing whydiff

whydiff ships as a Claude Code plugin from this repo's marketplace. The plugin
cache is keyed by **version**: if `.claude-plugin/plugin.json` doesn't change,
installed users keep the old assembled template no matter what merged to `main`.
So the version bump *is* the release — forget it and the change reaches nobody.

## The model: one bump per shipped PR

Every PR that touches shipped code (`templates/ agents/ skills/ schema/ hooks/
bin/` and the binary's Go sources: `cmd/ internal/` except `internal/desktop/`,
`assets.go`, `go.mod`) bumps the version and adds a dated `CHANGELOG.md` entry **in the same
PR**. There is no separate "release" step and no `Unreleased` section — merging
the PR is the release. The `version-guard` check enforces exactly this, so a
missed bump cannot merge.

## Branching

- **`main` is the only long-lived branch.** It is always releasable and
  protected: changes land through a PR with a green `version-guard` check.
- **One topic → one short-lived branch → one PR → delete.** Name by intent, not
  by version: `feat/big-map-scaling`, `fix/edge-labels`, `docs/…`. Squash-merge
  so each feature is one clean commit.
- Never reuse a long-lived `assets-*`-style branch across many PRs — it drifts
  from `main` and is how a bump gets lost.

## Versioning (SemVer)

- **patch** — fixes and shipped-doc/schema-text changes; map behavior unchanged.
- **minor** — new viewer/analysis features (e.g. 0.11.0, big-map scaling).
- **major** — breaking: a `review-map` schema change old maps can't read, or a
  CLI break.

## In a shipped PR

On your feature branch, with the smagew git identity:

```bash
make bump BUMP=minor NOTE="readable big maps"
```

This bumps the version in all four places (`plugin.json`, `package.json`,
`marketplace.json`) and opens a dated section in `CHANGELOG.md`. Flesh out the
changelog bullets, commit everything together, and open the PR into `main`.

After it merges (squash), the `release` workflow does the rest on `main`: it builds the
`whydiff` binary for darwin/linux arm64+amd64 and windows/amd64, writes `SHA256SUMS`, and
creates the `vX.Y.Z` tag and GitHub Release with those assets attached (one command, so a
release never exists without its binaries). The plugin's launcher (`bin/whydiff`) downloads
exactly that release's asset for the user's platform on its first run and checks it against
`SHA256SUMS`. Until the workflow finishes (a few minutes), a freshly updated plugin says the
release is still being built.

The desktop app is released separately (`app-vX.Y.Z`, `desktop.yml`).

## Verify it landed

```bash
claude plugin update whydiff
ls ~/.claude/plugins/cache/whydiff/whydiff/   # a fresh X.Y.Z/ dir appears
~/.claude/plugins/cache/whydiff/whydiff/X.Y.Z/bin/whydiff version   # downloads once, prints X.Y.Z
```

## The guard

`scripts/check-version.mjs` enforces two things, so a missed bump can't merge:

1. the version string is identical across all four files;
2. if any **shipped** path changed vs `main`
   (the list above; tests, golden files and the desktop app are exempt),
   `plugin.json`'s version must differ from `main`'s.

It runs in `make check`, in the `.githooks/pre-push` hook (`make hooks` to
install; `git push --no-verify` to bypass in a pinch), and as the required CI
check on PRs into `main`.
