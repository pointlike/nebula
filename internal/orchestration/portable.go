package orchestration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"nebula/internal/engine"
)

// A portable suspension captures the exact module graph already read by the
// compiler. It contains neither paths to reopen on the host nor capabilities.
// The original definition still pins the bundle, input and handler profile.
type Snapshot struct {
	Entry   string            `json:"entry"`
	Sources map[string]string `json:"sources"`
	// Digest pins the compiler's output, including the embedded SDK. Older
	// saved wake-ups used only the digest in the run history.
	Digest   string        `json:"digest,omitempty"`
	Input    string        `json:"input"`
	Jobs     int           `json:"jobs"`
	Timeout  time.Duration `json:"timeout"`
	Previews bool          `json:"previews,omitempty"`
	Queue    string        `json:"queue,omitempty"`
	Priority string        `json:"priority,omitempty"`
}

// Capture bundles only the static module closure; a submitter never grants
// the coordinator access to a path on the submitting computer.
func Capture(filename, root string) (Snapshot, error) {
	p, err := compileFile(filename, root, currentVersion)
	if err != nil {
		return Snapshot{}, err
	}
	return p.snapshot(), nil
}

// CaptureSubmission supplies the same omitted-input semantics as a local run.
// The coordinator receives concrete JSON even when no --input was given.
func CaptureSubmission(ctx context.Context, filename, root, input string) (Snapshot, error) {
	p, err := compileFile(filename, root, currentVersion)
	if err != nil {
		return Snapshot{}, err
	}
	if input == "" {
		m, err := p.describe(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		data, err := m.Validate(nil)
		if err != nil {
			return Snapshot{}, err
		}
		input = string(data)
	}
	s := p.snapshot()
	s.Input = input
	return s, nil
}

// CaptureFS lets a project share one open root across all its entries.
func CaptureFS(modules fs.FS, entry string) (Snapshot, error) {
	p, err := CompileFS(modules, entry)
	if err != nil {
		return Snapshot{}, err
	}
	return p.snapshot(), nil
}

func (p *Program) snapshot() Snapshot {
	m := p.modules
	sources := map[string]string{m.entry: m.source}
	m.imports.Range(func(name, source any) bool {
		sources[name.(string)] = source.(string)
		return true
	})
	return Snapshot{Entry: m.entry, Sources: sources, Digest: hex.EncodeToString(p.digest[:])}
}

func ExecutePortableFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run, timeout time.Duration) (json.RawMessage, error) {
	return execute(ctx, input, run, timeout, func(version string) (*Program, error) {
		return compileFile(filename, root, version)
	})
}

// Compile from memory only. Resolving a missing import must never fall back
// to the service's filesystem, even if the database has been edited.
func (s Snapshot) Compile() (*Program, error) {
	if s.Jobs < 0 || s.Timeout <= 0 || !json.Valid([]byte(s.Input)) {
		return nil, errors.New("invalid wake-up metadata")
	}
	return s.compileDefinition(true)
}

func (s Snapshot) compileDefinition(allowPriorSDK bool) (*Program, error) {
	entry, err := modulePath(".", s.Entry)
	if err != nil {
		return nil, err
	}
	source, ok := s.Sources[entry]
	if !ok || entry != s.Entry {
		return nil, fmt.Errorf("invalid or missing entry %q", s.Entry)
	}
	m := moduleLoader{entry: entry, source: source, imports: new(sync.Map), sources: s.Sources}
	p, err := m.bundle()
	if err != nil {
		return nil, err
	}
	for name := range s.Sources {
		if _, loaded := m.imports.Load(name); name != entry && !loaded {
			return nil, fmt.Errorf("unreferenced module %q", name)
		}
	}
	m.sources = nil
	p.filename, p.modules = entry, m
	if s.Digest != "" && s.Digest != hex.EncodeToString(p.digest[:]) {
		if allowPriorSDK {
			p = p.matchingBuild(s.Digest)
		}
		if s.Digest != hex.EncodeToString(p.digest[:]) {
			return nil, errors.New("pipeline digest mismatch: sources, compiler or SDK changed")
		}
	}
	return p, nil
}
