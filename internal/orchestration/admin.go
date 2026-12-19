package orchestration

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"

	"nebula/internal/admin"
)

//go:embed admin.ts
var adminSource string

// Only this bundle has an admin SDK. Its private entry reads the snapshot
// made by defineAdmin, without calling or serializing an arbitrary export.
var adminModules = map[string]string{
	"entry":             `import { readAdmin } from "./admin.ts"; import config from "module"; export default readAdmin(config)`,
	"@nebula/sdk/admin": `export { defineAdmin, queue, pool } from "./admin.ts"`,
	"./admin.ts":        adminSource,
}

func (m moduleLoader) setupAdmin(build api.PluginBuild) {
	resolver := moduleResolver{moduleLoader: m}
	build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
		switch {
		case a.Kind == api.ResolveEntryPoint:
			return api.OnResolveResult{Namespace: "sdk", Path: "entry"}, nil
		case a.Namespace == "sdk" && a.Path == "module":
			return api.OnResolveResult{Namespace: "pipeline", Path: m.entry}, nil
		case a.Namespace == "sdk" || a.Kind == api.ResolveJSImportStatement && len(a.With) == 0 && a.Path == "@nebula/sdk/admin":
			return api.OnResolveResult{Namespace: "sdk", Path: a.Path}, nil
		case strings.HasPrefix(a.Path, "./") || strings.HasPrefix(a.Path, "../"):
			return resolver.resolve(a)
		default:
			return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in admin configuration", a.Path)
		}
	})
	build.OnLoad(api.OnLoadOptions{Filter: ".*"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
		return m.loadWithSDK(a, adminModules)
	})
}

// EvaluateAdmin evaluates just the named local entry and its static imports
// in a fresh VM without pipeline hooks. The caller validates the resulting
// partial manifest with admin.Validate before sending it to the coordinator.
func EvaluateAdmin(ctx context.Context, filename string) (admin.Config, error) {
	var config admin.Config
	if err := ctx.Err(); err != nil {
		return config, err
	}
	dir, entry, err := openEntry(filename, "")
	if err != nil {
		return config, err
	}
	defer dir.Close()
	if _, err := modulePath(".", entry); err != nil {
		return config, err
	}
	source, err := readModule(dir.FS(), entry)
	if err != nil {
		return config, err
	}
	m := moduleLoader{fsys: dir.FS(), entry: entry, source: source, imports: new(sync.Map)}
	diagnostics := maps.Clone(importErrors)
	diagnostics["duplicate-object-key"] = api.LogLevelError
	p, err := buildBundle(m, api.Plugin{Name: "admin", Setup: m.setupAdmin}, diagnostics, "\n__entry.default")
	if err != nil {
		return config, err
	}
	p.modules = m
	if err := p.snapshot().checkSources(); err != nil {
		return config, err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return config, err
	}
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	text, _ := sobek.AssertFunction(vm.Get("String"))
	value, err := vm.RunProgram(p.code)
	if err != nil {
		err = definitionError(text, err)
	}
	if ctx.Err() != nil {
		return config, ctx.Err()
	}
	if err != nil {
		return config, p.diagnose(err)
	}
	if len(unhandled) != 0 {
		return config, p.diagnose(unhandled.failure(vm, "unhandled promise rejection in admin configuration"))
	}
	raw, ok := value.(sobek.String)
	if !ok || raw.Length() > 1<<20 {
		return config, errors.New("invalid or oversized admin configuration")
	}
	data := []byte(raw.String())
	if len(data) > 1<<20 || len(data) == 0 || data[0] != '{' || !json.Valid(data) || !validInputText(data) {
		return config, errors.New("invalid or oversized admin configuration")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return admin.Config{}, fmt.Errorf("invalid admin configuration: %w", err)
	}
	return config, nil
}
