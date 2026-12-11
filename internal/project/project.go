// Package project captures pipelines declared in nebula.json or nebula.ts.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"nebula/internal/orchestration"
)

type Project struct {
	Name      string                  `json:"name"`
	Pipelines PipelineSet             `json:"pipelines"`
	Config    *orchestration.Snapshot `json:"config,omitempty"`
	files     map[string]fs.FileInfo
}

type PipelineSet map[string]orchestration.Snapshot

// Reject duplicate keys on upload just as we do in local manifests.
func (s *PipelineSet) UnmarshalJSON(data []byte) error {
	entries, err := object[orchestration.Snapshot](data)
	if err == nil {
		*s = entries
	}
	return err
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

func ValidID(s string) bool { return identifier.MatchString(s) }

const manifest = "nebula.json"
const MaxPipelines = 256

// Load never invokes a pipeline or walks unrelated files. Declarations in
// nebula.ts are evaluated with no host hooks. All reads share a confined root.
func Load(dir string) (Project, error) {
	root, err := openRoot(dir)
	if err != nil {
		return Project{}, err
	}
	defer root.Close()
	tree := &trackedFS{ReadLinkFS: root.FS().(fs.ReadLinkFS), files: make(map[string]fs.FileInfo)}
	info, jsonErr := tree.Lstat(manifest)
	_, tsErr := tree.Lstat(orchestration.ProjectEntry)
	if tsErr != nil && !errors.Is(tsErr, fs.ErrNotExist) {
		return Project{}, tsErr
	}
	if jsonErr != nil && !errors.Is(jsonErr, fs.ErrNotExist) {
		return Project{}, jsonErr
	}
	if tsErr == nil {
		if jsonErr == nil {
			return Project{}, errors.New("expected only one of nebula.json or nebula.ts")
		}
		ctx := context.Background()
		config, def, err := orchestration.CaptureProject(ctx, tree)
		if err != nil {
			// A complete closure with a failing initializer can still be
			// watched. Missing imports, in contrast, must be probed again.
			var failed Project
			if config.Sources != nil {
				failed.files = tree.files
			}
			return failed, fmt.Errorf("nebula.ts: %w", err)
		}
		p, err := fromDefinition(ctx, config, def)
		p.files = tree.files
		return p, err
	}
	if jsonErr != nil {
		return Project{}, fmt.Errorf("expected nebula.json or nebula.ts: %w", jsonErr)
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
	p := Project{Name: name, Pipelines: make(PipelineSet, len(entries)), files: tree.files}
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

func fromDefinition(ctx context.Context, config orchestration.Snapshot, def orchestration.ProjectDefinition) (Project, error) {
	if !ValidID(def.Name) || len(def.Pipelines) == 0 || len(def.Pipelines) > MaxPipelines {
		return Project{}, fmt.Errorf("expected nebula.ts with a valid name and 1–%d pipelines", MaxPipelines)
	}
	p := Project{Name: def.Name, Config: &config, Pipelines: make(PipelineSet, len(def.Pipelines))}
	for _, entry := range def.Pipelines {
		if err := ctx.Err(); err != nil {
			return Project{}, err
		}
		if _, ok := p.Pipelines[entry.Key]; ok || !ValidID(entry.Key) {
			return Project{}, fmt.Errorf("invalid or duplicate pipeline %q", entry.Key)
		}
		s, err := config.CaptureEntry(entry.Entry)
		if err != nil {
			return Project{}, fmt.Errorf("pipeline %q: %w", entry.Key, err)
		}
		p.Pipelines[entry.Key] = s
	}
	sources := make(map[string]map[string]bool, len(def.Sources))
	routes := make(map[string]bool)
	for _, s := range def.Sources {
		if !ValidID(s.Name) || sources[s.Name] != nil {
			return Project{}, fmt.Errorf("invalid or duplicate source %q", s.Name)
		}
		events := make(map[string]bool, len(s.Events))
		for _, event := range s.Events {
			if !ValidID(event) || events[event] {
				return Project{}, fmt.Errorf("source %q: invalid or duplicate event %q", s.Name, event)
			}
			events[event] = true
		}
		for event, route := range s.Signals {
			if !ValidID(route.Name) || routes[route.Name] || !ValidID(route.Signal) {
				return Project{}, fmt.Errorf("source %q: invalid or duplicate signal route %q", s.Name, route.Name)
			}
			if !ValidID(event) || len(events) > 0 && !events[event] {
				return Project{}, fmt.Errorf("signal route %q: invalid event %q for source %q", route.Name, event, s.Name)
			}
			if _, ok := p.Pipelines[route.Pipeline]; !ok {
				return Project{}, fmt.Errorf("signal route %q: unknown pipeline %q", route.Name, route.Pipeline)
			}
			routes[route.Name] = true
		}
		sources[s.Name] = events
	}
	seen := make(map[string]bool, len(def.Triggers))
	for _, t := range def.Triggers {
		if !ValidID(t.Name) || seen[t.Name] {
			return Project{}, fmt.Errorf("invalid or duplicate trigger %q", t.Name)
		}
		seen[t.Name] = true
		if _, ok := p.Pipelines[t.Pipeline]; !ok {
			return Project{}, fmt.Errorf("trigger %q: unknown pipeline %q", t.Name, t.Pipeline)
		}
		if _, ok := p.Pipelines[t.Source]; (t.Kind == "completion" && !ok) || (t.Kind != "completion" && t.Source != "") {
			return Project{}, fmt.Errorf("trigger %q: invalid source %q", t.Name, t.Source)
		}
		if t.Kind == "subscription" {
			events, ok := sources[t.Stream]
			if !ok {
				return Project{}, fmt.Errorf("trigger %q: unknown source %q", t.Name, t.Stream)
			}
			if !ValidID(t.Event) || len(events) > 0 && !events[t.Event] {
				return Project{}, fmt.Errorf("trigger %q: invalid event %q for source %q", t.Name, t.Event, t.Stream)
			}
		} else if t.Stream != "" {
			return Project{}, fmt.Errorf("trigger %q: unexpected stream %q", t.Name, t.Stream)
		}
	}
	return p, nil
}

// Definitions re-derives the project from the uploaded closure. An uploader
// cannot substitute a different pipeline under a declared trigger target.
func (p *Project) Definitions(ctx context.Context) ([]orchestration.SourceSpec, []orchestration.TriggerSpec, error) {
	if p.Config == nil {
		return nil, nil, nil
	}
	config := *p.Config
	def, err := config.PinProject(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("nebula.ts: %w", err)
	}
	if def.Name != p.Name || len(def.Pipelines) != len(p.Pipelines) {
		return nil, nil, errors.New("project does not match nebula.ts")
	}
	derived, err := fromDefinition(ctx, config, def)
	if err != nil {
		return nil, nil, err
	}
	for key, expected := range derived.Pipelines {
		s := p.Pipelines[key]
		if s.Entry != expected.Entry || !maps.Equal(s.Sources, expected.Sources) ||
			(s.Digest != "" && s.Digest != expected.Digest) || s.Input != "" || s.Jobs != 0 ||
			s.Timeout != 0 || s.Previews || s.Queue != "" || s.Priority != "" {
			return nil, nil, fmt.Errorf("pipeline %q does not match nebula.ts", key)
		}
	}
	p.Config, p.Pipelines = derived.Config, derived.Pipelines
	return def.Sources, def.Triggers, nil
}

func (p *Project) Triggers(ctx context.Context) ([]orchestration.TriggerSpec, error) {
	_, triggers, err := p.Definitions(ctx)
	return triggers, err
}

// The standard map decoder silently overwrites duplicate IDs. Decode keys
// individually (including JSON escapes) in the already syntax-checked input.
func object[T any](data []byte) (map[string]T, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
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
	other := orchestration.ProjectEntry
	if _, ok := p.files[other]; ok {
		other = manifest
	}
	if _, err := root.Lstat(other); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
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
