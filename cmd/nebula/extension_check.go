package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
)

type extensionCheckReport struct {
	extension.Descriptor
	Fixtures int                   `json:"fixtures"`
	Tests    []extensionTestResult `json:"tests,omitempty"`
	Failed   int                   `json:"failed,omitempty"`
}

type extensionTestResult struct {
	Name    string `json:"name"`
	Handler string `json:"handler"`
	Passed  bool   `json:"passed"`
	Error   string `json:"error,omitempty"`
}

func extensionCheck(ctx context.Context, args []string, out, logs io.Writer) error {
	const usage = "usage: nebula extension check|test DIR [--json]"
	if len(args) == 0 || args[0] != "check" && args[0] != "test" {
		return errors.New(usage)
	}
	f := flag.NewFlagSet("extension "+args[0], flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() { fmt.Fprintln(logs, usage) }
	asJSON := f.Bool("json", false, "print a JSON report")
	pos, err := parseArgs(f, args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] == "" {
		return errors.New(usage)
	}
	b, err := extension.Load(pos[0])
	if err != nil {
		return err
	}
	if len(b.Descriptor().Handlers) == 0 {
		return errors.New("bundle has no handlers; use nebula provider check or test")
	}
	if err := b.Check(); err != nil {
		return err
	}
	data, err := b.Fixtures()
	if err != nil {
		return err
	}
	report := extensionCheckReport{Descriptor: b.Descriptor()}
	fixtures, err := parseExtensionFixtures(data, report.Handlers)
	if err != nil {
		return err
	}
	report.Fixtures = len(fixtures)
	if args[0] == "test" {
		if len(fixtures) == 0 {
			return errors.New("extension test requires tests.json in the bundle")
		}
		err = report.run(ctx, b, fixtures)
	}
	if writeErr := report.write(out, *asJSON); writeErr != nil {
		return writeErr
	}
	return err
}

func (r *extensionCheckReport) run(ctx context.Context, b *extension.Bundle, fixtures []extensionFixture) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	runner := local.Runner{Logs: io.Discard}
	for i, tc := range fixtures {
		var problem string
		if ctx.Err() == nil {
			call := engine.WithInvocation(ctx, "extension-test:"+r.Digest, engine.ID(i+1))
			problem = tc.run(call, runner.Extension(b, tc.handler))
		}
		// Preserve the partial report. A suite deadline is never an
		// expected case timeout, even if it interrupted a slow handler.
		interrupted := ctx.Err()
		if interrupted != nil {
			problem = "suite: " + interrupted.Error()
		}
		r.Tests = append(r.Tests, extensionTestResult{tc.name, tc.handler, problem == "", problem})
		if problem != "" {
			r.Failed++
		}
		if interrupted != nil {
			return interrupted
		}
	}
	if r.Failed > 0 {
		return fmt.Errorf("%d of %d extension tests failed", r.Failed, r.Fixtures)
	}
	return nil
}

func (r extensionCheckReport) write(out io.Writer, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(r)
	}
	var buf strings.Builder
	fmt.Fprintf(&buf, "%s@%s (protocol %d, %s)\nHandlers: %s\nFixtures: %d\n",
		r.Name, r.Version, r.Protocol, r.Digest, strings.Join(r.Handlers, ", "), r.Fixtures)
	for _, test := range r.Tests {
		if test.Passed {
			fmt.Fprintf(&buf, "PASS %s (%s)\n", test.Name, test.Handler)
		} else {
			fmt.Fprintf(&buf, "FAIL %s (%s): %s\n", test.Name, test.Handler, test.Error)
		}
	}
	_, err := io.WriteString(out, buf.String())
	return err
}

type extensionFixture struct {
	name, handler, expect string
	input, output         json.RawMessage
	limit                 time.Duration
}

// Validate every case before the first invocation. Bound both the work and
// the report, and never include fixture data in a decoding error.
func parseExtensionFixtures(data []byte, handlers []string) ([]extensionFixture, error) {
	if data == nil {
		return nil, nil
	}
	if !utf8.Valid(data) {
		return nil, errors.New("tests.json: expected UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if start, err := d.Token(); err != nil || start != json.Delim('[') {
		return nil, errors.New("tests.json: expected a JSON array")
	}
	var cases []extensionFixture
	names := make(map[string]bool)
	for d.More() {
		if len(cases) == 128 {
			return nil, errors.New("tests.json: at most 128 cases allowed")
		}
		var tc extensionFixture
		if err := tc.decode(d); err != nil {
			return nil, fmt.Errorf("tests.json case %d: %w", len(cases)+1, err)
		}
		if names[tc.name] {
			return nil, fmt.Errorf("tests.json case %d: duplicate name", len(cases)+1)
		}
		if !slices.Contains(handlers, tc.handler) {
			return nil, fmt.Errorf("tests.json case %d: unknown handler", len(cases)+1)
		}
		names[tc.name] = true
		cases = append(cases, tc)
	}
	if end, err := d.Token(); err != nil || end != json.Delim(']') || len(cases) == 0 || d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("tests.json: expected one nonempty JSON array")
	}
	return cases, nil
}

func (tc *extensionFixture) decode(d *json.Decoder) error {
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return errors.New("expected an object")
	}
	// Read keys explicitly so duplicate or misspelled expectations cannot
	// silently override one another. Only input and output allow JSON null.
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		field, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || seen[field] || d.Decode(&value) != nil {
			return errors.New("invalid or duplicate field")
		}
		seen[field] = true
		switch {
		case field == "name":
			if json.Unmarshal(value, &tc.name) != nil || len(tc.name) > 128 || strings.IndexFunc(tc.name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				return errors.New("name must be printable and at most 128 bytes")
			}
		case field == "handler":
			if json.Unmarshal(value, &tc.handler) != nil {
				return errors.New("expected a handler name")
			}
		case field == "input":
			tc.input = value
		case field == "limit":
			var duration string
			if json.Unmarshal(value, &duration) != nil {
				return errors.New("expected a duration limit")
			}
			tc.limit, err = time.ParseDuration(duration)
			if err != nil || tc.limit < time.Millisecond || tc.limit >= 30*time.Second {
				return errors.New("expected a duration of at least 1ms and less than 30s")
			}
		case tc.expect != "":
			return errors.New("unexpected field or multiple expectations")
		case field == "output":
			tc.output, tc.expect = value, "output"
		case field == "exitCode":
			var code int
			if json.Unmarshal(value, &code) != nil || code <= 0 {
				return errors.New("exitCode must be a positive integer")
			}
			tc.expect = fmt.Sprintf("exit code %d", code)
		case field == "invalidResult" && string(value) == "true":
			tc.expect = "invalid result"
		case field == "timeout" && string(value) == "true":
			tc.expect = "timeout"
		default:
			return errors.New("expected output, exitCode, invalidResult:true or timeout:true")
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || strings.TrimSpace(tc.name) == "" || tc.handler == "" || tc.input == nil || tc.expect == "" {
		return errors.New("expected name, handler, input and exactly one expectation")
	}
	if tc.limit == 0 {
		tc.limit = 5 * time.Second
	}
	return nil
}

func (tc extensionFixture) run(ctx context.Context, handler engine.Handler) string {
	ctx, cancel := context.WithTimeout(ctx, tc.limit)
	defer cancel()
	result, err := handler(ctx, tc.input)
	// Never forward process output, stderr or arbitrary handler error text.
	var exit interface{ ExitCode() int }
	var got string
	switch {
	case err == nil:
		got = "output"
	case engine.IsInvalidResult(err):
		got = "invalid result"
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded:
		got = "timeout"
	case !engine.IsInvalidInput(err) && errors.As(err, &exit) && exit.ExitCode() > 0:
		got = fmt.Sprintf("exit code %d", exit.ExitCode())
	default:
		return "handler failed"
	}
	if got != tc.expect {
		return "expected " + tc.expect + ", got " + got
	}
	if got == "output" && !equalExtensionJSON(tc.output, result.Output) {
		return "output mismatch"
	}
	return ""
}

// Object order and number spelling don't matter. Avoid rounding distinct
// integers to the same float64, including inside arrays and objects.
func equalExtensionJSON(want, got json.RawMessage) bool {
	if bytes.Equal(want, got) {
		return true
	}
	var values [2]any
	for i, data := range [...]json.RawMessage{want, got} {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		if d.Decode(&values[i]) != nil {
			return false
		}
	}
	return equalExtensionValue(values[0], values[1])
}

func equalExtensionValue(a, b any) bool {
	switch a := a.(type) {
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equalExtensionValue)
	case map[string]any:
		b, ok := b.(map[string]any)
		return ok && maps.EqualFunc(a, b, equalExtensionValue)
	case json.Number:
		b, ok := b.(json.Number)
		if !ok || a == b {
			return ok
		}
		x, xe := extensionDecimal(a)
		y, ye := extensionDecimal(b)
		return x == y && xe.Cmp(ye) == 0
	default:
		return a == b
	}
}

// Normalize to signed digits and a decimal exponent. Never expand a short
// number such as 1e1000000 into a million-digit integer.
func extensionDecimal(n json.Number) (string, *big.Int) {
	s, negative := strings.CutPrefix(n.String(), "-")
	mantissa, power, _ := strings.Cut(strings.ToLower(s), "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	exponent := new(big.Int)
	if digits == "" {
		return "0", exponent
	}
	if power != "" {
		exponent.SetString(power, 10)
	}
	coefficient := strings.TrimRight(digits, "0")
	exponent.Add(exponent, big.NewInt(int64(len(digits)-len(coefficient)-len(fraction))))
	if negative {
		coefficient = "-" + coefficient
	}
	return coefficient, exponent
}
