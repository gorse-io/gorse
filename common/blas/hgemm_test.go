//go:build cgo && (mkl || (arm64 && (kleidiai || darwin)))

package blas

import (
	"math"
	"slices"
	"testing"

	"github.com/x448/float16"
)

func half(v float32) uint16 { return float16.Fromfloat32(v).Bits() }

func halves(values ...float32) []uint16 {
	out := make([]uint16, len(values))
	for i, v := range values {
		out[i] = half(v)
	}
	return out
}

func TestHGEMMStrides(t *testing.T) {
	testHGEMMStrides(t, "overwrite", 1, 0)
	testHGEMMStrides(t, "accumulate", 0.5, 1)
}

func testHGEMMStrides(t *testing.T, name string, alpha, beta float32) {
	// Cross tile boundaries in each dimension. Small integers keep the dot products exact.
	const m, n, k = 7, 19, 9
	av := func(i, p int) float32 { return float32((3*i+p)%7 - 3) }
	bv := func(p, j int) float32 { return float32((p+2*j)%9 - 4) }
	matrix := func(rows, cols, pad int, trans Transpose, value func(int, int) float32) ([]uint16, int) {
		stride, count := cols+pad, rows
		if trans == Trans {
			stride, count = rows+pad, cols
		}
		data := slices.Repeat([]uint16{half(99)}, count*stride)
		for i := range rows {
			for j := range cols {
				idx := i*stride + j
				if trans == Trans {
					idx = j*stride + i
				}
				data[idx] = half(value(i, j))
			}
		}
		return data, stride
	}
	for _, layout := range []struct {
		name string
		a, b Transpose
	}{{"NN", NoTrans, NoTrans}, {"NT", NoTrans, Trans}, {"TN", Trans, NoTrans}, {"TT", Trans, Trans}} {
		t.Run(layout.name+"/"+name, func(t *testing.T) {
			a, lda := matrix(m, k, 2, layout.a, av)
			b, ldb := matrix(k, n, 3, layout.b, bv)
			c, ldc := matrix(m, n, 1, NoTrans, func(i, j int) float32 { return float32(i - j) })
			want := slices.Clone(c)
			for i := range m {
				for j := range n {
					var dot float32
					for p := range k {
						dot += av(i, p) * bv(p, j)
					}
					want[i*ldc+j] = half(alpha*dot + beta*float32(i-j))
					if beta == 0 {
						c[i*ldc+j] = half(float32(math.NaN()))
					}
				}
			}
			HGEMM(RowMajor, layout.a, layout.b, m, n, k, half(alpha), a, lda, b, ldb, half(beta), c, ldc)
			for idx, v := range c {
				if v != want[idx] {
					t.Fatalf("C[%d,%d] = %#04x, want %#04x", idx/ldc, idx%ldc, v, want[idx])
				}
			}
		})
	}
}

func TestHGEMMScaleBeforeNarrowing(t *testing.T) {
	// The unscaled dot product overflows binary16, but the final result is exact.
	c := halves(12, 99)
	HGEMM(RowMajor, NoTrans, NoTrans, 1, 1, 2, half(0.5), halves(256, 256), 2, halves(128, 128), 1, half(0), c, 2)
	if want := halves(32768, 99); !slices.Equal(c, want) {
		t.Fatalf("got %x, want %x", c, want)
	}
}

func TestHGEMMZeroDimensions(t *testing.T) {
	for _, shape := range []struct {
		name string
		m, n int
	}{{"zeroRows", 0, 3}, {"zeroColumns", 2, 0}} {
		t.Run(shape.name, func(t *testing.T) {
			c := halves(19)
			HGEMM(RowMajor, NoTrans, NoTrans, shape.m, shape.n, 2, half(1), nil, 2, nil, 3, half(0), c, 3)
			if c[0] != half(19) {
				t.Fatal("modified empty output")
			}
		})
	}
	t.Run("zeroKOverwrite", func(t *testing.T) {
		testHGEMMZeroK(t, 0, halves(float32(math.NaN()), 1, 99, -1, 2, 99), halves(0, 0, 99, 0, 0, 99))
	})
}

func testHGEMMZeroK(t *testing.T, beta float32, c, want []uint16) {
	t.Helper()
	HGEMM(RowMajor, NoTrans, NoTrans, 2, 2, 0, half(1), nil, 1, nil, 2, half(beta), c, 3)
	if !slices.Equal(c, want) {
		t.Fatalf("got %x, want %x", c, want)
	}
}
