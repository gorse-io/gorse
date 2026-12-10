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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLabelsPatchMerge(t *testing.T) {
	current := map[string]any{"nested": map[string]any{"drop": "x", "keep": "y"}, "tags": []string{"old"}}
	doc := `{"nested":{"drop":null,"id":9007199254740993},"tags":["new"]}`
	got, err := mergeStoredLabels(current, json.RawMessage(doc), 0)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"nested": map[string]any{"id": json.Number("9007199254740993"), "keep": "y"}, "tags": []any{"new"}}, got)
	require.Equal(t, map[string]any{"drop": "x", "keep": "y"}, current["nested"])
}

func TestLabelsPatchChangesRootType(t *testing.T) {
	for _, current := range []any{nil, "old", []string{"old"}} {
		got, err := mergeStoredLabels(current, json.RawMessage(`{"new":{"drop":null,"id":9007199254740993}}`), 0)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"new": map[string]any{"id": json.Number("9007199254740993")}}, got)
	}
}

func TestLabelsPatchInvalid(t *testing.T) {
	for _, doc := range []string{`true`, `{} {}`, `{"key":null,"key":1}`, `[1,"two"]`} {
		t.Run(doc, func(t *testing.T) {
			_, err := mergeStoredLabels(nil, json.RawMessage(doc), 0)
			require.ErrorIs(t, err, ErrInvalidLabelsPatch)
		})
	}
}

func TestLabelsPatchSizeAndClear(t *testing.T) {
	got, err := mergeStoredLabels("value", json.RawMessage(`null`), 1)
	require.NoError(t, err)
	require.Nil(t, got)
	limit := len(`"\u003c"`)
	got, err = mergeStoredLabels("<", nil, limit)
	require.NoError(t, err)
	require.Equal(t, "<", got)
	limit--
	_, err = mergeStoredLabels("<", nil, limit)
	require.ErrorIs(t, err, ErrLabelsTooLarge)
}
