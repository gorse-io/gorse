//go:build cgo && (mkl || (arm64 && darwin && !armpl))

package blas

import (
	"slices"
	"testing"
)

// ArmPL HGEMM can overflow a binary16 dot product before scaling.
func TestHGEMMScaleBeforeNarrowing(t *testing.T) {
	// The unscaled dot product overflows binary16, but the final result is exact.
	c := halves(12, 99)
	HGEMM(RowMajor, NoTrans, NoTrans, 1, 1, 2, half(0.5), halves(256, 256), 2, halves(128, 128), 1, half(0), c, 2)
	if want := halves(32768, 99); !slices.Equal(c, want) {
		t.Fatalf("got %x, want %x", c, want)
	}
}
