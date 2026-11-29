// Package cli is the seam between the whydiff command table and the binaries that carry it.
//
// The desktop app is one executable that is also the `whydiff` CLI: started with a command
// (`whydiff-app run …`, `whydiff-app serve …`) it behaves exactly like `whydiff`, which is how
// the plugin's launcher (bin/whydiff, pointed at the app by WHYDIFF_BIN) reaches it during an
// analysis the app started.
//
// TODO(lead): move the command table from cmd/whydiff into this package once the other ports
// have landed, set Dispatch to it here, and make cmd/whydiff's main a one-liner over it. Until
// then Dispatch is nil and the app falls back to the Node scripts of a development checkout
// (see app/cli.go), so the app can be driven end to end before the port is finished.
package cli

// Dispatch runs one CLI invocation (args without the program name, e.g. ["run", repo, range])
// and returns its exit code. Nil until the command table moves here.
var Dispatch func(args []string) int
