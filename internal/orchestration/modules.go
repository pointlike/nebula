package orchestration

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"
)

//go:embed sdk.ts
var sdkSource string

//go:embed durable.ts
var durableSource string

//go:embed duration.ts
var durationSource string

//go:embed steps.ts
var stepsSource string

//go:embed build.ts
var buildSource string

//go:embed workspace.ts
var workspaceSource string

//go:embed scheduling.ts
var schedulingSource string

//go:embed inputs.ts
var inputsSource string

//go:embed environment.ts
var environmentSource string

//go:embed bindings.ts
var bindingsSource string

//go:embed telemetry.ts
var telemetrySource string

const telemetryModule = "@nebula/sdk/telemetry"

//go:embed events.ts
var eventsSource string

const eventsModule = "@nebula/sdk/events"
const runtimeModule = "../../sdk/runtime.ts"

// Only child-enabled bundles supply the declaration table. Its one-based
// positions are stable across VMs; callers look up targets by identity.
const embeddedRuntime = `
	export const hooks = globalThis
	export const bindTasks = (_, create) => create()
` + embeddedPipelines

const embeddedPipelines = `
	export const pipelines = typeof __nebulaEntries === "undefined" ? undefined : new Map()
	export const registerPipeline = pipelines && ((invoke, name, jobs, timeoutMs) => {
		if (__nebulaEntries) pipelines.set(invoke, { name, jobs, timeoutMs, target: __nebulaEntries.push(invoke) })
	})`

// The public entry points share a single resolver, including its private
// scheduling symbol. The Node adapter is replaced at the module boundary.
var sdkModules = map[string]string{
	"@nebula/sdk": `
		export { all, settled, isStepError, StepError } from "./sdk.ts"
		export { pipeline, child, map, mapSettled } from "./scheduling.ts"
		export { defineStep as step, extension, sleep } from "./durable.ts"
		export { input } from "./inputs.ts"
		export { secret, resource } from "./bindings.ts"
		export { environment } from "./environment.ts"`,
	"@nebula/sdk/build":  buildSource,
	"@nebula/sdk/steps":  stepsSource,
	"../../sdk/index.ts": `export { defineStep as step } from "./durable.ts"`,
	telemetryModule:      telemetrySource,
	eventsModule:         `export { signal, run } from "./events.ts"`,
	"./events.ts":        eventsSource,
	"./bindings.ts":      bindingsSource,
	"./environment.ts":   environmentSource,
	"./inputs.ts":        inputsSource,
	"./scheduling.ts":    schedulingSource,
	"./durable.ts":       durableSource,
	"./duration.ts":      durationSource,
	"./workspace.ts":     workspaceSource,
	"./sdk.ts":           sdkSource,
	runtimeModule:        embeddedRuntime,
}

type moduleLoader struct {
	fsys          fs.FS
	entry, source string
	imports       *sync.Map         // module name -> source; esbuild can load concurrently
	sources       map[string]string // portable closure
}

// Only the resolver needs package manifests. Its cache lives for one build;
// neither the program nor its portable closure retains the original metadata.
type moduleResolver struct {
	moduleLoader
	manifests sync.Map
}

func (m *moduleResolver) resolve(a api.OnResolveArgs) (api.OnResolveResult, error) {
	if a.Kind == api.ResolveEntryPoint {
		return api.OnResolveResult{Namespace: "pipeline", Path: m.entry}, nil
	}
	if a.Kind != api.ResolveJSImportStatement || len(a.With) != 0 {
		return api.OnResolveResult{}, fmt.Errorf("only static imports are supported, got %q", a.Path)
	}
	if a.Namespace == "sdk" || a.Path == "@nebula/sdk" || a.Path == "@nebula/sdk/build" ||
		a.Path == "@nebula/sdk/steps" || a.Path == telemetryModule || a.Path == eventsModule {
		return api.OnResolveResult{Namespace: "sdk", Path: a.Path}, nil
	}
	if m.fsys == nil && m.sources == nil {
		return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in orchestration", a.Path)
	}
	if !strings.HasPrefix(a.Path, "./") && !strings.HasPrefix(a.Path, "../") {
		return m.resolvePackage(a.Path)
	}
	if a.Namespace == "npm" {
		return packageRelative(a.Importer, a.Path)
	}
	name, err := modulePath(path.Dir(a.Importer), a.Path)
	if err != nil {
		return api.OnResolveResult{}, err
	}
	return api.OnResolveResult{Namespace: "pipeline", Path: name}, nil
}

// Validate the specifier before cleaning it; use only the normalized path
// for identity and reads. In particular ./x.ts/ is not an explicit filename.
func modulePath(dir, spec string) (string, error) {
	if path.IsAbs(spec) || strings.ContainsAny(spec, "\\:*?#\x00") {
		return "", fmt.Errorf("invalid module path %q", spec)
	}
	if ext := path.Ext(spec); ext != ".ts" && ext != ".js" {
		return "", fmt.Errorf("expected a .ts or .js module, got %q", spec)
	}
	name := path.Join(dir, spec)
	if !fs.ValidPath(name) {
		return "", fmt.Errorf("module %q escapes the module root", spec)
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.EqualFold(strings.TrimRight(part, ". "), "node_modules") {
			return "", fmt.Errorf("import a package by its exported name, not a node_modules path: %q", spec)
		}
	}
	return name, nil
}

func readModule(fsys fs.FS, name string) (string, error) {
	// Reject aliases, including directory symlinks. An ordinary os.DirFS
	// follows these outside its tree, and aliases would fork module identity.
	if links, ok := fsys.(fs.ReadLinkFS); ok {
		var prefix string
		for part := range strings.SplitSeq(name, "/") {
			prefix = path.Join(prefix, part)
			info, err := links.Lstat(prefix)
			if err != nil {
				return "", err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return "", fmt.Errorf("symlink %q is unavailable in orchestration", prefix)
			}
			if prefix == name && !info.Mode().IsRegular() {
				return "", fmt.Errorf("expected a regular module file, got %q", name)
			}
		}
	}
	data, err := fs.ReadFile(fsys, name)
	return string(data), err
}

func (m moduleLoader) load(a api.OnLoadArgs) (api.OnLoadResult, error) {
	return m.loadWithSDK(a, sdkModules)
}

func (m moduleLoader) loadWithSDK(a api.OnLoadArgs, sdk map[string]string) (api.OnLoadResult, error) {
	if a.Namespace == "sdk" {
		if text, ok := sdk[a.Path]; ok {
			return api.OnLoadResult{Contents: &text, Loader: api.LoaderTS}, nil
		}
	}
	if a.Namespace != "pipeline" && a.Namespace != "npm" {
		return api.OnLoadResult{}, fmt.Errorf("cannot load %q in orchestration", a.Path)
	}
	text := m.source
	if a.Path != m.entry {
		// A manual resume combines the user's local tree with pinned npm
		// imports. A portable launch has no filesystem at all.
		if m.sources != nil && (m.fsys == nil || a.Namespace == "npm") {
			var ok bool
			if text, ok = m.sources[a.Path]; !ok {
				return api.OnLoadResult{}, fmt.Errorf("unknown module %q", a.Path)
			}
		} else {
			var err error
			text, err = readModule(m.fsys, a.Path)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return api.OnLoadResult{}, fmt.Errorf("module %q not found", a.Path)
				}
				return api.OnLoadResult{}, err
			}
		}
		m.imports.Store(a.Path, text)
	}
	loader := api.LoaderTS
	if path.Ext(a.Path) == ".js" {
		loader = api.LoaderJS
	}
	// With source maps enabled esbuild follows even file: URLs in virtual
	// modules. Override the last directive for both passes without changing
	// literals, positions or the captured source.
	if strings.Contains(text, "sourceMappingURL=") {
		text += "\n//# sourceMappingURL=nebula:ignored"
	}
	if err := checkImports(a.Path, text, loader); err != nil {
		return api.OnLoadResult{}, err
	}
	return api.OnLoadResult{Contents: &text, Loader: loader}, nil
}

var importErrors = map[string]api.LogLevel{
	"unsupported-dynamic-import": api.LogLevelError,
	"unsupported-require-call":   api.LogLevelError,
	"indirect-require":           api.LogLevelError,
}

// A cheap prefilter only. Let esbuild parse possible calls (including
// comments, escaped identifiers and shadowing) instead of matching JS text.
var possibleImport = regexp.MustCompile(`import[[:space:]]*[(./\x80-\x{10FFFF}]`)

func checkImports(name, source string, loader api.Loader) error {
	if !strings.Contains(source, "require") && !strings.Contains(source, `\u`) && !possibleImport.MatchString(source) {
		return nil
	}
	// esbuild expands computed relative paths as filesystem globs *before*
	// OnResolve. Its non-bundling parser instead reports non-literal imports.
	// Mark unbound require references too: require.resolve and optional
	// calls can otherwise pass through the bundler without any diagnostic.
	unavailable := "__nebula_unavailable_require__"
	for strings.Contains(source, unavailable) {
		unavailable += "_"
	}
	check := api.Transform(source, api.TransformOptions{
		Loader: loader, Sourcefile: name, Format: api.FormatESModule, LogOverride: importErrors,
		Sourcemap: api.SourceMapExternal, SourcesContent: api.SourcesContentExclude,
		Define: map[string]string{"require": unavailable, "module.require": unavailable},
	})
	if len(check.Errors) != 0 {
		return compileDiagnostic(check.Errors[0])
	}
	if offset := bytes.Index(check.Code, []byte(unavailable)); offset >= 0 {
		return requireDiagnostic(name, source, check, offset)
	}
	return nil
}
