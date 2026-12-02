//go:build cgo && (mkl || (arm64 && kleidiai))

package blas

import (
	"slices"
	"testing"
)

func TestHGEMM(t *testing.T) {
	// Store B transposed and leave one padding element per output row.
	a := halves(1, 2, 3, 4, 5, 6)
	b := halves(1, 0, -1, 0, 2, 1)
	c := halves(1, 2, 99, 3, 4, 99)
	HGEMM(RowMajor, NoTrans, Trans, 2, 2, 3, half(0.5), a, 3, b, 3, half(-1), c, 3)
	if want := halves(-2, 1.5, 99, -4, 4, 99); !slices.Equal(c, want) {
		t.Fatalf("got %x, want %x", c, want)
	}
}

func TestHGEMMArbitraryBeta(t *testing.T) {
	testHGEMMStrides(t, "scaled", 0.5, -2)
	t.Run("zeroK", func(t *testing.T) {
		testHGEMMZeroK(t, -2, halves(2, -3, 99, 1, 4, 99), halves(-4, 6, 99, -2, -8, 99))
	})
}
