package main

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"nebula/internal/engine"
)

func enableProgress(run *engine.Run, logs io.Writer) {
	// Invocation IDs repeat across children. Number physical attempts across
	// the whole tree so concurrent copies of the same step are distinguishable.
	var next atomic.Uint64
	run.OnAttempt = func(name string, attempt int) func(string) {
		label := fmt.Sprintf("[#%d] %q (attempt %d)", next.Add(1), name, attempt)
		fmt.Fprintln(logs, label, "running")
		start := time.Now()
		return func(status string) {
			d := time.Since(start)
			if d >= time.Millisecond {
				d = d.Round(time.Millisecond)
			}
			fmt.Fprintf(logs, "%s %s (%s)\n", label, status, d)
		}
	}
}
