// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build go1.28

package exportdata

// This file defines hooks for the external tests when the package
// delegates to go/types/exportdata. It is the go1.28 counterpart of
// iexport_internal_test.go, whose white-box tests are run by the
// standard library's copy of this package.

import (
	"go/constant"
	"math/big"
)

// ConstantToFloat converts a numeric constant to a big.Float with
// the same precision (512) as the encoder and cmd/compile.
func ConstantToFloat(x constant.Value) *big.Float {
	const mpprec = 512
	f := new(big.Float).SetPrec(mpprec)
	switch v := constant.Val(constant.ToFloat(x)).(type) {
	case *big.Rat:
		f.SetRat(v)
	case *big.Float:
		f.Set(v)
	default:
		panic("not a float constant")
	}
	return f
}
