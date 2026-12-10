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
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"

	"github.com/go-rotini/jsonc"
)

var (
	ErrInvalidLabelsPatch = errors.New("invalid labels patch")
	ErrLabelsTooLarge     = errors.New("labels size exceeds limit")
	ErrLabelsConflict     = errors.New("labels patch conflict")
)

const (
	maxLabelPatchInput = 1 << 20 // combined JSON Patch and serialized current document
	maxLabelPatchWork  = 8 << 20 // cumulative estimated tree bytes visited or cloned
)

// LabelsPatch modifies only Labels, never other fields of the stored record.
type LabelsPatch struct {
	MediaType string
	Document  []byte
	MaxSize   int
}

// Apply returns the patched labels without modifying current.
func (p LabelsPatch) Apply(current any) (any, error) {
	raw, err := json.Marshal(struct{ Labels any }{current})
	if err != nil {
		return nil, err
	}
	document := jsontext.Value(p.Document)
	if p.MediaType == "application/json-patch+json" && len(raw) > maxLabelPatchInput-len(document) {
		return nil, fmt.Errorf("%w: JSON Patch inputs exceed work limit", ErrLabelsTooLarge)
	}
	if !document.IsValid() {
		return nil, fmt.Errorf("%w: malformed JSON", ErrInvalidLabelsPatch)
	}
	var labels any
	switch p.MediaType {
	case "application/merge-patch+json":
		labels, err = applyLabelMerge(raw, document)
	case "application/json-patch+json":
		labels, err = applyLabelOperations(raw, document)
	default:
		return nil, fmt.Errorf("%w: unsupported media type %q", ErrInvalidLabelsPatch, p.MediaType)
	}
	if errors.Is(err, ErrLabelsTooLarge) {
		return nil, err
	}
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

func decodeLabelOperations(document jsontext.Value) (jsonc.Patch, error) {
	if document.Kind() != '[' {
		return nil, errors.New("expected an array of operations")
	}
	// Unmarshal case-sensitively and distinguish absent operands from JSON null.
	d := jsontext.NewDecoder(bytes.NewReader(document))
	if _, err := d.ReadToken(); err != nil { // opening '['
		return nil, err
	}
	var patch jsonc.Patch
	for i := 0; d.PeekKind() != ']'; i++ {
		if i == 256 {
			return nil, fmt.Errorf("%w: JSON Patch exceeds 256 operations", ErrLabelsTooLarge)
		}
		var op struct {
			Op    string           `json:"op"`
			Path  jsontext.Pointer `json:"path"`
			From  jsontext.Value   `json:"from"`
			Value jsontext.Value   `json:"value"`
		}
		if err := jsonv2.UnmarshalDecode(d, &op); err != nil {
			return nil, err
		}
		if !scopedLabelPointer(op.Path) {
			return nil, fmt.Errorf("operation %d: invalid Labels path", i)
		}
		step := jsonc.PatchOp{Op: op.Op, Path: string(op.Path)}
		if op.From != nil || op.Op == "copy" || op.Op == "move" {
			var from jsontext.Pointer
			if jsonv2.Unmarshal(op.From, &from) != nil || !scopedLabelPointer(from) {
				return nil, fmt.Errorf("operation %d: invalid Labels source path", i)
			}
			step.From = string(from)
		}
		switch op.Op {
		case "add", "replace", "test":
			v, err := jsonc.Parse(op.Value)
			if err != nil {
				return nil, fmt.Errorf("operation %d: invalid value: %w", i, err)
			}
			step.Value = v.Root
		case "copy", "move", "remove":
		default:
			return nil, fmt.Errorf("operation %d: unsupported op %q", i, op.Op)
		}
		patch = append(patch, step)
	}
	return patch, nil
}

func applyLabelOperations(current []byte, document jsontext.Value) (any, error) {
	patch, err := decodeLabelOperations(document)
	if err != nil {
		return nil, err
	}
	file, err := jsonc.Parse(current)
	if err != nil {
		return nil, err
	}
	root := file.Root
	// Each operation can scan the whole tree; a move can also clone its source.
	// Upper-bound growth within a batch. After a copy, measure the actual tree
	// instead of assuming repeated copies of small leaves double it each time.
	size := labelTreeCost(root)
	budget := maxLabelPatchWork - len(current) - len(document)
	start := 0
	for i, op := range patch {
		switch op.Op {
		case "copy":
			size *= 2
			fallthrough
		case "add", "move", "replace":
			size += 32 + len(op.Path) + labelTreeCost(op.Value)
		case "test":
			budget -= labelTreeCost(op.Value)
		}
		budget -= size
		if budget < 0 {
			return nil, fmt.Errorf("%w: JSON Patch work limit exceeded", ErrLabelsTooLarge)
		}
		if op.Op != "copy" && i+1 < len(patch) {
			continue
		}
		root, err = patch[start : i+1].Apply(root)
		if err != nil {
			return nil, err
		}
		start = i + 1
		if i+1 < len(patch) {
			size = labelTreeCost(root)
		}
	}
	result, err := jsonc.NodeToBytes(root)
	if err != nil {
		return nil, err
	}
	var envelope struct{ Labels any }
	err = decodeLabels(result, &envelope)
	return envelope.Labels, err
}

func labelTreeCost(root *jsonc.Node) int {
	size := 0
	jsonc.Walk(root, func(n *jsonc.Node) bool {
		size += 32 + len(n.Key) + len(n.Value)
		return true
	})
	return size
}

func scopedLabelPointer(p jsontext.Pointer) bool {
	return p.IsValid() && jsontext.Pointer("/Labels").Contains(p)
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
