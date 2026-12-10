package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"nebula/internal/engine"
)

// A portable suspension captures the exact module graph already read by the
// compiler. It contains neither paths to reopen on the host nor capabilities.
// The original definition still pins the bundle, input and handler profile.
type Snapshot struct {
	Entry    string            `json:"entry"`
	Sources  map[string]string `json:"sources"`
	Input    string            `json:"input"`
	Jobs     int               `json:"jobs"`
	Timeout  time.Duration     `json:"timeout"`
	Previews bool              `json:"previews,omitempty"`
}

func ExecutePortableFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run, timeout time.Duration) (json.RawMessage, error) {
	var program *Program
	// Serialize only if the run actually suspends.
	run.ResumeData = func() ([]byte, error) {
		m := program.modules
		if m.imports == nil {
			return nil, nil
		} // No portable module graph in v1.
		sources := map[string]string{m.entry: m.source}
		m.imports.Range(func(name, source any) bool {
			sources[name.(string)] = source.(string)
			return true
		})
		return json.Marshal(Snapshot{Entry: m.entry, Sources: sources, Input: string(input), Jobs: run.Parallelism, Timeout: timeout, Previews: !run.Private})
	}
	return execute(ctx, input, run, func(version string) (*Program, error) {
		var err error
		program, err = compileFile(filename, root, version)
		return program, err
	})
}

// Compile from memory only. Resolving a missing import must never fall back
// to the service's filesystem, even if the database has been edited.
func (s Snapshot) Compile() (*Program, error) {
	entry, err := modulePath(".", s.Entry)
	if err != nil {
		return nil, err
	}
	source, ok := s.Sources[entry]
	if !ok || s.Jobs < 0 || s.Timeout <= 0 || !json.Valid([]byte(s.Input)) {
		return nil, errors.New("invalid wake-up metadata")
	}
	m := moduleLoader{entry: entry, source: source, imports: new(sync.Map), cached: true}
	for name, text := range s.Sources {
		m.imports.Store(name, text)
	}
	p, err := m.bundle()
	if err != nil {
		return nil, err
	}
	p.filename, p.modules = entry, m
	return p, nil
}
