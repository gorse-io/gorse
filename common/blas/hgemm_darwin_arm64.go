//go:build cgo && !kleidiai && !mkl

// Copyright 2026 gorse Project Authors
// SPDX-License-Identifier: Apache-2.0

package blas

/*
#cgo LDFLAGS: -framework Accelerate
#include <Accelerate/Accelerate.h>

static BNNSNDArrayDescriptor half_matrix(size_t rows, size_t cols, size_t ld) {
	return (BNNSNDArrayDescriptor){
		.layout = BNNSDataLayoutRowMajorMatrix,
		.size = {cols, rows}, .stride = {1, ld},
		.data_type = BNNSDataTypeFloat16,
	};
}

static int bnns_hgemm(bool ta, bool tb, size_t m, size_t n, size_t k,
                      float alpha, const void *a, size_t lda, const void *b, size_t ldb,
                      float beta, void *c, size_t ldc) {
	// Describe physical storage; BNNS applies the transposes to those views.
	BNNSLayerParametersBroadcastMatMul params = {
		.alpha = alpha, .beta = beta, .transA = ta, .transB = tb,
		.iA_desc = half_matrix(ta ? k : m, ta ? m : k, lda),
		.iB_desc = half_matrix(tb ? n : k, tb ? k : n, ldb),
		.o_desc = half_matrix(m, n, ldc),
	};
	// No data pointers at creation. Borrow the Go buffers only during apply.
	BNNSFilter filter = BNNSFilterCreateLayerBroadcastMatMul(&params, NULL);
	if (!filter) return -2;
	int status = BNNSFilterApplyTwoInput(filter, a, b, c);
	BNNSFilterDestroy(filter);
	return status;
}
*/
import "C"

import (
	"math"
	"unsafe"

	"github.com/x448/float16"
)

// HGEMM computes C = alpha*op(A)*op(B) + beta*C on row-major binary16
// matrices. Scalars are binary16 bit patterns. BNNS supports only beta ±0 or +1.
func HGEMM(order Order, transA, transB Transpose, m, n, k int, alpha uint16, a []uint16, lda int, b []uint16, ldb int, beta uint16, c []uint16, ldc int) {
	if order != RowMajor || (transA != NoTrans && transA != Trans) || (transB != NoTrans && transB != Trans) {
		panic("blas: invalid HGEMM layout or transpose")
	}
	if min(m, n, k) < 0 || max(m, n, k) > math.MaxInt32 {
		panic("blas: invalid HGEMM dimensions")
	}
	const one = 0x3c00
	if beta&0x7fff != 0 && beta != one {
		panic("blas: BNNS HGEMM requires beta 0 or 1")
	}
	noProduct := k == 0 || alpha&0x7fff == 0
	if m == 0 || n == 0 || (noProduct && beta == one) {
		return
	}
	check := func(rows, cols, ld, length int, trans Transpose) {
		if trans == Trans {
			rows, cols = cols, rows
		}
		// LP64 BLAS dimensions and strides fit int32, so the span fits int64.
		if ld < cols || ld > math.MaxInt32 || (rows-1)*ld+cols > length {
			panic("blas: invalid HGEMM stride or short matrix")
		}
	}
	check(m, n, ldc, len(c), NoTrans)
	if !noProduct {
		check(m, k, lda, len(a), transA)
		check(k, n, ldb, len(b), transB)
	}
	var outputScale C.float
	if beta == one {
		outputScale = 1
	} else {
		// Overwrite must not propagate NaNs from the old C, even if the
		// implementation evaluates beta*C. Leave row padding untouched.
		for i := range m {
			clear(c[i*ldc : i*ldc+n])
		}
	}
	if noProduct {
		return
	}
	status := C.bnns_hgemm(C.bool(transA == Trans), C.bool(transB == Trans), C.size_t(m), C.size_t(n), C.size_t(k),
		C.float(float16.Frombits(alpha).Float32()), unsafe.Pointer(unsafe.SliceData(a)), C.size_t(lda),
		unsafe.Pointer(unsafe.SliceData(b)), C.size_t(ldb), outputScale, unsafe.Pointer(unsafe.SliceData(c)), C.size_t(ldc))
	switch status {
	case 0:
	case -2:
		panic("blas: BNNS HGEMM filter creation failed")
	default:
		panic("blas: BNNS HGEMM filter application failed")
	}
}
