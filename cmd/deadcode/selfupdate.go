// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"go/constant"
	"go/token"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// selfUpdates identifies reads and stores that only update the same
// field, as in x.f = x.f + 1. A read may be a field selection on a
// struct value or a load through a field address.
func selfUpdates(fn *ssa.Function) map[ssa.Instruction]bool {
	updates := make(map[ssa.Instruction]bool)
	for _, block := range fn.Blocks {
		for _, instr := range block.Instrs {
			var read ssa.Value
			switch v := instr.(type) {
			case *ssa.Field:
				read = v
			case *ssa.UnOp:
				if _, ok := v.X.(*ssa.FieldAddr); !ok || v.Op != token.MUL {
					continue
				}
				read = v
			default:
				continue
			}
			for _, store := range updateStores(read) {
				updates[instr] = true
				updates[store] = true
			}
		}
	}
	return updates
}

// updateStores follows uses of read through arithmetic, conversions,
// and control flow. It returns nil if any use escapes or stores the
// result anywhere other than the original field.
func updateStores(read ssa.Value) []*ssa.Store {
	var stores []*ssa.Store
	var joins []*ssa.BasicBlock
	seen := make(map[ssa.Value]bool)
	work := []ssa.Value{read}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[v] {
			continue
		}
		seen[v] = true
		refs := *v.Referrers()
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			switch next := ref.(type) {
			case *ssa.Phi:
				joins = append(joins, next.Block())
			case *ssa.BinOp, *ssa.ChangeType, *ssa.Convert:
				// Follow the resulting value.
			case *ssa.UnOp:
				if next.Op == token.MUL || next.Op == token.ARROW {
					return nil // dereference or receive
				}
			case *ssa.Store:
				if next.Val != v || !loadedFrom(read, next.Addr) {
					return nil
				}
				stores = append(stores, next)
				continue
			default:
				return nil
			}
			work = append(work, ref.(ssa.Value))
		}
	}
	if len(joins) > 0 && len(stores) > 0 && !stableReceiver(stores[0].Addr, joins) {
		return nil
	}
	return stores
}

// stableReceiver checks that the receiver definition strictly dominates
// each join. Otherwise a loop may carry a value read from the previous
// iteration's receiver into a store to the current one.
func stableReceiver(addr ssa.Value, joins []*ssa.BasicBlock) bool {
	for {
		field, ok := addr.(*ssa.FieldAddr)
		if !ok {
			break
		}
		addr = field.X
	}
	if def, ok := addr.(ssa.Instruction); ok {
		for _, join := range joins {
			if def.Block() == join || !def.Block().Dominates(join) {
				return false
			}
		}
	}
	return true
}

// sameAddress reports whether x and y are known to denote the same address.
// A global or embedded pointer may be loaded twice for p.f = p.f + 1.
// Only equate such loads when the intervening instructions merely
// compute field addresses: a call or store could change the pointer.
func sameAddress(x, y ssa.Value) bool {
	if x == y {
		return true
	}
	switch a := x.(type) {
	case *ssa.FieldAddr:
		b, ok := y.(*ssa.FieldAddr)
		return ok && a.Field == b.Field && sameAddress(a.X, b.X)
	case *ssa.IndexAddr:
		b, ok := y.(*ssa.IndexAddr)
		return ok && sameIndex(a.Index, b.Index) && sameAddress(a.X, b.X)
	case *ssa.UnOp:
		b, ok := y.(*ssa.UnOp)
		if !ok || a.Op != token.MUL || b.Op != token.MUL || a.Block() != b.Block() {
			return false
		}
		instrs := a.Block().Instrs
		i := slices.Index(instrs, ssa.Instruction(a))
		j := slices.Index(instrs, ssa.Instruction(b))
		for _, instr := range instrs[min(i, j)+1 : max(i, j)] {
			if _, ok := instr.(*ssa.FieldAddr); !ok {
				return false
			}
		}
		return sameAddress(a.X, b.X)
	}
	return false
}

// sameIndex reports whether two indices are the same SSA value or
// equal integer constants. SSA may create a fresh constant for each use.
func sameIndex(x, y ssa.Value) bool {
	if x == y {
		return true
	}
	a, xconst := x.(*ssa.Const)
	b, yconst := y.(*ssa.Const)
	return xconst && yconst && constant.Compare(a.Value, token.EQL, b.Value)
}

// loadedFrom reports whether v was loaded from addr, possibly by loading
// an enclosing struct and then selecting fields from the resulting value.
func loadedFrom(v, addr ssa.Value) bool {
	switch v := v.(type) {
	case *ssa.UnOp:
		return v.Op == token.MUL && sameAddress(v.X, addr)
	case *ssa.Field:
		f, ok := addr.(*ssa.FieldAddr)
		return ok && v.Field == f.Field && loadedFrom(v.X, f.X)
	}
	return false
}
