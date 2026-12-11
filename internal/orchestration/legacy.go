package orchestration

import (
	"context"
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/evanw/esbuild/pkg/api"

	"nebula/internal/engine"
)

//go:embed sdk-v1.ts
var sdkV1 string

const legacyVersion = "sobek-v1"

// Only v1 histories need the old stdin bundle, SDK and scheduling semantics.
func compileV1(filename, source string) (*Program, error) {
	loader := api.LoaderTS
	if filepath.Ext(filename) == ".js" {
		loader = api.LoaderJS
	}
	modules := api.Plugin{Name: "nebula", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Path != "@nebula/sdk" {
				return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in sobek-v1", args.Path)
			}
			return api.OnResolveResult{Path: args.Path, Namespace: "nebula"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "nebula"}, func(api.OnLoadArgs) (api.OnLoadResult, error) {
			return api.OnLoadResult{Contents: &sdkV1, Loader: api.LoaderTS}, nil
		})
	}}
	p, err := buildProgram(filename, api.BuildOptions{
		Stdin:   &api.StdinOptions{Contents: source, Sourcefile: filename, Loader: loader},
		Plugins: []api.Plugin{modules},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", engine.ErrDiverged, err)
	}
	return p, nil
}

// Select the adapter before compiling the entry. Pass the same prefix to
// the engine so resume only reads history once, including large step outputs.
func versionForRun(ctx context.Context, run *engine.Run) (string, error) {
	if run.Resume && run.History != nil {
		events, err := run.History.Load(ctx, run.ID)
		if err != nil {
			return "", err
		}
		// The cached History adapter below would hide the store's optional
		// inbox when a resumed execution reaches a live signal wait.
		if run.Signals == nil {
			run.Signals, _ = run.History.(engine.SignalReader)
		}
		run.History = loadedHistory{run.History, events}
		if len(events) != 0 && strings.HasPrefix(events[0].Definition, legacyVersion+":") {
			if run.ExpectedVersion != 0 {
				return "", engine.ErrDiverged
			}
			return legacyVersion, nil
		}
	}
	return currentVersion, nil
}

type loadedHistory struct {
	engine.History
	events []engine.Event
}

func (h loadedHistory) Load(context.Context, string) ([]engine.Event, error) {
	return h.events, nil
}

// Both the SDK and the build module gained exports observable through
// namespace imports. Rebundle only on a mismatch, using the exact same
// source graph, and accept a fallback only for an exact recorded digest.
func (h loadedHistory) compatibleBuild(p *Program) *Program {
	if len(h.events) == 0 {
		return p
	}
	version, rest, _ := strings.Cut(h.events[0].Definition, ":")
	digest, _, ok := strings.Cut(rest, ":")
	if !ok || version != currentVersion {
		return p
	}
	return p.matchingBuild(digest)
}

func (p *Program) matchingBuild(digest string) *Program {
	if len(digest) != len(p.digest)*2 || digest == fmt.Sprintf("%x", p.digest) {
		return p
	}
	modules := p.modules
	modules.sources = p.snapshot().Sources
	for modules.sdk = 1; modules.sdk < len(sdkGenerations); modules.sdk++ {
		if old, err := modules.bundle(); err == nil && fmt.Sprintf("%x", old.digest) == digest {
			modules.sources = nil
			old.modules, old.filename = modules, p.filename
			return old
		}
	}
	return p
}
