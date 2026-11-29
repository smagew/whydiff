pdfjs-dist's browser build (`pdf.min.mjs`, `pdf.worker.min.mjs` and its `LICENSE`, Apache-2.0)
is copied here from `app/node_modules/pdfjs-dist` by `make pdfjs` and embedded in the desktop
app, which runs it inside Chrome to find the locator tokens of a printed review
(`../export.go`). The files are not committed; without them the app builds and prints, but
notes cannot become PDF comments.
