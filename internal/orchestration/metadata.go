package orchestration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

type Metadata struct {
	Name           string                `json:"name"`
	Title          string                `json:"title,omitempty"`
	Description    string                `json:"description,omitempty"`
	Queue          string                `json:"queue,omitempty"`
	Priority       string                `json:"priority,omitempty"`
	TimeoutMs      int64                 `json:"timeoutMs,omitempty"`
	Jobs           int                   `json:"jobs,omitempty"`
	QueueTimeoutMs int64                 `json:"queueTimeoutMs,omitempty"`
	Inputs         map[string]InputField `json:"inputs,omitzero"`
}

type InputField struct {
	Type        string                `json:"type"`
	Label       string                `json:"label,omitempty"`
	Description string                `json:"description,omitempty"`
	Placeholder string                `json:"placeholder,omitempty"`
	Example     any                   `json:"example,omitempty"`
	Default     any                   `json:"default,omitempty"`
	Optional    bool                  `json:"optional,omitempty"`
	Values      []string              `json:"values,omitempty"`
	Min         *float64              `json:"min,omitempty"`
	Max         *float64              `json:"max,omitempty"`
	MinLength   *int                  `json:"minLength,omitempty"`
	MaxLength   *int                  `json:"maxLength,omitempty"`
	Pattern     string                `json:"pattern,omitempty"`
	Multiline   bool                  `json:"multiline,omitempty"`
	Items       *InputField           `json:"items,omitempty"`
	MinItems    *int                  `json:"minItems,omitempty"`
	MaxItems    *int                  `json:"maxItems,omitempty"`
	Fields      map[string]InputField `json:"fields,omitzero"`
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
	if len(input) != 0 && (json.Unmarshal(input, &values) != nil || values == nil || !validInputText(input)) {
		return nil, errors.New("expected a JSON pipeline input object")
	}
	v := inputValidator{visits: 100_000, chars: 16 << 20}
	result, err := v.object(m.Inputs, values, "", 1)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// Both encoding/json and Sobek silently replace unpaired surrogate escapes
// with U+FFFD. Check the original text before either host admits typed input.
func validInputText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for len(data) != 0 {
		i := bytes.IndexByte(data, '\\')
		if i < 0 {
			break
		}
		// Syntax was checked by the JSON decoder. Skip escaped backslashes.
		data = data[i+1:]
		if data[0] != 'u' {
			data = data[1:]
			continue
		}
		code, _ := strconv.ParseUint(string(data[1:5]), 16, 16)
		data = data[5:]
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code > 0xdbff || !bytes.HasPrefix(data, []byte(`\u`)) {
			return false
		}
		low, _ := strconv.ParseUint(string(data[2:6]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		data = data[6:]
	}
	return true
}

// Mirror inputs.ts. Bound expansion when many items inherit large defaults.
// Cache patterns per invocation, never globally across unrelated pipelines.
type inputValidator struct {
	visits, chars int
	patterns      map[string]*regexp.Regexp
}

// ECMAScript's dot excludes all four line terminators; RE2 excludes just
// LF. Leave escaped dots and dots inside character classes untouched.
var patternAtoms = regexp.MustCompile(`\\.|\[(?:\\.|[^\]\\])*\]|\.`)

func (v *inputValidator) pattern(source string) (*regexp.Regexp, error) {
	if cached := v.patterns[source]; cached != nil {
		return cached, nil
	}
	expression := patternAtoms.ReplaceAllStringFunc(source, func(atom string) string {
		if atom == "." {
			return "[^\r\n\u2028\u2029]"
		}
		return atom
	})
	re, err := regexp.Compile(expression)
	if err != nil {
		return nil, err
	}
	if v.patterns == nil {
		v.patterns = make(map[string]*regexp.Regexp)
	}
	v.patterns[source] = re
	return re, nil
}

func (v *inputValidator) object(fields map[string]InputField, values map[string]any, prefix string, depth int) (map[string]any, error) {
	for name := range values {
		if _, ok := fields[name]; !ok {
			return nil, fmt.Errorf("unknown input %q", prefix+name)
		}
	}
	v.visits -= len(fields)
	if v.visits < 0 {
		return nil, fmt.Errorf("input too large at %q", prefix)
	}
	result := make(map[string]any, len(values))
	for name, field := range fields {
		value, ok := values[name]
		if !ok {
			if field.Default != nil {
				value = field.Default
			} else if field.Optional {
				continue
			} else {
				return nil, fmt.Errorf("missing required input %q", prefix+name)
			}
		}
		v.chars -= utf8.RuneCountInString(name)
		checked, err := v.check(prefix+name, &field, value, depth)
		if err != nil {
			return nil, err
		}
		result[name] = checked
	}
	return result, nil
}

func (v *inputValidator) check(name string, f *InputField, value any, depth int) (any, error) {
	if depth > 16 || v.chars < 0 {
		return nil, fmt.Errorf("input too large at %q", name)
	}
	switch f.Type {
	case "string", "enum":
		s, ok := value.(string)
		if !ok {
			break
		}
		size := utf8.RuneCountInString(s)
		v.chars -= size
		if v.chars < 0 {
			return nil, fmt.Errorf("input too large at %q", name)
		}
		if f.Type == "enum" && !slices.Contains(f.Values, s) {
			return nil, fmt.Errorf("input %q: expected one of %q", name, f.Values)
		}
		if f.MinLength != nil && size < *f.MinLength {
			return nil, fmt.Errorf("input %q: must be at least %d characters", name, *f.MinLength)
		}
		if f.MaxLength != nil && size > *f.MaxLength {
			return nil, fmt.Errorf("input %q: must be at most %d characters", name, *f.MaxLength)
		}
		if f.Pattern != "" {
			re, err := v.pattern(f.Pattern)
			if err != nil {
				return nil, fmt.Errorf("input %q: invalid pattern: %w", name, err)
			}
			if !re.MatchString(s) {
				return nil, fmt.Errorf("input %q: must match %q", name, f.Pattern)
			}
		}
		return s, nil
	case "boolean":
		if b, ok := value.(bool); ok {
			return b, nil
		}
	case "number", "integer":
		n, ok := value.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			break
		}
		if f.Type == "integer" && (math.Trunc(n) != n || math.Abs(n) > 1<<53-1) {
			return nil, fmt.Errorf("input %q: expected a safe integer", name)
		}
		if f.Min != nil && n < *f.Min {
			return nil, fmt.Errorf("input %q: must be at least %g", name, *f.Min)
		}
		if f.Max != nil && n > *f.Max {
			return nil, fmt.Errorf("input %q: must be at most %g", name, *f.Max)
		}
		return n, nil
	case "object":
		if object, ok := value.(map[string]any); ok && f.Fields != nil {
			return v.object(f.Fields, object, name+".", depth+1)
		}
	case "array":
		items, ok := value.([]any)
		if !ok || f.Items == nil {
			break
		}
		if f.MinItems != nil && len(items) < *f.MinItems {
			return nil, fmt.Errorf("input %q: must have at least %d items", name, *f.MinItems)
		}
		if f.MaxItems != nil && len(items) > *f.MaxItems {
			return nil, fmt.Errorf("input %q: must have at most %d items", name, *f.MaxItems)
		}
		v.visits -= len(items)
		if v.visits < 0 {
			return nil, fmt.Errorf("input too large at %q", name)
		}
		result := make([]any, len(items))
		for i, item := range items {
			checked, err := v.check(name+"["+strconv.Itoa(i)+"]", f.Items, item, depth+1)
			if err != nil {
				return nil, err
			}
			result[i] = checked
		}
		return result, nil
	}
	return nil, fmt.Errorf("input %q: expected %s", name, f.Type)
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
	// A one-off submission, unlike a published definition, must carry its
	// root defaults through admission before a scheduling session starts.
	if s.Input != "" {
		s.applyDefaults(m)
	}
	return m, nil
}

func (s *Snapshot) applyDefaults(m Metadata) {
	s.Queue, s.Priority = cmp.Or(s.Queue, m.Queue), cmp.Or(s.Priority, m.Priority)
	s.Jobs = cmp.Or(s.Jobs, m.Jobs)
	s.Timeout = cmp.Or(s.Timeout, time.Duration(m.TimeoutMs)*time.Millisecond)
}

// InspectSubmission fills missing fields from a verified root. Legacy clients
// always supplied a positive timeout and resolved jobs (including --jobs 0).
func (s *Snapshot) InspectSubmission(ctx context.Context, p *Program) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	m, err := p.describe(ctx)
	if err != nil {
		return err
	}
	if s.Timeout == 0 {
		s.applyDefaults(m)
	} else {
		s.Queue, s.Priority = cmp.Or(s.Queue, m.Queue), cmp.Or(s.Priority, m.Priority)
	}
	return nil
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

// Plain JS exports can supply a descriptor without calling pipeline(). Check
// the actual wire schema in a clean VM, using the SDK's own grammar and bounds.
// Only discovery runs this check; admission uses the persisted fields directly.
var schemaCheck = sync.OnceValues(func() (*sobek.Program, error) {
	check := api.Transform(inputsSource+"\nschema(JSON.parse(__fields))", api.TransformOptions{
		Loader: api.LoaderTS, Format: api.FormatIIFE, TreeShaking: api.TreeShakingTrue,
	})
	if len(check.Errors) != 0 {
		return nil, compileDiagnostic(check.Errors[0])
	}
	return sobek.Compile("inputs", string(check.Code), true)
})

func checkFields(ctx context.Context, fields map[string]InputField) error {
	program, err := schemaCheck()
	if err != nil {
		return err
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	vm, _, stop := newVM(ctx)
	defer stop()
	if err := vm.Set("__fields", string(data)); err != nil {
		return err
	}
	if _, err := vm.RunProgram(program); err != nil {
		return fmt.Errorf("invalid pipeline inputs: %w", err)
	}
	return nil
}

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
	if err := m.decodeJSON([]byte(data.String()), true); err != nil {
		return Metadata{}, fmt.Errorf("invalid pipeline metadata: %w", err)
	}
	if strings.TrimSpace(m.Name) == "" {
		return Metadata{}, errors.New("invalid pipeline metadata")
	}
	if len(m.Inputs) != 0 {
		if err := checkFields(ctx, m.Inputs); err != nil {
			return Metadata{}, err
		}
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
