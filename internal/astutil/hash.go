// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package astutil

import (
	"go/ast"
	"hash/maphash"
	"reflect"
	"unsafe"
)

// seed is shared by all calls to DeepHash so that their results are comparable.
var seed = maphash.MakeSeed()

// DeepHash computes a hash of an ast.Node so that
// if the data structure is mutated, the hash usually changes.
//
// It ignores the deprecated ast.Object-related fields,
// and thus cannot detect mutations to them.
func DeepHash(n ast.Node) []byte {
	seen := make(map[unsafe.Pointer]bool) // to break cycles

	var h maphash.Hash
	h.SetSeed(seed)

	var visit func(reflect.Value)
	visit = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			switch v.Interface().(type) {
			case *ast.Object, *ast.Scope:
				return // deprecated
			}

			ptr := v.UnsafePointer()
			maphash.WriteComparable(&h, ptr)
			if !v.IsNil() {
				if !seen[ptr] {
					seen[ptr] = true
					visit(v.Elem())
				}
			}

		case reflect.Struct:
			for i := 0; i < v.Type().NumField(); i++ {
				if v.Type() == fileStructType && i == fileUnresolvedIdx {
					continue // deprecated
				}
				visit(v.Field(i))
			}

		case reflect.Slice:
			ptr := v.UnsafePointer()
			// We may encounter different slices at the same address,
			// so don't mark ptr as "seen".
			maphash.WriteComparable(&h, ptr)
			maphash.WriteComparable(&h, v.Len())
			maphash.WriteComparable(&h, v.Cap())
			for i := 0; i < v.Len(); i++ {
				visit(v.Index(i))
			}

		case reflect.Interface:
			if v.IsNil() {
				maphash.WriteComparable(&h, 0)
			} else {
				maphash.WriteComparable(&h, v.Type())
				visit(v.Elem())
			}

		case reflect.String, reflect.Bool,
			reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			maphash.WriteComparable(&h, v.Interface())

		default: // reflect.Array, reflect.Chan, reflect.Func, reflect.Map, reflect.UnsafePointer, reflect.Uintptr
			panic(v) // unreachable in AST
		}
	}
	visit(reflect.ValueOf(n))

	return h.Sum(nil)
}
