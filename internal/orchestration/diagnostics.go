package orchestration

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/go-sourcemap/sourcemap"
	"github.com/grafana/sobek"
)

// DiagnosticError identifies the original module relative to the module root.
// Lines and UTF-16 columns are one-based; zero means no location was available.
type DiagnosticError struct {
	File         string
	Line, Column int
	Message      string
	LineText     string `json:"-"` // local check excerpts only, never included in Error()
	trace        string
}

func (e *DiagnosticError) Error() string {
	if e.trace != "" || e.File == "" {
		return e.Message + e.trace
	}
	if e.Line == 0 {
		return e.File + ": " + e.Message
	}
	return fmt.Sprintf("%s:%d:%d: %s", e.File, e.Line, e.Column, e.Message)
}

func diagnosticPath(source string) string {
	// Transforms use bare names; bundles use the plugin namespace. Exclude
	// the SDK and synthetic project re-exports, even for the same file name.
	if ns, name, ok := strings.Cut(source, ":"); ok {
		if ns != "pipeline" && ns != "npm" {
			return ""
		}
		source = name
	}
	if !fs.ValidPath(source) || strings.ContainsAny(source, `:\`) || strings.IndexFunc(source, unicode.IsControl) >= 0 {
		return ""
	}
	return source
}

// Sobek and esbuild's diagnostics use byte offsets. Source maps and TS
// editors count UTF-16 code units. Even ASCII-targeted JS can contain
// non-ASCII text in regex literals.
func utf16Column(line string, offset int) int {
	column := 0
	for _, r := range line[:min(offset, len(line))] {
		column += utf16.RuneLen(r)
	}
	return column
}

func compileDiagnostic(msg api.Message) *DiagnosticError {
	// A plugin may already have the precise location in the imported module.
	if d, ok := msg.Detail.(*DiagnosticError); ok {
		return d
	}
	d := &DiagnosticError{Message: msg.Text}
	if msg.PluginName == "" {
		// Linker errors name the exporting module as well as the importer.
		for _, prefix := range []string{`"pipeline:`, `"npm:`, `"project:`, `"sdk:`} {
			d.Message = strings.ReplaceAll(d.Message, prefix, `"`)
		}
	}
	if loc := msg.Location; loc != nil && loc.Line > 0 && loc.Column >= 0 {
		if name := diagnosticPath(loc.File); name != "" {
			d.File, d.Line, d.Column = name, loc.Line, 1+utf16Column(loc.LineText, loc.Column)
			d.LineText = loc.LineText
		}
	}
	return d
}

// esbuild replaced an unbound require. Map the marker, not a textual match
// that could be in a comment, a string or a different lexical scope.
func requireDiagnostic(name, source string, check api.TransformResult, offset int) *DiagnosticError {
	d := &DiagnosticError{File: diagnosticPath(name), Message: "require is unavailable in orchestration; use a static import"}
	sm, err := sourcemap.Parse("", check.Map)
	if err != nil {
		return d
	}
	prefix := string(check.Code[:offset])
	last := prefix[strings.LastIndexByte(prefix, '\n')+1:]
	_, _, line, col, ok := sm.Source(1+strings.Count(prefix, "\n"), utf16Column(last, len(last)))
	if !ok {
		return d
	}
	d.Line, d.Column = line, col+1
	for text := range strings.SplitSeq(source, "\n") {
		line--
		if line == 0 {
			d.LineText = text
			break
		}
	}
	return d
}

// A failed read of a direct project import points at the generated re-export.
// Ask esbuild for the matching specifier in the already checked nebula.ts.
// This error-only pass has no module loads, files or source maps.
func projectImportLocation(source, target string) *api.Location {
	match := errors.New("project import")
	plugin := api.Plugin{Name: "locate", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
			if path.Clean(a.Path) == target {
				return api.OnResolveResult{}, match
			}
			return api.OnResolveResult{External: true}, nil
		})
	}}
	result := api.Build(api.BuildOptions{
		Stdin:  &api.StdinOptions{Sourcefile: ProjectEntry, Contents: source, Loader: api.LoaderTS},
		Bundle: true, Plugins: []api.Plugin{plugin}, TsconfigRaw: bundleTSConfig,
	})
	for _, msg := range result.Errors {
		if msg.Detail == match {
			return msg.Location
		}
	}
	return nil
}

type sourceMap struct {
	filename string
	decode   func() (*sourcemap.Consumer, []string)
}

func newSourceMap(filename, script string, data []byte) sourceMap {
	// Programs can be shared by multiple VMs. Decode only on the first failure.
	return sourceMap{filename, sync.OnceValues(func() (*sourcemap.Consumer, []string) {
		m, _ := sourcemap.Parse("", data) // An empty module may have no mappings.
		return m, strings.Split(script, "\n")
	})}
}

// The journal compares the exact failure string on replay. Carry frames out
// of the engine separately: even a blank line can change the map without
// changing the compiled script or its digest.
type scriptFailure struct {
	error
	stack []sobek.StackFrame
}

func rejection(vm *sobek.Runtime, reason sobek.Value, err error) error {
	if _, ok := reason.(*sobek.Object); !ok {
		return err
	}
	// Re-throw inside Sobek to recover the Error's original native stack,
	// including async callers. Never access a user-controlled .stack property.
	ex := vm.Try(func() { panic(reason) })
	return &scriptFailure{err, ex.Stack()}
}

func (p *Program) diagnose(err error) error {
	failure, ok := err.(*scriptFailure)
	if !ok {
		return err
	}
	var trace strings.Builder
	d := p.locations.lookup(failure.stack, &trace)
	if d == nil {
		return failure.error
	}
	d.Message, d.trace = failure.Error(), trace.String()
	return d
}

// lookup returns the first authored frame. Only failures need a full trace;
// a task's creation site needs just the innermost mapped caller.
func (s sourceMap) lookup(stack []sobek.StackFrame, trace *strings.Builder) *DiagnosticError {
	if len(stack) == 0 {
		return nil
	}
	m, lines := s.decode()
	if m == nil {
		return nil
	}
	var d *DiagnosticError
	prologue := strings.Count(restrictedRuntime, "\n")
	count := 0
	for _, frame := range stack {
		pos := frame.Position()
		if pos.Filename != s.filename || pos.Line <= prologue || pos.Line > len(lines) || pos.Column < 1 {
			continue // native, eval or a host script
		}
		column := utf16Column(lines[pos.Line-1], pos.Column-1)
		src, _, line, col, found := m.Source(pos.Line-prologue, column)
		name := diagnosticPath(src)
		if !found || name == "" {
			continue
		}
		if d == nil {
			d = &DiagnosticError{File: name, Line: line, Column: col + 1}
			if trace == nil {
				break
			}
		}
		fmt.Fprintf(trace, "\n    at %s:%d:%d", name, line, col+1)
		count++
		if count == 6 {
			break
		}
	}
	return d
}

type rejections map[*sobek.Promise]uint64

func (u rejections) failure(vm *sobek.Runtime, message string) error {
	// Select the earliest still-unhandled rejection regardless of map order.
	var first *sobek.Promise
	for promise, order := range u {
		if first == nil || order < u[first] {
			first = promise
		}
	}
	return rejection(vm, first.Result(), errors.New(message))
}
