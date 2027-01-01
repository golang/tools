// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"slices"

	"golang.org/x/tools/go/callgraph/rta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
	"golang.org/x/tools/internal/typeparams"
	"golang.org/x/tools/internal/typesinternal"
)

// A declaration is a type, constant, or struct field that deadcode may report.
type declaration struct {
	obj  types.Object
	kind string // e.g. "unreferenced field"
	name string // e.g. "Point.X"
}

// deadDeclarations finds unused declarations in packages matching filter.
// It inspects the syntax of reachable functions because SSA may fold
// away the only use of a type or constant, as in len(MyString("")).
func deadDeclarations(initial []*packages.Package, res *rta.Result, filter *regexp.Regexp) []declaration {
	a := declAnalysis{
		selfUpdates: make(map[token.Pos]bool),
		arguments:   make(map[*types.TypeParam][]types.Type),
		live:        make(map[token.Pos]bool),
		fieldLinks:  make(map[token.Pos][]token.Pos),
		linked:      make(map[[2]*types.Struct]bool),
		seen:        make(map[types.Type]bool),
		inits:       make(map[types.Object]func()),
		bodies:      make(map[ast.Node]bool),
	}

	// The syntax of a generic function is shared by all its instances.
	// Collect their type arguments first so that a use of T, even in a
	// folded expression such as len(T("")), accounts for all of them.
	for fn := range res.Reachable {
		params := fn.TypeParams()
		for i, arg := range fn.TypeArgs() {
			param := params.At(i)
			a.arguments[param] = append(a.arguments[param], arg)

			// A field used in T{...} is used in each instantiation.
			// The converse would conflate distinct type arguments.
			a.linkFields(param, arg)
		}
	}

	livePackages := make(map[*types.Package]bool)
	for fn := range res.Reachable {
		if syntax := fn.Syntax(); syntax != nil {
			a.bodies[syntax] = true
		}
		if fn.Pkg != nil && fn.Name() == "init" {
			livePackages[fn.Pkg.Pkg] = true
		}
		a.visitSSA(fn)
	}

	// Index each package before visiting its reachable code. Visit
	// dependencies first so we can follow references across packages.
	var candidates []declaration
	for p := range packages.Postorder(initial) {
		decls := a.declarations(p)
		if filter.MatchString(p.PkgPath) {
			candidates = append(candidates, decls...)
		}
		for _, file := range p.Syntax {
			for _, decl := range file.Decls {
				gen, _ := decl.(*ast.GenDecl)
				initVar := gen != nil && gen.Tok == token.VAR && livePackages[p.Types]
				if a.bodies[decl] || initVar {
					a.walk(p.TypesInfo, decl)
				}
			}
		}
	}

	// A conversion may connect two fields after we have visited a use
	// of one of them. Propagate uses once all links are known.
	for pos := range a.fieldLinks {
		if a.live[pos] {
			a.visitFields(pos)
		}
	}

	return a.unused(initial[0].Fset, candidates)
}

// unused returns the declarations unused in every package variant.
// Physical positions identify the same declaration across parses of a file.
func (a *declAnalysis) unused(fset *token.FileSet, candidates []declaration) []declaration {
	used := make(map[token.Position]bool)
	for _, d := range candidates {
		if pos := d.obj.Pos(); a.live[pos] {
			used[fset.PositionFor(pos, false)] = true
		}
	}
	dead := candidates[:0]
	for _, d := range candidates {
		key := fset.PositionFor(d.obj.Pos(), false)
		if d.obj.Name() == "_" || used[key] {
			continue
		}
		used[key] = true
		dead = append(dead, d)
	}

	slices.SortFunc(dead, func(x, y declaration) int {
		return comparePos(fset, x.obj.Pos(), y.obj.Pos())
	})
	return dead
}

// A declAnalysis tracks the declarations used by reachable code.
// It identifies declarations by position because different instantiations
// of a generic type may have distinct objects for the same field.
type declAnalysis struct {
	live        map[token.Pos]bool // positions of used declarations
	bodies      map[ast.Node]bool  // reachable function declarations and literals
	selfUpdates map[token.Pos]bool // field selections used only in self-updates
	arguments   map[*types.TypeParam][]types.Type
	seen        map[types.Type]bool     // types already visited by markValue
	inits       map[types.Object]func() // unvisited constant initializers and type declarations

	anonymous  typeutil.Map              // unnamed struct type -> previous occurrence
	fieldLinks map[token.Pos][]token.Pos // fields implied by a use of this field
	linked     map[[2]*types.Struct]bool // struct pairs visited by linkFields
}

// visitSSA records concrete types and implicit field uses that may not
// appear in the syntax of fn.
func (a *declAnalysis) visitSSA(fn *ssa.Function) {
	if recv := fn.Signature.Recv(); recv != nil {
		a.markValue(recv.Type())
	}
	a.markValue(fn.Signature.Params())
	a.markValue(fn.Signature.Results())
	updates := selfUpdates(fn)
	for _, block := range fn.Blocks {
		for _, instr := range block.Instrs {
			switch instr := instr.(type) {
			case *ssa.ChangeType:
				a.shareFields(instr.X.Type(), instr.Type())
			case *ssa.Field:
				a.field(instr.X.Type(), instr.Field, instr.Pos(), updates[instr])
			case *ssa.FieldAddr:
				// Taking the address for any other purpose counts as a use.
				refs := *instr.Referrers()
				update := len(refs) > 0
				for _, ref := range refs {
					update = update && updates[ref]
				}
				a.field(typeparams.MustDeref(instr.X.Type()), instr.Field, instr.Pos(), update)
			}
			if v, ok := instr.(ssa.Value); ok {
				a.markValue(v.Type())
			}
		}
	}
}

// field records a field selection. A use other than a self-update in
// any instantiation keeps the selection live.
func (a *declAnalysis) field(t types.Type, index int, pos token.Pos, update bool) {
	if prev, seen := a.selfUpdates[pos]; pos.IsValid() && (!seen || prev) {
		a.selfUpdates[pos] = update
	}

	// A promoted method may select an embedded field implicitly,
	// for example in a synthetic wrapper for an interface call.
	f := typeparams.CoreType(t).(*types.Struct).Field(index)
	if f.Embedded() && !a.selfUpdates[pos] {
		a.live[f.Pos()] = true
	}
}

// shareFields makes uses of corresponding fields count in both directions.
// For example, after a pointer conversion, either pointer may be used
// to access the same field.
func (a *declAnalysis) shareFields(x, y types.Type) {
	a.linkFields(x, y)
	a.linkFields(y, x)
}

// linkFields propagates uses from the fields of x to the corresponding
// fields of y, including fields of nested structs.
func (a *declAnalysis) linkFields(x, y types.Type) {
	if x == y {
		return
	}
	s, _ := typeparams.CoreType(typeparams.Deref(x)).(*types.Struct)
	t, _ := typeparams.CoreType(typeparams.Deref(y)).(*types.Struct)
	if s == nil || t == nil || s == t {
		return
	}
	pair := [2]*types.Struct{s, t}
	if a.linked[pair] {
		return
	}
	a.linked[pair] = true
	for i := range s.NumFields() {
		f, g := s.Field(i), t.Field(i)
		if f.Pos() != g.Pos() {
			a.fieldLinks[f.Pos()] = append(a.fieldLinks[f.Pos()], g.Pos())
		}
		a.linkFields(f.Type(), g.Type())
	}
}

// visitFields marks the fields linked to a referenced field.
func (a *declAnalysis) visitFields(pos token.Pos) {
	for _, other := range a.fieldLinks[pos] {
		if !a.live[other] {
			a.live[other] = true
			a.visitFields(other)
		}
	}
}

// recordStructs connects identical unnamed structs, which can be assigned
// to one another without a conversion. Look through pointers and containers
// too: for example, an alias for []struct{ X T } may be instantiated with
// T = int and passed to a function taking []struct{ X int }.
func (a *declAnalysis) recordStructs(t types.Type) {
	switch t := types.Unalias(t).(type) {
	case *types.Struct:
		if prev := a.anonymous.Set(t, t); prev != nil {
			a.shareFields(t, prev.(*types.Struct))
		}
	case *types.Map:
		a.recordStructs(t.Key())
		a.recordStructs(t.Elem())
	case interface{ Elem() types.Type }: // array, slice, pointer, or channel
		a.recordStructs(t.Elem())
	}
}

// declarations lists the declarations in p and records how to follow
// references to its types and constants.
func (a *declAnalysis) declarations(p *packages.Package) []declaration {
	var candidates []declaration
	owners := make(map[*ast.StructType]*types.TypeName)
	for _, file := range p.Syntax {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Field:
				// Structs in a type parameter's constraint describe
				// a type set. Their fields aren't declarations to report.
				if len(n.Names) > 0 {
					if _, ok := p.TypesInfo.Defs[n.Names[0]].(*types.TypeName); ok {
						return false
					}
				}
			case *ast.TypeSpec:
				obj := p.TypesInfo.Defs[n.Name].(*types.TypeName)
				if obj.Name() == "_" {
					return false
				}
				a.inits[obj] = func() { a.walk(p.TypesInfo, n) }

				// A non-basic interface can only be used as a constraint.
				if iface, ok := obj.Type().Underlying().(*types.Interface); ok && !iface.IsMethodSet() {
					return false
				}
				if !obj.IsAlias() {
					candidates = append(candidates, declaration{obj, "uninstantiated type", obj.Name()})
				}
				if st, ok := ast.Unparen(n.Type).(*ast.StructType); ok {
					owners[st] = obj
				}
			case *ast.StructType:
				st := p.TypesInfo.TypeOf(n).Underlying().(*types.Struct)
				owner := owners[n]
				if owner == nil || owner.IsAlias() {
					a.recordStructs(st)
				}
				var prefix string
				if owner != nil {
					prefix = owner.Name() + "."
				}
				for f := range st.Fields() {
					candidates = append(candidates, declaration{f, "unreferenced field", prefix + f.Name()})
				}
			case *ast.GenDecl:
				if n.Tok == token.CONST {
					candidates = append(candidates, a.constants(p.TypesInfo, n)...)
				}
			}
			return true
		})
	}
	return candidates
}

// constants records the initializer of each constant in decl. A spec
// without values repeats the preceding expression list and optional type.
func (a *declAnalysis) constants(info *types.Info, decl *ast.GenDecl) []declaration {
	var result []declaration
	var init *ast.ValueSpec
	for _, spec := range decl.Specs {
		v := spec.(*ast.ValueSpec)
		if len(v.Values) > 0 {
			init = v
		}
		for i, id := range v.Names {
			obj := info.Defs[id]
			typ, expr := init.Type, init.Values[i]
			a.inits[obj] = func() {
				a.walk(info, typ)
				a.walk(info, expr)
			}
			result = append(result, declaration{obj, "unreferenced const", id.Name})
		}
	}
	return result
}

// follow visits the expression defining a referenced constant or type once.
func (a *declAnalysis) follow(obj types.Object) {
	if visit := a.inits[obj]; visit != nil {
		delete(a.inits, obj)
		visit()
	}
}

// markValue records that a value of type t is created. A struct or array
// value contains a value of each of its fields or elements. A pointer
// value need not point to anything.
func (a *declAnalysis) markValue(t types.Type) {
	if t == nil || a.seen[t] {
		return
	}
	a.seen[t] = true
	a.recordStructs(t)
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		a.live[t.Obj().Pos()] = true
	case *types.TypeParam:
		for _, arg := range a.arguments[t] {
			a.markValue(arg)
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Array:
		if u.Len() > 0 {
			a.markValue(u.Elem())
		}
	case *types.Struct:
		for f := range u.Fields() {
			a.markValue(f.Type())
		}
	case *types.Tuple:
		for v := range u.Variables() {
			a.markValue(v.Type())
		}
	}
}

// walk records uses in reachable syntax. It follows references to
// constants and types on demand, so dead declarations don't keep
// other declarations live.
func (a *declAnalysis) walk(info *types.Info, root ast.Node) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			if !a.bodies[n] {
				// Creating a function value uses its signature even
				// if the function is never called.
				a.walk(info, n.Type)
				return false
			}
		case *ast.GenDecl:
			if n.Tok == token.CONST || n.Tok == token.TYPE {
				return false
			}
		case *ast.IncDecStmt:
			if s, ok := ast.Unparen(n.X).(*ast.SelectorExpr); ok {
				a.selfUpdates[s.Sel.Pos()] = true
			}
		case *ast.AssignStmt:
			if n.Tok != token.ASSIGN && n.Tok != token.DEFINE {
				if s, ok := ast.Unparen(n.Lhs[0]).(*ast.SelectorExpr); ok {
					a.selfUpdates[s.Sel.Pos()] = true
				}
			}
		case *ast.SelectorExpr:
			// A promoted field or method also references each embedded
			// field on the selection path.
			if sel := info.Selections[n]; sel != nil {
				for f := range typesinternal.ImplicitFieldSelections(sel) {
					a.live[f.Pos()] = true
				}
			}
		case *ast.CompositeLit:
			t := info.TypeOf(n)
			if ptr, ok := t.Underlying().(*types.Pointer); ok {
				t = ptr.Elem()
				a.markValue(t)
			}
			if s, ok := typeparams.CoreType(t).(*types.Struct); ok {
				for i, e := range n.Elts {
					if _, keyed := e.(*ast.KeyValueExpr); !keyed {
						a.live[s.Field(i).Pos()] = true
					}
				}
			}
		case *ast.Ident:
			switch obj := info.Uses[n].(type) {
			case *types.Const:
				a.live[obj.Pos()] = true
				a.follow(obj)
			case *types.TypeName:
				a.follow(obj)
			case *types.Var:
				if obj.IsField() && !a.selfUpdates[n.Pos()] {
					a.live[obj.Pos()] = true
				}
			}
			if v, ok := info.Defs[n].(*types.Var); ok {
				switch v.Kind() {
				case types.LocalVar, types.PackageVar:
					a.markValue(v.Type())
				}
			}
		case *ast.CallExpr:
			a.recordAllocation(info, n)
		}
		if e, ok := n.(ast.Expr); ok {
			if tv := info.Types[e]; tv.IsValue() {
				a.markValue(tv.Type)
			}
		}
		return true
	})
}

// recordAllocation accounts for values whose type is implicit in a call,
// such as the elements of the backing array allocated by make([]T, n).
func (a *declAnalysis) recordAllocation(info *types.Info, call *ast.CallExpr) {
	if info.Types[call.Fun].IsType() {
		dst, ok := typeparams.CoreType(info.TypeOf(call)).(*types.Slice)
		if !ok {
			return
		}
		arg := info.Types[call.Args[0]]
		src, ok := typeparams.CoreType(arg.Type).(*types.Basic)
		if ok && src.Info()&types.IsString != 0 && (arg.Value == nil || constant.StringVal(arg.Value) != "") {
			a.markValue(dst.Elem())
		}
		return
	}
	builtin, ok := typeutil.Callee(info, call).(*types.Builtin)
	if !ok {
		return
	}
	switch builtin.Name() {
	case "new":
		a.markValue(info.TypeOf(call).Underlying().(*types.Pointer).Elem())
	case "make":
		if s, ok := typeparams.CoreType(info.TypeOf(call)).(*types.Slice); ok {
			// With no explicit capacity, make uses the length.
			capacity := info.Types[call.Args[len(call.Args)-1]].Value
			if capacity == nil || constant.Sign(capacity) > 0 {
				a.markValue(s.Elem())
			}
		}
	}
}
