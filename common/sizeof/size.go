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
	"reflect"
	"time"
)

// DeepSize estimates the size of v and its referenced data in bytes. It
// counts identical pointers, maps and slice views once, but may count shared
// strings and overlapping slices more than once. Map capacity is estimated.
func DeepSize(v any) int {
	if v == nil {
		return 0
	}
	rv := reflect.ValueOf(v)
	return int(rv.Type().Size() + referencedSize(rv, make(map[visit]bool)))
}

type visit struct {
	typ              reflect.Type
	ptr              uintptr
	length, capacity int
}

// referencedSize excludes the inline storage already counted by the caller.
func referencedSize(v reflect.Value, seen map[visit]bool) uintptr {
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return 0
		}
		key := visit{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			key.length, key.capacity = v.Len(), v.Cap()
		}
		if seen[key] {
			return 0
		}
		seen[key] = true
	}
	var size uintptr
	switch v.Kind() {
	case reflect.String:
		return uintptr(v.Len())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			elem := v.Elem()
			return elem.Type().Size() + referencedSize(elem, seen)
		}
	case reflect.Struct:
		// A timestamp's location is shared, not owned by each timestamp.
		if v.Type() == reflect.TypeFor[time.Time]() {
			return 0
		}
		for i := range v.NumField() {
			size += referencedSize(v.Field(i), seen)
		}
	case reflect.Slice, reflect.Array:
		elem := v.Type().Elem()
		if v.Kind() == reflect.Slice {
			size = uintptr(v.Cap()) * elem.Size()
		}
		// Numeric vectors need no per-element traversal.
		switch elem.Kind() {
		case reflect.Array, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.String, reflect.Struct:
			for i := range v.Len() {
				size += referencedSize(v.Index(i), seen)
			}
		}
	case reflect.Map:
		// Estimate a small map or a power of two slots at up to 7/8 occupancy.
		slots := uintptr(8)
		for v.Len() > 8 && uintptr(v.Len()) > slots/8*7 {
			slots *= 2
		}
		size = 48 + slots*(v.Type().Key().Size()+v.Type().Elem().Size())
		for iter := v.MapRange(); iter.Next(); {
			size += referencedSize(iter.Key(), seen) + referencedSize(iter.Value(), seen)
		}
	}
	return size
}
