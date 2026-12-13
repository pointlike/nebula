package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"nebula/internal/binding"
	"nebula/internal/lint"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

// check compiles the same closure as run/publish, but only evaluates
// declarations and an explicitly requested sample mapping. It can inspect
// a granted bundle, but never opens a journal or artifact store or runs a step.
type checker struct {
	grants
	root, input, trigger, event string
	sources                     map[string]string
	diagnostics                 []lint.Diagnostic
	bindings                    []binding.Capability
}

func checkCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	c := checker{sources: map[string]string{}, diagnostics: []lint.Diagnostic{}}
	f := flag.NewFlagSet("check", flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() {
		fmt.Fprintln(logs, "usage: nebula check [flags] [DIR|pipeline.ts]")
		f.PrintDefaults()
	}
	asJSON := f.Bool("json", false, "emit a JSON array of diagnostics")
	f.StringVar(&c.root, "module-root", "", "root for imports when checking one file")
	f.StringVar(&c.input, "input", "", "check a sample JSON input against one pipeline")
	f.StringVar(&c.trigger, "trigger", "", "check a project trigger's mapping with --event")
	f.StringVar(&c.event, "event", "", "normalized JSON event for --trigger")
	c.flags(f)
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("expected a single project directory or pipeline file")
	}
	target := "."
	if len(pos) == 1 {
		target = pos[0]
	}
	if err := c.validateGrants(); err != nil {
		return err
	}
	if err := c.extensions.load(io.Discard, false); err != nil {
		return err
	}
	c.bindings = c.extensions.store.Capabilities()
	// Omission skips a sample; an explicitly empty value is not a sample.
	f.Visit(func(opt *flag.Flag) {
		switch opt.Name {
		case "input", "event", "trigger":
			if opt.Value.String() == "" {
				c.issue(target, fmt.Errorf("expected a nonempty --%s value", opt.Name))
			}
		}
	})
	if len(c.diagnostics) > 0 {
		return c.report(out, *asJSON)
	}
	info, err := os.Stat(target)
	switch {
	case err != nil:
		c.issue(target, err)
	case info.IsDir() || filepath.Base(target) == orchestration.ProjectEntry || filepath.Base(target) == "nebula.json":
		if c.input != "" || c.root != "" {
			return errors.New("--input and --module-root apply to a single pipeline file")
		}
		if !info.IsDir() {
			target = filepath.Dir(target)
		}
		c.project(ctx, target)
	default:
		if c.trigger != "" || c.event != "" {
			return errors.New("--trigger and --event require a TypeScript project")
		}
		s, m, err := orchestration.CheckFile(ctx, target, c.root)
		maps.Copy(c.sources, s.Sources)
		if err == nil && c.input != "" {
			_, err = m.Validate(json.RawMessage(c.input))
		}
		c.issue(cmp.Or(s.Entry, target), err)
	}
	for file, source := range c.sources {
		if !strings.HasPrefix(file, "node_modules/.exports/") && (strings.HasSuffix(file, ".ts") || strings.HasSuffix(file, ".js")) {
			c.analyze(file, source)
		}
	}
	return c.report(out, *asJSON)
}

func (c *checker) project(ctx context.Context, dir string) {
	p, err := project.Load(dir)
	if err != nil {
		c.issue(dir, err)
		return
	}
	metadata := make(map[string]orchestration.Metadata, len(p.Pipelines))
	for _, name := range slices.Sorted(maps.Keys(p.Pipelines)) {
		s := p.Pipelines[name]
		maps.Copy(c.sources, s.Sources)
		m, err := s.Describe(ctx)
		if err == nil {
			metadata[name] = m
		}
		c.issue(s.Entry, err)
	}
	if p.Config == nil {
		if c.trigger != "" || c.event != "" {
			c.issue(dir, errors.New("--trigger and --event require nebula.ts"))
		}
		return
	}
	maps.Copy(c.sources, p.Config.Sources)
	def, err := p.Config.PinProject(ctx)
	if err == nil {
		err = trigger.CheckDefinition(def)
	}
	if err == nil && (c.trigger != "" || c.event != "") {
		err = c.mapping(ctx, p.Config, def, metadata)
	}
	c.issue(orchestration.ProjectEntry, err)
}

func (c *checker) mapping(ctx context.Context, config *orchestration.Snapshot, def orchestration.ProjectDefinition, metadata map[string]orchestration.Metadata) error {
	if c.trigger == "" || !json.Valid([]byte(c.event)) {
		return errors.New("expected --trigger NAME and --event JSON")
	}
	for _, spec := range def.Triggers {
		if spec.Name != c.trigger {
			continue
		}
		input, matched, err := config.EvaluateTrigger(ctx, spec.Name, json.RawMessage(c.event))
		if err != nil {
			return err
		}
		if !matched || spec.Revision != "" {
			message := "Event was filtered; the input mapping did not run."
			if matched {
				message = "The target is pinned to a catalog revision; its input schema is unavailable locally."
			}
			c.diagnostics = append(c.diagnostics, lint.Diagnostic{
				File: orchestration.ProjectEntry, Code: "NB2003", Severity: "warning", Message: message,
			})
			return nil
		}
		if _, err := metadata[spec.Pipeline].Validate(input); err != nil {
			return fmt.Errorf("trigger %q → %s: %w", spec.Name, spec.Pipeline, err)
		}
		return nil
	}
	return fmt.Errorf("unknown trigger %q", c.trigger)
}

func (c *checker) issue(file string, err error) {
	if err == nil {
		return
	}
	d := lint.Diagnostic{File: file, Code: "NB2001", Severity: "error", Message: strings.TrimSpace(err.Error())}
	var located *orchestration.DiagnosticError
	if errors.As(err, &located) && located.File != "" {
		d.File, d.Line, d.Column, d.Message = located.File, located.Line, located.Column, located.Message
		d.LineText = located.LineText
	}
	c.diagnostics = append(c.diagnostics, d)
}

func (c *checker) analyze(file, source string) {
	diagnostics, requirements := lint.AnalyzeWithRequirements(file, source)
	c.diagnostics = append(c.diagnostics, diagnostics...)
	for _, r := range requirements {
		var missing []string
		switch r.Handler {
		case "secret", "resource":
			b, ok := binding.Find(c.bindings, r.Name)
			if r.Name != "" && (!ok || (r.Handler == "secret") != (b.Type == "") || r.Type != "" && r.Type != b.Type) {
				missing = append(missing, fmt.Sprintf("--bindings FILE with a matching %s %q", r.Handler, r.Name))
			}
		case "readText":
			if c.file == "" {
				missing = append(missing, "--file")
			}
		case "snapshot", "exec", "workspace":
			if c.artifacts == "" {
				missing = append(missing, "--artifacts")
			}
			if r.Handler == "snapshot" {
				if c.source == "" {
					missing = append(missing, "--source")
				}
			} else if !c.allowExec && c.containerRuntime == "" {
				missing = append(missing, "--allow-exec or --container-runtime")
			}
		default:
			if strings.Contains(r.Handler, ".") && !strings.HasPrefix(r.Handler, "workspace.") && c.extensions.handlers[r.Handler] == nil {
				missing = append(missing, "--extension DIR")
			}
		}
		if len(missing) > 0 {
			c.diagnostics = append(c.diagnostics, lint.Diagnostic{
				File: file, Line: r.Line, Column: r.Column, Severity: "warning", Code: "NB2002",
				Message: fmt.Sprintf("Local execution of %s needs %s.", r.Handler, strings.Join(missing, " and ")),
			})
		}
	}
}

func (c *checker) report(out io.Writer, asJSON bool) error {
	slices.SortFunc(c.diagnostics, func(a, b lint.Diagnostic) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column),
			strings.Compare(a.Code, b.Code), strings.Compare(a.Message, b.Message))
	})
	// A top-level access can fail both lint and initialization. Prefer the
	// specific lint diagnostic with a hint at the same source position.
	c.diagnostics = slices.CompactFunc(c.diagnostics, func(a, b lint.Diagnostic) bool {
		if a.Code == "NB2001" {
			a, b = b, a
		}
		return a == b || a.Line > 0 && a.File == b.File && a.Line == b.Line && a.Column == b.Column &&
			(a.Code == "NB1002" || a.Code == "NB1003") && b.Code == "NB2001"
	})
	if asJSON {
		if err := json.NewEncoder(out).Encode(c.diagnostics); err != nil {
			return err
		}
	}
	failed := false
	var current string
	var lines []string
	for _, d := range c.diagnostics {
		failed = failed || d.Severity == "error"
		if asJSON {
			continue
		}
		where := d.File
		if d.Line > 0 {
			where += fmt.Sprintf(":%d:%d", d.Line, d.Column)
		}
		fmt.Fprintf(out, "%s  %s %s: %s\n", where, d.Severity, d.Code, d.Message)
		if current != d.File {
			current, lines = d.File, strings.Split(c.sources[d.File], "\n")
		}
		line := d.LineText
		if d.Line > 0 && d.Line <= len(lines) && lines[d.Line-1] != "" {
			line = lines[d.Line-1]
		}
		if line != "" && len(line) <= 240 {
			printExcerpt(out, strings.TrimSuffix(line, "\r"), d.Line, d.Column)
		}
		if d.Hint != "" {
			fmt.Fprintln(out, "  "+d.Hint)
		}
	}
	if failed {
		return errors.New("check failed")
	}
	if !asJSON && len(c.diagnostics) == 0 {
		fmt.Fprintln(out, "No issues found.")
	}
	return nil
}

func printExcerpt(out io.Writer, line string, number, column int) {
	fmt.Fprintf(out, "  %d │ %s\n", number, line)
	units := utf16.Encode([]rune(line))
	if column < 1 || column > len(units)+1 {
		return
	}
	padding := make([]byte, column-1)
	for i := range padding {
		padding[i] = ' '
		if units[i] == '\t' {
			padding[i] = '\t'
		}
	}
	fmt.Fprintf(out, "  %*s │ %s^\n", len(fmt.Sprint(number)), "", padding)
}
