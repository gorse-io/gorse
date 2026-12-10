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
	"encoding/json/jsontext"
	"errors"
	"fmt"
)

var (
	ErrInvalidLabelsPatch = errors.New("invalid labels patch")
	ErrLabelsTooLarge     = errors.New("labels size exceeds limit")
	ErrLabelsConflict     = errors.New("labels patch conflict")
)

// LabelsPatch modifies only Labels, never other fields of the stored record.
type LabelsPatch struct {
	Document []byte
	MaxSize  int
}

// Apply returns the patched labels without modifying current.
func (p LabelsPatch) Apply(current any) (any, error) {
	raw, err := json.Marshal(struct{ Labels any }{current})
	if err != nil {
		return nil, err
	}
	document := jsontext.Value(p.Document)
	if !document.IsValid() {
		return nil, fmt.Errorf("%w: malformed JSON", ErrInvalidLabelsPatch)
	}
	labels, err := applyLabelMerge(raw, document)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
	}
	if err := ValidateLabels(labels); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
	}
	if p.MaxSize > 0 && labels != nil {
		encoded, err := json.Marshal(labels)
		if err != nil {
			return nil, err
		}
		if len(encoded) > p.MaxSize {
			return nil, fmt.Errorf("%w (%d > %d bytes)", ErrLabelsTooLarge, len(encoded), p.MaxSize)
		}
	}
	return labels, nil
}

func decodeLabels(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}

func applyLabelMerge(current []byte, document jsontext.Value) (any, error) {
	if document.Kind() != '{' {
		return nil, errors.New("expected an object")
	}
	var patch, target map[string]any
	if err := decodeLabels(document, &patch); err != nil {
		return nil, err
	}
	for k := range patch {
		if k != "Labels" {
			return nil, errors.New("only Labels may be patched")
		}
	}
	if err := decodeLabels(current, &target); err != nil {
		return nil, err
	}
	mergeLabelValue(target, patch)
	return target["Labels"], nil
}

// RFC 7396: only objects merge recursively; all other values replace.
func mergeLabelValue(current, patch any) any {
	obj, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	target, ok := current.(map[string]any)
	if !ok {
		target = make(map[string]any)
	}
	for k, v := range obj {
		if v == nil {
			delete(target, k)
		} else {
			target[k] = mergeLabelValue(target[k], v)
		}
	}
	return target
}
