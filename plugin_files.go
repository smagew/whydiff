package whydiff

import "embed"

// PluginFS is the part of the plugin a Claude Code run loads: the manifest, the agents, the
// skills, the hooks, the launcher, the schema and the viewer templates. The desktop app carries
// it inside its own executable and extracts it to a version-keyed cache on first use, then
// passes that directory to `run --plugin-dir` (internal/desktop/plugin.go). bin/whydiff-local,
// a development build that sits next to the launcher, is deliberately not part of it.
//
//go:embed .claude-plugin agents skills hooks bin/whydiff schema templates
var PluginFS embed.FS

// PluginRunFiles lists the files a run cannot do without; the app's tests assert every one is
// embedded, so a pattern change above cannot silently ship an app whose runs fail.
var PluginRunFiles = []string{
	".claude-plugin/plugin.json",
	"agents/classifier.md",
	"agents/diagrammer.md",
	"agents/illustrator.md",
	"agents/summariser.md",
	"agents/standards-reviewer.md",
	"agents/tests-analyst.md",
	"agents/story-writer.md",
	"agents/translator.md",
	"skills/whydiff/SKILL.md",
	"skills/whydiff-work/SKILL.md",
	"hooks/hooks.json",
	"bin/whydiff",
	"schema/review-map.schema.json",
	"templates/viewer.html",
	"templates/viewer-logic.mjs",
	"templates/storyboard-icons.json",
}
