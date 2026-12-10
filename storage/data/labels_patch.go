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
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"

	jsonpatch "github.com/evanphx/json-patch/v5"
)

var (
	ErrInvalidLabelsPatch = errors.New("invalid labels patch")
	ErrLabelsTooLarge     = errors.New("labels size exceeds limit")
	ErrLabelsConflict     = errors.New("labels patch conflict")
)

type labelsSizeLimitKey struct{}

// WithLabelsSizeLimit applies the local configuration's quota to a label merge.
// This value is not part of a patch and is never sent over the wire.
func WithLabelsSizeLimit(ctx context.Context, limit int) context.Context {
	return context.WithValue(ctx, labelsSizeLimitKey{}, limit)
}

func labelsSizeLimit(ctx context.Context) int {
	limit, _ := ctx.Value(labelsSizeLimitKey{}).(int)
	return limit
}

// mergeStoredLabels distinguishes omitted Labels (nil) from an explicit JSON
// null (json.RawMessage("null")). Decode into a fresh tree so neither caller's
// value is mutated and numeric tokens are not converted through float64.
func mergeStoredLabels(current, delta any, maxSize int) (any, error) {
	// Wrap the value in an object so null, scalar and array labels use the
	// same merge path as object labels. The wire payload is the value alone.
	type envelope struct{ Labels any }
	raw, err := json.Marshal(envelope{current})
	if err != nil {
		return nil, err
	}
	if delta != nil {
		patch, err := json.Marshal(envelope{delta})
		if err != nil || !jsontext.Value(patch).IsValid() {
			return nil, fmt.Errorf("%w: malformed label value", ErrInvalidLabelsPatch)
		}
		raw, err = jsonpatch.MergePatch(raw, patch)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
		}
	}
	var result envelope
	if err := decodeLabels(raw, &result); err != nil {
		return nil, err
	}
	labels := result.Labels
	if err := ValidateLabels(labels); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
	}
	if maxSize > 0 && labels != nil {
		encoded, err := json.Marshal(labels)
		if err != nil {
			return nil, err
		}
		if len(encoded) > maxSize {
			return nil, fmt.Errorf("%w (%d > %d bytes)", ErrLabelsTooLarge, len(encoded), maxSize)
		}
	}
	return labels, nil
}

func decodeLabels(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}
