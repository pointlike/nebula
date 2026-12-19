package orchestration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"nebula/internal/engine"
)

// A portable snapshot captures the exact module graph already read by the
// compiler. It contains neither paths to reopen on the host nor capabilities.
// The original definition still pins the bundle, input and handler profile.
type Snapshot struct {
	Entry   string            `json:"entry"`
	Sources map[string]string `json:"sources"`
	// Digest pins the compiler's output, including the embedded SDK.
	Digest        string        `json:"digest,omitempty"`
	Input         string        `json:"input"`
	Jobs          int           `json:"jobs"`
	Timeout       time.Duration `json:"timeout"`
	Previews      bool          `json:"previews,omitempty"`
	Queue         string        `json:"queue,omitempty"`
	Priority      string        `json:"priority,omitempty"`
	ChildDepth    int           `json:"childDepth,omitempty"`
	childPolicies []childPolicy // derived locally, never trusted from a submitter
}

// Capture bundles only the static module closure; a submitter never grants
// the coordinator access to a path on the submitting computer.
func Capture(filename, root string) (Snapshot, error) {
	p, err := compileFile(filename, root)
	if err != nil {
		return Snapshot{}, err
	}
	return p.snapshot(), nil
}

// CaptureSubmission resolves the definition before admission, even for an
// explicit input. The coordinator needs concrete limits to start its clock.
func CaptureSubmission(ctx context.Context, filename, root, input string) (Snapshot, error) {
	p, err := compileFile(filename, root)
	if err != nil {
		return Snapshot{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	m, err := p.describe(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if input == "" {
		data, err := m.Validate(nil)
		if err != nil {
			return Snapshot{}, err
		}
		input = string(data)
	}
	s := p.snapshot()
	s.Input = input
	s.applyDefaults(m)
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

// ExecutePortableFile applies the CLI fallback when neither the caller nor
// the definition provides a timeout, and makes named runs portable.
func ExecutePortableFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run, timeout time.Duration) (json.RawMessage, error) {
	return executeFile(ctx, filename, root, input, run, launchOptions{timeout: timeout, portable: true})
}

func ExecuteFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return executeFile(ctx, filename, root, input, run, launchOptions{})
}

func executeFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run, opts launchOptions) (json.RawMessage, error) {
	opts.started = time.Now()
	var p *Program
	var err error
	if run.Resume && run.History != nil {
		p, err = compileResume(ctx, filename, root, &run)
	} else {
		p, err = compileFile(filename, root)
		if err == nil && run.History != nil && !opts.portable {
			run.StartData, err = p.dependencies()
		}
	}
	if err != nil {
		return nil, err
	}
	return p.launch(ctx, input, run, opts)
}

// Keep the exact input used for the journal fingerprint, including the
// distinction between a missing typed input ({}) and an untyped one (null).
func (p *Program) portableData(run *engine.Run, limits portableLimits) ([]byte, error) {
	s := p.snapshot()
	if err := s.checkSources(); err != nil {
		return nil, err
	}
	s.Input, s.Jobs, s.Timeout = string(run.Input), limits.jobs, limits.timeout
	s.Previews, s.ChildDepth = !run.Private, run.ChildDepth
	return json.Marshal(s)
}

// Compile from memory only. Resolving a missing import must never fall back
// to the service's filesystem, even if the database has been edited.
func (s Snapshot) Compile() (*Program, error) {
	if s.Digest == "" || s.Jobs < 0 || s.Jobs > MaxJobs || s.Timeout <= 0 || !json.Valid([]byte(s.Input)) ||
		s.ChildDepth < 0 || s.ChildDepth > engine.MaxChildDepth {
		return nil, errors.New("invalid wake-up metadata")
	}
	return s.compileDefinition()
}

// ResumePortable executes a captured launch, keeping subsequent suspensions
// (including newly demanded descendants) self-contained. Run.Resume controls
// whether to replay an existing journal or start a new one.
func (p *Program) ResumePortable(ctx context.Context, s Snapshot, run engine.Run) (json.RawMessage, error) {
	run.ChildDepth = s.ChildDepth
	if run.Parallelism == 0 {
		run.Parallelism = s.Jobs
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > s.Timeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	return p.execute(ctx, json.RawMessage(s.Input), run, portableLimits{s.Jobs, s.Timeout}, nil)
}

// Keep the launch settings, not the current host's ceiling or remaining
// time, in every subsequent suspension.
type portableLimits struct {
	jobs    int
	timeout time.Duration
}

func (s Snapshot) compileDefinition() (*Program, error) {
	entry, err := modulePath(".", s.Entry)
	if err != nil {
		return nil, err
	}
	source, ok := s.Sources[entry]
	if !ok || entry != s.Entry {
		return nil, fmt.Errorf("invalid or missing entry %q", s.Entry)
	}
	p, err := moduleLoader{entry: entry, source: source, sources: s.Sources}.bundle()
	if err != nil {
		return nil, err
	}
	for name := range s.Sources {
		if _, loaded := p.modules.imports.Load(name); name != entry && !loaded {
			return nil, fmt.Errorf("unreferenced module %q", name)
		}
	}
	if s.Digest != "" && s.Digest != hex.EncodeToString(p.digest[:]) {
		return nil, errors.New("pipeline digest mismatch: sources, compiler or SDK changed")
	}
	return p, nil
}
