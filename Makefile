# whydiff development loop — test changes locally, before pushing.
#
#   make check              fast checks, no LLM, no plugin install (~20s)
#   make preview            assemble the reference example and open it
#   make fixtures           list the fixture projects
#   make run-synthetic      build a fixture and open Claude with THIS working tree
#   make report-synthetic   show the timing report of the last run there
#   make eval               score the analysis on known fixtures (COSTS tokens, ~3 min/case)
#
# `run-*` loads the plugin with --plugin-dir, so the working tree is what runs:
# no commit, no push, no version bump. It also overrides an installed copy of
# whydiff for that session. Inside: `/whydiff HEAD~1..HEAD`, and `/reload-plugins`
# after editing agents/ or hooks/ (skills reload on their own).

PLUGIN_DIR := $(shell pwd)
# Outside the plugin dir on purpose: Claude Code refuses writes inside --plugin-dir,
# so a fixture under it could never get its .whydiff/ written (tests/fixtures/dir.mjs).
FIXDIR     ?= $(HOME)/.cache/whydiff/fixtures
export WHYDIFF_FIXTURES := $(FIXDIR)
EXAMPLE    := examples/rate-limit/review-map.json

.PHONY: help check goldens pdf-e2e preview fixtures clean-fixtures bump hooks eval screenshots-update pdfjs app app-dev app-selftest app-test bundles go-build
.DEFAULT_GOAL := help

help: ## show this help
	@grep -hE '^[a-z0-9%-]+:.*##' $(MAKEFILE_LIST) \
		| sed -e 's/:.*##[[:space:]]*/\t/' \
		| awk -F'\t' '{printf "  \033[1m%-18s\033[0m %s\n", $$1, $$2}'
	@echo ""
	@$(MAKE) --no-print-directory fixtures

check: go-test ## contract + viewer + manifest + version checks (no LLM)
	go run ./cmd/whydiff validate $(EXAMPLE)
	node scripts/check-version.mjs
	npm test
	claude plugin validate . --strict

bundles: ## copy the browser bundles the Go binary embeds (mermaid, highlight.js) from node_modules
	@test -f node_modules/mermaid/dist/mermaid.min.js || { echo "run npm ci first"; exit 1; }
	cp node_modules/mermaid/dist/mermaid.min.js bundles/mermaid.min.js
	cp node_modules/@highlightjs/cdn-assets/highlight.min.js bundles/highlight.min.js

go-build: bundles ## build the whydiff binary into bin/whydiff-local (the launcher bin/whydiff prefers it)
	go build -trimpath -o bin/whydiff-local ./cmd/whydiff

pdfjs: ## copy the pdfjs build the desktop app runs in the system WebView (PDF comments) from app/node_modules
	@test -f app/node_modules/pdfjs-dist/build/pdf.min.mjs || { echo "run (cd app && npm ci) first"; exit 1; }
	cp app/node_modules/pdfjs-dist/build/pdf.min.mjs app/node_modules/pdfjs-dist/build/pdf.worker.min.mjs internal/desktop/pdf/pdfjs/
	cp app/node_modules/pdfjs-dist/LICENSE internal/desktop/pdf/pdfjs/LICENSE

# The desktop app (Wails v2, app/): one executable that is also the whydiff CLI. `wails` is
# github.com/wailsapp/wails/v2/cmd/wails@v2.17.1 (go install it once).
# APP_VERSION stamps the app's version (the release workflow passes the app-v* tag's).
APP_VERSION ?= $(shell node -p "require('./app/package.json').version")
app: bundles pdfjs ## build the desktop app into app/build/bin (macOS: whydiff.app)
	cd app && wails build -clean -trimpath -m -ldflags "-X main.version=$(APP_VERSION)"

app-dev: bundles pdfjs ## run the desktop app with a live-reloading renderer
	cd app && wails dev -m

app-selftest: bundles pdfjs ## build the app with the scripted self-test driver (app/selftest_darwin.go; never ship it)
	cd app && wails build -clean -trimpath -m -tags selftest -ldflags "-X main.version=$(APP_VERSION)"

app-test: ## the desktop app's Go tests, plus the PDF e2e on the system WebView
	go test ./internal/desktop/... ./app/...

# The PDF end-to-end prints through the system WebView in a helper process with a time budget;
# it runs on its own, after the rest, so a machine busy building every other package cannot
# starve it. On Linux it needs a display (CI runs it under xvfb-run).
go-test: ## vet + test the Go side (the system-WebView PDF e2e last, on its own)
	go vet ./...
	go test $$(go list ./... | grep -v /internal/desktop/pdf)
	go test ./internal/desktop/pdf

# Refresh every golden (each package's testdata/) from the Go implementation after a DELIBERATE
# change (viewer, viewer-logic, storyboard icons, agent prompts, Go behaviour); review the
# testdata diff before committing. Refused under CI. See internal/golden.
goldens: bundles ## rewrite the Go tests' golden files from the current code, then compare again
	WHYDIFF_UPDATE_GOLDEN=1 go test $$(go list ./... | grep -v /internal/desktop/pdf)
	$(MAKE) --no-print-directory go-test

pdf-e2e: ## end-to-end PDF comments: system WebView print → locate → annotate
	go test -count=1 -run 'TestExportE2E|TestExportOccluded' ./internal/desktop/pdf

bump: ## bump version + open a CHANGELOG entry: make bump BUMP=minor [NOTE="…"]
	@test -n "$(BUMP)" || { echo 'usage: make bump BUMP=<patch|minor|major> [NOTE="…"]'; exit 1; }
	node scripts/version.mjs $(BUMP) $(if $(NOTE),--note,) $(if $(NOTE),"$(NOTE)",)

hooks: ## install the repo git hooks (version guard on push)
	git config core.hooksPath .githooks
	@echo "✓ core.hooksPath → .githooks"

preview: go-build ## assemble the reference example and open it in a browser
	@mkdir -p $(FIXDIR)
	bin/whydiff-local assemble $(EXAMPLE) --out $(FIXDIR)/preview.html
	open $(FIXDIR)/preview.html

fixtures: ## list the fixture projects and what each one is for
	@node tests/fixtures/prepare.mjs --list

fixture-%: ## prepare fixture <name> in $(FIXDIR)/<name>
	@node tests/fixtures/prepare.mjs $*

# go-build first: the plugin's bin/whydiff launcher runs bin/whydiff-local when it exists, so the
# session uses the binary built from this working tree, not a downloaded release.
run-%: go-build fixture-% ## prepare fixture <name> and open Claude there with this working tree
	@echo ""
	@echo "→ in the session: /whydiff HEAD~1..HEAD"
	@echo ""
	@cd $(FIXDIR)/$* && claude --plugin-dir $(PLUGIN_DIR)

report-%: go-build ## show the timing report from the last run against fixture <name>
	@bin/whydiff-local timing report --repo $(FIXDIR)/$*
	@cat $(FIXDIR)/$*/.whydiff/timing-report.md

map-%: ## open the HTML map produced by the last run against fixture <name>
	@open $$(ls -t $(FIXDIR)/$*/.whydiff/*.html | head -1)

serve-%: go-build ## serve fixture <name>'s map with live Q&A (asks via `claude -p`)
	@echo "→ open the printed URL; the ask UI exists only on this served copy"
	@bin/whydiff-local serve $(FIXDIR)/$*/.whydiff/review-map.json --repo $(FIXDIR)/$*

# Re-record the viewer screenshot baselines — ONLY after a deliberate visual change, and
# look at every changed PNG before committing. Both platforms: this Mac (-darwin) and the
# official Playwright image (-linux), which is the image CI runs in (pixel parity).
PW_IMAGE := mcr.microsoft.com/playwright:v$(shell node -p "require('@playwright/test/package.json').version")-noble
screenshots-update: ## re-record viewer screenshot baselines (darwin + linux via docker) after a deliberate visual change
	npx playwright test -c tests/visual --update-snapshots=all
	docker run --rm -v "$(PLUGIN_DIR)":/work -v /work/node_modules -v /work/app/node_modules -w /work $(PW_IMAGE) \
		bash -c "npm ci --no-audit --no-fund >/dev/null && npx playwright test -c tests/visual --update-snapshots=all"

CASES ?=
RUNS  ?= 1
eval: ## score the analysis passes on known fixtures — runs the real pipeline, COSTS tokens (CASES="quick" RUNS=3)
	@node evals/run.mjs $(CASES) --runs $(RUNS)

clean-fixtures: ## remove all prepared fixtures
	rm -rf $(FIXDIR)
