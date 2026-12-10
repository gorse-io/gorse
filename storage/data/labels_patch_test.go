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
	doc := `{"Labels":{"nested":{"drop":null,"id":9007199254740993},"tags":["new"]}}`
	got, err := (LabelsPatch{Document: []byte(doc)}).Apply(current)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"nested": map[string]any{"id": json.Number("9007199254740993"), "keep": "y"}, "tags": []any{"new"}}, got)
	require.Equal(t, map[string]any{"drop": "x", "keep": "y"}, current["nested"])
}

func TestLabelsPatchInvalid(t *testing.T) {
	for _, doc := range []string{`null`, `[]`, `{"labels":1}`, `{"Labels":{},"Comment":null}`, `{"Labels":{}} {}`, `{"Labels":null,"Labels":1}`, `{"Labels":[1,"two"]}`} {
		t.Run(doc, func(t *testing.T) {
			_, err := (LabelsPatch{Document: []byte(doc)}).Apply(nil)
			require.ErrorIs(t, err, ErrInvalidLabelsPatch)
		})
	}
}

func TestLabelsPatchSizeAndClear(t *testing.T) {
	got, err := (LabelsPatch{Document: []byte(`{"Labels":null}`), MaxSize: 1}).Apply("value")
	require.NoError(t, err)
	require.Nil(t, got)
	p := LabelsPatch{Document: []byte(`{}`), MaxSize: len(`"\u003c"`)}
	got, err = p.Apply("<")
	require.NoError(t, err)
	require.Equal(t, "<", got)
	p.MaxSize--
	_, err = p.Apply("<")
	require.ErrorIs(t, err, ErrLabelsTooLarge)
}
