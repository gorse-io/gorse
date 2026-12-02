//go:build cgo && !mkl && !kleidiai

package blas

import "testing"

func TestHGEMMRejectsUnsupportedBeta(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("HGEMM accepted beta=-1")
		}
	}()
	HGEMM(RowMajor, NoTrans, NoTrans, 1, 1, 1, half(1), halves(2), 1, halves(3), 1, half(-1), halves(4), 1)
}
