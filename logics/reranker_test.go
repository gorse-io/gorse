// Copyright 2025 gorse Project Authors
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

package logics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorse-io/gorse/common/reranker"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestReranker(t *testing.T) {
	s := reranker.NewMockServer()
	go func() {
		err := s.Start()
		if err != nil && err != http.ErrServerClosed {
			panic(err)
		}
	}()
	s.Ready()
	defer s.Close()

	reranker, err := NewReranker(config.RerankerAPIConfig{
		AuthToken:        s.AuthToken(),
		URL:              s.URL(),
		Model:            "gte-rerank",
		QueryTemplate:    "{{ user.UserId }} is a {{ user.Comment }} watched the following movies recently: {% for item in feedback %}{{ item.Comment }}, {% endfor %}",
		DocumentTemplate: "{{ item.Comment }}",
	})
	assert.NoError(t, err)

	items, err := reranker.Rank(t.Context(), &data.User{
		UserId:  "Tom",
		Comment: "horror movie enthusiast",
	}, []*FeedbackItem{
		{ItemId: "tt0387564", Comment: "Saw"},
		{ItemId: "tt0432348", Comment: "Saw II"},
		{ItemId: "tt0435761", Comment: "Saw III"},
	}, []*data.Item{
		{ItemId: "tt1233227", Comment: "Harry Potter and the Half-Blood Prince"},
		{ItemId: "tt0926084", Comment: "Harry Potter and the Deathly Hallows: Part 1"},
		{ItemId: "tt0890870", Comment: "Saw IV"},
		{ItemId: "tt1132626", Comment: "Saw VI"},
		{ItemId: "tt0435761", Comment: "Saw V"},
	})
	assert.NoError(t, err)
	assert.Equal(t, []cache.Score{
		{Id: "tt1233227", Score: 1},
		{Id: "tt0926084", Score: 0.5},
		{Id: "tt0890870", Score: 0.3333333333333333},
		{Id: "tt1132626", Score: 0.25},
		{Id: "tt0435761", Score: 0.2},
	}, items)
}

func TestDecision(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		var request struct {
			Model     string `json:"model"`
			State     string `json:"state"`
			Questions map[string]struct {
				Type         string   `json:"type"`
				Instructions string   `json:"instructions"`
				Criteria     []string `json:"criteria"`
			} `json:"questions"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "test-model", request.Model)
		require.Equal(t, "u1: history", request.State)
		require.Len(t, request.Questions, 2)
		require.Equal(t, "noul", request.Questions["a"].Type)
		require.Equal(t, "{{not a template}} first", request.Questions["a"].Instructions)
		require.Empty(t, request.Questions["a"].Criteria)
		_, _ = w.Write([]byte(`{"answers":{"a":{"type":"noul","noul":0.15},"b":{"type":"noul","noul":0.85}}}`))
	}))
	defer server.Close()
	ranker, err := NewDecision(config.DecisionAPIConfig{AuthToken: "test-key", URL: server.URL, Model: "test-model", StateTemplate: "{{user.UserId}}: {% for f in feedback %}{{f.ItemId}}{% endfor %}", InstructionsTemplate: "{% raw %}{{not a template}}{% endraw %} {{item.Comment}}"})
	require.NoError(t, err)
	scores, err := ranker.Rank(t.Context(), &data.User{UserId: "u1"}, []*FeedbackItem{{Item: data.Item{ItemId: "history"}}}, []*data.Item{{ItemId: "a", Comment: "first"}, {ItemId: "b", Comment: "second"}})
	require.NoError(t, err)
	require.Equal(t, []cache.Score{{Id: "b", Score: 0.85}, {Id: "a", Score: 0.15}}, scores)
	scores, err = ranker.Rank(t.Context(), nil, nil, nil)
	require.NoError(t, err)
	require.Empty(t, scores)
}

func TestRankerErrors(t *testing.T) {
	_, err := NewReranker(config.RerankerAPIConfig{QueryTemplate: "{% if %}"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"answers":{},"results":[{"index":-1}]}`))
	}))
	defer server.Close()
	items := []*data.Item{{ItemId: "a"}}
	d, err := NewDecision(config.DecisionAPIConfig{URL: server.URL, Model: "test", StateTemplate: "test", InstructionsTemplate: "test"})
	require.NoError(t, err)
	_, err = d.Rank(t.Context(), &data.User{}, nil, items)
	assert.Equal(t, codes.Internal, status.Code(err))
	r, err := NewReranker(config.RerankerAPIConfig{URL: server.URL, QueryTemplate: "test", DocumentTemplate: "test"})
	require.NoError(t, err)
	_, err = r.Rank(t.Context(), &data.User{}, nil, items)
	assert.Equal(t, codes.Internal, status.Code(err))
}

func TestRankerRequestErrors(t *testing.T) {
	var r rankerBase
	err := r.retry(t.Context(), func() error { return &reranker.APIError{StatusCode: http.StatusUnauthorized} })
	assert.Equal(t, codes.Internal, status.Code(err))
	attempts := 0
	err = r.retry(t.Context(), func() error { attempts++; return &reranker.APIError{StatusCode: http.StatusServiceUnavailable} })
	assert.Equal(t, 3, attempts)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
