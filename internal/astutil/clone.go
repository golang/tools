// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package astutil

import (
	"go/ast"
	"reflect"
)

var (
	fileStructType    = reflect.TypeFor[ast.File]()
	identPtrType      = reflect.TypeFor[*ast.Ident]()
	fileScopeIdx      = fieldIndex(fileStructType, "Scope")
	fileUnresolvedIdx = fieldIndex(fileStructType, "Unresolved")
)

func fieldIndex(t reflect.Type, name string) int {
	f, ok := t.FieldByName(name)
	if !ok {
		panic(name)
	}
	return f.Index[0]
}

// CloneNode returns a deep copy of a Node.
// It omits pointers to ast.{Scope,Object} variables and ast.File.Unresolved.
// If n is nil, CloneNode returns nil.
func CloneNode[T ast.Node](n T) T {
	v := reflect.ValueOf(n)
	if !v.IsValid() {
		return n
	}
	return clone(v).Interface().(T)
}

func clone(x reflect.Value) reflect.Value {
	switch x.Kind() {
	case reflect.Pointer:
		if x.IsNil() {
			return x
		}
		// Copy ast.Ident directly without reading its deprecated Obj field,
		// which may be mutated concurrently by lazy syntactic resolution
		// (see parsego.File.Resolve).
		if x.Type() == identPtrType {
			id := x.Interface().(*ast.Ident)
			return reflect.ValueOf(&ast.Ident{NamePos: id.NamePos, Name: id.Name})
		}
		y := reflect.New(x.Type().Elem())
		y.Elem().Set(clone(x.Elem()))
		return y

	case reflect.Struct:
		y := reflect.New(x.Type()).Elem()
		isFile := x.Type() == fileStructType
		for i := range x.NumField() {
			// Skip deprecated Scope and Unresolved fields on ast.File,
			// which may contain cycles or be mutated concurrently by
			// lazy syntactic resolution.
			if isFile && (i == fileScopeIdx || i == fileUnresolvedIdx) {
				continue
			}
			y.Field(i).Set(clone(x.Field(i)))
		}
		return y

	case reflect.Slice:
		if x.IsNil() {
			return x
		}
		y := reflect.MakeSlice(x.Type(), x.Len(), x.Len())
		for i := range x.Len() {
			y.Index(i).Set(clone(x.Index(i)))
		}
		return y

	case reflect.Interface:
		if x.IsNil() {
			return x
		}
		return clone(x.Elem())

	case reflect.Array, reflect.Chan, reflect.Func, reflect.Map, reflect.UnsafePointer:
		panic(x) // unreachable in AST

	default:
		return x // bool, string, number
	}
}
