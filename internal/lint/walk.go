package lint

import (
	"cmp"

	"github.com/grafana/sobek/ast"
	"github.com/grafana/sobek/token"
)

func (s *scope) statements(list []ast.Statement) {
	for _, stmt := range list {
		s.visit(stmt)
	}
}

func (s *scope) exportLocal(id *ast.Identifier, name string) {
	s.uses = append(s.uses, use{scope: s, id: id})
	if s.exports != nil {
		// An export list may precede the declaration.
		s.exports[name] = s.declare(id.Name.String())
	}
}

func (s *scope) export(d *ast.ExportDeclaration) {
	switch {
	case d.NamedExports != nil:
		var from symbol
		if d.FromClause != nil {
			from = s.namespace(d.FromClause)
		}
		for _, spec := range d.NamedExports.ExportsList {
			key := spec.IdentifierName.String()
			name := cmp.Or(spec.Alias.String(), key)
			if d.FromClause == nil {
				s.exportLocal(&ast.Identifier{Name: spec.IdentifierName}, name)
			} else if s.exports != nil {
				s.exports[name] = &binding{symbol: from, key: key}
			}
		}
	case d.ExportFromClause != nil && d.ExportFromClause.Alias != "" && s.exports != nil:
		s.exports[d.ExportFromClause.Alias.String()] = &binding{symbol: s.namespace(d.FromClause)}
	case d.AssignExpression != nil:
		s.visit(d.AssignExpression)
		if s.exports != nil {
			s.exports["default"] = &binding{scope: s, init: d.AssignExpression}
		}
	case d.HoistableDeclaration != nil:
		s.visit(d.HoistableDeclaration.FunctionDeclaration)
	case d.ClassDeclaration != nil:
		s.visit(d.ClassDeclaration)
	case d.Variable != nil || d.LexicalDeclaration != nil:
		var list []*ast.Binding
		if d.Variable != nil {
			s.visit(d.Variable)
			list = d.Variable.List
		} else {
			s.visit(d.LexicalDeclaration)
			list = d.LexicalDeclaration.List
		}
		for _, decl := range list {
			if id, ok := decl.Target.(*ast.Identifier); ok {
				s.exportLocal(id, id.Name.String())
			}
		}
	}
}

func (s *scope) declarations(list []*ast.Binding, kind token.Token) {
	target := s
	if kind == token.VAR {
		target = s.function
	}
	for _, decl := range list {
		var init ast.Expression
		if kind == token.CONST {
			init = decl.Initializer
		}
		b := target.bind(decl.Target, init)
		if _, array := decl.Target.(*ast.ArrayPattern); array {
			s.value(decl.Initializer)
			continue
		}
		if pattern, ok := decl.Target.(*ast.ObjectPattern); ok && readsResult(pattern) {
			s.value(decl.Initializer)
			continue
		}
		s.walk(decl.Initializer, b)
	}
}

// Binding names and noncomputed keys aren't reads. Defaults and computed
// keys, however, can contain arbitrary expressions.
func (s *scope) bind(target ast.Expression, init ast.Expression) *binding {
	switch n := target.(type) {
	case *ast.Identifier:
		b := s.declare(n.Name.String())
		b.init = init
		return b
	case *ast.AssignExpression:
		s.bind(n.Left, nil)
		s.visit(n.Right)
	case *ast.ArrayPattern:
		for _, elem := range n.Elements {
			s.bind(elem, nil)
		}
		s.bind(n.Rest, nil)
	case *ast.ObjectPattern:
		for _, prop := range n.Properties {
			switch p := prop.(type) {
			case *ast.PropertyShort:
				b := s.bind(&p.Name, init)
				b.key = p.Name.Name.String()
				s.visit(p.Initializer)
			case *ast.PropertyKeyed:
				if p.Computed {
					s.visit(p.Key)
				}
				b := s.bind(p.Value, nil)
				if key := literal(p.Key); b != nil && key != "" {
					b.init, b.key = init, key
				}
			}
		}
		s.bind(n.Rest, nil)
	}
	return nil
}

func (s *scope) body(expr ast.Expression, name *ast.Identifier, args *ast.ParameterList, body ast.Node) {
	fn := s.child()
	fn.function = fn
	if name != nil {
		fn.declare(name.Name.String())
	}
	for i, arg := range args.List {
		b := fn.bind(arg.Target, nil)
		if i == 0 && b != nil {
			s.firstParam[expr] = b
		}
		fn.visit(arg.Initializer)
	}
	fn.bind(args.Rest, nil)
	fn.visit(body)
}

func (s *scope) visit(node ast.Node) {
	s.walk(node, nil)
}

// Record only operands that can resolve to a Task. Ordinary arguments and
// return values may intentionally forward a lazy handle without awaiting it.
func (s *scope) value(expr ast.Expression) {
	switch expr.(type) {
	case *ast.Identifier, *ast.CallExpression, *ast.Optional, *ast.OptionalChain:
		s.operands = append(s.operands, operand{scope: s, expr: expr})
	}
	s.visit(expr)
}

func readsResult(pattern *ast.ObjectPattern) bool {
	for _, prop := range pattern.Properties {
		switch p := prop.(type) {
		case *ast.PropertyShort:
			if p.Name.Name != "then" {
				return true
			}
		case *ast.PropertyKeyed:
			if key := literal(p.Key); key != "" && key != "then" {
				return true
			}
		}
	}
	return false
}

// Pass a result destination through expressions whose value is forwarded.
// In particular, arrow expression bodies return their value, and only the
// last item in a comma expression can be consumed by its parent.
func (s *scope) walk(node ast.Node, result *binding) {
	switch n := node.(type) {
	case *ast.CallExpression:
		s.calls = append(s.calls, call{s, n, result})
		s.visit(n.Callee)
		for _, arg := range n.ArgumentList {
			s.visit(arg)
		}
	case *ast.ConditionalExpression:
		s.value(n.Test)
		s.walk(n.Consequent, result)
		s.walk(n.Alternate, result)
	case *ast.BinaryExpression:
		switch n.Operator {
		case token.LOGICAL_AND, token.LOGICAL_OR:
			s.value(n.Left)
			s.walk(n.Right, result)
		case token.COALESCE:
			s.visit(n.Left)
			s.walk(n.Right, result)
		case token.EQUAL, token.NOT_EQUAL, token.STRICT_EQUAL, token.STRICT_NOT_EQUAL:
			// Identity comparisons between shared handles are meaningful.
			if primitive(n.Left) || primitive(n.Right) {
				s.value(n.Left)
				s.value(n.Right)
			} else {
				s.visit(n.Left)
				s.visit(n.Right)
			}
		case token.IN, token.INSTANCEOF:
			s.visit(n.Left)
			s.visit(n.Right)
		default:
			s.value(n.Left)
			s.value(n.Right)
		}
	case *ast.SequenceExpression:
		for i, item := range n.Sequence {
			if i == len(n.Sequence)-1 {
				s.walk(item, result)
			} else {
				s.walk(item, &s.discarded)
			}
		}
	case *ast.OptionalChain:
		s.walk(n.Expression, result)
	case *ast.ImportDeclaration:
		s.imports(n)
	case *ast.ExportDeclaration:
		s.export(n)
	case *ast.BlockStatement:
		s.child().statements(n.List)
	case *ast.LexicalDeclaration:
		s.declarations(n.List, n.Token)
	case *ast.VariableStatement:
		s.declarations(n.List, token.VAR)
	case *ast.FunctionDeclaration:
		s.declare(n.Function.Name.Name.String())
		s.visit(n.Function)
	case *ast.ClassDeclaration:
		if n.Class.Name != nil {
			s.declare(n.Class.Name.Name.String())
		}
		s.visit(n.Class)
	case *ast.ExpressionStatement:
		s.walk(n.Expression, &s.discarded)
	case *ast.ReturnStatement:
		s.visit(n.Argument)
	case *ast.ThrowStatement:
		s.visit(n.Argument)
	case *ast.IfStatement:
		s.value(n.Test)
		s.visit(n.Consequent)
		s.visit(n.Alternate)
	case *ast.SwitchStatement:
		s.visit(n.Discriminant)
		block := s.child()
		for _, c := range n.Body {
			block.visit(c.Test)
			block.statements(c.Consequent)
		}
	case *ast.TryStatement:
		s.visit(n.Body)
		if c := n.Catch; c != nil {
			block := s.child()
			block.bind(c.Parameter, nil)
			block.visit(c.Body)
		}
		if n.Finally != nil {
			s.visit(n.Finally)
		}
	case *ast.LabelledStatement:
		s.visit(n.Statement)
	case *ast.WhileStatement:
		s.value(n.Test)
		s.visit(n.Body)
	case *ast.DoWhileStatement:
		s.visit(n.Body)
		s.value(n.Test)
	case *ast.ForStatement:
		block := s.child()
		block.visit(n.Initializer)
		block.value(n.Test)
		block.walk(n.Update, &s.discarded)
		block.visit(n.Body)
	case *ast.ForInStatement:
		s.loop(n.Into, n.Source, n.Body)
	case *ast.ForOfStatement:
		s.loop(n.Into, n.Source, n.Body)
	case *ast.ForLoopInitializerExpression:
		s.walk(n.Expression, &s.discarded)
	case *ast.ForLoopInitializerLexicalDecl:
		s.visit(&n.LexicalDeclaration)
	case *ast.ForLoopInitializerVarDeclList:
		s.declarations(n.List, token.VAR)
	case *ast.ForDeclaration:
		s.bind(n.Target, nil)
	case *ast.ForIntoVar:
		s.function.bind(n.Binding.Target, nil)
	case *ast.ForIntoExpression:
		s.visit(n.Expression)

	case *ast.FunctionLiteral:
		s.body(n, n.Name, n.ParameterList, n.Body)
	case *ast.ArrowFunctionLiteral:
		s.body(n, nil, n.ParameterList, n.Body)
	case *ast.ExpressionBody:
		s.visit(n.Expression)
	case *ast.ClassLiteral:
		block := s.child()
		if n.Name != nil {
			block.declare(n.Name.Name.String())
		}
		block.visit(n.SuperClass)
		for _, el := range n.Body {
			block.visit(el)
		}
	case *ast.FieldDefinition:
		if n.Computed {
			s.visit(n.Key)
		}
		s.visit(n.Initializer)
	case *ast.MethodDefinition:
		if n.Computed {
			s.visit(n.Key)
		}
		s.visit(n.Body)
	case *ast.ClassStaticBlock:
		block := s.child()
		block.function = block
		block.visit(n.Block)
	case *ast.Identifier:
		ignored := result == &s.discarded || result != nil && result.init == n
		s.uses = append(s.uses, use{scope: s, id: n, global: n.Name.String(), ignored: ignored})
	case *ast.DotExpression, *ast.BracketExpression:
		s.reference(node.(ast.Expression), false)
	case *ast.PrivateDotExpression:
		s.visit(n.Left)
	case *ast.Optional:
		// An absent property can be probed with ?. but a bare unbound
		// identifier (e.g. fetch?.()) still raises ReferenceError.
		_, bare := n.Expression.(*ast.Identifier)
		s.reference(n.Expression, !bare)
	case *ast.NewExpression:
		s.visit(n.Callee)
		for _, arg := range n.ArgumentList {
			s.visit(arg)
		}
	case *ast.AwaitExpression:
		s.operands = append(s.operands, operand{scope: s, expr: n.Argument, awaited: true})
		s.visit(n.Argument)
	case *ast.YieldExpression:
		s.visit(n.Argument)
	case *ast.AssignExpression:
		s.visit(n.Left)
		s.visit(n.Right)
	case *ast.UnaryExpression:
		switch n.Operator {
		case token.VOID:
			s.walk(n.Operand, &s.discarded)
		case token.TYPEOF:
			s.reference(n.Operand, true)
		case token.NOT, token.BITWISE_NOT, token.PLUS, token.MINUS:
			s.value(n.Operand)
		default:
			s.visit(n.Operand)
		}
	case *ast.ArrayLiteral:
		for _, item := range n.Value {
			s.walk(item, result)
		}
	case *ast.ArrayPattern:
		for _, item := range n.Elements {
			s.visit(item)
		}
		s.visit(n.Rest)
	case *ast.ObjectPattern:
		for _, prop := range n.Properties {
			s.visit(prop)
		}
		s.visit(n.Rest)
	case *ast.ObjectLiteral:
		for _, prop := range n.Value {
			s.walk(prop, result)
		}
	case *ast.PropertyShort:
		s.visit(&n.Name)
		s.visit(n.Initializer)
	case *ast.PropertyKeyed:
		if n.Computed {
			s.visit(n.Key)
		}
		s.walk(n.Value, result)
	case *ast.SpreadElement:
		s.visit(n.Expression)
	case *ast.TemplateLiteral:
		s.visit(n.Tag)
		for _, expr := range n.Expressions {
			if n.Tag == nil {
				s.value(expr)
			} else {
				s.visit(expr)
			}
		}
	}
}

func (s *scope) loop(into ast.ForInto, source ast.Expression, body ast.Statement) {
	block := s.child()
	block.visit(into)
	block.value(source)
	block.visit(body)
}

func (s *scope) reference(e ast.Expression, probe bool) {
	var id *ast.Identifier
	var global string
	switch n := e.(type) {
	case *ast.Identifier:
		id, global = n, n.Name.String()
	case *ast.DotExpression:
		key := n.Identifier.Name.String()
		id, global = globalMember(n.Left, key)
		if id == nil {
			s.receiver(n.Left, key)
		}
	case *ast.BracketExpression:
		key := literal(n.Member)
		if index, ok := n.Member.(*ast.NumberLiteral); ok {
			key = index.Literal
		}
		id, global = globalMember(n.Left, key)
		if id == nil {
			s.receiver(n.Left, key)
		}
		s.visit(n.Member)
	default:
		s.visit(e)
	}
	if id != nil {
		if probe {
			global = ""
		}
		s.uses = append(s.uses, use{scope: s, id: id, global: global})
	}
}

func (s *scope) receiver(left ast.Expression, key string) {
	switch key {
	case "", "then", "constructor", "toString", "valueOf", "hasOwnProperty":
		s.visit(left)
	default:
		s.value(left)
	}
}

func primitive(expr ast.Expression) bool {
	switch expr.(type) {
	case *ast.StringLiteral, *ast.NumberLiteral, *ast.BooleanLiteral:
		return true
	}
	return false
}

func globalMember(left ast.Expression, key string) (*ast.Identifier, string) {
	if id, ok := left.(*ast.Identifier); ok {
		if id.Name == "globalThis" {
			return id, key
		}
		if id.Name == "Math" && key == "random" {
			return id, "Math.random"
		}
	}
	if dot, ok := left.(*ast.DotExpression); ok && dot.Identifier.Name == "Math" && key == "random" {
		if id, ok := dot.Left.(*ast.Identifier); ok && id.Name == "globalThis" {
			return id, "Math.random"
		}
	}
	return nil, ""
}
