package lint

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/grafana/sobek/ast"

	"nebula/internal/artifact"
)

type operand struct {
	scope   *scope
	expr    ast.Expression
	awaited bool
}

func (op operand) check(report reporter) {
	v := op.scope.resolve(op.expr)
	switch {
	case !op.awaited && v.kind == taskValue:
		report(op.expr.Idx0(), Diagnostic{
			Severity: "warning", Code: "NB1004",
			Message: "This expression uses the lazy Task, not its result",
			Hint:    "Await the Task before using its value. For a property, use (await task).property.",
		})
	case op.awaited && v.createsTask():
		report(op.expr.Idx0(), Diagnostic{
			Severity: "warning", Code: "NB1004",
			Message: "Awaiting a function does not call it",
			Hint:    "Call the function with its arguments, then await the returned Task.",
		})
	case op.awaited && v.kind == taskArray:
		report(op.expr.Idx0(), Diagnostic{
			Severity: "warning", Code: "NB1004",
			Message: "Awaiting an array does not run its Tasks",
			Hint:    "Use await all([...]) or await settled([...]) from @nebula/sdk.",
		})
	}
}

func (c call) check(fn symbol, report reporter) Requirement {
	args := c.node.ArgumentList
	discarded := c.result != nil && !c.result.used
	switch fn.kind {
	case bindingFactory:
		return c.binding(fn.name, report)
	case stepFactory:
		if len(args) > 1 {
			c.options(fn.name, args[1], report)
		}
	case arrayMap:
		c.checkCallback(0, "Array.prototype.map() passes the item, index and array", report)
	case collectionFunc:
		c.checkCallback(2, fn.name+"() passes the item and index", report)
		if discarded {
			report(c.node.Idx0(), Diagnostic{
				Severity: "warning", Code: "NB1006",
				Message: "Unjoined " + fn.name + "() may outlive the pipeline",
				Hint:    "Await or return its Promise to wait for the results and handle failures.",
			})
		}
	case promiseJoin:
		if len(args) != 0 && c.scope.resolve(args[0]).kind == taskArray {
			hint := "Use all() from @nebula/sdk to wait for every branch before returning or throwing."
			switch fn.name {
			case "allSettled":
				hint = "Use settled() from @nebula/sdk for a recorded join with passed/failed outcomes."
			case "race", "any":
				hint = "Keep the race if intentional. Use all() or settled() if later work depends on every branch."
			}
			report(c.node.Idx0(), Diagnostic{
				Severity: "warning", Code: "NB1009",
				Message: "Promise." + fn.name + "() does not record a Task join for selective reruns",
				Hint:    hint,
			})
		}
	case taskValue:
		report(c.node.Idx0(), Diagnostic{
			Severity: "error", Code: "NB1005", Message: "A Task is not callable",
			Hint: "Await the Task directly. To create another Task, call the original function.",
		})
	case builtinTask, buildFunc:
		if !c.validArguments(fn.name, report) {
			return Requirement{}
		}
	case taskFunc:
		if fn.name != "" { // A step has a JSON boundary; a nested pipeline does not.
			c.checkData(args, report)
		}
	}

	if discarded && fn.createsTask() {
		report(c.node.Idx0(), Diagnostic{
			Severity: "warning", Code: "NB1001",
			Message: "Discarded lazy Task will never run",
			Hint:    "Use await, return it, or pass it to a step, pipeline, child(), all(), or settled().",
		})
	}
	if fn.kind == buildFunc {
		return c.build(fn.name, report)
	}
	if fn.kind == taskFunc {
		return Requirement{Handler: fn.name}
	}
	return Requirement{}
}

func (c call) checkCallback(index int, message string, report reporter) {
	args := c.node.ArgumentList
	if len(args) <= index {
		return
	}
	for _, arg := range args[:index] {
		if _, spread := arg.(*ast.SpreadElement); spread {
			return
		}
	}
	callback := args[index]
	if !c.scope.resolve(callback).unary {
		return
	}
	name := "fn"
	switch n := callback.(type) {
	case *ast.Identifier:
		name = n.Name.String()
	case *ast.DotExpression:
		if ns, ok := n.Left.(*ast.Identifier); ok {
			name = ns.Name.String() + "." + n.Identifier.Name.String()
		}
	}
	item := "item"
	if name == item || strings.HasPrefix(name, "item.") {
		item = "value"
	}
	report(callback.Idx0(), Diagnostic{
		Severity: "warning", Code: "NB1010",
		Message: message + " to a step that expects one argument",
		Hint:    fmt.Sprintf("Forward just the item with an explicit callback, e.g. %s => %s(%s).", item, name, item),
	})
}

func (c call) validArguments(name string, report reporter) bool {
	args := c.node.ArgumentList
	for _, arg := range args {
		if _, spread := arg.(*ast.SpreadElement); spread {
			return true
		}
	}
	var first symbol
	if len(args) > 0 {
		first = c.scope.resolve(args[0])
	}
	var message, hint string
	switch name {
	case "snapshot":
		if len(args) != 1 || c.defined(args[0]) && !artifact.ValidSnapshotPath(literal(args[0])) {
			message = "snapshot(path) expects one clean relative directory path as a string"
			hint = `Use snapshot("src/lib") for a subdirectory or snapshot(".") for the entire --allow-read root.`
		}
	case "child":
		if len(args) == 0 || first.kind == taskValue || first.createsTask() && (first.kind != taskFunc || first.name != "") {
			message = "child() expects a pipeline declaration as its first argument"
			hint = "Use child(build, input), not child(build(input))."
		} else {
			c.checkData(args[1:], report)
		}
	case "all", "settled":
		if len(args) != 1 || first.kind == taskValue || first.createsTask() || primitive(args[0]) {
			message = name + "() expects one array or object of Tasks"
			hint = "Pass the Tasks together, e.g. " + name + "([a(), b()]) or " + name + "({a: a(), b: b()})."
			break
		}
		items := maps.Values(properties(args[0]))
		if array, ok := args[0].(*ast.ArrayLiteral); ok {
			items = slices.Values(array.Value)
		}
		for item := range items {
			if c.scope.resolve(item).createsTask() {
				message = name + "() received a function instead of a Task"
				hint = "Call each function to create a Task."
				break
			}
		}
	case "sleep":
		if first.kind == taskValue {
			message = "sleep() cannot use a lazy Task as a duration"
			hint = "Await the duration first, e.g. await sleep(await delay())."
		}
	}
	if message == "" {
		return true
	}
	report(c.node.Idx0(), Diagnostic{Severity: "error", Code: "NB1005", Message: message, Hint: hint})
	return false
}

// Only direct Task arguments are resolved before serialization. Do not
// follow mutable objects or assume that an arbitrary function serializes.
func (c call) checkData(args []ast.Expression, report reporter) {
	check := func(e ast.Expression, nested bool) {
		switch c.scope.resolve(e).kind {
		case bindingValue:
			report(e.Idx0(), bindingData)
		case taskValue:
			if nested {
				report(e.Idx0(), Diagnostic{
					Severity: "warning", Code: "NB1004",
					Message: "A Task nested in JSON input will not resolve automatically",
					Hint:    "Await it before constructing the input or pass it as a direct argument.",
				})
			}
		}
	}
	for _, arg := range args {
		switch v := arg.(type) {
		case *ast.ObjectLiteral:
			for _, value := range properties(v) {
				check(value, true)
			}
		case *ast.ArrayLiteral:
			for _, item := range v.Value {
				check(item, true)
			}
		default:
			check(arg, false)
		}
	}
}
