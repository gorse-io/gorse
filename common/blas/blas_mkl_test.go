//go:build cgo && mkl

package blas

import (
	"slices"
	"testing"

	"github.com/x448/float16"
)

func TestHGEMM(t *testing.T) {
	bits := func(values ...float32) []uint16 {
		out := make([]uint16, len(values))
		for i, v := range values {
			out[i] = float16.Fromfloat32(v).Bits()
		}
		return out
	}
	// Store B transposed and leave one padding element per output row.
	a := bits(1, 2, 3, 4, 5, 6)
	b := bits(1, 0, -1, 0, 2, 1)
	c := bits(1, 2, 99, 3, 4, 99)
	HGEMM(RowMajor, NoTrans, Trans, 2, 2, 3, float16.Fromfloat32(0.5).Bits(), a, 3, b, 3, float16.Fromfloat32(-1).Bits(), c, 3)
	if want := bits(-2, 1.5, 99, -4, 4, 99); !slices.Equal(c, want) {
		t.Fatalf("got %x, want %x", c, want)
	}
}
