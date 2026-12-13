package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/secrets"
)

// Snapshot all explicitly trusted bundles before opening a run or accepting
// work. A remote-only coordinator retains just the public contracts.
type extensionGrants struct {
	dirs        []string
	descriptors []extension.Descriptor
	handlers    engine.Registry
	path        string
	store       *secrets.Store
	catalog     bindingCatalog
}

func (g *extensionGrants) flag(f *flag.FlagSet) {
	f.Func("bindings", "operator configuration for secrets and resources in FILE", fleetValue(&g.path))
	f.Func("extension", "grant a trusted handler or provider bundle in DIR (repeatable)", func(dir string) error {
		if dir == "" {
			return errors.New("expected an extension directory")
		}
		g.dirs = append(g.dirs, dir)
		return nil
	})
}

func (g *extensionGrants) load(logs io.Writer, remoteOnly bool) error {
	if len(g.dirs) == 0 && g.path == "" {
		return nil
	}
	bundles, err := extension.LoadAll(g.dirs)
	if err != nil {
		return err
	}
	store, err := secrets.Load(g.path, bundles)
	if err != nil {
		return err
	}
	g.catalog = catalogFor(store)
	if !remoteOnly {
		g.store = store
	}
	g.handlers = make(engine.Registry)
	runner := local.Runner{Logs: logs, Bindings: g.store}
	for _, b := range bundles {
		if !remoteOnly {
			if err := b.Check(); err != nil {
				return err
			}
		}
		d := b.Descriptor()
		if len(d.Handlers) == 0 {
			continue
		}
		g.descriptors = append(g.descriptors, d)
		for _, name := range d.Handlers {
			if remoteOnly {
				g.handlers[name] = remoteExtension
			} else {
				g.handlers[name] = runner.Extension(b, name)
			}
		}
	}
	return nil
}

func remoteExtension(context.Context, json.RawMessage) (engine.Result, error) {
	return engine.Result{}, errors.New("extension requires a remote agent")
}

func (g *extensionGrants) register(run *engine.Run) error {
	for name, handler := range g.handlers {
		if _, ok := run.Steps[name]; ok {
			return fmt.Errorf("extension handler %q conflicts with a built-in step", name)
		}
		run.Steps[name] = handler
	}
	// LoadAll sorts by name. A digest covers the complete manifest and files,
	// so paths and argument order can change but implementations cannot.
	for _, d := range g.descriptors {
		run.Definition += "\x00extension-v1\x00" + d.Digest
	}
	// Each fixed-width pin includes the source contract (including any
	// provider bundle) and logical name, never the resolved credential.
	if len(g.catalog.Bindings) > 0 {
		h := sha256.New()
		for _, b := range g.catalog.Bindings {
			run.Bindings = append(run.Bindings, b.Capability)
			io.WriteString(h, b.Digest)
		}
		run.Definition += fmt.Sprintf("\x00bindings-v1\x00%x", h.Sum(nil))
	}
	return nil
}
