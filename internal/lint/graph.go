package lint

import (
	"path"
	"strings"
)

const packageExports = "node_modules/.exports/"

type graph struct {
	sources map[string]string
	modules map[string]*analysis
}

// AnalyzeSources links only the modules and package exports captured by the
// compiler. Collect all declarations before resolving calls, so cycles and
// the order of the input map don't affect which names are visible.
func AnalyzeSources(sources map[string]string) ([]Diagnostic, map[string][]Requirement) {
	g := graph{sources: sources, modules: make(map[string]*analysis)}
	for name := range sources {
		if !strings.HasPrefix(name, packageExports) && (path.Ext(name) == ".ts" || path.Ext(name) == ".js") {
			g.modules[name] = &analysis{graph: &g, exports: make(map[string]*binding)}
		}
	}
	for name, a := range g.modules {
		a.parse(name, sources[name])
	}
	var diagnostics []Diagnostic
	requirements := make(map[string][]Requirement)
	for name, a := range g.modules {
		ds, rs := a.results(true)
		diagnostics = append(diagnostics, ds...)
		if len(rs) != 0 {
			requirements[name] = rs
		}
	}
	return diagnostics, requirements
}

func (g *graph) imported(from, spec string) *analysis {
	if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
		return g.modules[path.Join(path.Dir(from), spec)]
	}
	// A bare specifier's captured target is relative to the package root,
	// even for a subpath export. Scoped names include the second component.
	target, ok := strings.CutPrefix(g.sources[packageExports+spec], "./")
	if !ok {
		return nil
	}
	name, rest, _ := strings.Cut(spec, "/")
	if strings.HasPrefix(name, "@") {
		base, _, _ := strings.Cut(rest, "/")
		name += "/" + base
	}
	return g.modules["node_modules/"+name+"/"+target]
}
