// Package lint checks captured orchestration source without filesystem access or execution.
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
	Environment  string // literal environment name for exec or workspace
	Bridge       bool   // requests bridge networking
	Dynamic      bool   // cannot determine host vs container statically
}

func Analyze(filename, source string) []Diagnostic {
	d, _ := analyze(filename, source, false)
	return d
}

func Requirements(filename, source string) []Requirement {
	_, r := AnalyzeWithRequirements(filename, source)
	return r
}

// AnalyzeWithRequirements shares parsing and name resolution between checks.
// The compiler owns syntax and import errors.
func AnalyzeWithRequirements(filename, source string) ([]Diagnostic, []Requirement) {
	return analyze(filename, source, true)
}

func analyze(filename, source string, withRequirements bool) ([]Diagnostic, []Requirement) {
	var a analysis
	a.parse(filename, source)
	return a.results(withRequirements)
}

func (a *analysis) parse(filename, source string) {
	loader := api.LoaderTS
	if filepath.Ext(filename) == ".js" {
		loader = api.LoaderJS
	}
	// Override any input source map without rewriting strings or positions.
	// As in the compiler, esbuild uses the last directive.
	if strings.Contains(source, "sourceMappingURL=") {
		source += "\n//# sourceMappingURL=nebula:ignored"
	}
	// Preserve export declarations. Converting to ESM would lower a default
	// expression to a mutable var, losing its identity as an immutable alias.
	js := api.Transform(source, api.TransformOptions{
		Loader: loader, Sourcefile: filename,
		TsconfigRaw: `{"compilerOptions":{"verbatimModuleSyntax":true}}`,
		Sourcemap:   api.SourceMapExternal, SourcesContent: api.SourcesContentExclude,
		Charset: api.CharsetASCII,
	})
	if len(js.Errors) != 0 {
		return
	}
	program, err := parser.ParseFile(nil, filename, js.Code, 0, parser.IsModule, parser.WithDisableSourceMaps)
	if err != nil {
		return
	}
	a.filename, a.position = filename, positions(program.File, js.Map)
	a.firstParam = make(map[ast.Expression]*binding)
	root := &scope{analysis: a}
	root.function = root
	root.statements(program.Body)
	// Mark uses before resolving any imports. Resolution caches immutable
	// aliases and would otherwise lose the links that forward demand.
	for _, u := range a.uses {
		if b := u.scope.lookup(u.id.Name.String()); b != nil {
			if !u.ignored {
				b.markUsed()
			}
		} else if d := globalDiagnostic(u.global); d.Code != "" {
			a.report(u.id.Idx, d)
		}
	}
	a.uses = nil
}

type analysis struct {
	graph       *graph
	exports     map[string]*binding
	filename    string
	position    func(file.Idx) (int, int)
	diagnostics []Diagnostic
	uses        []use
	calls       []call
	operands    []operand
	firstParam  map[ast.Expression]*binding
	discarded   binding
}

type use struct {
	scope   *scope
	id      *ast.Identifier
	global  string // name to check if unbound; empty for a typeof probe
	ignored bool   // bare discard or a const alias, which forwards demand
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

type reporter func(file.Idx, Diagnostic)

func (a *analysis) report(idx file.Idx, d Diagnostic) {
	d.File = a.filename
	d.Line, d.Column = a.position(idx)
	if d.Line != 0 {
		a.diagnostics = append(a.diagnostics, d)
	}
}

func (a *analysis) results(withRequirements bool) ([]Diagnostic, []Requirement) {
	var requirements []Requirement
	for _, c := range a.calls {
		fn := c.scope.resolve(c.node.Callee)
		// Calls precede their arguments in the walk, so the callback's
		// parameter is known before resolving calls inside its body.
		if fn.kind == buildFunc && fn.name == "workspace" && len(c.node.ArgumentList) > 1 {
			if b := a.firstParam[c.node.ArgumentList[1]]; b != nil {
				b.symbol = symbol{kind: workspaceHandle}
			}
		}
		r := c.check(fn, a.report)
		if withRequirements && r.Handler != "" {
			r.Line, r.Column = a.position(c.node.Idx0())
			if r.Line != 0 {
				requirements = append(requirements, r)
			}
		}
	}
	for _, op := range a.operands {
		op.check(a.report)
	}
	slices.SortFunc(a.diagnostics, func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})
	return a.diagnostics, requirements
}
