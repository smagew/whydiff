// whydiff: the deterministic half of the whydiff plugin in one binary. The skill and the agents
// call it through the launcher bin/whydiff; the analysis itself is done by Claude. The command
// table lives in internal/cli, shared with the desktop app.
package main

import (
	"os"

	"github.com/smagew/whydiff/internal/cli"
)

func main() { os.Exit(cli.Dispatch(os.Args[1:])) }
