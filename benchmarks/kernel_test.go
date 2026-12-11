package benchmarks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/local"
	"nebula/internal/orchestration"
)

var kernelDirs = strings.Fields("arch block crypto drivers fs ipc kernel lib mm net sched virt")
var pageShifts = []int{12, 16}
var buildPhases = []string{"clean", "edit", "incremental"}

type kernelTree struct {
	src    string
	perDir int
}

// go test ./benchmarks -run '^$' -bench '^BenchmarkKernelBuild$' -benchtime=1x
// One operation builds both configurations, each from scratch and after an edit.
// Phase times sum make process wall time; ns/op includes Nebula's snapshot,
// workspace, orchestration and journal costs. Verification is outside the timer.
func BenchmarkKernelBuild(b *testing.B) {
	for _, tool := range []string{"/bin/sh", "make", "cc", "ar"} {
		if _, err := exec.LookPath(tool); err != nil {
			b.Skipf("kernel build needs %s", tool)
		}
	}
	version, err := exec.CommandContext(b.Context(), "make", "--version").Output()
	if err != nil || !bytes.Contains(version, []byte("GNU Make")) {
		b.Skip("kernel build needs GNU Make")
	}
	tree := kernelTree{src: b.TempDir(), perDir: 20}
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		tree.perDir = 60
	}
	tree.generate(b)
	b.Run("make", tree.native)
	b.Run("nebula", tree.nebula)
}

func (k kernelTree) generate(b *testing.B) {
	if err := os.CopyFS(k.src, os.DirFS("testdata/kernel/src")); err != nil {
		b.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(k.src, name), []byte(text), 0600); err != nil {
			b.Fatal(err)
		}
	}
	var units strings.Builder
	for i, dir := range kernelDirs {
		if err := os.Mkdir(filepath.Join(k.src, dir), 0700); err != nil {
			b.Fatal(err)
		}
		write(dir+"/local.h", fmt.Sprintf("#define WEIGHT %du\n", i+1))
		for j := range k.perDir {
			name := fmt.Sprintf("%s_%03d", dir, j)
			fmt.Fprintf(&units, "UNIT(%s)\n", name)
			write(dir+"/"+name+".c", fmt.Sprintf(`#include "kernel.h"
#include "local.h"

uint32_t %s(uint32_t state)
{
    return fold_page(state, (%du << 8) | WEIGHT);
}
`, name, j))
		}
	}
	write("units.inc", units.String())
}

type kernelTimes map[string]time.Duration

func (k kernelTree) report(b *testing.B, times kernelTimes) {
	ms := func(d time.Duration) float64 { return d.Seconds() * 1000 / float64(b.N) }
	for _, phase := range buildPhases {
		b.ReportMetric(ms(times[phase]), phase+"-ms/op")
	}
	if snapshots, ok := times["snapshots"]; ok {
		// The configurations are serial. Subtract their actual make times,
		// not a separately timed native build affected by different host load.
		other := b.Elapsed() - times["clean"] - times["edit"] - times["incremental"]
		b.ReportMetric(ms(other), "outside-make-ms/op")
		b.ReportMetric(ms(snapshots), "snapshot-ms/op")
	}
	b.ReportMetric(float64(len(pageShifts)*(1+len(kernelDirs)*k.perDir)), "clean-objects/op")
	b.ReportMetric(float64(len(pageShifts)*k.perDir), "rebuilt-objects/op")
}

func (k kernelTree) native(b *testing.B) {
	times := kernelTimes{}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		for _, shift := range pageShifts {
			tmp := b.TempDir()
			work := filepath.Join(tmp, "workspace")
			if err := os.CopyFS(work, os.DirFS(k.src)); err != nil {
				b.Fatal(err)
			}
			for _, phase := range buildPhases {
				args := []string{"-j4", fmt.Sprintf("PAGE_SHIFT=%d", shift), "image"}
				if phase == "edit" {
					args = []string{"edit"}
				}
				cmd := exec.CommandContext(b.Context(), "make", args...)
				cmd.Dir = work
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp}
				b.StartTimer()
				start := time.Now()
				logs, err := cmd.CombinedOutput()
				times[phase] += time.Since(start)
				b.StopTimer()
				if err != nil {
					b.Fatalf("make %s: %v\n%s", phase, err, logs)
				}
				if phase != "edit" {
					k.check(b, work, shift, phase)
				}
			}
		}
		b.StartTimer()
	}
	k.report(b, times)
}

func (k kernelTree) nebula(b *testing.B) {
	ctx := b.Context()
	db, err := history.Open(ctx, filepath.Join(b.TempDir(), "runs.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	input, err := json.Marshal(pageShifts)
	if err != nil {
		b.Fatal(err)
	}
	times := kernelTimes{}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		tmp := b.TempDir()
		store, err := artifact.Open(tmp)
		if err != nil {
			b.Fatal(err)
		}
		var logs bytes.Buffer
		runner := local.Runner{Store: store, TempDir: tmp, Logs: &logs}
		run := engine.Run{
			ID: strconv.Itoa(i), History: db, Private: true,
			Steps: engine.Registry{
				"snapshot": engine.Step(func(ctx context.Context, _ any) (artifact.Ref, error) {
					return store.Snapshot(ctx, k.src, []string{"."})
				}),
			},
			Scopes: map[string]func() *engine.Scope{"workspace": runner.Workspace},
		}
		b.StartTimer()
		out, err := orchestration.ExecuteFile(ctx, "testdata/kernel/build.ts", "", input, run)
		b.StopTimer()
		if err != nil {
			b.Fatalf("kernel pipeline: %v\n%s", err, &logs)
		}
		times.record(b, db, run.ID)
		var builds []map[string]artifact.Ref
		if err := json.Unmarshal(out, &builds); err != nil || len(builds) != len(pageShifts) {
			b.Fatalf("kernel outputs: %s (%v)", out, err)
		}
		for i, shift := range pageShifts {
			for _, phase := range []string{"clean", "incremental"} {
				ref := builds[i][phase]
				dest := filepath.Join(tmp, fmt.Sprintf("%d-%s", shift, phase))
				if err := store.Materialize(ctx, ref.Digest, dest); err != nil {
					b.Fatal(err)
				}
				k.check(b, dest, shift, phase)
			}
		}
		b.StartTimer()
	}
	k.report(b, times)
}

func (times kernelTimes) record(b *testing.B, db *history.SQLite, id string) {
	events, err := db.InspectEvents(b.Context(), id, false)
	if err != nil {
		b.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		b.Fatal(err)
	}
	var sources, workspaces, snapshots int
	processes := make(map[string]int)
	for _, node := range trace.Nodes {
		switch cmp.Or(node.Handler, node.Name) {
		case "snapshot":
			sources++
			times["snapshots"] += time.Duration(node.DurationUs) * time.Microsecond
		case "workspace":
			workspaces++
		case "workspace.snapshot":
			snapshots++
			times["snapshots"] += time.Duration(node.DurationUs) * time.Microsecond
		case "workspace.exec":
			processes[node.Name]++
			if node.Usage == nil || node.Usage.ProcessUs <= 0 {
				b.Fatalf("missing process usage for %s", node.Name)
			}
			times[node.Name] += time.Duration(node.Usage.ProcessUs) * time.Microsecond
		}
	}
	if sources != 1 || workspaces != len(pageShifts) || snapshots != 2*len(pageShifts) {
		b.Fatalf("got %d sources, %d workspaces, %d output snapshots", sources, workspaces, snapshots)
	}
	for _, phase := range buildPhases {
		if processes[phase] != len(pageShifts) || len(processes) != len(buildPhases) {
			b.Fatalf("unexpected make processes: %v", processes)
		}
	}
}

// Check the actual recipe set as well as a checksum that depends on every
// linked unit, the generated config header and the edited subsystem header.
func (k kernelTree) check(b *testing.B, dir string, shift int, phase string) {
	b.Helper()
	want := []string{"kernel.bin"}
	if phase == "clean" {
		want = append(want, "init.o")
	}
	var state uint32
	for i, sub := range kernelDirs {
		weight := uint32(i + 1)
		if phase == "incremental" && sub == "arch" {
			weight = 100
		}
		rebuild := phase == "clean" || sub == "arch"
		if rebuild {
			want = append(want, sub+"/built-in.a")
		}
		for j := range k.perDir {
			tag := uint32(j)<<8 | weight
			state = (state ^ (state>>shift + tag)) * 16777619
			if rebuild {
				want = append(want, fmt.Sprintf("%s/%s_%03d.o", sub, sub, j))
			}
		}
	}
	slices.Sort(want)
	built, err := os.ReadFile(filepath.Join(dir, "built"))
	if err != nil || !slices.Equal(strings.Fields(string(built)), want) {
		b.Fatalf("%s: expected %d targets, got %s (%v)", phase, len(want), built, err)
	}
	cmd := exec.CommandContext(b.Context(), "./kernel.bin")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != fmt.Sprintln(state) {
		b.Fatalf("%s PAGE_SHIFT=%d: want %d, got %q (%v)", phase, shift, state, out, err)
	}
}
