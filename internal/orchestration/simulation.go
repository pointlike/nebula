package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"

	"nebula/internal/simulation"
)

// JSON.stringify normally drops undefined properties and functions, and turns
// nonfinite numbers into null. Fail on those configuration errors instead.
const scenarioEntry = `
	;JSON.stringify(__entry.default, (key, value) => {
		switch (typeof value) {
			case "string": case "boolean": return value;
			case "number":
				if (Number.isFinite(value)) return value;
				break;
			case "object":
				if (value === null) break;
				const proto = Object.getPrototypeOf(value);
				if (Array.isArray(value) || proto === Object.prototype || proto === null) return value;
		}
		throw new TypeError("Expected plain scenario data at " + (key || "default export"));
	})
`

// LoadScenario evaluates a trusted local module with no execution hooks. The
// identity helper is available only in this bundle, never in pipeline code.
func LoadScenario(ctx context.Context, filename string) (simulation.Scenario, error) {
	var scenario simulation.Scenario
	if err := ctx.Err(); err != nil {
		return scenario, err
	}
	dir, entry, err := openEntry(filename, "")
	if err != nil {
		return scenario, err
	}
	defer dir.Close()
	switch path.Ext(entry) {
	case ".ts", ".mts", ".js", ".mjs":
	default:
		return scenario, errors.New("expected a TypeScript or JavaScript scenario")
	}
	source, err := readModule(dir.FS(), entry)
	if err != nil {
		return scenario, err
	}
	m := moduleLoader{fsys: dir.FS(), entry: entry, source: source, imports: new(sync.Map)}
	plugin := api.Plugin{Name: "scenario", Setup: func(build api.PluginBuild) {
		resolver := moduleResolver{moduleLoader: m}
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
			if a.Kind == api.ResolveJSImportStatement && len(a.With) == 0 && a.Path == "@nebula/sdk/simulation" {
				return api.OnResolveResult{Namespace: "scenario", Path: a.Path}, nil
			}
			r, err := resolver.resolve(a)
			if r.Namespace == "sdk" {
				return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in scenarios", a.Path)
			}
			return r, err
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "scenario"}, func(api.OnLoadArgs) (api.OnLoadResult, error) {
			text := `export const scenario = value => value`
			return api.OnLoadResult{Contents: &text, Loader: api.LoaderJS}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*"}, m.load)
	}}
	diagnostics := maps.Clone(importErrors)
	diagnostics["duplicate-object-key"] = api.LogLevelError
	p, err := buildBundle(m, plugin, diagnostics, scenarioEntry)
	if err != nil {
		return scenario, err
	}
	p.modules = m
	if err := p.snapshot().checkSources(); err != nil {
		return scenario, err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	text, _ := sobek.AssertFunction(vm.Get("String"))
	value, err := vm.RunProgram(p.code)
	if ctx.Err() != nil {
		return scenario, ctx.Err()
	}
	if err != nil {
		return scenario, p.diagnose(definitionError(text, err))
	}
	if len(unhandled) != 0 {
		return scenario, p.diagnose(unhandled.failure(vm, "unhandled promise rejection in scenario"))
	}
	raw, ok := value.(sobek.String)
	if !ok || raw.Length() > 1<<20 {
		return scenario, errors.New("invalid or oversized scenario")
	}
	if err := decodeSimulationObject([]byte(raw.String()), &scenario); err != nil {
		return simulation.Scenario{}, fmt.Errorf("invalid scenario: %w", err)
	}
	return scenario, nil
}

func decodeSimulationObject(raw []byte, target any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !utf8.Valid(raw) || !json.Valid(raw) {
		return errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}
