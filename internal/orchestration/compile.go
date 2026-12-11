// Package orchestration embeds a fresh Sobek VM per run. Only explicitly
// provided Go steps can interact with the host.
package orchestration

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"
)

const currentVersion = "sobek-v2"

type Program struct {
	code      *sobek.Program
	digest    [sha256.Size]byte
	telemetry bool
	events    bool

	// v1 pinned the exact entry spelling and used a single source file.
	filename string
	modules  moduleLoader
}

// Compile takes the entry as data. It cannot resolve local imports.
func Compile(filename, source string) (*Program, error) {
	if ext := filepath.Ext(filename); ext != ".ts" && ext != ".js" {
		return nil, errors.New("expected a .ts or .js pipeline")
	}
	return compile(nil, filepath.Base(filename), filename, source)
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

func compileFile(filename, root, version string) (*Program, error) {
	dir, entry, err := openEntry(filename, root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return compileFS(dir.FS(), entry, filename, version)
}

// CompileFS uses slash-separated names relative to the supplied filesystem.
// Use os.Root.FS for mutable directories; fs.FS defines the trust boundary.
func CompileFS(modules fs.FS, entry string) (*Program, error) {
	return compileFS(modules, entry, entry, currentVersion)
}

func compileFS(modules fs.FS, entry, filename, version string) (*Program, error) {
	name, err := modulePath(".", entry)
	if err != nil {
		return nil, err
	}
	source, err := readModule(modules, name)
	if err != nil {
		return nil, err
	}
	if version == legacyVersion {
		return compileV1(filename, source)
	}
	return compile(modules, name, filename, source)
}

func compile(fsys fs.FS, entry, filename, source string) (*Program, error) {
	modules := moduleLoader{fsys: fsys, entry: entry, source: source, imports: new(sync.Map)}
	p, err := modules.bundle()
	if err != nil {
		return nil, err
	}
	// Retain the exact source graph for compatibility, never its filesystem
	// grant. A reusable Program can outlive an open module root.
	modules.fsys = nil
	p.filename, p.modules = filename, modules
	return p, nil
}

func (modules moduleLoader) bundle() (*Program, error) {
	// Keep the runtime globals of existing pipelines unchanged as well as
	// their bundle bytes. esbuild can load transitive imports concurrently.
	var telemetry, events atomic.Bool
	plugin := api.Plugin{Name: "nebula", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, modules.resolve)
		build.OnLoad(api.OnLoadOptions{Filter: ".*"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
			if a.Namespace == "sdk" {
				switch a.Path {
				case telemetryModule:
					telemetry.Store(true)
				case eventsModule:
					events.Store(true)
				}
			}
			return modules.load(a)
		})
	}}
	// A fixed virtual entry keeps esbuild from probing the user's entry path
	// as a file or glob. All module identities are relative to the granted FS.
	p, err := buildProgram(modules.entry, api.BuildOptions{
		EntryPoints: []string{"entry"}, Plugins: []api.Plugin{plugin},
		TsconfigRaw: `{"compilerOptions":{"verbatimModuleSyntax":true}}`,
		LogOverride: importErrors,
	})
	if err != nil {
		return nil, err
	}
	p.telemetry = telemetry.Load()
	p.events = events.Load()
	return p, nil
}

func buildProgram(filename string, options api.BuildOptions) (*Program, error) {
	bundle, err := buildBundle(options)
	if err != nil {
		return nil, err
	}
	// Sobek's native module loader isn't needed. The bundle exports one callable
	// default value. Keep host inputs and outputs on the JSON boundary.
	script := restrictedRuntime + bundle + `
		if (typeof __entry.default !== "function") {
			throw new Error("Expected export default pipeline(...)");
		}
		(async input => JSON.stringify((await __entry.default(JSON.parse(input))) ?? null))
	`
	return compileScript(filename, script)
}

const restrictedRuntime = `
		"use strict";
		delete globalThis.Date;
		delete Math.random;
	`

func buildBundle(options api.BuildOptions) (string, error) {
	options.Bundle, options.Platform = true, api.PlatformNeutral
	options.Format, options.GlobalName, options.Target = api.FormatIIFE, "__entry", api.ES2017
	bundle := api.Build(options)
	if len(bundle.Errors) > 0 {
		return "", errors.New(api.FormatMessages(bundle.Errors, api.FormatMessagesOptions{Kind: api.ErrorMessage})[0])
	}
	return string(bundle.OutputFiles[0].Contents), nil
}

func compileScript(filename, script string) (*Program, error) {
	ast, err := sobek.Parse(filename, script, parser.WithDisableSourceMaps)
	if err != nil {
		return nil, err
	}
	code, err := sobek.CompileAST(ast, true)
	if err != nil {
		return nil, err
	}
	return &Program{code: code, digest: sha256.Sum256([]byte(script))}, nil
}
