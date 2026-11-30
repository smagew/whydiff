package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The app carries the plugin a Claude Code run loads (manifest, agents, skills, hooks, the
// launcher, schema, templates) inside its own executable. On first use it is extracted to a
// cache directory keyed by the plugin version AND a hash of the embedded files — so a new
// release, or a rebuilt development binary with changed agents, never runs against a stale
// copy — and that directory is what `run --plugin-dir` gets.

// PluginCache extracts an embedded plugin once per process.
type PluginCache struct {
	FS   fs.FS  // the embedded plugin (whydiff.PluginFS)
	Root string // where versions are extracted, e.g. <user cache>/whydiff/app-plugin

	once sync.Once
	dir  string
	err  error
}

// PluginVersion reads "version" from the embedded .claude-plugin/plugin.json.
func PluginVersion(fsys fs.FS) (string, error) {
	b, err := fs.ReadFile(fsys, ".claude-plugin/plugin.json")
	if err != nil {
		return "", err
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", err
	}
	if m.Version == "" {
		return "", errors.New("plugin.json has no version")
	}
	return m.Version, nil
}

// pluginFiles lists every regular file in fsys, sorted, and a hash over names and contents.
func pluginFiles(fsys fs.FS) ([]string, string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(b))
		h.Write(b)
	}
	return files, hex.EncodeToString(h.Sum(nil))[:12], nil
}

// Dir returns the extracted plugin directory, extracting it on the first call.
func (p *PluginCache) Dir() (string, error) {
	p.once.Do(func() { p.dir, p.err = p.extract() })
	return p.dir, p.err
}

const pluginComplete = ".whydiff-complete"

func (p *PluginCache) extract() (string, error) {
	version, err := PluginVersion(p.FS)
	if err != nil {
		return "", fmt.Errorf("embedded plugin: %w", err)
	}
	files, sum, err := pluginFiles(p.FS)
	if err != nil {
		return "", fmt.Errorf("embedded plugin: %w", err)
	}
	name := version + "-" + sum
	dest := filepath.Join(p.Root, name)
	if _, err := os.Stat(filepath.Join(dest, pluginComplete)); err == nil {
		return dest, nil
	}
	if err := os.MkdirAll(p.Root, 0o755); err != nil {
		return "", err
	}
	// Extract into a temporary sibling and rename it into place, so a crash mid-way never
	// leaves a half-written plugin that looks complete.
	tmp, err := os.MkdirTemp(p.Root, ".extract-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	for _, f := range files {
		b, err := fs.ReadFile(p.FS, f)
		if err != nil {
			return "", err
		}
		out := filepath.Join(tmp, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return "", err
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(f, "bin/") || path.Ext(f) == ".sh" {
			mode = 0o755 // the launcher is executed by the hooks and skills
		}
		if err := os.WriteFile(out, b, mode); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, pluginComplete), []byte(name+"\n"), 0o644); err != nil {
		return "", err
	}
	_ = os.RemoveAll(dest)
	if err := os.Rename(tmp, dest); err != nil {
		if _, serr := os.Stat(filepath.Join(dest, pluginComplete)); serr == nil {
			return dest, nil // another app instance won the race with the same content
		}
		return "", err
	}
	// Older extractions are dead weight; drop them once they are a day old (a younger one may
	// still be in use by a run of another app build that is open right now).
	if entries, err := os.ReadDir(p.Root); err == nil {
		for _, e := range entries {
			if !e.IsDir() || e.Name() == name || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				_ = os.RemoveAll(filepath.Join(p.Root, e.Name()))
			}
		}
	}
	return dest, nil
}
