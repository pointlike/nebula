package lint

import (
	"cmp"

	"github.com/grafana/sobek/ast"
)

type kind uint8

const (
	unknown kind = iota
	namespace
	stepFactory
	bindingFactory
	bindingValue
	environmentFactory
	environmentValue
	taskFactory
	taskFunc // a declared step, pipeline or signal, or a built-in step
	builtinTask
	buildFunc
	workspaceHandle
	taskValue
	collectionFunc // map and mapSettled return eager Promises
	taskArray      // array literal with at least one known Task
	globalObject
	nativePromise
	promiseJoin
)

// Only an SDK import can introduce a Task. Keep SDK combinators distinct
// from native Promise methods and user steps with the same handler name.
type symbol struct {
	name   string
	kind   kind
	bridge bool // environment() with an explicit request for bridge networking
}

func (v symbol) createsTask() bool {
	return v.kind == taskFunc || v.kind == builtinTask || v.kind == buildFunc
}

func (v symbol) member(key string) symbol {
	if v.kind == globalObject && key == "Promise" {
		return symbol{kind: nativePromise}
	}
	if v.kind == nativePromise {
		switch key {
		case "all", "allSettled", "race", "any":
			return symbol{kind: promiseJoin, name: key}
		}
	}
	if v.kind == workspaceHandle && (key == "exec" || key == "snapshot") {
		return symbol{kind: buildFunc, name: "workspace." + key}
	}
	if v.kind != namespace {
		return symbol{}
	}
	switch v.name {
	case "@nebula/sdk":
		switch key {
		case "step", "extension":
			return symbol{kind: stepFactory, name: key}
		case "secret", "resource":
			return symbol{kind: bindingFactory, name: key}
		case "environment":
			return symbol{kind: environmentFactory}
		case "pipeline":
			return symbol{kind: taskFactory}
		case "sleep", "child", "all", "settled":
			return symbol{kind: builtinTask, name: key}
		case "map", "mapSettled":
			return symbol{kind: collectionFunc, name: key}
		}
	case "@nebula/sdk/events":
		if key == "signal" {
			return symbol{kind: taskFactory}
		}
	case "@nebula/sdk/steps":
		switch key {
		case "readText", "sha256", "lineCount", "log":
			return symbol{kind: taskFunc, name: key}
		}
	case "@nebula/sdk/build":
		switch key {
		case "snapshot", "exec", "workspace":
			return symbol{kind: buildFunc, name: key}
		}
	}
	return symbol{}
}

type scope struct {
	*analysis
	parent, function *scope
	names            map[string]*binding
}

type binding struct {
	used bool
	symbol
	// Only follow immutable aliases. Resolve once, in the declaring scope.
	scope *scope
	init  ast.Expression
	key   string
}

// A const alias forwards demand; declaring it alone does not consume a
// Task. Follow each link at most once, before resolve caches its symbol.
func (b *binding) markUsed() {
	for b != nil && !b.used {
		b.used = true
		id, alias := b.init.(*ast.Identifier)
		if !alias {
			return
		}
		b = b.scope.lookup(id.Name.String())
	}
}

func (s *scope) child() *scope {
	return &scope{analysis: s.analysis, parent: s, function: s.function}
}

func (s *scope) declare(name string) *binding {
	if s.names == nil {
		s.names = make(map[string]*binding)
	}
	if b := s.names[name]; b != nil {
		return b
	}
	b := &binding{scope: s}
	s.names[name] = b
	return b
}

func (s *scope) lookup(name string) *binding {
	for ; s != nil; s = s.parent {
		if b := s.names[name]; b != nil {
			return b
		}
	}
	return nil
}

func (s *scope) imports(d *ast.ImportDeclaration) {
	clause := d.ImportClause
	if clause == nil || d.FromClause == nil {
		return
	}
	module := symbol{kind: namespace, name: d.FromClause.ModuleSpecifier.String()}
	if id := clause.ImportedDefaultBinding; id != nil {
		s.declare(id.Name.String())
	}
	if ns := clause.NameSpaceImport; ns != nil {
		s.declare(ns.ImportedBinding.String()).symbol = module
	}
	if names := clause.NamedImports; names != nil {
		for _, spec := range names.ImportsList {
			key := spec.IdentifierName.String()
			s.declare(cmp.Or(spec.Alias.String(), key)).symbol = module.member(key)
		}
	}
}

func (s *scope) resolve(e ast.Expression) symbol {
	switch n := e.(type) {
	case *ast.Identifier:
		if b := s.lookup(n.Name.String()); b != nil {
			if init := b.init; init != nil {
				b.init = nil // break cycles
				b.symbol = b.scope.resolve(init)
				if b.key != "" {
					b.symbol = b.symbol.member(b.key)
				}
			}
			return b.symbol
		}
		switch n.Name {
		case "globalThis":
			return symbol{kind: globalObject}
		case "Promise":
			return symbol{kind: nativePromise}
		}
	case *ast.ArrayLiteral:
		for _, item := range n.Value {
			if spread, ok := item.(*ast.SpreadElement); ok {
				if s.resolve(spread.Expression).kind == taskArray {
					return symbol{kind: taskArray}
				}
			} else if s.resolve(item).kind == taskValue {
				return symbol{kind: taskArray}
			}
		}
	case *ast.DotExpression:
		return s.resolve(n.Left).member(n.Identifier.Name.String())
	case *ast.BracketExpression:
		return s.resolve(n.Left).member(literal(n.Member))
	case *ast.Optional:
		return s.resolve(n.Expression)
	case *ast.OptionalChain:
		return s.resolve(n.Expression)
	case *ast.CallExpression:
		fn := s.resolve(n.Callee)
		if fn.createsTask() {
			return symbol{kind: taskValue}
		}
		switch fn.kind {
		case stepFactory:
			if len(n.ArgumentList) > 0 {
				return symbol{kind: taskFunc, name: literal(n.ArgumentList[0])}
			}
		case taskFactory:
			return symbol{kind: taskFunc}
		case bindingFactory:
			return symbol{kind: bindingValue, name: fn.name}
		case environmentFactory:
			if len(n.ArgumentList) >= 2 {
				options := properties(n.ArgumentList[1])
				return symbol{kind: environmentValue, name: literal(n.ArgumentList[0]), bridge: literal(options["network"]) == "bridge"}
			}
		}
	}
	return symbol{}
}

func literal(e ast.Expression) string {
	if str, ok := e.(*ast.StringLiteral); ok {
		return str.Value.String()
	}
	return ""
}

func globalDiagnostic(name string) Diagnostic {
	code := "NB1003"
	var hint string
	switch name {
	case "Date", "Math.random":
		code = "NB1002"
		hint = "Pass the value as input or obtain it from a step so replay uses the recorded result."
	case "setTimeout", "setInterval", "clearTimeout", "clearInterval", "setImmediate", "clearImmediate":
		hint = `Use await sleep("1s") from @nebula/sdk for a durable delay.`
	case "console":
		hint = "Use await log(message) from @nebula/sdk/steps."
	case "fetch", "WebSocket", "XMLHttpRequest":
		hint = "Perform network I/O in a registered step and await its result."
	case "process", "global", "Buffer", "require", "module", "exports", "__dirname", "__filename":
		hint = "Node.js APIs are unavailable. Pass data as input or move host access into a step."
	case "crypto", "performance", "queueMicrotask", "TextEncoder", "TextDecoder", "window", "document", "navigator":
		hint = "Pass the value as input or move host access into a step."
	default:
		return Diagnostic{}
	}
	return Diagnostic{Severity: "error", Code: code, Message: name + " is unavailable in orchestration", Hint: hint}
}
