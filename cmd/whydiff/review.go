package main

import (
	"os"

	"github.com/smagew/whydiff/internal/review"
)

func init() {
	commands["review"] = command{run: runReview, help: "read and drive the review journal (tasks, notes, the work queue)"}
}

func runReview(args []string) int { return review.RunReview(args, os.Stdout, os.Stderr) }
