package orchestration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"nebula/internal/engine"
)

// Non-portable ExecuteFile callers only need the installed dependencies.
// Older standalone checkpoints used this format too.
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
	usePrefix(run, events)
	if len(events) == 0 || len(events[0].ResumeData) == 0 {
		return compileFile(filename, root)
	}
	var s Snapshot
	if err := json.Unmarshal(events[0].ResumeData, &s); err != nil || s.Digest == "" || s.Sources == nil {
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
	// Resume follows imports from the supplied entry, never paths named
	// by a saved checkpoint. Only installed packages come from history.
	if _, err := modulePath(".", entry); err != nil {
		return nil, err
	}
	source, err := readModule(dir.FS(), entry)
	if err != nil {
		return nil, err
	}
	p, err := moduleLoader{fsys: dir.FS(), entry: entry, source: source, sources: s.Sources}.bundle()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrDiverged, err)
	}
	if s.Digest != hex.EncodeToString(p.digest[:]) {
		return nil, fmt.Errorf("%w: pipeline digest mismatch", engine.ErrDiverged)
	}
	return p, nil
}
