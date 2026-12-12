package orchestration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/grafana/sobek"
)

type Metadata struct {
	Name        string                `json:"name"`
	Title       string                `json:"title,omitempty"`
	Description string                `json:"description,omitempty"`
	Queue       string                `json:"queue,omitempty"`
	Priority    string                `json:"priority,omitempty"`
	Inputs      map[string]InputField `json:"inputs,omitzero"`
}

type InputField struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Default     any      `json:"default,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Values      []string `json:"values,omitempty"`
	Min         *float64 `json:"min,omitempty"`
	Max         *float64 `json:"max,omitempty"`
}

// Validate runs before admission, without a compiler or VM. Preserve the
// original bytes for untyped pipelines: they can accept any JSON value and
// run history pins the exact input bytes.
func (m Metadata) Validate(input json.RawMessage) (json.RawMessage, error) {
	if m.Inputs == nil {
		if len(input) == 0 {
			return json.RawMessage("null"), nil
		}
		if !json.Valid(input) || !utf8.Valid(input) {
			return nil, errors.New("expected a JSON pipeline input")
		}
		return input, nil
	}
	values := make(map[string]any)
	if len(input) != 0 && (!utf8.Valid(input) || json.Unmarshal(input, &values) != nil || values == nil) {
		return nil, errors.New("expected a JSON pipeline input object")
	}
	for name := range values {
		if _, ok := m.Inputs[name]; !ok {
			return nil, fmt.Errorf("unknown input %q", name)
		}
	}
	for name, field := range m.Inputs {
		value, ok := values[name]
		if !ok {
			if field.Default != nil {
				value = field.Default
				values[name] = value
			} else if field.Optional {
				continue
			} else {
				return nil, fmt.Errorf("missing required input %q", name)
			}
		}
		if err := field.check(value); err != nil {
			return nil, fmt.Errorf("input %q: %w", name, err)
		}
	}
	return json.Marshal(values)
}

func (f InputField) check(value any) error {
	var ok bool
	switch f.Type {
	case "string":
		_, ok = value.(string)
	case "boolean":
		_, ok = value.(bool)
	case "number":
		if n, valid := value.(float64); valid {
			if f.Min != nil && n < *f.Min {
				return fmt.Errorf("must be at least %g", *f.Min)
			}
			if f.Max != nil && n > *f.Max {
				return fmt.Errorf("must be at most %g", *f.Max)
			}
			return nil
		}
	case "enum":
		if s, valid := value.(string); !valid || !slices.Contains(f.Values, s) {
			return fmt.Errorf("expected one of %q", f.Values)
		}
		return nil
	}
	if !ok {
		return fmt.Errorf("expected %s", f.Type)
	}
	return nil
}

// CheckFile returns the exact sources used for diagnostics, even if a module
// initializer fails. Don't compile a second time to inspect the metadata.
func CheckFile(ctx context.Context, filename, root string) (Snapshot, Metadata, error) {
	p, err := compileFile(filename, root)
	if err != nil {
		return Snapshot{}, Metadata{}, err
	}
	s := p.snapshot()
	if err := s.checkSources(); err != nil {
		return Snapshot{}, Metadata{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	m, err := p.describe(ctx)
	return s, m, err
}

// Describe evaluates module declarations only, with no host hooks. There is
// no execution input or run configuration in a pipeline definition.
func (s Snapshot) Describe(ctx context.Context) (Metadata, error) {
	return s.Pin(ctx)
}

// Pin also fills the digest when accepting an unpinned definition. Persist
// this snapshot with the revision so a changed SDK cannot silently run it.
func (s *Snapshot) Pin(ctx context.Context) (Metadata, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}
	if err := s.checkSources(); err != nil {
		return Metadata{}, err
	}
	p, err := s.compileDefinition()
	if ctx.Err() != nil {
		return Metadata{}, ctx.Err()
	}
	if err != nil {
		return Metadata{}, err
	}
	m, err := p.describe(ctx)
	if ctx.Err() != nil {
		return Metadata{}, ctx.Err()
	}
	if err != nil {
		return Metadata{}, err
	}
	s.Digest = hex.EncodeToString(p.digest[:])
	return m, nil
}

// Bound work before entering the compiler, which has no VM interrupt.
func (s Snapshot) checkSources() error {
	remaining := 16 << 20
	for name, source := range s.Sources {
		remaining -= len(name) + len(source)
		if remaining < 0 || len(s.Sources) > 4096 {
			return errors.New("pipeline definition too large")
		}
		if !utf8.ValidString(source) {
			return fmt.Errorf("invalid UTF-8 in %q", name)
		}
	}
	return nil
}

// Read the descriptor's data value, without invoking an arbitrary accessor
// on an ordinary function export or calling the bundled start function.
var descriptor = sobek.MustCompile("metadata", `JSON.stringify(Object.getOwnPropertyDescriptor(__entry.default, "__nebulaMetadata")?.value)`, true)

func (p *Program) describe(ctx context.Context) (Metadata, error) {
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	text, _ := sobek.AssertFunction(vm.Get("String"))
	_, err := vm.RunProgram(p.code)
	var raw sobek.Value
	if err == nil && ctx.Err() == nil {
		raw, err = vm.RunProgram(descriptor)
	}
	if ctx.Err() != nil {
		return Metadata{}, ctx.Err()
	}
	if err != nil {
		return Metadata{}, p.diagnose(definitionError(text, err))
	}
	if len(unhandled) != 0 {
		return Metadata{}, p.diagnose(unhandled.failure(vm, "unhandled promise rejection during pipeline definition"))
	}
	if sobek.IsUndefined(raw) {
		entry := path.Base(p.modules.entry)
		return Metadata{Name: strings.TrimSuffix(entry, path.Ext(entry))}, nil
	}
	data, ok := raw.(sobek.String)
	if !ok || data.Length() > 1<<20 {
		return Metadata{}, errors.New("invalid or oversized pipeline metadata")
	}
	var m Metadata
	if err := json.Unmarshal([]byte(data.String()), &m); err != nil || strings.TrimSpace(m.Name) == "" {
		return Metadata{}, errors.New("invalid pipeline metadata")
	}
	return m, nil
}

// Exception.Error() can itself call user JS. Convert under the same interrupt
// and stack limits, before discarding the VM.
func definitionError(text sobek.Callable, err error) error {
	if ex, ok := err.(*sobek.Exception); ok {
		message, failed := text(sobek.Undefined(), ex.Value())
		if failed != nil {
			return &scriptFailure{errors.New("definition threw an unprintable exception"), ex.Stack()}
		}
		return &scriptFailure{errors.New(message.String()), ex.Stack()}
	}
	if ex, ok := err.(*sobek.StackOverflowError); ok {
		return &scriptFailure{errors.New("maximum call stack size exceeded"), ex.Stack()}
	}
	return err
}
