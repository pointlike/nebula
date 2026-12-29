package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"nebula/internal/dev"
	"nebula/internal/dev/recording"
	"nebula/internal/dev/watch"
	"nebula/internal/engine"
	"nebula/internal/lint"
	"nebula/internal/orchestration"
)

type development struct {
	entry, root, file string
	timeout           time.Duration
	asJSON            bool
	options           dev.Options
	program           *orchestration.Program
	diagnostics       []lint.Diagnostic
}

func devCommand(ctx context.Context, args []string, in io.Reader, out, logs io.Writer) error {
	var d development
	f := flag.NewFlagSet("dev", flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() {
		fmt.Fprintln(logs, "usage: nebula dev pipeline.ts [flags]\n       nebula dev --from RUN [--db PATH] --export-fixtures FILE")
		fmt.Fprintln(logs, "Watch and simulate orchestration locally. Commands, providers and child runs require fixtures.")
		f.PrintDefaults()
	}
	db := f.String("db", "runs.db", "local SQLite recording (read-only)")
	from := f.String("from", "", "reuse matching deliveries from this run")
	export := f.String("export-fixtures", "", "write a new scrubbed fixture template and exit")
	input := inputFlag(f)
	f.StringVar(&d.file, "fixtures", "", "JSON step, signal and child responses")
	f.StringVar(&d.root, "module-root", "", "root for imports (default: pipeline directory)")
	f.DurationVar(&d.timeout, "timeout", 5*time.Second, "wall-clock limit per simulation")
	f.BoolVar(&d.options.Auto, "once", false, "run once, skipping sleeps and retry delays with a virtual clock")
	f.BoolVar(&d.asJSON, "json", false, "emit a structured report (implies --once)")
	f.BoolVar(&d.options.ShowValues, "show-values", false, "include call values, replay output and original errors")
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if d.timeout <= 0 {
		return errors.New("expected a positive --timeout")
	}
	if *export != "" {
		if *from == "" || len(pos) != 0 || d.file != "" || *input != "" || d.root != "" || d.asJSON || d.options.ShowValues {
			return errors.New("use nebula dev --from RUN [--db PATH] --export-fixtures FILE")
		}
	} else if len(pos) != 1 {
		return errors.New("expected a pipeline file; use nebula dev --help")
	}
	if *from != "" {
		if engine.IsChildID(*from) {
			return d.loadError(out, errors.New("use --from with the owning parent; child results are replayed at the parent boundary"))
		}
		d.options.Tape, err = recording.Load(ctx, *db, *from)
		if err != nil {
			return d.loadError(out, err)
		}
		if *export != "" {
			return exportFixtures(*export, d.options.Tape, out)
		}
	}
	d.entry = pos[0]
	d.options.Auto = d.options.Auto || d.asJSON
	d.options.Input = json.RawMessage(*input)
	d.options.Builtins = builtinSteps(io.Discard)
	if d.options.Auto {
		if err := d.load(nil); err != nil {
			return d.loadError(out, err)
		}
		_, err := d.simulate(ctx, d.options, out)
		return err
	}
	w, err := watch.New(d.entry, d.root)
	if err != nil {
		return err
	}
	return d.interact(ctx, w, in, out)
}

func (d *development) loadError(out io.Writer, err error) error {
	if d.asJSON {
		return writeDevReport(out, dev.Report{Status: "failed", Calls: []*dev.Call{}}, nil, err)
	}
	return err
}

func exportFixtures(path string, t *recording.Tape, out io.Writer) error {
	data, err := dev.Export(t)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	if err = errors.Join(err, file.Close()); err != nil {
		os.Remove(path)
		return err
	}
	fmt.Fprintf(out, "Created %s with public call names. Replace missing replies with test values.\n", path)
	return nil
}

func loadFixtures(file string) (dev.Fixtures, error) {
	f, err := os.Open(file)
	if err != nil {
		return dev.Fixtures{}, err
	}
	defer f.Close()
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return dev.Fixtures{}, err
	}
	if len(data) > limit {
		return dev.Fixtures{}, errors.New("fixtures exceed 8 MiB")
	}
	return dev.ParseFixtures(data)
}

func (d *development) load(w *watch.Watcher) error {
	d.program = nil
	d.diagnostics = nil
	p, err := orchestration.CompileDev(d.entry, d.root)
	var sources map[string]string
	if err == nil {
		sources = p.DevSources()
	}
	if w != nil {
		var extra []string
		if d.file != "" {
			extra = []string{d.file}
		}
		if track := w.Track(sources, extra...); track != nil {
			return errors.Join(err, track)
		}
	}
	if err != nil {
		return err
	}
	if d.file != "" {
		d.options.Fixtures, err = loadFixtures(d.file)
		if err != nil {
			return fmt.Errorf("%s: %w", d.file, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasPrefix(name, "node_modules/") && !strings.Contains(name, "/node_modules/") && !strings.HasSuffix(name, ".json") {
			d.diagnostics = append(d.diagnostics, lint.Analyze(name, sources[name])...)
		}
	}
	d.program = p
	return nil
}

func (d *development) simulate(ctx context.Context, opt dev.Options, out io.Writer) (dev.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	start := time.Now()
	report, err := dev.Run(ctx, d.program, opt)
	if err != nil && !errors.Is(err, dev.ErrInputUnavailable) && !opt.ShowValues && opt.Tape != nil && ctx.Err() == nil {
		var diag *orchestration.DiagnosticError
		where := ""
		if errors.As(err, &diag) && diag.File != "" {
			where = fmt.Sprintf(" at %s:%d:%d", diag.File, diag.Line, diag.Column)
		}
		err = fmt.Errorf("replay failed%s; check --input or use --show-values for the original error", where)
	}
	if report.Status == "waiting" && opt.Auto {
		err = errors.New("simulation paused: supply the missing replies with --fixtures or use interactive dev")
	}
	if d.asJSON {
		return report, writeDevReport(out, report, d.diagnostics, err)
	} else {
		for _, issue := range d.diagnostics {
			fmt.Fprintf(out, "%s:%d:%d  %s: %s %s\n", issue.File, issue.Line, issue.Column, issue.Code, issue.Message, issue.Hint)
		}
		printDev(out, report, time.Since(start))
	}
	return report, err
}

func writeDevReport(out io.Writer, report dev.Report, diagnostics []lint.Diagnostic, err error) error {
	r := struct {
		dev.Report
		Diagnostics []lint.Diagnostic `json:"diagnostics,omitempty"`
		Error       string            `json:"error,omitempty"`
	}{Report: report, Diagnostics: diagnostics}
	if err != nil {
		r.Error = err.Error()
	}
	if writeErr := json.NewEncoder(out).Encode(r); writeErr != nil {
		return writeErr
	}
	return err
}

func printDev(out io.Writer, r dev.Report, elapsed time.Duration) {
	if r.From != "" {
		fmt.Fprintf(out, "Recording %q (%s)\n", r.From, r.RecordedStatus)
	}
	if r.Change != "" {
		where := ""
		if r.ChangedID != 0 {
			where = fmt.Sprintf(" at #%d", r.ChangedID)
		}
		fmt.Fprintf(out, "Fork%s: %s. Using fixtures from here.\n", where, r.Change)
	}
	hidden := 0
	for i, c := range r.Calls {
		if c.Status == "passed" && i >= 20 && i < len(r.Calls)-5 && c.ID != r.ChangedID {
			hidden++
			continue
		}
		if hidden > 0 {
			fmt.Fprintf(out, "  … %d passed\n", hidden)
			hidden = 0
		}
		fmt.Fprintf(out, "  #%d %q", c.ID, c.Name)
		if c.Handler != "" {
			fmt.Fprintf(out, " (%s)", c.Handler)
		}
		fmt.Fprintf(out, "  %s", c.Status)
		if c.Source != "" {
			fmt.Fprintf(out, " · %s", c.Source)
		}
		if c.Attempts > 1 {
			fmt.Fprintf(out, " · %d attempts", c.Attempts)
		}
		if c.DueMs > 0 {
			fmt.Fprintf(out, " · due at %dms", c.DueMs)
		}
		if c.File != "" {
			fmt.Fprintf(out, "  %s:%d:%d", c.File, c.Line, c.Column)
		}
		if c.Status == "missing" {
			cmd := "mock"
			if c.Kind == "signal" {
				cmd = "signal"
			}
			fmt.Fprintf(out, "  → %s %d JSON", cmd, c.ID)
		}
		fmt.Fprintln(out)
		if len(c.Input) > 0 {
			fmt.Fprintf(out, "      input:  %s\n", c.Input)
		}
		if len(c.Output) > 0 {
			fmt.Fprintf(out, "      output: %s\n", c.Output)
		}
		if c.Error != "" {
			fmt.Fprintf(out, "      error:  %q\n", c.Error)
		}
	}
	fmt.Fprintf(out, "%s · %dms virtual · %s", r.Status, r.NowMs, elapsed.Round(time.Microsecond))
	if r.OutputMatch != nil {
		if *r.OutputMatch {
			fmt.Fprint(out, " · same output")
		} else {
			fmt.Fprint(out, " · output changed")
		}
	}
	fmt.Fprintln(out)
	if len(r.Output) > 0 {
		if len(r.Output) > 4096 {
			fmt.Fprintln(out, "Output exceeds 4 KiB; use --json for the complete result.")
		} else {
			fmt.Fprintln(out, string(r.Output))
		}
	}
}
