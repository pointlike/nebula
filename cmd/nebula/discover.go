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
	"time"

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
		if m.Jobs > 0 {
			fmt.Fprintf(&b, "  Jobs: %d\n", m.Jobs)
		}
		if m.TimeoutMs > 0 {
			fmt.Fprintf(&b, "  Timeout: %s\n", time.Duration(m.TimeoutMs)*time.Millisecond)
		}
		if m.QueueTimeoutMs > 0 {
			fmt.Fprintf(&b, "  Queue timeout: %s\n", time.Duration(m.QueueTimeoutMs)*time.Millisecond)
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
	describeFields(b, "    ", inputs)
}

func describeFields(b *strings.Builder, indent string, fields map[string]orchestration.InputField) {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		describeField(b, indent, name, fields[name])
	}
}

func describeField(b *strings.Builder, indent, name string, f orchestration.InputField) {
	fmt.Fprintf(b, "%s%s: %s", indent, name, f.Type)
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
	if f.MinLength != nil {
		fmt.Fprintf(b, ", minLength: %d", *f.MinLength)
	}
	if f.MaxLength != nil {
		fmt.Fprintf(b, ", maxLength: %d", *f.MaxLength)
	}
	if f.Pattern != "" {
		fmt.Fprintf(b, ", pattern: %q", f.Pattern)
	}
	if f.Multiline {
		b.WriteString(", multiline")
	}
	if f.MinItems != nil {
		fmt.Fprintf(b, ", minItems: %d", *f.MinItems)
	}
	if f.MaxItems != nil {
		fmt.Fprintf(b, ", maxItems: %d", *f.MaxItems)
	}
	if f.Label != "" {
		fmt.Fprintf(b, ", label: %q", f.Label)
	}
	if f.Placeholder != "" {
		fmt.Fprintf(b, ", placeholder: %q", f.Placeholder)
	}
	if f.Example != nil {
		example, _ := json.Marshal(f.Example)
		fmt.Fprintf(b, ", example: %s", example)
	}
	b.WriteByte(')')
	if f.Description != "" {
		fmt.Fprintf(b, " — %s", f.Description)
	}
	b.WriteByte('\n')
	if f.Items != nil {
		describeField(b, indent+"  ", "[]", *f.Items)
	}
	describeFields(b, indent+"  ", f.Fields)
}

// Keep the example minimal: omitted fields get the same defaults as a real run.
func runExample(entry, root string, m orchestration.Metadata) string {
	cmd := "nebula run"
	if root != "" && filepath.Dir(entry) != filepath.Clean(root) {
		cmd += " --module-root " + shellQuote(root)
	}
	if len(m.Inputs) > 0 {
		data := exampleFields(m.Inputs)
		// A pattern may need an author-provided example. Never print an
		// invalid literal or expand huge nested minItems into a command.
		if _, err := m.Validate(data); data == nil || err != nil {
			cmd += ` --input "${INPUT:?supply JSON matching the inputs}"`
		} else if string(data) != "{}" {
			cmd += " --input " + shellQuote(string(data))
		}
	}
	if strings.HasPrefix(entry, "-") {
		cmd += " --"
	}
	return cmd + " " + shellQuote(entry)
}

const exampleLimit = 16 << 10

func exampleFields(fields map[string]orchestration.InputField) json.RawMessage {
	input := make(map[string]json.RawMessage)
	size := 0
	for name, f := range fields {
		if f.Optional || f.Default != nil {
			continue
		}
		value := exampleValue(f)
		size += len(name) + len(value)
		if value == nil || size > exampleLimit {
			return nil
		}
		input[name] = value
	}
	return exampleJSON(input)
}

func exampleJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil || len(data) > exampleLimit {
		return nil
	}
	return data
}

func exampleRange[T int | float64](n T, lower, upper *T) T {
	if lower != nil {
		n = max(n, *lower)
	}
	if upper != nil {
		n = min(n, *upper)
	}
	return n
}

func exampleValue(f orchestration.InputField) json.RawMessage {
	if f.Example != nil {
		return exampleJSON(f.Example)
	}
	if f.Default != nil { // An array item can also supply a starting value.
		return exampleJSON(f.Default)
	}
	switch f.Type {
	case "string":
		const sample = "example"
		n := exampleRange(len(sample), f.MinLength, f.MaxLength)
		if n < 0 || n > exampleLimit {
			return nil
		}
		return exampleJSON((sample + strings.Repeat("x", max(0, n-len(sample))))[:n])
	case "boolean":
		return json.RawMessage("false")
	case "enum":
		if len(f.Values) > 0 {
			return exampleJSON(f.Values[0])
		}
	case "number", "integer":
		return exampleJSON(exampleRange(1.0, f.Min, f.Max))
	case "object":
		return exampleFields(f.Fields)
	case "array":
		n := exampleRange(1, f.MinItems, f.MaxItems)
		if n == 0 {
			return json.RawMessage("[]")
		}
		if f.Items == nil || n < 0 || n > exampleLimit {
			return nil
		}
		item := exampleValue(*f.Items)
		if item == nil || n > exampleLimit/(len(item)+1) {
			return nil
		}
		items := make([]json.RawMessage, n)
		for i := range items {
			items[i] = item
		}
		return exampleJSON(items)
	}
	return nil
}

var simpleShellArg = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

func shellQuote(s string) string {
	if simpleShellArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
