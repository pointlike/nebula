package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectSuites(t *testing.T) {
	s, err := selectSuites(suites(false), "logs,history")
	if err != nil || len(s) != 2 || s[0].name != "logs" || s[1].name != "history" {
		t.Fatal(s, err)
	}
	for _, spec := range []string{"logs,logs", "logs,", "bogus"} {
		if _, err := selectSuites(suites(true), spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
}

func TestParse(t *testing.T) {
	const rows = `goos: linux
BenchmarkRuns/concurrency=100-2  1  200 ns/op  1.5 p95-ms/run  100 B/op  3 allocs/op
BenchmarkTail  1  40 ns/op  2e+05 lines
PASS
`
	got, err := parse([]byte(rows), "1")
	if err != nil || len(got) != 2 || got["Runs/concurrency=100"]["p95-ms/run"] != 1.5 || got["Tail"]["lines"] != 200000 {
		t.Fatal(got, err)
	}
	for _, input := range []string{
		"PASS", "BenchmarkTail 1 20", "BenchmarkTail 1 NaN ns/op", "BenchmarkTail 1 10 B/op",
		rows + "BenchmarkTail 1 100 ns/op", "BenchmarkTail 1 10 ns/op missing", "BenchmarkTail 3 10 ns/op",
	} {
		if _, err := parse([]byte(input), "1"); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestThresholdNamesEveryRegression(t *testing.T) {
	read := func(lines string) sample {
		t.Helper()
		m, err := parse([]byte(lines), "3")
		if err != nil {
			t.Fatal(err)
		}
		return sample{Results: m}
	}
	before := read("BenchmarkPage-2 3 100 ns/op\nBenchmarkTail-2 3 10 ns/op")
	after := read("BenchmarkPage-2 3 125 ns/op\nBenchmarkTail-2 3 12 ns/op")
	var r report
	if err := r.add("reads", []sample{after}, []sample{before}); err != nil {
		t.Fatal(err)
	}
	err := r.check(15)
	if err == nil || !strings.Contains(err.Error(), "Page: median ns/op increased by 25.00%") ||
		!strings.Contains(err.Error(), "Tail: median ns/op increased by 20.00%") {
		t.Fatalf("unexpected regression report: %v", err)
	}
}

func TestComparison(t *testing.T) {
	samples := func(ns ...float64) []sample {
		var ss []sample
		for _, n := range ns {
			ss = append(ss, sample{Results: map[string]metrics{"Tail": {"ns/op": n, "lines": 100}}})
		}
		return ss
	}
	var r report
	if err := r.add("logs", samples(900, 110, 108), samples(90, 110, 100)); err != nil {
		t.Fatal(err)
	}
	if r.check(9) == nil || r.check(10) != nil || median(samples(3, 5), "Tail", "ns/op") != 4 {
		t.Fatal("incorrect median or threshold")
	}
	var out bytes.Buffer
	r.table(&out)
	for _, want := range []string{"100ns", "110ns", "+10.0%", "100 lines"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out.String())
		}
	}
	if err := r.add("logs", samples(14), []sample{{}}); err == nil {
		t.Fatal("accepted different workloads")
	}
}
