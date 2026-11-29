// Package cli is the whydiff command table: the deterministic half of the plugin, one command
// per former scripts/<name>.mjs. Two binaries carry it: cmd/whydiff (what the plugin's launcher
// bin/whydiff runs) and the desktop app, which is one executable that is also the `whydiff` CLI
// — started with a command it behaves exactly like `whydiff`, which is how the launcher (pointed
// at the app by WHYDIFF_BIN) reaches it during an analysis the app started.
package cli

import (
	"fmt"
	"os"
	"sort"
)

// A command takes its own arguments (after the command name) and returns the exit code.
type command struct {
	run  func(args []string) int
	help string
}

// commands is filled by the files of this package, one per command, in their init.
var commands = map[string]command{}

// Has reports whether name is a whydiff command (the app uses it to tell a CLI invocation from
// its own launch flags).
func Has(name string) bool {
	_, ok := commands[name]
	return ok
}

func usage() string {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	s := "usage: whydiff <command> [args]\n\ncommands:\n"
	for _, n := range names {
		s += fmt.Sprintf("  %-10s %s\n", n, commands[n].help)
	}
	return s
}

// Dispatch runs one CLI invocation (args without the program name, e.g. ["run", repo, range])
// and returns its exit code.
func Dispatch(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(usage())
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	c, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "whydiff: unknown command %q\n\n%s", args[0], usage())
		return 2
	}
	return c.run(args[1:])
}
