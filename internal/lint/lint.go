// Package lint checks orchestration source without loading imports or running it.
package lint

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/go-sourcemap/sourcemap"
	"github.com/grafana/sobek/ast"
	"github.com/grafana/sobek/file"
	"github.com/grafana/sobek/parser"
)

// Diagnostic positions are one-based lines and UTF-16 columns in the input.
type Diagnostic struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Hint     string `json:"hint,omitempty"`
	LineText string `json:"-"`
}

// Requirement is a statically named handler or binding, not a prediction that a
// branch will run or that the task will be demanded.
type Requirement struct {
	Handler      string
	Line, Column int
	Name, Type   string // literal arguments of secret() or resource()
}

func Analyze(filename, source string) []Diagnostic {
	d, _ := AnalyzeWithRequirements(filename, source)
	return d
}

func Requirements(filename, source string) []Requirement {
	_, r := AnalyzeWithRequirements(filename, source)
	return r
}

// AnalyzeWithRequirements shares parsing and name resolution between checks.
// The compiler owns syntax and import errors.
func AnalyzeWithRequirements(filename, source string) ([]Diagnostic, []Requirement) {
	loader := api.LoaderTS
	if filepath.Ext(filename) == ".js" {
		loader = api.LoaderJS
	}
	// Override any input source map without rewriting strings or positions.
	// As in the compiler, esbuild uses the last directive.
	if strings.Contains(source, "sourceMappingURL=") {
		source += "\n//# sourceMappingURL=nebula:ignored"
	}
	js := api.Transform(source, api.TransformOptions{
		Loader: loader, Sourcefile: filename, Format: api.FormatESModule,
		TsconfigRaw: `{"compilerOptions":{"verbatimModuleSyntax":true}}`,
		Sourcemap:   api.SourceMapExternal, SourcesContent: api.SourcesContentExclude,
		Charset: api.CharsetASCII,
	})
	if len(js.Errors) != 0 {
		return nil, nil
	}
	program, err := parser.ParseFile(nil, filename, js.Code, 0, parser.IsModule, parser.WithDisableSourceMaps)
	if err != nil {
		return nil, nil
	}
	a := analysis{firstParam: make(map[ast.Expression]*binding)}
	root := &scope{analysis: &a}
	root.function = root
	root.statements(program.Body)
	return a.results(program.File, js.Map)
}

type analysis struct {
	uses       []use
	calls      []call
	firstParam map[ast.Expression]*binding
	discarded  binding
}

type use struct {
	scope  *scope
	id     *ast.Identifier
	global string // name to check if unbound; empty for a typeof probe
}

type call struct {
	scope  *scope
	node   *ast.CallExpression
	result *binding // nil if consumed, otherwise a variable or a discarded value
}

// Decode only on the first finding. Sobek indexes bytes, while source maps
// use zero-based UTF-16 columns. Even ASCII-targeted JS can contain raw
// Unicode in regular expressions.
func positions(f *file.File, data []byte) func(file.Idx) (int, int) {
	var sm *sourcemap.Consumer
	var nonASCII bool
	return func(idx file.Idx) (int, int) {
		if data != nil {
			sm, _ = sourcemap.Parse("", data)
			data = nil
			nonASCII = strings.IndexFunc(f.Source(), func(r rune) bool { return r >= utf8.RuneSelf }) >= 0
		}
		if sm != nil {
			offset := int(idx) - f.Base()
			p := f.Position(offset)
			column := p.Column - 1
			if nonASCII {
				prefix := f.Source()[offset-column : offset]
				column = 0
				for _, r := range prefix {
					column += utf16.RuneLen(r)
				}
			}
			if _, _, line, col, ok := sm.Source(p.Line, column); ok {
				return line, col + 1
			}
		}
		return 0, 0
	}
}

func (a *analysis) results(f *file.File, data []byte) ([]Diagnostic, []Requirement) {
	position := positions(f, data)
	var diagnostics []Diagnostic
	var requirements []Requirement
	report := func(idx file.Idx, d Diagnostic) {
		d.File = f.Name()
		d.Line, d.Column = position(idx)
		if d.Line != 0 {
			diagnostics = append(diagnostics, d)
		}
	}
	// Resolve after walking the whole module: a later declaration can shadow
	// a global or SDK import, and a closure or another branch can use a task.
	for _, u := range a.uses {
		if b := u.scope.lookup(u.id.Name.String()); b != nil {
			b.used = true
		} else if d := globalDiagnostic(u.global); d.Code != "" {
			report(u.id.Idx, d)
		}
	}
	for _, c := range a.calls {
		fn := c.scope.resolve(c.node.Callee)
		if fn.kind == bindingFactory {
			args := c.node.ArgumentList
			line, col := position(c.node.Idx0())
			if line != 0 && len(args) > 0 && literal(args[0]) != "" {
				r := Requirement{Handler: fn.name, Name: literal(args[0]), Line: line, Column: col}
				if fn.name == "resource" && len(args) > 1 {
					r.Type = literal(args[1])
				}
				requirements = append(requirements, r)
			}
			continue
		}
		// Calls precede their arguments in the walk, so the callback's
		// parameter is known before resolving calls inside its body.
		if fn.kind == workspaceFunc && len(c.node.ArgumentList) > 1 {
			if b := a.firstParam[c.node.ArgumentList[1]]; b != nil {
				b.symbol = symbol{kind: workspaceHandle}
			}
		} else if fn.kind != taskFunc {
			continue
		}
		if c.result != nil && !c.result.used {
			report(c.node.Idx0(), Diagnostic{
				Severity: "warning", Code: "NB1001",
				Message: "Discarded lazy Task will never run",
				Hint:    "Use await, return it, or pass it to a step, pipeline, child(), all(), or settled().",
			})
		}
		if fn.name != "" {
			if line, col := position(c.node.Idx0()); line != 0 {
				requirements = append(requirements, Requirement{Handler: fn.name, Line: line, Column: col})
			}
		}
	}
	slices.SortFunc(diagnostics, func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})
	return diagnostics, requirements
}
