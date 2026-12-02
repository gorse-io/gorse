//go:build arm64 && cgo && armpl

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
#cgo LDFLAGS: -larmpl_lp64
#include <cblas.h>
#include <stdint.h>
#include <string.h>

// cgo cannot pass native half scalars by value. Preserve their binary16 bits.
static armpl_fp16_t half_from_bits(uint16_t bits) {
	armpl_fp16_t value;
	memcpy(&value, &bits, sizeof(value));
	return value;
}

static void armpl_hgemm(CBLAS_LAYOUT order, CBLAS_TRANSPOSE ta, CBLAS_TRANSPOSE tb,
                        armpl_int_t m, armpl_int_t n, armpl_int_t k,
                        uint16_t alpha, const void *a, armpl_int_t lda, const void *b, armpl_int_t ldb,
                        uint16_t beta, void *c, armpl_int_t ldc) {
	cblas_hgemm(order, ta, tb, m, n, k, half_from_bits(alpha), a, lda, b, ldb, half_from_bits(beta), c, ldc);
}
*/
import "C"
import "unsafe"

// HGEMM computes C = alpha*op(A)*op(B) + beta*C using binary16 bit patterns.
// ArmPL may overflow a half-precision dot product before applying alpha.
func HGEMM(order Order, transA, transB Transpose, m, n, k int, alpha uint16, a []uint16, lda int, b []uint16, ldb int, beta uint16, c []uint16, ldc int) {
	if m == 0 || n == 0 {
		return
	}
	C.armpl_hgemm(C.CBLAS_LAYOUT(order), C.CBLAS_TRANSPOSE(transA), C.CBLAS_TRANSPOSE(transB), C.armpl_int_t(m), C.armpl_int_t(n), C.armpl_int_t(k),
		C.uint16_t(alpha), unsafe.Pointer(unsafe.SliceData(a)), C.armpl_int_t(lda), unsafe.Pointer(unsafe.SliceData(b)), C.armpl_int_t(ldb),
		C.uint16_t(beta), unsafe.Pointer(unsafe.SliceData(c)), C.armpl_int_t(ldc))
}
