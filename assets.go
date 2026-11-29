// Package whydiff holds the files the Go binary carries inside itself: the viewer the map is
// assembled into, the logic it shares with the generator, the map's schema, and the browser
// bundles (mermaid, highlight.js) inlined into every assembled page.
//
// The bundles come from node_modules (`make bundles`) and are not committed: a plugin install
// clones this repository, and 3.5 MB of minified JS in its history would weigh on every user.
// Without them the binary still builds; diagrams then show as source text, as before.
package whydiff

import (
	"embed"
	"io/fs"
)

//go:embed templates/viewer.html templates/viewer-logic.mjs templates/storyboard-icons.json schema/review-map.schema.json agents/*.md
var Files embed.FS

//go:embed bundles
var bundles embed.FS

// PluginJSON is .claude-plugin/plugin.json; its version is the binary's version, so the
// launcher can tell a cached binary from the one this plugin release needs.
//
//go:embed .claude-plugin/plugin.json
var PluginJSON []byte

// Bundle returns a browser bundle by file name (mermaid.min.js, highlight.min.js), or nil
// when this binary was built without it.
func Bundle(name string) []byte {
	b, err := fs.ReadFile(bundles, "bundles/"+name)
	if err != nil {
		return nil
	}
	return b
}

// File returns one embedded source file by its repository path; it panics on a path that is
// not embedded, which is a build mistake, not a runtime condition.
func File(path string) []byte {
	b, err := fs.ReadFile(Files, path)
	if err != nil {
		panic("whydiff: not embedded: " + path)
	}
	return b
}
