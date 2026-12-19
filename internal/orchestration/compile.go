// Package orchestration embeds a fresh Sobek VM per run. Only explicitly
// provided Go steps can interact with the host.
package orchestration

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"
)

type Program struct {
	code              *sobek.Program
	locations         sourceMap
	digest            [sha256.Size]byte
	telemetry         bool
	events            bool
	children          bool
	childDeclarations string
	packages          bool
	modules           moduleLoader
}

// Compile takes the entry as data. It cannot resolve local imports.
func Compile(filename, source string) (*Program, error) {
	if ext := filepath.Ext(filename); ext != ".ts" && ext != ".js" {
		return nil, errors.New("expected a .ts or .js pipeline")
	}
	return moduleLoader{entry: filepath.Base(filename), source: source}.bundle()
}

// openEntry confines the entry and all imports to root, defaulting to the
// entry's directory. The open root protects reads even during a symlink swap.
func openEntry(filename, root string) (*os.Root, string, error) {
	abs, err := filepath.Abs(filename)
	if err != nil {
		return nil, "", err
	}
	if root == "" {
		root = filepath.Dir(abs)
	} else if root, err = filepath.Abs(root); err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, "", fmt.Errorf("pipeline %q is outside --module-root %q", filename, root)
	}
	dir, err := os.OpenRoot(root)
	return dir, filepath.ToSlash(rel), err
}

func compileFile(filename, root string) (*Program, error) {
	return compileLocal(filename, root, sdkModules)
}

func compileLocal(filename, root string, sdk map[string]string) (*Program, error) {
	dir, entry, err := openEntry(filename, root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return compileFS(dir.FS(), entry, sdk)
}

// CompileFS uses slash-separated names relative to the supplied filesystem.
// Use os.Root.FS for mutable directories; fs.FS defines the trust boundary.
func CompileFS(modules fs.FS, entry string) (*Program, error) {
	return compileFS(modules, entry, sdkModules)
}

func compileFS(modules fs.FS, entry string, sdk map[string]string) (*Program, error) {
	name, err := modulePath(".", entry)
	if err != nil {
		return nil, err
	}
	source, err := readModule(modules, name)
	if err != nil {
		return nil, err
	}
	return moduleLoader{fsys: modules, entry: name, source: source}.bundleWithSDK(sdk)
}

func (modules moduleLoader) bundle() (*Program, error) {
	return modules.bundleWithSDK(sdkModules)
}

func (modules moduleLoader) bundleWithSDK(sdk map[string]string) (*Program, error) {
	// esbuild can load transitive imports concurrently.
	modules.imports = new(sync.Map)
	var telemetry, events atomic.Bool
	plugin := api.Plugin{Name: "nebula", Setup: func(build api.PluginBuild) {
		resolver := moduleResolver{moduleLoader: modules}
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, resolver.resolve)
		build.OnLoad(api.OnLoadOptions{Filter: ".*"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
			if a.Namespace == "sdk" {
				switch a.Path {
				case telemetryModule:
					telemetry.Store(true)
				case eventsModule:
					events.Store(true)
				}
			}
			return modules.loadWithSDK(a, sdk)
		})
	}}
	p, err := buildBundle(modules, plugin, importErrors, "")
	if err != nil {
		return nil, err
	}
	// Capture only the resolved imports, never a filesystem grant or
	// unrelated sources from the enclosing project.
	modules.fsys, modules.sources = nil, nil
	p.modules = modules
	p.telemetry, p.events = telemetry.Load(), events.Load()
	return p, nil
}

const restrictedRuntime = `
		"use strict";
		delete globalThis.Date;
		delete Math.random;
	`

const checkEntry = `
		if (typeof __entry.default !== "function") {
			throw new Error("Expected export default pipeline(...)");
		}
	`

const rootEntry = checkEntry + `
		(async (input, isChild) => {
			if (isChild) throw new TypeError("Invalid child pipeline target");
			return JSON.stringify((await __entry.default(JSON.parse(input))) ?? null);
		})
	`

// Keep the declaration table block-local, leaving __entry available for
// discovery. Close registration before any promise jobs or run hooks.
// The prefix shares esbuild's unmapped IIFE line to preserve source positions.
const childScope = `{ let __nebulaEntries = []; `
const childEntry = checkEntry + `
		((pipelines) => {
			__nebulaEntries = undefined;
			return async (input, isChild) => {
				const value = JSON.parse(input);
				if (!isChild) return JSON.stringify((await __entry.default(value)) ?? null);
				const { target, args } = value ?? {};
				if (!Number.isSafeInteger(target) || target < 1 || target > pipelines.length || !Array.isArray(args)) {
					throw new TypeError("Invalid child pipeline target or arguments");
				}
				return JSON.stringify((await pipelines[target - 1](...args)) ?? null);
			};
		})(Object.freeze(__nebulaEntries))
	}`

const bundleTSConfig = `{"compilerOptions":{"verbatimModuleSyntax":true}}`

func buildBundle(m moduleLoader, plugin api.Plugin, diagnostics map[string]api.LogLevel, footer string) (*Program, error) {
	bundle := api.Build(api.BuildOptions{
		// A fixed virtual entry keeps esbuild from probing the user's entry
		// path as a file or glob. Only the plugin can supply modules.
		EntryPoints: []string{"entry"}, Plugins: []api.Plugin{plugin},
		TsconfigRaw: bundleTSConfig, LogOverride: diagnostics,
		Bundle: true, Platform: api.PlatformNeutral, Target: api.ES2017,
		Format: api.FormatIIFE, GlobalName: "__entry",
		// Keep the map in memory, separate from the script and replay digest.
		Outfile: "bundle.js", Sourcemap: api.SourceMapExternal, SourcesContent: api.SourcesContentExclude,
	})
	if len(bundle.Errors) > 0 {
		msg := bundle.Errors[0]
		if loc := msg.Location; loc != nil {
			if target, ok := strings.CutPrefix(loc.File, "project:"); ok && target != ProjectEntry {
				msg.Location = projectImportLocation(m.source, target)
			}
		}
		return nil, compileDiagnostic(msg)
	}
	var js, mapping []byte
	for _, file := range bundle.OutputFiles {
		switch filepath.Ext(file.Path) {
		case ".js":
			js = file.Contents
		case ".map":
			mapping = file.Contents
		}
	}
	// Look for the SDK hook after tree shaking. A matching string literal
	// can conservatively opt a bundle in; the host still enforces grants.
	children := bytes.Contains(js, []byte("__nebulaChild"))
	var scope string
	if children {
		scope = childScope
		if footer == "" {
			footer = childEntry
		} else {
			// Project discovery may import module-level child handles too.
			footer = "\n__nebulaEntries = undefined;" + footer + "\n}"
		}
	} else if footer == "" {
		footer = rootEntry
	}
	script := restrictedRuntime + scope + string(js) + footer
	ast, err := sobek.Parse(m.entry, script, parser.WithDisableSourceMaps)
	if err != nil {
		return nil, err
	}
	code, err := sobek.CompileAST(ast, true)
	if err != nil {
		return nil, err
	}
	p := &Program{
		code: code, digest: sha256.Sum256([]byte(script)),
		locations: newSourceMap(m.entry, script, mapping),
		children:  children,
	}
	if children && footer == childEntry {
		p.childDeclarations = strings.TrimSuffix(script, footer)
	}
	m.pinPackages(p)
	return p, nil
}
