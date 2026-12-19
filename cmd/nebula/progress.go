package main

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"nebula/internal/engine"
)

func enableProgress(run *engine.Run, logs io.Writer) {
	// Bound output across the whole tree even for very wide fan-outs.
	// Keep independent slots so a pipeline can't drown out its workers.
	var pipeline, step atomic.Int64
	run.OnProgress = func(name string, attempt int, p engine.Progress) {
		slot := &pipeline
		if attempt != 0 {
			slot = &step
		}
		last := slot.Load()
		if p.At-last < (400*time.Millisecond).Microseconds() || !slot.CompareAndSwap(last, p.At) {
			return
		}
		unit := p.Unit
		if unit != "" {
			unit = " " + unit
		}
		if attempt == 0 {
			fmt.Fprintf(logs, "pipeline %q %d/%d%s\n", name, p.Completed, p.Total, unit)
		} else {
			fmt.Fprintf(logs, "%q (attempt %d) %d/%d%s\n", name, attempt, p.Completed, p.Total, unit)
		}
	}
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
