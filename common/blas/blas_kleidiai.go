//go:build arm64 && cgo && kleidiai && !mkl

// Copyright 2026 gorse Project Authors
// SPDX-License-Identifier: Apache-2.0

package blas

// Build libkleidiai separately from Arm KleidiAI v1.34.0, for example:
//   cmake -S "$src" -B "$build" -DKLEIDIAI_BUILD_TESTS=OFF -DCMAKE_BUILD_TYPE=Release
//   cmake --build "$build" --target kleidiai
// Use CGO_CFLAGS="-I$src" CGO_LDFLAGS="-L$build" and -tags kleidiai.
// Do not set process-wide -march flags: FP16 arithmetic is dispatched at runtime.

/*
#cgo LDFLAGS: -lkleidiai
#include "kai/ukernels/matmul/matmul_clamp_f16_f16_f16p/kai_matmul_clamp_f16_f16_f16p16x1biasf16_6x16x8_neon_mla.h"
#include "kai/ukernels/matmul/matmul_clamp_f32_f32_f32p/kai_matmul_clamp_f32_f32_f32p8x1biasf32_6x8x4_neon_mla.h"
#include "kai/ukernels/matmul/pack/kai_rhs_pack_kxn_f16p16x1biasf16_f16_f16_neon.h"
#include "kai/ukernels/matmul/pack/kai_rhs_pack_kxn_f32p8x1biasf32_f32_f32_neon.h"
*/
import "C"

import (
	"math"
	"unsafe"

	"github.com/x448/float16"
	"golang.org/x/sys/cpu"
)

// HGEMM computes C = alpha*op(A)*op(B) + beta*C on row-major matrices.
// Elements and scalars are IEEE 754 binary16 bit patterns. On FP16-capable
// CPUs the unscaled overwrite uses native half accumulation. Otherwise the
// product and epilogue use float32, narrowing only the final result.
func HGEMM(order Order, transA, transB Transpose, m, n, k int, alpha uint16, a []uint16, lda int, b []uint16, ldb int, beta uint16, c []uint16, ldc int) {
	if order != RowMajor || (transA != NoTrans && transA != Trans) || (transB != NoTrans && transB != Trans) {
		panic("blas: invalid HGEMM layout or transpose")
	}
	// Match the MKL LP64 interface and keep dimension products in range on
	// arm64. Both KleidiAI kernels internally narrow k to unsigned int.
	if min(m, n, k) < 0 || max(m, n, k) > math.MaxInt32 {
		panic("blas: invalid HGEMM dimensions")
	}
	if m == 0 || n == 0 {
		return
	}
	checkMatrix := func(rows, cols, stride, length int) {
		if stride < cols || stride > math.MaxInt32 || (rows-1)*stride+cols > length {
			panic("blas: invalid HGEMM stride or short matrix")
		}
	}
	checkMatrix(m, n, ldc, len(c))
	betaZero := beta&0x7fff == 0
	scale := float16.Frombits(beta).Float32()
	if k == 0 || alpha&0x7fff == 0 {
		if beta == 0x3c00 {
			return
		}
		for i := 0; i < m; i++ {
			row := c[i*ldc : i*ldc+n]
			if betaZero {
				clear(row)
				continue
			}
			for j, v := range row {
				row[j] = float16.Fromfloat32(scale * float16.Frombits(v).Float32()).Bits()
			}
		}
		return
	}
	if transA == Trans {
		checkMatrix(k, m, lda, len(a))
	} else {
		checkMatrix(m, k, lda, len(a))
	}
	if transB == Trans {
		checkMatrix(n, k, ldb, len(b))
	} else {
		checkMatrix(k, n, ldb, len(b))
	}
	if !cpu.ARM64.HasASIMD {
		panic("blas: KleidiAI HGEMM requires Advanced SIMD")
	}
	cm, cn, ck := C.size_t(m), C.size_t(n), C.size_t(k)
	if cpu.ARM64.HasASIMDHP && cpu.ARM64.HasFPHP && alpha == 0x3c00 && betaZero {
		if transA == Trans {
			a = denseOperand(m, k, a, lda, transA, func(v uint16) uint16 { return v })
			lda = k
		}
		if transB == Trans {
			b = denseOperand(k, n, b, ldb, transB, func(v uint16) uint16 { return v })
			ldb = n
		}
		bias := make([]uint16, n)
		packed := make([]byte, C.kai_get_rhs_packed_size_rhs_pack_kxn_f16p16x1biasf16_f16_f16_neon(cn, ck))
		C.kai_run_rhs_pack_kxn_f16p16x1biasf16_f16_f16_neon(1, cn, ck, 16, 1, 1, C.size_t(ldb*2), data(b), data(bias), nil, data(packed), 0, nil)
		C.kai_run_matmul_clamp_f16_f16_f16p16x1biasf16_6x16x8_neon_mla(cm, cn, ck, data(a), C.size_t(lda*2), data(packed), data(c), C.size_t(ldc*2), 2, C.float(math.Inf(-1)), C.float(math.Inf(1)))
		return
	}
	// Using a half-output kernel here would round (or overflow) the dot
	// product before alpha and beta can change its value.
	widen := func(v uint16) float32 { return float16.Frombits(v).Float32() }
	lhs := denseOperand(m, k, a, lda, transA, widen)
	rhs := denseOperand(k, n, b, ldb, transB, widen)
	bias := make([]float32, n)
	packed := make([]byte, C.kai_get_rhs_packed_size_rhs_pack_kxn_f32p8x1biasf32_f32_f32_neon(cn, ck))
	product := make([]float32, m*n)
	C.kai_run_rhs_pack_kxn_f32p8x1biasf32_f32_f32_neon(1, cn, ck, 8, 1, 1, C.size_t(n*4), data(rhs), data(bias), nil, data(packed), 0, nil)
	C.kai_run_matmul_clamp_f32_f32_f32p8x1biasf32_6x8x4_neon_mla(cm, cn, ck, data(lhs), C.size_t(k*4), data(packed), data(product), C.size_t(n*4), 4, C.float(math.Inf(-1)), C.float(math.Inf(1)))
	factor := widen(alpha)
	for i := 0; i < m; i++ {
		for j := 0; j < n; j++ {
			v := factor * product[i*n+j]
			if !betaZero {
				v += scale * widen(c[i*ldc+j])
			}
			c[i*ldc+j] = float16.Fromfloat32(v).Bits()
		}
	}
}

func data[T uint16 | float32 | byte](x []T) unsafe.Pointer {
	return unsafe.Pointer(unsafe.SliceData(x))
}

// denseOperand materializes op(src) in kernel order, without row padding.
func denseOperand[T uint16 | float32](rows, cols int, src []uint16, stride int, trans Transpose, convert func(uint16) T) []T {
	dst := make([]T, rows*cols)
	for i := 0; i < rows; i++ {
		for j := 0; j < cols; j++ {
			if trans == Trans {
				dst[i*cols+j] = convert(src[j*stride+i])
			} else {
				dst[i*cols+j] = convert(src[i*stride+j])
			}
		}
	}
	return dst
}
