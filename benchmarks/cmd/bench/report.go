package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

type metrics map[string]float64

type sample struct {
	CPUSeconds  float64            `json:"cpuSeconds"`
	PeakKiB     int64              `json:"peakRSSKiB,omitempty"`
	ReadBlocks  int64              `json:"readBlocks,omitempty"`
	WriteBlocks int64              `json:"writeBlocks,omitempty"`
	Results     map[string]metrics `json:"results"`
}

type comparison struct {
	Suite   string   `json:"suite"`
	Current []sample `json:"current"`
	Before  []sample `json:"before,omitempty"`
}

type report struct {
	Profile    string       `json:"profile"`
	Platform   string       `json:"platform"`
	Iterations int          `json:"iterations"`
	Go         string       `json:"go"`
	Procs      string       `json:"gomaxprocs"`
	Baseline   string       `json:"baseline,omitempty"`
	Suites     []comparison `json:"suites"`
}

func measure(pkg, bin, match string, iterations int) (sample, error) {
	count := strconv.Itoa(iterations)
	cmd := exec.Command(bin, "-test.run=^$", "-test.bench="+match, "-test.benchtime="+count+"x", "-test.benchmem", "-test.timeout=10m")
	cmd.Dir = pkg
	out, err := cmd.CombinedOutput()
	if err != nil {
		return sample{}, fmt.Errorf("%w\n%s", err, out)
	}
	s := sample{CPUSeconds: (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds()}
	resources(&s, cmd.ProcessState)
	s.Results, err = parse(out, count)
	return s, err
}

var cores = regexp.MustCompile(`-\d+$`)

func parse(out []byte, count string) (map[string]metrics, error) {
	results := map[string]metrics{}
	for line := range bytes.Lines(out) {
		if !bytes.HasPrefix(line, []byte("Benchmark")) {
			continue
		}
		fields := strings.Fields(string(line))
		if len(fields) < 4 || len(fields)%2 != 0 || fields[1] != count {
			return nil, fmt.Errorf("unexpected benchmark row: %s", line)
		}
		name := cores.ReplaceAllString(strings.TrimPrefix(fields[0], "Benchmark"), "")
		m := metrics{}
		for i := 2; i < len(fields); i += 2 {
			value, err := strconv.ParseFloat(fields[i], 64)
			if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
				return nil, fmt.Errorf("invalid metric: %s", line)
			}
			m[fields[i+1]] = value
		}
		if results[name] != nil || m["ns/op"] <= 0 {
			return nil, fmt.Errorf("duplicate or untimed benchmark: %s", line)
		}
		results[name] = m
	}
	if len(results) == 0 {
		return nil, errors.New("no benchmarks matched")
	}
	return results, nil
}

func (r *report) add(name string, current, before []sample) error {
	first := current[0].Results
	for _, group := range [][]sample{current, before} {
		for _, s := range group {
			if !maps.EqualFunc(first, s.Results, func(_, _ metrics) bool { return true }) {
				return fmt.Errorf("%s: workload names changed between samples", name)
			}
		}
	}
	r.Suites = append(r.Suites, comparison{name, current, before})
	return nil
}

func median(set []sample, name, unit string) float64 {
	values := make([]float64, len(set))
	for i, s := range set {
		values[i] = s.Results[name][unit]
	}
	slices.Sort(values)
	return (values[(len(values)-1)/2] + values[len(values)/2]) / 2
}

func (c comparison) change(name string) float64 {
	before := median(c.Before, name, "ns/op")
	return 100 * (median(c.Current, name, "ns/op") - before) / before
}

func (r report) check(limit float64) error {
	var failures []error
	for _, c := range r.Suites {
		for _, name := range slices.Sorted(maps.Keys(c.Current[0].Results)) {
			if delta := c.change(name); delta > limit {
				failures = append(failures, fmt.Errorf("%s: median ns/op increased by %.2f%% (limit %g%%)", name, delta, limit))
			}
		}
	}
	return errors.Join(failures...)
}

func (r report) table(out io.Writer) {
	fmt.Fprintf(out, "%s • %s • %s • GOMAXPROCS=%s • median of %d × %d ops\n", r.Profile, r.Platform, r.Go, r.Procs, len(r.Suites[0].Current), r.Iterations)
	if r.Baseline != "" {
		fmt.Fprintln(out, "Baseline:", r.Baseline)
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "Workload\tBefore\tCurrent\tΔ time\tB/op\tallocs/op\tOther metrics")
	for _, c := range r.Suites {
		for _, name := range slices.Sorted(maps.Keys(c.Current[0].Results)) {
			now := func(unit string) float64 { return median(c.Current, name, unit) }
			base, delta := "—", "—"
			if len(c.Before) > 0 {
				base = time.Duration(median(c.Before, name, "ns/op")).String()
				delta = fmt.Sprintf("%+.1f%%", c.change(name))
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%.0f\t%.0f\t", name, base, time.Duration(now("ns/op")), delta, now("B/op"), now("allocs/op"))
			for _, unit := range slices.Sorted(maps.Keys(c.Current[0].Results[name])) {
				if unit != "ns/op" && unit != "B/op" && unit != "allocs/op" {
					fmt.Fprintf(w, "%g %s  ", now(unit), unit)
				}
			}
			fmt.Fprintln(w)
		}
	}
	w.Flush()
}
