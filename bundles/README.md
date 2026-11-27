# bundles

Browser bundles the Go binary embeds and inlines into every assembled map:
`mermaid.min.js` and `highlight.min.js`. `make bundles` copies them here from
`node_modules` (pinned in `package.json`); they are git-ignored. A binary built
without them still works, and diagrams then show as source text.
