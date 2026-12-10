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

package data

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// numberParts removes insignificant zeros without expanding the exponent.
// The input is a valid JSON number. Exponents outside int32 cannot describe
// a nonzero BSON decimal or float64 within the storage document size limit.
func numberParts(s string) (digits string, exponent int64, ok bool) {
	mantissa, power := s, "0"
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa, power = s[:i], s[i+1:]
	}
	mantissa, negative := strings.CutPrefix(mantissa, "-")
	fraction := 0
	if i := strings.IndexByte(mantissa, '.'); i >= 0 {
		fraction = len(mantissa) - i - 1
		mantissa = mantissa[:i] + mantissa[i+1:]
	}
	mantissa = strings.TrimLeft(mantissa, "0")
	if mantissa == "" {
		return "0", 0, true
	}
	digits = strings.TrimRight(mantissa, "0")
	exponent, err := strconv.ParseInt(power, 10, 32)
	exponent += int64(len(mantissa) - len(digits) - fraction)
	if negative {
		digits = "-" + digits
	}
	return digits, exponent, err == nil
}

// Keep the float64 values expected by embedding and expression consumers only
// if encoding the float as JSON gives back the original decimal number.
func storedJSONNumber(n json.Number) any {
	f, err := n.Float64()
	// Beyond 2^53, even the shortest round-trip text can conceal a different
	// binary integer (1000000000000000100 prints that way but rounds to ...128).
	if err == nil && f > -(1<<53) && f < 1<<53 {
		raw, _ := json.Marshal(f) // ParseFloat rejects infinities for valid JSON numbers.
		if string(raw) == n.String() {
			return f
		}
		a, ea, ok := numberParts(n.String())
		b, eb, _ := numberParts(string(raw))
		if ok && a == b && ea == eb {
			return f
		}
	}
	return n
}

// Rewrite numbers in a freshly decoded JSON tree, including vectors.
func mapLabelNumbers(v any, convert func(json.Number) (any, error)) (any, error) {
	var err error
	switch x := v.(type) {
	case json.Number:
		return convert(x)
	case []any:
		for k, n := range x {
			if x[k], err = mapLabelNumbers(n, convert); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for k, n := range x {
			if x[k], err = mapLabelNumbers(n, convert); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

func decodeStoredLabels(raw []byte, dst *any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if len(bytes.Trim(raw[d.InputOffset():], " 	\n\r")) != 0 {
		return errors.New("trailing data after labels")
	}
	var err error
	*dst, err = mapLabelNumbers(*dst, func(n json.Number) (any, error) { return storedJSONNumber(n), nil })
	return err
}
