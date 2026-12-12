# Mixed-workload stability test (18C)

[`TestStability`](stability_test.go) is off by default. From the repository
root, opt in with a positive Go duration:

```sh
GOMAXPROCS=2 go test -p 1 -run '^TestStability$' -count=1 -timeout=30s -v \
  ./benchmarks -args -stability=3s
```

Set `TMPDIR` to an existing scratch directory. A memory-backed filesystem
keeps the repeated writes off the disk, but cannot test disk durability.
For a longer run, increase `-stability` and set `-timeout` above it with room
for the last cycle. The test stops between whole cycles. Each cycle has a
15-second context deadline; the Go test timeout is the backstop for a hang.

## What one cycle checks

The same compiled TypeScript program and two-slot local scheduler live for
the whole test. Each cycle opens a fresh SQLite journal and starts three
named roots concurrently:

1. Two roots fan out steps, a 100 ms timer and a child each. The roots and
   children compete for one `sink` permit; overlapping writes fail the test.
   Both children wait for a signal. A third root cancels its own context
   from a running handler.
2. After both trees suspend, the test closes SQLite and pauses for 250 ms
   to pace writes and let the timers come due. It reopens SQLite, finds each
   pending child in history, signals it and resumes its parent. Results must
   match the ordered inputs, including the child's signal-derived value.
3. Replaying each completed root must reproduce the result without changing
   the database revision. The test checks eight effects before recovery and
   ten total, four passed journals and one canceled journal, and a drained
   scheduler with no outstanding runs, work or CPU reservations.

Each cycle removes its entire temporary directory before the next begins.
A longer duration increases cumulative I/O, not the number of live databases.
This exercises clean close/reopen and VM reconstruction in one process. It
doesn't simulate a crash, measure one growing history or exercise remote
agents. Use the [existing benchmarks](README.md#larger-workloads-and-profiling)
for large fan-out, history populations, artifact trees and loopback agents.

## Reading the output

`-v` shows the first completed cycle, progress about every 30 seconds and the
last cycle. Compare samples from the same machine and filesystem.

- `elapsed`, `cycles`, `resumes` and `grants` are cumulative. Each cycle
  resumes two trees. `resume_p50`, `resume_p95` and `resume_max` cover the
  most recent 256 resumes or fewer. They time the parent execution through
  completion, including child recovery, excluding the pause, database open,
  signal submission and terminal replay.
- `db_max_bytes` and `wal_max_bytes` are separate file-size maxima sampled
  before each close, since the last connection can remove the WAL. Their
  sum above 16 MiB fails the test. This is a regression check, not a disk
  quota or a measurement of peak filesystem use.
- `heap_bytes` is live Go heap after forced GC and cycle cleanup. `goroutines`
  and `fds` are process-wide counts (`-1` for unavailable Linux procfs or
  other platforms). Growth over the first completed cycle by more than
  32 MiB of heap, eight goroutines or eight descriptors fails the test.
  These loose thresholds catch large regressions. Look for steady drift
  below them too; a short smoke run only checks the workload.
