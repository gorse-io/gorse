// Copyright 2020 gorse Project Authors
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

package sizeof

import (
	"math"
	"reflect"
	"time"
)

// DeepSize reports the size of v in bytes, as reflect.Size, but also including
// all recursive substructures of v via maps, pointers, and slices. If v
// contains any cycles, the size of each pointer (re)introducing the cycle is
// included but the acyclic substructure is counted only once.
//
// Only values whose size and structure can be obtained by the reflect package
// are counted.  Some values have components that are not visible by
// reflection, and so are not counted or may be undercounted. In particular:
//
// The space occupied by code and data, reachable through variables captured in
// the closure of a function pointer, are not counted. A value of function type
// is counted only as a pointer.
//
// The unused buckets of a map cannot be inspected by the reflect package.
// Their size is estimated by assuming unfilled slots contain zeroes of their
// type.
//
// The unused capacity of the array under a slice is estimated by assuming the
// unused slots contain zeroes of their type. It is possible they contain non
// zero values from sharing or reslicing, but without explicitly reslicing the
// reflect package cannot touch them.
func DeepSize(v any) int {
	return int(valueSize(reflect.ValueOf(v), make(map[visit]bool)))
}

type visit struct {
	typ              reflect.Type
	ptr              uintptr
	length, capacity int
}

func valueSize(v reflect.Value, seen map[visit]bool) uintptr {
	if !v.IsValid() {
		return 0
	}
	base := v.Type().Size()
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return base
		}
		key := visit{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			key.length, key.capacity = v.Len(), v.Cap()
		}
		if seen[key] {
			return base
		}
		seen[key] = true
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return base + valueSize(v.Elem(), seen)

	case reflect.Slice:
		// Numeric vectors have no referenced storage.
		switch v.Type().Elem().Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
			return base + uintptr(v.Cap())*v.Type().Elem().Size()
		}
		n := v.Len()
		for i := range n {
			base += valueSize(v.Index(i), seen)
		}

		// Account for the parts of the array not covered by this slice.  Since
		// we can't get the values directly, assume they're zeroes. That may be
		// incorrect, in which case we may underestimate.
		if cap := v.Cap(); cap > n {
			base += v.Type().Elem().Size() * uintptr(cap-n)
		}

	case reflect.Map:
		// A map m has len(m) / 6.5 buckets, rounded up to a power of two, and
		// a minimum of one bucket. Each bucket is 16 bytes + 8*(keysize + valsize).
		//
		// We can't tell which keys are in which bucket by reflection, however,
		// so here we count the 16-byte header for each bucket, and then just add
		// in the computed key and value sizes.
		nb := uintptr(math.Pow(2, math.Ceil(math.Log(float64(v.Len())/6.5)/math.Log(2))))
		if nb == 0 {
			nb = 1
		}
		base += 16 * nb
		for iter := v.MapRange(); iter.Next(); {
			base += valueSize(iter.Key(), seen)
			base += valueSize(iter.Value(), seen)
		}

		// We have nb buckets of 8 slots each, and v.Len() slots are filled.
		// The remaining slots we will assume contain zero key/value pairs.
		zk := v.Type().Key().Size()  // a zero key
		zv := v.Type().Elem().Size() // a zero value
		base += (8*nb - uintptr(v.Len())) * (zk + zv)

	case reflect.Struct:
		// A timestamp's location is shared across items.
		if v.Type() == reflect.TypeFor[time.Time]() {
			return base
		}
		// The struct already includes the inline size of each field.
		for i := range v.NumField() {
			field := v.Field(i)
			base += valueSize(field, seen) - field.Type().Size()
		}

	case reflect.Array:
		for i := range v.Len() {
			base += valueSize(v.Index(i), seen) - v.Type().Elem().Size()
		}

	case reflect.String:
		return base + uintptr(v.Len())

	}
	return base
}
