//go:build cgo && (mkl || (arm64 && darwin && !armpl))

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
