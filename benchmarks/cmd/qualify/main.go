//go:build unix

// Command qualify rehearses a release against disposable installations.
// Only an explicit profile opts into a full release build or longer run.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type profile struct {
	name                string
	stability, deadline time.Duration
}

func selectProfile(name string) (profile, error) {
	switch name {
	case "smoke":
		return profile{name, 3 * time.Second, 3 * time.Minute}, nil
	case "standard":
		return profile{name, 10 * time.Minute, 40 * time.Minute}, nil
	case "extended":
		return profile{name, 90 * time.Minute, 2*time.Hour + 15*time.Minute}, nil
	case "soak":
		return profile{name, 24 * time.Hour, 25 * time.Hour}, nil
	}
	return profile{}, fmt.Errorf("unknown profile %q", name)
}

type report struct {
	Profile   string    `json:"profile"`
	Status    string    `json:"status"`
	Started   time.Time `json:"started"`
	Seconds   float64   `json:"seconds"`
	Platform  string    `json:"platform"`
	Go        string    `json:"go"`
	Commit    string    `json:"commit,omitempty"`
	Dirty     bool      `json:"dirty"`
	Version   string    `json:"version,omitempty"`
	CLI       string    `json:"cliSHA256,omitempty"`
	SDK       string    `json:"sdkSHA256,omitempty"`
	Baseline  string    `json:"baseline,omitempty"`
	Prior     string    `json:"priorSHA256,omitempty"`
	Checks    []check   `json:"checks"`
	Reproduce string    `json:"reproduce"`
}

type check struct {
	Name    string             `json:"name"`
	Package string             `json:"package,omitempty"`
	Status  string             `json:"status"`
	Seconds float64            `json:"seconds"`
	Tests   []string           `json:"tests,omitempty"`
	Metrics map[string]float64 `json:"metrics,omitempty"`
	Failure string             `json:"failure,omitempty"`
}

type run struct {
	ctx context.Context
	profile
	report                    report
	dir, cli, prior, baseline string
	env                       []string
}

func main() {
	name := flag.String("profile", "smoke", "smoke, standard, extended (90 min stability) or soak (24 h stability)")
	jsonOut := flag.Bool("json", false, "write the full report as JSON to stdout")
	baseline := flag.String("baseline", "51723649e65266386c114ef8cfe1fab48a9696f8", "trusted Git revision for full-profile comparisons and prior CLI")
	prior := flag.String("prior", "", "trusted compatible prior CLI for full-profile rollback (defaults to building the baseline)")
	flag.Parse()
	p, err := selectProfile(*name)
	if err != nil || flag.NArg() != 0 || *baseline == "" || p.name == "smoke" && *prior != "" {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, p.deadline)
	r := run{ctx: ctx, profile: p, prior: *prior, baseline: *baseline}
	r.report = report{Profile: p.name, Started: time.Now().UTC(), Status: "FAIL", Platform: runtime.GOOS + "/" + runtime.GOARCH, Go: runtime.Version()}
	r.report.Reproduce = "npm run --silent qualify -- --profile " + p.name + " --json"
	err = r.execute()
	if r.report.Baseline != "" {
		r.report.Reproduce += " --baseline " + r.report.Baseline
	}
	if *prior != "" {
		r.report.Reproduce += ` --prior "$PRIOR_CLI"`
	}
	cancel()
	stop()
	if err == nil {
		r.report.Status = "PASS"
	}
	r.report.Seconds = time.Since(r.report.Started).Seconds()
	if *jsonOut {
		err = errors.Join(err, json.NewEncoder(os.Stdout).Encode(r.report))
	} else {
		fmt.Printf("\nNebula %s · %s · %s\n", r.report.Version, p.name, r.report.Commit)
		for _, c := range r.report.Checks {
			fmt.Printf("%-40s %5s %7.2fs\n", c.Name, c.Status, c.Seconds)
		}
		fmt.Printf("Qualification (%s): %s in %.1fs\n", p.name, r.report.Status, r.report.Seconds)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "qualify:", err)
		os.Exit(1)
	}
}

func (r *run) step(name string, fn func(*check) error) error {
	fmt.Fprintln(os.Stderr, "qualify:", name)
	start := time.Now()
	c := check{Name: name, Status: "PASS", Metrics: map[string]float64{}}
	err := fn(&c)
	c.Seconds = time.Since(start).Seconds()
	if err != nil {
		c.Status = "FAIL"
		c.Failure = err.Error()
		fmt.Fprintln(os.Stderr, "qualify:", name+":", err)
	}
	r.report.Checks = append(r.report.Checks, c)
	return err
}

func (r *run) execute() (err error) {
	dir, err := os.MkdirTemp("", "nebula-qualify-")
	if err != nil {
		return err
	}
	r.dir, err = filepath.Abs(dir)
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err != nil {
		return err
	}
	if err = r.step("Candidate build and identity", r.build); err != nil {
		return err
	}
	if r.name != "smoke" {
		if err = r.step("Prior build and compatibility", r.previous); err != nil {
			return err
		}
	}
	// The live installation runs before the isolated fault fixtures.
	// Keep backend handles in this process even when a test process dies.
	checks := []error{r.live()}
	for _, s := range suites(r.name != "smoke") {
		if r.ctx.Err() != nil {
			return errors.Join(append(checks, r.ctx.Err())...)
		}
		checks = append(checks, r.tests(s, nil))
	}
	if r.ctx.Err() != nil {
		return errors.Join(append(checks, r.ctx.Err())...)
	}
	checks = append(checks, r.step("Performance and contention", r.performance))
	// Never spend hours soaking a build that has already failed.
	if err = errors.Join(checks...); err != nil {
		return err
	}
	return r.tests(suite{"Restart, replay and resource stability", "benchmarks", "TestStability"}, nil)
}

func (r *run) tests(s suite, env []string) error {
	return r.step(s.label, func(c *check) error {
		c.Package = s.pkg
		names := strings.Fields(s.tests)
		re := "^(" + strings.Join(names, "|") + ")$"
		timeout := 90 * time.Second
		var extra []string
		if s.tests == "TestStability" {
			timeout += r.stability
			extra = []string{"-args", "-stability=" + r.stability.String()}
		}
		if s.tests == "TestProductionFleet" && r.name != "smoke" {
			timeout += time.Minute
		}
		args := []string{"test", "-json", "-count=1", "-mod=readonly", "-buildvcs=false", "-timeout=" + timeout.String(), "-run", re, "./" + s.pkg}
		if s.pkg == "benchmarks/qualification" {
			env = append(env, "NEBULA_QUALIFY_CLI="+r.cli, "NEBULA_QUALIFY_PROFILE="+r.name, "NEBULA_QUALIFY_PRIOR="+r.prior)
		}
		out, cmdErr := r.command("", env, "go", append(args, extra...)...)
		return errors.Join(checkTests(out, names, c), cmdErr)
	})
}
