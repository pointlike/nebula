// Command bench runs a bounded selection of the native Go benchmarks. It lives
// outside the CLI: measurement and comparison add no cost to a running fleet.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type suite struct {
	name, pkg, match string
}

// Separate processes keep peak memory from one workload out of the next.
// Match the leaf where a parent would also run an unbounded List or log read.
func suites(large bool) []suite {
	steps, runs, burst, ready, agents, files := 1000, 1000, 100, 1000, 10, 1000
	if large {
		steps, runs, burst, ready, agents, files = 100000, 1000000, 1000, 100000, 100, 100000
	}
	return []suite{
		{"engine", "internal/engine", `^BenchmarkExecute$/^steps=64$|^BenchmarkReplayCommands$`},
		{"orchestration", "internal/orchestration", fmt.Sprintf(`^BenchmarkOrchestration$/^(Parallel|Map64)$/^steps=%d$/^Memory$`, steps)},
		{"scheduler", "internal/scheduler", fmt.Sprintf(`^BenchmarkFanout$/^%d$/^permits=0$|^BenchmarkPriorityBacklog$|^BenchmarkHeterogeneousPlacement$/^agents=16$|^BenchmarkBackpressure$`, ready)},
		{"fleet", "internal/cluster", fmt.Sprintf(`^BenchmarkConnectedFleet$|^BenchmarkDistributedLoopback$/^agents=%d$`, agents)},
		{"writes", "internal/history", fmt.Sprintf(`^BenchmarkSQLiteConcurrentRuns$/^concurrency=%d$`, burst)},
		{"history", "internal/history", fmt.Sprintf(`^BenchmarkSQLiteHistory$/^runs=%d$/^Page$|^BenchmarkHistoryStatus$`, runs)},
		{"catalog", "internal/history", `^BenchmarkCatalogRecent$/^SQLite$`},
		{"suspended", "internal/history", fmt.Sprintf(`^BenchmarkSQLiteSuspended$/^runs=%d$/^(NextWake|SignalAndRecover)$`, runs)},
		{"artifacts", "internal/artifact", fmt.Sprintf(`^BenchmarkArtifactTree$/^files=%d$/^KiB=%d$/^(verify|materialize)$`, files, files)},
		{"dashboard", "internal/dashboard", fmt.Sprintf(`^BenchmarkDashboard$/^steps=%d$/^(detailWindow|detailDeep)$|^BenchmarkDashboard$/^batches$|^BenchmarkInsightsHTTP$/^ExplorePrevious$`, steps)},
		{"events", "internal/dashboard", `^BenchmarkEventSubscribers$`},
		{"logs", "internal/dashboard", `^BenchmarkLogTail$`},
		{"insights", "internal/insights", `^Benchmark(Index|Explore)Metrics$`},
		{"mixed", "benchmarks", `^BenchmarkMixed$`},
	}
}

func main() {
	profile := flag.String("profile", "local", "local or large (several GiB, opt in)")
	only := flag.String("only", "", "comma-separated suite names (default all)")
	compare := flag.String("compare", "", "trusted Git revision to benchmark alongside the working tree")
	samples := flag.Int("samples", 0, "fresh processes per suite and version (default 3 for local comparisons, otherwise 1)")
	iterations := flag.Int("iterations", 1, "operations per benchmark in each process")
	jsonOut := flag.Bool("json", false, "emit machine-readable samples instead of a table")
	limit := flag.Float64("fail-above", 0, "fail if median ns/op regresses by more than this percent (requires comparison)")
	flag.Parse()
	large := *profile == "large"
	if *samples == 0 {
		*samples = 1
		if *compare != "" && !large {
			*samples = 3
		}
	}
	if flag.NArg() != 0 || !large && *profile != "local" || *samples < 1 || *iterations < 1 ||
		math.IsNaN(*limit) || math.IsInf(*limit, 0) || *limit < 0 || *limit > 0 && *compare == "" {
		flag.Usage()
		os.Exit(2)
	}
	selected, err := selectSuites(suites(large), *only)
	if err == nil {
		err = run(selected, *profile, *compare, *samples, *iterations, *jsonOut, *limit)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func selectSuites(all []suite, only string) ([]suite, error) {
	if only == "" {
		return all, nil
	}
	var selected []suite
	for name := range strings.SplitSeq(only, ",") {
		i := slices.IndexFunc(all, func(s suite) bool { return s.name == name })
		if i == -1 || slices.Contains(selected, all[i]) {
			return nil, fmt.Errorf("unknown or duplicate suite %q", name)
		}
		selected = append(selected, all[i])
	}
	return selected, nil
}

func run(selected []suite, profile, ref string, samples, iterations int, jsonOut bool, limit float64) error {
	dir, err := os.MkdirTemp("", "nebula-bench-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if os.Getenv("GOMAXPROCS") == "" {
		os.Setenv("GOMAXPROCS", "2")
	}
	os.Setenv("NEBULA_BENCH_SCALE", profile)
	os.Setenv("GOWORK", "off")
	r := report{Profile: profile, Go: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Procs: os.Getenv("GOMAXPROCS"), Iterations: iterations}
	roots := []string{"."}
	if ref != "" {
		r.Baseline, err = checkout(dir, ref)
		if err != nil {
			return err
		}
		roots = append(roots, filepath.Join(dir, "base"))
	}
	binaries := make(map[string]string)
	for _, s := range selected {
		fmt.Fprintf(os.Stderr, "%s: %d sample(s) per build\n", s.name, samples)
		var builds [2][]sample
		for i := range samples {
			// Alternate the first build to reduce bias from warming and host load.
			for j := range roots {
				side := (i + j) % len(roots)
				pkg := filepath.Join(roots[side], s.pkg)
				if _, ok := binaries[pkg]; !ok {
					bin := filepath.Join(dir, fmt.Sprintf("bench-%d", len(binaries)))
					build := exec.Command("go", "test", "-mod=readonly", "-buildvcs=false", "-c", "-o", bin, ".")
					build.Dir, build.Stdout, build.Stderr = pkg, os.Stderr, os.Stderr
					if err := build.Run(); err != nil {
						return fmt.Errorf("build %s: %w", pkg, err)
					}
					binaries[pkg] = bin
				}
				v, err := measure(pkg, binaries[pkg], s.match, iterations)
				if err != nil {
					return fmt.Errorf("%s: %w", pkg, err)
				}
				builds[side] = append(builds[side], v)
			}
		}
		if err := r.add(s.name, builds[0], builds[1]); err != nil {
			return err
		}
	}
	if jsonOut {
		if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
			return err
		}
	} else {
		r.table(os.Stdout)
	}
	if limit > 0 {
		return r.check(limit)
	}
	return nil
}

// Export just the trusted comparison sources. No checkout, reset or stash
// in the developer's repository. Both binaries embed the same static UI.
func checkout(dir, ref string) (string, error) {
	id, err := exec.Command("git", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("cannot resolve Git commit %q", ref)
	}
	sha := strings.TrimSpace(string(id))
	root := filepath.Join(dir, "base")
	if err := os.Mkdir(root, 0700); err != nil {
		return "", err
	}
	archive := filepath.Join(dir, "base.tar")
	for _, cmd := range []*exec.Cmd{
		exec.Command("git", "archive", "-o", archive, sha, "go.mod", "go.sum", "internal", "benchmarks"),
		exec.Command("tar", "-xf", archive, "-C", root),
	} {
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return "", err
		}
	}
	const dist = "internal/dashboard/dist"
	if err := os.CopyFS(filepath.Join(root, dist), os.DirFS(dist)); err != nil {
		return "", fmt.Errorf("copy embedded UI (run npm run build:dashboard): %w", err)
	}
	// Use today's workloads on both sides, including on revisions predating
	// these fixtures. Keep them independent of implementation-only helpers.
	for _, path := range []string{
		"benchmarks/mixed_test.go",
		"internal/engine/replay_bench_test.go",
		"internal/history/catalog_recent_benchmark_test.go",
		"internal/history/sqlite_benchmark_test.go",
		"internal/dashboard/benchmark_test.go",
		"internal/scheduler/priority_bench_test.go",
		"internal/dashboard/scale_bench_test.go",
		"internal/cluster/connected_bench_test.go",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(root, path), data, 0600); err != nil {
			return "", err
		}
	}
	return sha, nil
}
