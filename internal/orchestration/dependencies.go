package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"nebula/internal/engine"
)

// A standalone resume still takes the user's pipeline and checks its
// fingerprint. Only installed dependencies come from history. Keep the
// project-relative filenames as placeholders, not copies of user source.
func (p *Program) dependencies() ([]byte, error) {
	if !p.packages {
		return nil, nil
	}
	s := p.snapshot()
	if err := s.checkSources(); err != nil {
		return nil, err
	}
	for name := range s.Sources {
		if !strings.HasPrefix(name, "node_modules/") {
			s.Sources[name] = ""
		}
	}
	return json.Marshal(s)
}

func compileResume(ctx context.Context, filename, root string, run *engine.Run) (*Program, error) {
	events, err := run.History.Load(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	// Pass on this checked journal prefix rather than loading it twice.
	if run.Signals == nil {
		run.Signals, _ = run.History.(engine.SignalReader)
	}
	run.History = wakeHistory{run.History, events}
	if len(events) == 0 || len(events[0].ResumeData) == 0 {
		return compileFile(filename, root)
	}
	var s Snapshot
	if err := json.Unmarshal(events[0].ResumeData, &s); err != nil || s.Digest == "" {
		return nil, fmt.Errorf("%w: invalid dependency snapshot", engine.ErrDiverged)
	}
	dir, entry, err := openEntry(filename, root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if s.Entry != entry {
		return nil, fmt.Errorf("%w: expected entry %q", engine.ErrDiverged, s.Entry)
	}
	for name := range s.Sources {
		if strings.HasPrefix(name, "node_modules/") {
			continue
		}
		if path, err := modulePath(".", name); err != nil || path != name {
			return nil, fmt.Errorf("%w: invalid local dependency %q", engine.ErrDiverged, name)
		}
		s.Sources[name], err = readModule(dir.FS(), name)
		if err != nil {
			return nil, err
		}
	}
	p, err := s.compileDefinition()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrDiverged, err)
	}
	return p, nil
}
