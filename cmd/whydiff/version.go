package main

import (
	"encoding/json"
	"fmt"

	"github.com/smagew/whydiff"
)

func init() {
	commands["version"] = command{run: runVersion, help: "print the plugin version this binary was built from"}
}

// Version is the plugin version, read from the embedded package.json-free source of truth:
// .claude-plugin/plugin.json is embedded at build time via whydiff.PluginJSON.
func runVersion(args []string) int {
	var p struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(whydiff.PluginJSON, &p); err != nil || p.Version == "" {
		fmt.Println("unknown")
		return 1
	}
	fmt.Println(p.Version)
	return 0
}
