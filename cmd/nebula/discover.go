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
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"nebula/internal/orchestration"
	"nebula/internal/project"
)

type localPipeline struct {
	Project  string                 `json:"project,omitempty"`
	Pipeline string                 `json:"pipeline"`
	Entry    string                 `json:"entry"`
	Metadata orchestration.Metadata `json:"metadata"`
	Example  string                 `json:"example"`
}

func describeCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	const usage = "usage: nebula describe [FILE|DIR] [--module-root DIR] [--json]"
	f := flag.NewFlagSet("describe", flag.ContinueOnError)
	f.SetOutput(logs)
	root := f.String("module-root", "", "root for imports when describing one file")
	asJSON := f.Bool("json", false, "emit a JSON array of local pipelines")
	f.Usage = func() {
		fmt.Fprintln(logs, usage)
		fmt.Fprintln(logs, "Inspect a pipeline or the current project without running or registering it.")
		fmt.Fprintln(logs, "Examples supply required inputs. Use nebula check to identify local grants.")
		f.PrintDefaults()
	}
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	target := "."
	if len(pos) == 1 && pos[0] != "" {
		target = pos[0]
	} else if len(pos) != 0 {
		return errors.New(usage)
	}
	pipelines, err := discoverPipelines(ctx, target, *root)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(pipelines)
	}
	for i, p := range pipelines {
		var b strings.Builder
		if i > 0 {
			b.WriteByte('\n')
		}
		if p.Project != "" {
			fmt.Fprintf(&b, "%s/", p.Project)
		}
		b.WriteString(p.Pipeline)
		m := p.Metadata
		if p.Pipeline != m.Name {
			fmt.Fprintf(&b, " (%s)", m.Name)
		}
		if m.Title != "" {
			fmt.Fprintf(&b, " — %s", m.Title)
		}
		b.WriteByte('\n')
		if m.Description != "" {
			fmt.Fprintf(&b, "  %s\n", m.Description)
		}
		describeInputs(&b, m.Inputs)
		fmt.Fprintf(&b, "  %s\n", p.Example)
		if _, err := io.WriteString(out, b.String()); err != nil {
			return err
		}
	}
	return nil
}

func discoverPipelines(ctx context.Context, target, root string) ([]localPipeline, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		switch filepath.Base(target) {
		case "nebula.json", orchestration.ProjectEntry:
			target = filepath.Dir(target)
		default:
			_, m, err := orchestration.CheckFile(ctx, target, root)
			if err != nil {
				return nil, err
			}
			return []localPipeline{{Pipeline: m.Name, Entry: target, Metadata: m, Example: runExample(target, root, m)}}, nil
		}
	}
	if root != "" {
		return nil, errors.New("--module-root requires a single pipeline file")
	}
	p, err := project.Load(target)
	if err != nil {
		return nil, err
	}
	list := make([]localPipeline, 0, len(p.Pipelines))
	for _, key := range slices.Sorted(maps.Keys(p.Pipelines)) {
		s := p.Pipelines[key]
		m, err := s.Describe(ctx)
		if err != nil {
			return nil, fmt.Errorf("pipeline %q: %w", key, err)
		}
		entry := filepath.Join(target, filepath.FromSlash(s.Entry))
		list = append(list, localPipeline{
			Project: p.Name, Pipeline: key, Entry: s.Entry, Metadata: m, Example: runExample(entry, target, m),
		})
	}
	return list, nil
}

func describeInputs(b *strings.Builder, inputs map[string]orchestration.InputField) {
	switch {
	case inputs == nil:
		b.WriteString("  Input: any JSON (default: null)\n")
	case len(inputs) == 0:
		b.WriteString("  Inputs: none\n")
	default:
		b.WriteString("  Inputs:\n")
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		f := inputs[name]
		fmt.Fprintf(b, "    %s: %s", name, f.Type)
		if len(f.Values) != 0 {
			values, _ := json.Marshal(f.Values)
			fmt.Fprintf(b, " %s", values)
		}
		switch {
		case f.Default != nil:
			value, _ := json.Marshal(f.Default)
			fmt.Fprintf(b, " (default: %s", value)
		case f.Optional:
			b.WriteString(" (optional")
		default:
			b.WriteString(" (required")
		}
		if f.Min != nil {
			fmt.Fprintf(b, ", min: %g", *f.Min)
		}
		if f.Max != nil {
			fmt.Fprintf(b, ", max: %g", *f.Max)
		}
		b.WriteByte(')')
		if f.Description != "" {
			fmt.Fprintf(b, " — %s", f.Description)
		}
		b.WriteByte('\n')
	}
}

// Keep the example minimal: omitted fields get the same defaults as a real run.
func runExample(entry, root string, m orchestration.Metadata) string {
	input := map[string]any{}
	for name, f := range m.Inputs {
		if f.Optional || f.Default != nil {
			continue
		}
		switch f.Type {
		case "string":
			input[name] = "example"
		case "boolean":
			input[name] = false
		case "enum":
			if len(f.Values) > 0 {
				input[name] = f.Values[0]
			}
		case "number":
			n := 1.0
			if f.Min != nil {
				n = max(n, *f.Min)
			}
			if f.Max != nil {
				n = min(n, *f.Max)
			}
			input[name] = n
		}
	}
	cmd := "nebula run"
	if root != "" && filepath.Dir(entry) != filepath.Clean(root) {
		cmd += " --module-root " + shellQuote(root)
	}
	if len(input) > 0 {
		data, _ := json.Marshal(input)
		cmd += " --input " + shellQuote(string(data))
	}
	if strings.HasPrefix(entry, "-") {
		cmd += " --"
	}
	return cmd + " " + shellQuote(entry)
}

var simpleShellArg = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

func shellQuote(s string) string {
	if simpleShellArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
