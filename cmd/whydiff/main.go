// whydiff: the deterministic half of the whydiff plugin in one binary. The skill and the agents
// call it; the analysis itself is done by Claude.
//
//	whydiff gather | shards | merge | validate | rebind | timing | translate | assemble
//	whydiff serve | review | approve | run | version
package main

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

// commands is filled by the files of this package, one per command, as they are ported.
var commands = map[string]command{}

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

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(args []string) int {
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
