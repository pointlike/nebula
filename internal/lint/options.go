package lint

import (
	"fmt"
	"strings"

	"github.com/grafana/sobek/ast"

	bindings "nebula/internal/binding"
)

// Inspect only plain inline objects. A spread, computed key, accessor or
// custom prototype could change the effective options. nil means unknown.
func properties(expr ast.Expression) map[string]ast.Expression {
	obj, ok := expr.(*ast.ObjectLiteral)
	if !ok {
		return nil
	}
	fields := make(map[string]ast.Expression, len(obj.Value))
	for _, prop := range obj.Value {
		switch p := prop.(type) {
		case *ast.PropertyShort:
			fields[p.Name.Name.String()] = &p.Name
		case *ast.PropertyKeyed:
			key, ok := p.Key.(*ast.StringLiteral)
			if !ok || key.Value == "__proto__" || p.Kind == ast.PropertyKindGet || p.Kind == ast.PropertyKindSet {
				return nil
			}
			fields[key.Value.String()] = p.Value
		default:
			return nil
		}
	}
	return fields
}

func (c call) binding(kind string, report reporter) Requirement {
	args := c.node.ArgumentList
	var r Requirement
	if len(args) > 0 {
		if _, spread := args[0].(*ast.SpreadElement); spread {
			return r
		}
		r.Name = literal(args[0])
	}
	if len(args) == 0 || c.defined(args[0]) && !bindings.ValidName(r.Name) {
		report(c.node.Idx0(), Diagnostic{
			Severity: "error", Code: "NB1007", Message: "Invalid " + kind + " name",
			Hint: "Use 1–64 letters, digits, dots, underscores or hyphens, starting with a letter or digit.",
		})
		return Requirement{}
	}
	if kind == "resource" {
		if len(args) > 1 {
			r.Type = literal(args[1])
		}
		if len(args) < 2 || c.defined(args[1]) && !bindings.ValidType(r.Type) {
			report(c.node.Idx0(), Diagnostic{
				Severity: "error", Code: "NB1007", Message: "Expected a versioned resource type",
				Hint: `Pass the exact granted type as the second argument, e.g. resource("releases", "oci.registry/v1").`,
			})
			return Requirement{}
		}
	}
	if r.Name != "" {
		r.Handler = kind
	}
	return r
}

func (c call) build(name string, report reporter) Requirement {
	r := Requirement{Handler: name}
	var index int
	switch name {
	case "exec", "workspace.snapshot":
		index = 1
	case "workspace", "workspace.exec":
		index = 2
	default:
		return r
	}
	args := c.node.ArgumentList
	for _, arg := range args {
		if _, spread := arg.(*ast.SpreadElement); spread {
			r.Dynamic = true
			return r
		}
	}
	if len(args) <= index {
		return r
	}
	options := c.options(name, args[index], report)
	if name == "exec" || name == "workspace" {
		if env := options["environment"]; env != nil {
			v := c.scope.resolve(env)
			if v.kind == environmentValue {
				r.Environment, r.Bridge = v.name, v.bridge
			} else if c.defined(env) {
				report(env.Idx0(), Diagnostic{
					Severity: "error", Code: "NB1008", Message: "Invalid execution environment",
					Hint: `Pass a value created by environment("name", { image: "..." }) from @nebula/sdk.`,
				})
			}
			r.Dynamic = r.Environment == ""
		} else {
			r.Dynamic = options == nil
		}
	}
	return r
}

func (c call) options(name string, expr ast.Expression, report reporter) map[string]ast.Expression {
	opts := properties(expr)
	if opts == nil {
		return nil
	}
	if raw := opts["bindings"]; raw != nil {
		report(raw.Idx0(), Diagnostic{
			Severity: "error", Code: "NB1007", Message: "Raw bindings are not supported",
			Hint: "Use secretFiles or resourceFiles on exec() or a namespaced handler.",
		})
	}
	if env := opts["environment"]; env != nil && name != "exec" && name != "workspace" && c.defined(env) {
		report(env.Idx0(), Diagnostic{
			Severity: "error", Code: "NB1008", Message: name + "() cannot set an environment",
			Hint: "Set environment on exec() or the enclosing workspace().",
		})
	}
	if strings.HasPrefix(name, "workspace") {
		for _, option := range []string{"secretFiles", "resourceFiles", "recovery"} {
			if value := opts[option]; value != nil && c.defined(value) {
				report(value.Idx0(), Diagnostic{
					Severity: "error", Code: "NB1008", Message: option + " is unavailable in a mutable workspace",
					Hint: "Use a separate exec() outside the workspace for operations that need this option.",
				})
			}
		}
		return opts
	}
	var env map[string]ast.Expression
	if name == "exec" {
		c.checkData([]ast.Expression{opts["argv"], opts["outputs"]}, report)
		env = properties(opts["env"])
		for _, value := range env {
			if c.scope.resolve(value).kind == bindingValue {
				report(value.Idx0(), bindingData)
			}
		}
	}
	secrets, resources := properties(opts["secretFiles"]), properties(opts["resourceFiles"])
	if name == "step" && len(secrets)+len(resources) != 0 {
		handler := literal(c.node.ArgumentList[0])
		if handler != "" && (!strings.Contains(handler, ".") || !bindings.Supports(handler)) {
			report(expr.Idx0(), Diagnostic{
				Severity: "error", Code: "NB1007", Message: "Only namespaced step handlers accept file bindings",
				Hint: "Use exec() from @nebula/sdk/build or a namespaced extension handler.",
			})
		}
	}
	if len(secrets)+len(resources) > bindings.MaxRequests {
		report(expr.Idx0(), Diagnostic{
			Severity: "error", Code: "NB1007", Message: "Too many binding requests",
			Hint: fmt.Sprintf("Use at most %d entries across secretFiles and resourceFiles.", bindings.MaxRequests),
		})
		return opts
	}
	c.fileBindings("secret", secrets, env, nil, report)
	c.fileBindings("resource", resources, env, secrets, report)
	return opts
}

func (c call) defined(expr ast.Expression) bool {
	switch expr.(type) {
	case *ast.ObjectLiteral, *ast.ArrayLiteral, *ast.NullLiteral:
		return true
	}
	return primitive(expr) || c.scope.resolve(expr).kind != unknown
}

var bindingData = Diagnostic{
	Severity: "error", Code: "NB1007", Message: "A binding reference cannot be serialized as data",
	Hint: "Pass it via secretFiles or resourceFiles on exec() or a namespaced handler.",
}

func (c call) fileBindings(kind string, files, env, other map[string]ast.Expression, report reporter) {
	for key, value := range files {
		d := Diagnostic{Severity: "error", Code: "NB1007"}
		switch {
		case bindings.Validate([]bindings.Request{{Env: key, Name: "check"}}) != nil:
			d.Message = fmt.Sprintf("Invalid or reserved %sFiles environment name %q", kind, key)
			d.Hint = "Choose a non-reserved variable name such as TOKEN_FILE."
		case env[key] != nil || other[key] != nil:
			d.Message = fmt.Sprintf("Conflicting environment variable %q", key)
			d.Hint = "Use a different variable for each entry in env, secretFiles and resourceFiles."
		default:
			v := c.scope.resolve(value)
			if v.kind == bindingValue && v.name == kind || !c.defined(value) {
				continue
			}
			d.Message = fmt.Sprintf("%sFiles.%s requires a %s reference", kind, key, kind)
			d.Hint = "Use " + kind + "() from @nebula/sdk to declare the reference."
		}
		report(value.Idx0(), d)
	}
}
