//go:build cgo && !armpl

// Copyright 2026 gorse Project Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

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
	"unsafe"

	"github.com/x448/float16"
)

// HGEMM computes C = alpha*op(A)*op(B) + beta*C on row-major binary16
// matrices. Scalars are binary16 bit patterns. BNNS supports only beta ±0 or +1.
func HGEMM(_ Order, transA, transB Transpose, m, n, k int, alpha uint16, a []uint16, lda int, b []uint16, ldb int, beta uint16, c []uint16, ldc int) {
	if m == 0 || n == 0 {
		return
	}
	scale := float16.Frombits(beta).Float32()
	noProduct := k == 0 || alpha&0x7fff == 0
	if noProduct && scale == 1 {
		return
	}
	// Overwrite without propagating NaNs from C; never touch row padding.
	if scale == 0 || noProduct {
		for i := range m {
			row := c[i*ldc : i*ldc+n]
			if scale == 0 {
				clear(row)
				continue
			}
			for j, v := range row {
				row[j] = float16.Fromfloat32(scale * float16.Frombits(v).Float32()).Bits()
			}
		}
	}
	if noProduct {
		return
	}
	status := C.bnns_hgemm(C.bool(transA == Trans), C.bool(transB == Trans), C.size_t(m), C.size_t(n), C.size_t(k),
		C.float(float16.Frombits(alpha).Float32()), unsafe.Pointer(unsafe.SliceData(a)), C.size_t(lda),
		unsafe.Pointer(unsafe.SliceData(b)), C.size_t(ldb), C.float(scale), unsafe.Pointer(unsafe.SliceData(c)), C.size_t(ldc))
	switch status {
	case 0:
	case -2:
		panic("blas: BNNS HGEMM filter creation failed")
	default:
		panic("blas: BNNS HGEMM filter application failed")
	}
}
