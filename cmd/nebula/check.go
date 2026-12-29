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
	format := f.String("format", "", "diagnostic format: human (default), plain (editor), github (Actions), or json")
	f.StringVar(&c.root, "module-root", "", "root for imports when checking one file")
	f.StringVar(&c.input, "input", "", "check a sample JSON input against one pipeline")
	f.StringVar(&c.trigger, "trigger", "", "check a project trigger's mapping with --event")
	f.StringVar(&c.event, "event", "", "normalized JSON event for --trigger")
	c.flags(f)
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if *asJSON {
		if *format != "" && *format != "json" {
			return errors.New("--json conflicts with --format " + *format)
		}
		*format = "json"
	}
	switch *format {
	case "", "human", "plain", "github", "json":
	default:
		return errors.New("expected --format human, plain, github, or json")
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
		return c.report(out, *format)
	}
	if err := c.extensions.load(io.Discard, false); err != nil {
		// The loader checks the grants together. Only attribute its error
		// to a specific path when there is a single input.
		file := target
		if len(c.extensions.dirs) == 0 {
			file = c.extensions.path
		} else if len(c.extensions.dirs) == 1 && c.extensions.path == "" {
			file = c.extensions.dirs[0]
		}
		c.issue(file, err)
		return c.report(out, *format)
	}
	c.bindings = c.extensions.store.Capabilities()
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
		c.root = target
		c.project(ctx, target)
	default:
		if c.trigger != "" || c.event != "" {
			return errors.New("--trigger and --event require a TypeScript project")
		}
		s, m, err := orchestration.CheckFile(ctx, target, c.root)
		c.root = cmp.Or(c.root, filepath.Dir(target))
		maps.Copy(c.sources, s.Sources)
		if err == nil && c.input != "" {
			_, err = m.Validate(json.RawMessage(c.input))
		}
		c.issue(cmp.Or(s.Entry, target), err)
	}
	diagnostics, requirements := lint.AnalyzeSources(c.sources)
	c.diagnostics = append(c.diagnostics, diagnostics...)
	for file, calls := range requirements {
		c.checkRequirements(file, calls)
	}
	return c.report(out, *format)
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

func (c *checker) checkRequirements(file string, requirements []lint.Requirement) {
	for _, r := range requirements {
		var missing []string
		var hint string
		switch r.Handler {
		case "secret", "resource":
			b, ok := binding.Find(c.bindings, r.Name)
			if r.Name != "" && (!ok || (r.Handler == "secret") != (b.Type == "") || r.Type != "" && r.Type != b.Type) {
				missing = append(missing, fmt.Sprintf("--bindings FILE with a matching %s %q", r.Handler, r.Name))
				if r.Type != "" {
					hint = fmt.Sprintf("The resource type must match %q exactly, including its version.", r.Type)
				}
			}
		case "readText":
			if c.file == "" {
				missing = append(missing, "--file")
			}
		case "snapshot", "exec", "workspace":
			if c.artifacts == "" {
				missing = append(missing, "--artifacts")
			}
			switch {
			case r.Handler == "snapshot":
				if c.source == "" {
					missing = append(missing, "--source")
				}
			case r.Dynamic:
				if !c.allowExec && c.containerRuntime == "" {
					missing = append(missing, "--allow-exec or --container-runtime")
				}
			case r.Environment != "" && !slices.Contains(c.hostOverrides, r.Environment):
				if c.containerRuntime == "" {
					missing = append(missing, "--container-runtime podman or docker")
				}
				if r.Bridge && !c.network {
					missing = append(missing, "--allow-container-network")
				}
				hint = fmt.Sprintf("Environment %q requests container execution.", r.Environment)
			case !c.allowExec:
				missing = append(missing, "--allow-exec")
				hint = "This call runs on the host. To use a container, set its environment option."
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
				Hint:    hint,
			})
		}
	}
}
