// Package project captures the declared pipelines of a local nebula.json.
package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"nebula/internal/orchestration"
)

type Project struct {
	Name      string                            `json:"name"`
	Pipelines map[string]orchestration.Snapshot `json:"pipelines"`
	files     map[string]fs.FileInfo
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

func ValidID(s string) bool { return identifier.MatchString(s) }

const manifest = "nebula.json"
const MaxPipelines = 256

// Load never evaluates pipeline code or walks unrelated files. The manifest
// and all module reads share a single confined directory handle.
func Load(dir string) (Project, error) {
	root, err := openRoot(dir)
	if err != nil {
		return Project{}, err
	}
	defer root.Close()
	tree := &trackedFS{ReadLinkFS: root.FS().(fs.ReadLinkFS), files: make(map[string]fs.FileInfo)}
	info, err := tree.Lstat(manifest)
	if err != nil {
		return Project{}, err
	}
	if !info.Mode().IsRegular() {
		return Project{}, errors.New("expected a regular nebula.json file")
	}
	data, err := root.ReadFile(manifest)
	if err != nil {
		return Project{}, err
	}
	if !json.Valid(data) || !utf8.Valid(data) {
		return Project{}, errors.New("invalid nebula.json")
	}
	fields, err := object[json.RawMessage](data)
	if err != nil {
		return Project{}, fmt.Errorf("nebula.json: %w", err)
	}
	var name string
	if len(fields) != 2 || json.Unmarshal(fields["name"], &name) != nil || !ValidID(name) {
		return Project{}, errors.New("expected nebula.json with a valid name and pipelines")
	}
	entries, err := object[string](fields["pipelines"])
	if err != nil {
		return Project{}, fmt.Errorf("nebula.json pipelines: %w", err)
	}
	if len(entries) == 0 || len(entries) > MaxPipelines {
		return Project{}, fmt.Errorf("nebula.json must declare 1–%d pipelines", MaxPipelines)
	}
	p := Project{Name: name, Pipelines: make(map[string]orchestration.Snapshot, len(entries)), files: tree.files}
	for id, entry := range entries {
		if !ValidID(id) {
			return Project{}, fmt.Errorf("invalid pipeline ID %q", id)
		}
		entry = strings.TrimPrefix(entry, "./")
		if !fs.ValidPath(entry) || entry == "." {
			return Project{}, fmt.Errorf("invalid entry %q for pipeline %q", entry, id)
		}
		s, err := orchestration.CaptureFS(tree, entry)
		if err != nil {
			return Project{}, fmt.Errorf("pipeline %q: %w", id, err)
		}
		p.Pipelines[id] = s
	}
	return p, nil
}

// The standard map decoder silently overwrites duplicate IDs. Decode keys
// individually (including JSON escapes) in the already syntax-checked input.
func object[T any](data []byte) (map[string]T, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected an object")
	}
	out := make(map[string]T)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := key.(string)
		if _, ok := out[name]; ok {
			return nil, fmt.Errorf("duplicate key %q", name)
		}
		var value T
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

func openRoot(dir string) (*os.Root, error) {
	info, err := os.Lstat(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a project directory, got %q", dir)
	}
	return os.OpenRoot(dir)
}

// The compiler already checks every path component for symlinks. Reuse
// these stats, captured before each read, so edits during a build are seen.
type trackedFS struct {
	fs.ReadLinkFS
	mu    sync.Mutex
	files map[string]fs.FileInfo
}

func (t *trackedFS) Lstat(name string) (fs.FileInfo, error) {
	info, err := t.ReadLinkFS.Lstat(name)
	if err == nil {
		t.mu.Lock()
		if t.files[name] == nil {
			t.files[name] = info
		}
		t.mu.Unlock()
	}
	return info, err
}

// Changed probes the manifest and static closure without reading contents
// or recompiling. A project received over the wire has no local watch state.
func (p Project) Changed(dir string) bool {
	if p.files == nil {
		return true
	}
	root, err := openRoot(dir)
	if err != nil {
		return true
	}
	defer root.Close()
	for name, then := range p.files {
		now, err := root.Lstat(name)
		if err != nil || !os.SameFile(then, now) || then.Mode() != now.Mode() {
			return true
		}
		if !then.IsDir() && (then.Size() != now.Size() || !then.ModTime().Equal(now.ModTime())) {
			return true
		}
	}
	return false
}
