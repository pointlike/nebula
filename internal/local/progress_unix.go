//go:build unix

package local

import (
	"bufio"
	"context"
	"io"
	"os"
	"strconv"
	"strings"

	"nebula/internal/engine"
)

// An opt-in side channel, never a filter on stdout/stderr. Install it even
// without an observer so command behavior doesn't depend on inspection.
func (p *hostProcess) progressPipe(ctx context.Context) func() {
	r, w, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	p.progress = w
	done := make(chan struct{})
	go func() {
		defer close(done)
		readProgress(ctx, r)
	}()
	return func() {
		w.Close()
		r.Close() // a descendant may still hold the write end
		<-done
	}
}

func readProgress(ctx context.Context, src io.Reader) {
	r := bufio.NewReader(src)
	skip := false
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			skip = true
			continue
		}
		if err != nil {
			return
		}
		if skip || len(line) > 64 {
			skip = false
			continue
		}
		// Decimal counts and an optional public unit. Never echo bad input.
		completed, rest, _ := strings.Cut(string(line[:len(line)-1]), " ")
		total, unit, hasUnit := strings.Cut(rest, " ")
		if hasUnit && unit == "" {
			continue
		}
		n, err1 := strconv.ParseUint(completed, 10, 53)
		m, err2 := strconv.ParseUint(total, 10, 53)
		if err1 == nil && err2 == nil {
			engine.ReportProgress(ctx, engine.Progress{Completed: int64(n), Total: int64(m), Unit: unit})
		}
	}
}
