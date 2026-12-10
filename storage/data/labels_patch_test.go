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
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLabelsPatchMerge(t *testing.T) {
	current := map[string]any{"nested": map[string]any{"drop": "x", "keep": "y"}, "tags": []string{"old"}}
	doc := `{"Labels":{"nested":{"drop":null,"id":9007199254740993},"tags":["new"]}}`
	got, err := (LabelsPatch{MediaType: "application/merge-patch+json", Document: []byte(doc)}).Apply(current)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"nested": map[string]any{"id": json.Number("9007199254740993"), "keep": "y"}, "tags": []any{"new"}}, got)
	require.Equal(t, map[string]any{"drop": "x", "keep": "y"}, current["nested"])
}

func TestLabelsPatchOperations(t *testing.T) {
	current := map[string]any{"a/b~c": json.Number("9007199254740993"), "list": []string{"x", "y"}}
	doc := `[
		{"op":"test","path":"/Labels/a~1b~0c","value":9007199254740993.0},
		{"op":"copy","from":"/Labels/a~1b~0c","path":"/Labels/copy"},
		{"op":"remove","path":"/Labels/a~1b~0c"},
		{"op":"move","from":"/Labels/list/0","path":"/Labels/list/-"},
		{"op":"replace","path":"/Labels/list/0","value":"<"},
		{"op":"add","path":"/Labels/list/0","value":"new","extension":true}]`
	got, err := (LabelsPatch{"application/json-patch+json", []byte(doc), 0}).Apply(current)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"copy": json.Number("9007199254740993"), "list": []any{"new", "<", "x"}}, got)
	require.Equal(t, []string{"x", "y"}, current["list"])
}

func TestLabelsPatchValidatesOnlyFinalLabels(t *testing.T) {
	// Negative-looking and empty object member names are valid pointers, not array indices.
	doc := `[
		{"op":"add","path":"/Labels","value":{"-1":{"":true},"tmp":"not kept"}},
		{"op":"test","path":"/Labels/-1/","value":true},
		{"op":"replace","path":"/Labels/-1/","value":1e400},
		{"op":"remove","path":"/Labels/tmp"}]`
	want := map[string]any{"-1": map[string]any{"": json.Number("1e400")}}
	got, err := (LabelsPatch{"application/json-patch+json", []byte(doc), len(`{"-1":{"":1e400}}`)}).Apply(nil)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestLabelsPatchInvalid(t *testing.T) {
	current := map[string]any{"list": []string{"first"}, "id": json.Number("9007199254740993")}
	const ops = "application/json-patch+json"
	const merge = "application/merge-patch+json"
	for _, tc := range []struct{ media, doc string }{
		{merge, `null`}, {merge, `{"labels":1}`}, {merge, `{"Labels":{},"Comment":null}`},
		{merge, `{"Labels":{}} {}`}, {merge, `{"Labels":null,"Labels":1}`}, {merge, `{"Labels":[1,"two"]}`},
		{"application/json", `{}`}, {ops, `null`}, {ops, `{}`}, {ops, `[null]`},
		{ops, `[{"op":"add","path":"/Labels"}]`}, {ops, `[{"op":"test","path":"/Labels"}]`},
		{ops, `[{"op":"copy","path":"/Labels"}]`}, {ops, `[{"op":"add","path":"","value":1}]`},
		{ops, `[{"op":"replace","path":"/LabelsX","value":1}]`}, {ops, `[{"op":"copy","path":"/Labels/x","from":"/Comment"}]`},
		{ops, `[{"op":"remove","path":"/Labels/list/0","from":"/Comment"}]`}, {ops, `[{"op":"remove","path":"/Labels/~2"}]`},
		{ops, `[{"op":"add","path":"/Labels/list/-1","value":"z"}]`}, {ops, `[{"op":"remove","path":"/Labels/list/+0"}]`},
		{ops, `[{"op":"remove","path":"/Labels/list/00"}]`}, {ops, `[{"op":"copy","path":"/Labels/x","from":"/Labels/~"}]`},
		{ops, `[{"op":"merge","path":"/Labels"}]`}, {ops, `[{"op":"remove","op":"test","path":"/Labels","value":null}]`},
		{ops, `[{"Op":"remove","path":"/Labels"}]`}, {ops, `[{"op":"move","from":"/Labels","path":"/Labels/x"}]`},
		{ops, `[{"op":"remove","path":"/Labels/id"},{"op":"remove","path":"/Labels/id"}]`},
		{ops, `[{"op":"replace","path":"/Labels","value":false}]`},
	} {
		t.Run(tc.doc, func(t *testing.T) {
			got, err := (LabelsPatch{tc.media, []byte(tc.doc), 0}).Apply(current)
			require.ErrorIs(t, err, ErrInvalidLabelsPatch)
			require.Nil(t, got)
		})
	}
	for _, doc := range []string{`[{"op":"test","path":"/Labels/id","value":9007199254740992}]`, `[{"op":"test","path":"/Labels/missing","value":null}]`} {
		_, err := (LabelsPatch{ops, []byte(doc), 0}).Apply(current)
		require.Error(t, err)
	}
	require.Equal(t, map[string]any{"list": []string{"first"}, "id": json.Number("9007199254740993")}, current)
}

func TestLabelsPatchSizeAndClear(t *testing.T) {
	for _, tc := range []struct{ media, doc string }{
		{"application/merge-patch+json", `{"Labels":null}`},
		{"application/json-patch+json", `[{"op":"remove","path":"/Labels"}]`},
		{"application/json-patch+json", `[{"op":"replace","path":"/Labels","value":null}]`},
	} {
		got, err := (LabelsPatch{tc.media, []byte(tc.doc), 1}).Apply("value")
		require.NoError(t, err)
		require.Nil(t, got)
	}
	for _, tc := range []struct{ media, doc string }{{"application/merge-patch+json", `{}`}, {"application/json-patch+json", `[]`}} {
		p := LabelsPatch{tc.media, []byte(tc.doc), len(`"\u003c"`)}
		got, err := p.Apply("<")
		require.NoError(t, err)
		require.Equal(t, "<", got)
		p.MaxSize--
		_, err = p.Apply("<")
		require.ErrorIs(t, err, ErrLabelsTooLarge)
	}
}

func TestLabelsPatchOperationCount(t *testing.T) {
	const op = `{"op":"test","path":"/Labels","value":null}`
	for _, n := range []int{256, 257} {
		doc := `[` + strings.Repeat(op+`,`, n-1) + op + `]`
		_, err := (LabelsPatch{"application/json-patch+json", []byte(doc), 0}).Apply(nil)
		if n == 256 {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrLabelsTooLarge)
		}
	}
}

func TestLabelsPatchBoundsOperationWork(t *testing.T) {
	const lookup = `{"op":"test","path":"/Labels/tag","value":"ok"}`
	const move = `{"op":"move","from":"/Labels/a","path":"/Labels/b"},{"op":"move","from":"/Labels/b","path":"/Labels/a"}`
	large := strings.Repeat("x", 128<<10)
	for _, tc := range []struct {
		name, ops string
		current   map[string]any
	}{
		{"lookups", strings.Repeat(lookup+`,`, 80) + lookup, map[string]any{"tag": "ok", "a": large}},
		{"moves", strings.Repeat(move+`,`, 40) + move, map[string]any{"a": large}},
		{"after add", `{"op":"add","path":"/Labels/a","value":"` + large + `"},` + strings.Repeat(lookup+`,`, 80) + lookup, map[string]any{"tag": "ok"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (LabelsPatch{"application/json-patch+json", []byte(`[` + tc.ops + `]`), 0}).Apply(tc.current)
			require.ErrorIs(t, err, ErrLabelsTooLarge)
			require.Nil(t, got)
		})
	}
}

func TestLabelsPatchBoundsOperationInputs(t *testing.T) {
	const media = "application/json-patch+json"
	_, err := (LabelsPatch{media, []byte(`[]`), 0}).Apply(strings.Repeat("x", 1<<20))
	require.ErrorIs(t, err, ErrLabelsTooLarge)
	_, err = (LabelsPatch{media, []byte(strings.Repeat(" ", 1<<20) + `[]`), 0}).Apply(nil)
	require.ErrorIs(t, err, ErrLabelsTooLarge)
}

func TestLabelsPatchAllowsRepeatedSmallCopies(t *testing.T) {
	const op = `{"op":"copy","from":"/Labels/tag","path":"/Labels/tags/-"}`
	doc := `[` + strings.Repeat(op+`,`, 31) + op + `]`
	current := map[string]any{"tag": "ok", "tags": []string{}, "data": strings.Repeat("x", 32<<10)}
	got, err := (LabelsPatch{"application/json-patch+json", []byte(doc), 0}).Apply(current)
	require.NoError(t, err)
	require.Len(t, got.(map[string]any)["tags"], 32)
}

func TestLabelsPatchBoundsCopiesWithoutQuota(t *testing.T) {
	// Copy into a new key each time, so each intermediate result doubles.
	var body strings.Builder
	body.WriteByte('[')
	for i := range 40 {
		fmt.Fprintf(&body, `{"op":"copy","from":"/Labels","path":"/Labels/%d"},`, i)
	}
	body.WriteString(`{"op":"remove","path":"/Labels"}]`)
	_, err := (LabelsPatch{"application/json-patch+json", []byte(body.String()), 0}).Apply(map[string]any{"data": strings.Repeat("x", 4096)})
	require.ErrorIs(t, err, ErrLabelsTooLarge)
}
