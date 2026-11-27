package main

import (
	"os"

	"github.com/smagew/whydiff/internal/review"
)

func init() {
	commands["rebind"] = command{run: runRebind, help: "re-attach the review journal to a regenerated map"}
}

func runRebind(args []string) int { return review.RunRebind(args, os.Stdout, os.Stderr) }
