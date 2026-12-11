package orchestration

import (
	"bytes"
	_ "embed"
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

//go:embed telemetry.ts
var telemetrySource string

const telemetryModule = "@nebula/sdk/telemetry"

//go:embed events.ts
var eventsSource string

const eventsModule = "@nebula/sdk/events"

// Exact compiler inputs before execution environments. The request bridge
// already accepted recovery in this generation.
//
//go:embed v7/durable.ts
var durableSourceV7 string

//go:embed v7/build.ts
var buildSourceV7 string

//go:embed v7/workspace.ts
var workspaceSourceV7 string

//go:embed v7/scheduling.ts
var schedulingSourceV7 string

// Exact compiler inputs before recovery became part of the request bridge.
//
//go:embed v6/sdk.ts
var sdkSourceV6 string

// v7 and v8 shared v6's resolver. Reconstruct their three recovery edits
// from the frozen source, independent of changes to the current SDK.
var sdkSourceV8 = strings.NewReplacer(
	`export function createResolver`, `export function recoveryPolicy(recovery) {
  if (recovery === undefined || recovery === "stop") return ""
  if (recovery !== "repeat") throw new RangeError("recovery must be stop or repeat")
  return recovery
}
export function createResolver`,
	`arity = 1)`, `arity = 1, recovery = "")`,
	`id, payload, arity)`, `id, payload, arity, recovery)`,
).Replace(sdkSourceV6)

//go:embed v6/durable.ts
var durableSourceV6 string

//go:embed v6/build.ts
var buildSourceV6 string

//go:embed v6/workspace.ts
var workspaceSourceV6 string

//go:embed v3/scheduling.ts
var previousScheduling string

// Preserve the exact compiler inputs for histories made before scheduling.
//
//go:embed v2/durable.ts
var previousDurable string

//go:embed v2/build.ts
var previousBuild string

//go:embed v2/workspace.ts
var previousWorkspace string

// The public entry points share a single resolver, including its private
// scheduling symbol. The Node adapter is replaced at the module boundary.
const originalSDK = `export { step, pipeline, all } from "./sdk.ts"; export { snapshot as source, exec } from "@nebula/sdk/build"`

const previousSDK = `export { pipeline, all } from "./sdk.ts"; export { defineStep as step, sleep } from "./durable.ts"; export { snapshot as source, exec } from "@nebula/sdk/build"`
const schedulingSDK = `export { all } from "./sdk.ts"; export { pipeline, map } from "./scheduling.ts"; export { defineStep as step, sleep } from "./durable.ts"; export { snapshot as source, exec } from "@nebula/sdk/build"`
const inputsSDK = schedulingSDK + `; export { input } from "./inputs.ts"`
const exportWorkspace = `export { __nebulaWorkspace as workspace } from "./workspace.ts"`

const (
	sdkCurrent = iota
	sdkV8
	sdkV7
	sdkV6
)

// Newest first. Each older generation overrides only the modules that
// changed. Normal compilations need a single lookup; only replay walks back.
var sdkGenerations = [...]map[string]string{
	sdkCurrent: {
		"@nebula/sdk":          inputsSDK + `; export { environment } from "./environment.ts"`,
		"./environment.ts":     environmentSource,
		telemetryModule:        telemetrySource,
		eventsModule:           `export { signal, run } from "./events.ts"`,
		"./events.ts":          eventsSource,
		"./inputs.ts":          inputsSource,
		"./scheduling.ts":      schedulingSource,
		"./durable.ts":         durableSource,
		"@nebula/sdk/build":    buildSource + exportWorkspace,
		"./workspace.ts":       workspaceSource,
		"./sdk.ts":             sdkSource,
		"../../sdk/runtime.ts": `export const hooks = globalThis; export const bindTasks = (_, create) => create()`,
	},
	sdkV8: {"./sdk.ts": sdkSourceV8},
	sdkV7: {
		"@nebula/sdk":       inputsSDK,
		"./scheduling.ts":   schedulingSourceV7,
		"./durable.ts":      durableSourceV7,
		"@nebula/sdk/build": buildSourceV7 + exportWorkspace,
		"./workspace.ts":    workspaceSourceV7,
	},
	sdkV6: {
		"./sdk.ts":          sdkSourceV6,
		"./durable.ts":      durableSourceV6,
		"@nebula/sdk/build": buildSourceV6 + exportWorkspace,
		"./workspace.ts":    workspaceSourceV6,
	},
	{
		"@nebula/sdk":     schedulingSDK,
		"./scheduling.ts": previousScheduling,
	},
	{
		"@nebula/sdk":       previousSDK,
		"./durable.ts":      previousDurable,
		"./workspace.ts":    previousWorkspace,
		"@nebula/sdk/build": previousBuild + exportWorkspace,
	},
	{"@nebula/sdk": originalSDK},
	{"@nebula/sdk/build": previousBuild},
}

type moduleLoader struct {
	fsys          fs.FS
	entry, source string
	imports       *sync.Map         // module name -> source; esbuild can load concurrently
	sources       map[string]string // portable closure or a prior compilation
	sdk           int
}

func (m moduleLoader) resolve(a api.OnResolveArgs) (api.OnResolveResult, error) {
	if a.Kind == api.ResolveEntryPoint {
		return api.OnResolveResult{Namespace: "pipeline", Path: m.entry}, nil
	}
	if a.Kind != api.ResolveJSImportStatement || len(a.With) != 0 {
		return api.OnResolveResult{}, fmt.Errorf("only static imports are supported, got %q", a.Path)
	}
	if a.Namespace == "sdk" || a.Path == "@nebula/sdk" || a.Path == "@nebula/sdk/build" || a.Path == telemetryModule || a.Path == eventsModule {
		return api.OnResolveResult{Namespace: "sdk", Path: a.Path}, nil
	}
	if (m.fsys == nil && m.sources == nil) || !(strings.HasPrefix(a.Path, "./") || strings.HasPrefix(a.Path, "../")) {
		return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in orchestration", a.Path)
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
	if strings.Contains("/"+name, "/node_modules/") {
		return "", fmt.Errorf("node_modules is unavailable in orchestration: %q", spec)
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
	if a.Namespace == "sdk" {
		for i := m.sdk; i >= 0; i-- {
			if text, ok := sdkGenerations[i][a.Path]; ok {
				return api.OnLoadResult{Contents: &text, Loader: api.LoaderTS}, nil
			}
		}
	}
	if a.Namespace != "pipeline" {
		return api.OnLoadResult{}, fmt.Errorf("cannot load %q in orchestration", a.Path)
	}
	text := m.source
	if a.Path != m.entry {
		if m.sources != nil {
			var ok bool
			if text, ok = m.sources[a.Path]; !ok {
				return api.OnLoadResult{}, fmt.Errorf("unknown module %q", a.Path)
			}
		} else {
			var err error
			text, err = readModule(m.fsys, a.Path)
			if err != nil {
				return api.OnLoadResult{}, err
			}
		}
		m.imports.Store(a.Path, text)
	}
	loader := api.LoaderTS
	if path.Ext(a.Path) == ".js" {
		loader = api.LoaderJS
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
		Define: map[string]string{"require": unavailable, "module.require": unavailable},
	})
	if len(check.Errors) != 0 {
		return fmt.Errorf("%s: %s", name, check.Errors[0].Text)
	}
	if bytes.Contains(check.Code, []byte(unavailable)) {
		return fmt.Errorf("require is unavailable in orchestration: %q", name)
	}
	return nil
}
