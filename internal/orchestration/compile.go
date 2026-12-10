// Package orchestration embeds a fresh Sobek VM per run. Only explicitly
// provided Go steps can interact with the host.
package orchestration

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"
)

//go:embed sdk.ts
var sdkSource string

// Each VM already has its own global hooks and resolver. Elide the Node
// import and factory wrapper so v1 histories keep the same script digest.
var sdk = func() string {
	var body strings.Builder
	for line := range strings.Lines(sdkSource) {
		if !strings.HasSuffix(strings.TrimSpace(line), "// @node") {
			body.WriteString(line)
		}
	}
	return body.String()
}()

type Program struct {
	code   *sobek.Program
	digest [sha256.Size]byte
}

// Compile takes the entry source as data. There is deliberately no filesystem
// or npm fallback for the resolver, including for transitive imports.
func Compile(filename, source string) (*Program, error) {
	loader := api.LoaderTS
	switch filepath.Ext(filename) {
	case ".js":
		loader = api.LoaderJS
	case ".ts":
	default:
		return nil, errors.New("expected a .ts or .js pipeline")
	}
	modules := api.Plugin{Name: "nebula", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Path != "@nebula/sdk" {
				return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in orchestration; only @nebula/sdk is supported", args.Path)
			}
			return api.OnResolveResult{Path: args.Path, Namespace: "nebula"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "nebula"}, func(api.OnLoadArgs) (api.OnLoadResult, error) {
			return api.OnLoadResult{Contents: &sdk, Loader: api.LoaderTS}, nil
		})
	}}
	bundle := api.Build(api.BuildOptions{
		Stdin:  &api.StdinOptions{Contents: source, Sourcefile: filename, Loader: loader},
		Bundle: true, Plugins: []api.Plugin{modules}, Platform: api.PlatformNeutral,
		Format: api.FormatIIFE, GlobalName: "__entry", Target: api.ES2017,
	})
	if len(bundle.Errors) > 0 {
		return nil, errors.New(api.FormatMessages(bundle.Errors, api.FormatMessagesOptions{Kind: api.ErrorMessage})[0])
	}
	// Sobek's native module loader isn't needed. The bundle exports one callable
	// default value. Keep host inputs and outputs on the JSON boundary.
	script := `
		"use strict";
		delete globalThis.Date;
		delete Math.random;
	` + string(bundle.OutputFiles[0].Contents) + `
		if (typeof __entry.default !== "function") {
			throw new Error("Expected export default pipeline(...)");
		}
		(async input => JSON.stringify((await __entry.default(JSON.parse(input))) ?? null))
	`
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
