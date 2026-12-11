package orchestration

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

// SignalRoute fixes the destination in code. Only the run, correlation key
// and data come from the normalized event.
type SignalRoute struct {
	Name     string `json:"name"`
	Pipeline string `json:"pipeline"`
	Signal   string `json:"signal"`
}

// SourceSpec contains a verification policy, never the credential itself.
// Only dynamic sources need to enter the project VM after authentication.
type SourceSpec struct {
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	Provider         string   `json:"provider,omitempty"`
	SecretEnv        string   `json:"secretEnv"`
	Authentication   string   `json:"authentication"`
	Header           string   `json:"header,omitempty"`
	Prefix           string   `json:"prefix,omitempty"`
	Encoding         string   `json:"encoding,omitempty"`
	TimestampHeader  string   `json:"timestampHeader,omitempty"`
	ToleranceSeconds int64    `json:"toleranceSeconds,omitempty"`
	DeliveryHeader   string   `json:"deliveryHeader,omitempty"`
	EventHeader      string   `json:"eventHeader,omitempty"`
	Headers          []string `json:"headers,omitempty"`
	Events           []string `json:"events,omitempty"`
	Dynamic          bool     `json:"dynamic,omitempty"`
	// Indexed by event type. A route edit versions the source along with
	// its verification policy, even for static sources with no project VM.
	Signals map[string]SignalRoute `json:"signals,omitempty"`
}

type TriggerSpec struct {
	Name           string          `json:"name"`
	Pipeline       string          `json:"pipeline"`
	Kind           string          `json:"kind"`
	Cron           string          `json:"cron,omitempty"`
	Every          string          `json:"every,omitempty"`
	Timezone       string          `json:"timezone,omitempty"`
	Missed         string          `json:"missed,omitempty"`
	Limit          int             `json:"limit,omitempty"`
	Revision       string          `json:"revision,omitempty"`
	Authentication string          `json:"authentication,omitempty"`
	SecretEnv      string          `json:"secretEnv,omitempty"`
	Event          string          `json:"event,omitempty"`
	Repository     string          `json:"repository,omitempty"`
	Branches       []string        `json:"branches,omitempty"`
	Tags           []string        `json:"tags,omitempty"`
	Source         string          `json:"source,omitempty"`
	Stream         string          `json:"stream,omitempty"`
	Input          json.RawMessage `json:"input,omitempty"`
	Dynamic        bool            `json:"dynamic,omitempty"`
	KeepPayload    bool            `json:"keepPayload,omitempty"`
}

// ProjectDefinition is derived from code, never accepted on the wire.
type ProjectDefinition struct {
	Name      string
	Pipelines []struct{ Key, Entry string }
	Sources   []SourceSpec
	Triggers  []TriggerSpec
}

const ProjectEntry = "nebula.ts"

//go:embed project.ts
var projectSource string

//go:embed v5/project.ts
var projectSourceV5 string

//go:embed v4/project.ts
var projectSourceV4 string

// A project bundle also contains its pipelines. Pin the SDK generations
// together, using only combinations that actually shipped.
type projectSDK struct {
	exports, source string
	generation      int // index in sdkGenerations
}

const projectExports = `export { project, schedule, interval, webhook, git, onSuccess, onCompletion, source, defineWebhookProvider } from "./project.ts"`

var projectSDKs = [...]projectSDK{
	{projectExports, projectSource, sdkCurrent},
	{projectExports, projectSource, sdkV8},
	{projectExports, projectSource, sdkV7},
	{projectExports, projectSource, sdkV6},
	{projectExports, projectSourceV5, sdkV6},
	{`export { project, schedule, interval, webhook, git, onSuccess, onCompletion } from "./project.ts"`, projectSourceV4, sdkV6},
}

// The project entry imports ordinary modules through a virtual re-export.
// This associates default exports with their actual confined module paths by
// identity, without parsing user TS or guessing from pipeline display names.
// All transitive imports still share the normal resolver and module identity.
func (m moduleLoader) setupProject(build api.PluginBuild, sdk projectSDK) {
	build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
		if a.Kind == api.ResolveEntryPoint {
			return api.OnResolveResult{Namespace: "project", Path: ProjectEntry}, nil
		}
		if a.Namespace == "project" {
			if a.Path == "module" {
				return api.OnResolveResult{Namespace: "pipeline", Path: a.Importer}, nil
			}
			return api.OnResolveResult{Namespace: "sdk", Path: "./project.ts"}, nil
		}
		if a.Kind == api.ResolveJSImportStatement && len(a.With) == 0 && a.Path == "@nebula/sdk/project" {
			return api.OnResolveResult{Namespace: "sdk", Path: a.Path}, nil
		}
		r, err := m.resolve(a)
		if err == nil && r.Namespace == "pipeline" {
			if r.Path == ProjectEntry {
				return api.OnResolveResult{}, errors.New("cannot import the project entry")
			}
			if a.Importer == ProjectEntry {
				r.Namespace = "project"
			}
		}
		return r, err
	})
	build.OnLoad(api.OnLoadOptions{Filter: ".*"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
		var text string
		switch {
		case a.Namespace == "project" && a.Path == ProjectEntry:
			text = `import { openProject } from "internal"; import definition from "module"; export default openProject(definition)`
		case a.Namespace == "project":
			name, _ := json.Marshal(a.Path)
			text = `import { register } from "internal"; import * as entry from "module"; export * from "module"; export default register(` + string(name) + `, entry)`
		case a.Namespace == "sdk" && a.Path == "@nebula/sdk/project":
			text = sdk.exports
		case a.Namespace == "sdk" && a.Path == "./project.ts":
			text = sdk.source
		default:
			return m.load(a)
		}
		return api.OnLoadResult{Contents: &text, Loader: api.LoaderTS}, nil
	})
}

func (m moduleLoader) bundleProject(sdk projectSDK) (*Program, error) {
	m.sdk = sdk.generation
	diagnostics := maps.Clone(importErrors)
	diagnostics["duplicate-object-key"] = api.LogLevelError
	bundle, err := buildBundle(api.BuildOptions{
		EntryPoints: []string{"entry"},
		Plugins:     []api.Plugin{{Name: "project", Setup: func(b api.PluginBuild) { m.setupProject(b, sdk) }}},
		TsconfigRaw: `{"compilerOptions":{"verbatimModuleSyntax":true}}`,
		LogOverride: diagnostics,
	})
	if err != nil {
		return nil, err
	}
	return compileScript(ProjectEntry, restrictedRuntime+bundle+"\n__entry.default")
}

// CaptureProject reads the config and all entries once, from one root.
func CaptureProject(ctx context.Context, tree fs.FS) (Snapshot, ProjectDefinition, error) {
	source, err := readModule(tree, ProjectEntry)
	if err != nil {
		return Snapshot{}, ProjectDefinition{}, err
	}
	m := moduleLoader{fsys: tree, entry: ProjectEntry, source: source, imports: new(sync.Map)}
	p, err := m.bundleProject(projectSDKs[0])
	if err != nil {
		return Snapshot{}, ProjectDefinition{}, err
	}
	p.modules = m
	s := p.snapshot()
	if err := s.checkSources(); err != nil {
		return Snapshot{}, ProjectDefinition{}, err
	}
	def, err := p.projectDefinition(ctx)
	return s, def, err
}

// CaptureEntry builds a normal standalone pipeline from the already captured
// project sources. Config-only imports never enter the pipeline's revision.
func (s Snapshot) CaptureEntry(entry string) (Snapshot, error) {
	name, err := modulePath(".", entry)
	source, ok := s.Sources[entry]
	if err != nil || name != entry || !ok || entry == ProjectEntry {
		return Snapshot{}, fmt.Errorf("invalid pipeline entry %q", entry)
	}
	m := moduleLoader{entry: entry, source: source, sources: s.Sources, imports: new(sync.Map)}
	p, err := m.bundle()
	if err != nil {
		return Snapshot{}, err
	}
	p.modules = m
	return p.snapshot(), nil
}

// A burst of deliveries for the same project should pay for compilation
// once. Each cache slot holds only immutable bytecode and a source map copy,
// never a VM or filesystem. Check the full graph, not just a supplied pin.
type cachedProject struct {
	digest  string
	sources map[string]string
	program *Program
}

var projectCache [8]atomic.Pointer[cachedProject]

func (s Snapshot) compileProject(ctx context.Context) (*Program, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	source, ok := s.Sources[ProjectEntry]
	if s.Entry != ProjectEntry || !ok || s.Jobs != 0 || s.Timeout != 0 || s.Previews || s.Input != "" || s.Queue != "" || s.Priority != "" {
		return nil, errors.New("invalid project definition")
	}
	if s.Digest != "" {
		cached := projectCache[int(s.Digest[0])%len(projectCache)].Load()
		if cached != nil && cached.digest == s.Digest && maps.Equal(cached.sources, s.Sources) {
			return cached.program, nil
		}
	}
	if err := s.checkSources(); err != nil {
		return nil, err
	}
	m := moduleLoader{entry: ProjectEntry, source: source, sources: s.Sources, imports: new(sync.Map)}
	p, err := m.bundleProject(projectSDKs[0])
	if err != nil {
		return nil, err
	}
	size := 0
	for name, source := range s.Sources {
		size += len(name) + len(source)
		if _, loaded := m.imports.Load(name); name != ProjectEntry && !loaded {
			return nil, fmt.Errorf("unreferenced project module %q", name)
		}
	}
	digest := hex.EncodeToString(p.digest[:])
	if s.Digest != "" && s.Digest != digest {
		// Never silently upgrade a saved callback. Only an exact match
		// against the same captured module graph can use the older SDK.
		for _, sdk := range projectSDKs[1:] {
			previous, err := m.bundleProject(sdk)
			if err == nil && s.Digest == hex.EncodeToString(previous.digest[:]) {
				p, digest = previous, s.Digest
				break
			}
		}
		if digest != s.Digest {
			return nil, errors.New("project digest mismatch: sources, compiler or SDK changed")
		}
	}
	if size <= 512<<10 {
		projectCache[int(digest[0])%len(projectCache)].Store(&cachedProject{digest, maps.Clone(s.Sources), p})
	}
	return p, nil
}

func (s *Snapshot) PinProject(ctx context.Context) (ProjectDefinition, error) {
	p, err := s.compileProject(ctx)
	if err != nil {
		return ProjectDefinition{}, err
	}
	def, err := p.projectDefinition(ctx)
	if err == nil {
		s.Digest = hex.EncodeToString(p.digest[:])
	}
	return def, err
}

func (p *Program) projectDefinition(ctx context.Context) (ProjectDefinition, error) {
	var def ProjectDefinition
	err := p.callProject(ctx, "", nil, &def)
	return def, err
}

// NormalizeSource decodes one authenticated event. The caller passes only
// selected, non-secret headers. A nil result means the adapter ignored it.
func (s Snapshot) NormalizeSource(ctx context.Context, name string, raw json.RawMessage) (json.RawMessage, error) {
	var event *json.RawMessage
	if err := s.projectEvent(ctx, "source", name, raw, &event); err != nil || event == nil {
		return nil, err
	}
	return *event, nil
}

// EvaluateTrigger executes only the selected filter and input mapping, in a
// fresh VM with no run hooks. Catalog admission validates the mapped JSON
// against the selected revision, which may differ from the project sources.
func (s Snapshot) EvaluateTrigger(ctx context.Context, name string, event json.RawMessage) (json.RawMessage, bool, error) {
	var result struct {
		Status string
		Input  json.RawMessage
	}
	if err := s.projectEvent(ctx, "trigger", name, event, &result); err != nil {
		return nil, false, err
	}
	switch result.Status {
	case "matched":
		if result.Input != nil {
			return result.Input, true, nil
		}
	case "filtered":
		return nil, false, nil
	}
	return nil, false, errors.New("invalid trigger result")
}

func (s Snapshot) projectEvent(ctx context.Context, kind, name string, event json.RawMessage, out any) error {
	if s.Digest == "" || name == "" || name[0] == '@' || len(event) > 16<<20 || !utf8.Valid(event) || !json.Valid(event) {
		return fmt.Errorf("expected a pinned project, %s name and JSON event", kind)
	}
	p, err := s.compileProject(ctx)
	if err != nil {
		return err
	}
	// '@' cannot start a trigger ID. This also makes a pre-source bundle
	// reject normalization instead of invoking a trigger with the same name.
	if kind == "source" {
		name = "@" + name
	}
	return p.callProject(ctx, name, event, out)
}

func (p *Program) callProject(ctx context.Context, name string, event json.RawMessage, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	text, _ := sobek.AssertFunction(vm.Get("String"))
	entry, err := vm.RunProgram(p.code)
	var raw sobek.Value
	if err == nil && ctx.Err() == nil {
		call, ok := sobek.AssertFunction(entry)
		if !ok {
			return errors.New("expected export default project(...)")
		}
		raw, err = call(sobek.Undefined(), vm.ToValue(name), vm.ToValue(string(event)))
	}
	if err != nil {
		err = definitionError(text, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if len(unhandled) != 0 {
		return errors.New("unhandled promise rejection in project")
	}
	data, ok := raw.(sobek.String)
	if !ok || data.Length() > 1<<20 {
		return errors.New("invalid or oversized project result")
	}
	return json.Unmarshal([]byte(data.String()), out)
}
