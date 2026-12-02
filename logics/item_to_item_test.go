// Copyright 2024 gorse Project Authors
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
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/stretchr/testify/suite"
)

type ItemToItemTestSuite struct {
	suite.Suite
	dataClient   data.Database
	vectorClient vectors.Database
}

func (suite *ItemToItemTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	var err error
	suite.dataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.Require().NoError(err)
	suite.Require().NoError(suite.dataClient.Init())
	suite.vectorClient, err = vectors.Open(fmt.Sprintf("xvec://%s/vectors", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.NoError(suite.vectorClient.Init())
}

func (suite *ItemToItemTestSuite) TearDownTest() {
	suite.NoError(suite.dataClient.Close())
	suite.NoError(suite.vectorClient.Close())
}

func (suite *ItemToItemTestSuite) TestColumnFunc() {
	ctx := suite.T().Context()
	cfg := config.ItemToItemConfig{Name: "column", Type: "embedding", Column: "item.Labels.description"}
	collection := vectors.ItemToItemCollection(cfg.Name)
	item2item, err := newEmbeddingItemToItem(cfg, time.Now(), &ItemToItemOptions{
		Context: ctx, VectorClient: suite.vectorClient,
	})
	suite.NoError(err)

	// Add success
	suite.NoError(item2item.Add(&data.Item{
		ItemId: "1",
		Labels: map[string]any{
			"description": []float32{0.1, 0.2, 0.3},
		},
	}, nil))
	suite.NoError(item2item.Clean())
	count, err := suite.vectorClient.CountVectors(ctx, collection)
	suite.NoError(err)
	suite.Equal(int64(1), count)

	// Hidden
	suite.NoError(item2item.Add(&data.Item{
		ItemId:   "2",
		IsHidden: true,
		Labels: map[string]any{
			"description": []float32{0.1, 0.2, 0.3},
		},
	}, nil))
	suite.NoError(item2item.Clean())
	count, err = suite.vectorClient.CountVectors(ctx, collection)
	suite.NoError(err)
	suite.Equal(int64(2), count)

	// Dimension does not match
	suite.NoError(item2item.Add(&data.Item{
		ItemId: "1",
		Labels: map[string]any{
			"description": []float32{0.1, 0.2},
		},
	}, nil))
	suite.NoError(item2item.Clean())
	count, err = suite.vectorClient.CountVectors(ctx, collection)
	suite.NoError(err)
	suite.Equal(int64(2), count)

	// Type does not match
	suite.NoError(item2item.Add(&data.Item{
		ItemId: "1",
		Labels: map[string]any{
			"description": "hello",
		},
	}, nil))
	suite.NoError(item2item.Clean())
	count, err = suite.vectorClient.CountVectors(ctx, collection)
	suite.NoError(err)
	suite.Equal(int64(2), count)

	// Column does not exist
	suite.NoError(item2item.Add(&data.Item{
		ItemId: "2",
		Labels: []float32{0.1, 0.2, 0.3},
	}, nil))
	suite.NoError(item2item.Clean())
	count, err = suite.vectorClient.CountVectors(ctx, collection)
	suite.NoError(err)
	suite.Equal(int64(2), count)
}

func (suite *ItemToItemTestSuite) TestRefreshItemEmbeddings() {
	ctx := suite.T().Context()
	cfg := config.ItemToItemConfig{Name: "incremental", Type: "embedding", Column: `item.Comment == "skip" ? nil : item.Labels.v`}
	coll := vectors.ItemToItemCollection(cfg.Name)
	refresh := func(ids []string, items map[string]data.Item) error {
		return RefreshItemEmbeddings(ctx, suite.vectorClient, cfg, vectors.VectorConfig{}, ids, items, time.Now())
	}
	suite.Require().NoError(refresh([]string{"absent"}, nil))
	collections, err := suite.vectorClient.ListCollections(ctx)
	suite.Require().NoError(err)
	suite.Empty(collections)
	ids := []string{"changed", "gone", "wrong", "filtered", "keep"}
	items := map[string]data.Item{}
	for _, id := range ids {
		items[id] = data.Item{ItemId: id, Labels: map[string]any{"v": []float32{1, 2}}}
	}
	suite.Require().NoError(refresh(ids, items))
	items["changed"] = data.Item{ItemId: "changed", IsHidden: true, Categories: []string{"new"}, Labels: map[string]any{"v": []float32{3, 4}}}
	items["wrong"] = data.Item{ItemId: "wrong", Labels: map[string]any{"v": []float32{3}}}
	items["filtered"] = data.Item{ItemId: "filtered", Comment: "skip", Labels: items["keep"].Labels}
	delete(items, "gone")
	delete(items, "keep")
	suite.Require().NoError(refresh(ids[:4], items))
	got, err := suite.vectorClient.GetVectors(ctx, coll, ids)
	suite.Require().NoError(err)
	suite.Require().Len(got, 2)
	suite.Equal("changed", got[0].Id)
	suite.True(got[0].IsHidden)
	suite.Equal([]string{"new"}, got[0].Categories)
	suite.Equal([]float32{3, 4}, got[0].Float32Values())
	suite.Equal("keep", got[1].Id)
}

func (suite *ItemToItemTestSuite) TestEmbedding() {
	timestamp := time.Now()
	cfg := config.ItemToItemConfig{Name: "embedding", Type: "embedding", Column: "item.Labels.description"}
	item2item, err := newEmbeddingItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: suite.T().Context(), VectorClient: suite.vectorClient,
	})
	suite.NoError(err)

	for i := range 100 {
		suite.NoError(item2item.Add(&data.Item{
			ItemId: strconv.Itoa(i),
			Labels: map[string]any{
				"description": []float32{0.1 * float32(i), 0.2 * float32(i), 0.3 * float32(i)},
			},
		}, nil))
	}
	suite.NoError(item2item.Clean())

	suite.Require().NoError(suite.dataClient.BatchInsertItems(suite.T().Context(), []data.Item{{ItemId: "0", Labels: map[string]any{"description": []float32{0, 0, 0}}}}))
	scores, err := QueryItemToItem(suite.T().Context(), suite.dataClient, suite.vectorClient, cfg, "0", nil, 10)
	suite.NoError(err)
	suite.Len(scores, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i), scores[i-1].Id)
	}
}

func (suite *ItemToItemTestSuite) TestClean() {
	ctx := suite.T().Context()
	timestamp := time.Now().UTC().Truncate(time.Millisecond)
	cfg := config.ItemToItemConfig{Name: "cleanup", Type: "tags", Column: "item.Labels"}
	collection := vectors.ItemToItemCollection(cfg.Name)
	suite.Require().NoError(suite.vectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{}))
	suite.Require().NoError(suite.vectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "stale", Indices: []uint32{0}, Values: []float32{1}, Timestamp: timestamp.Add(-time.Hour)},
		{Id: "current", Indices: []uint32{0}, Values: []float32{1}, Timestamp: timestamp},
	}))

	item2item, err := NewItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: ctx, VectorClient: suite.vectorClient, TagsIDF: []float32{1},
	})
	suite.Require().NoError(err)
	suite.Require().NoError(item2item.Add(&data.Item{ItemId: "new", Labels: []dataset.ID{0}}, nil))
	suite.Require().NoError(item2item.Clean())

	stored, err := suite.vectorClient.GetVectors(ctx, collection, []string{"stale", "current", "new"})
	suite.Require().NoError(err)
	suite.Require().Len(stored, 3)
	suite.Equal("stale", stored[0].Id)
	suite.Equal("current", stored[1].Id)
	suite.Equal("new", stored[2].Id)
}

func (suite *ItemToItemTestSuite) TestHidden() {
	timestamp := time.Now()
	cfg := config.ItemToItemConfig{Name: "hidden", Type: "embedding", Column: "item.Labels.description"}
	item2item, err := newEmbeddingItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: suite.T().Context(), VectorClient: suite.vectorClient,
	})
	suite.NoError(err)

	items := []data.Item{
		{
			ItemId: "visible_1",
			Labels: map[string]any{
				"description": []float32{0.0, 0.0, 0.0},
			},
		},
		{
			ItemId: "visible_2",
			Labels: map[string]any{
				"description": []float32{0.1, 0.0, 0.0},
			},
		},
		{
			ItemId:   "hidden_1",
			IsHidden: true,
			Labels: map[string]any{
				"description": []float32{0.05, 0.0, 0.0},
			},
		},
	}
	suite.Require().NoError(suite.dataClient.BatchInsertItems(suite.T().Context(), items))
	for i := range items {
		suite.NoError(item2item.Add(&items[i], nil))
	}
	suite.NoError(item2item.Clean())

	// hidden item should have similar items generated from non-hidden index
	hiddenScores, err := QueryItemToItem(suite.T().Context(), suite.dataClient, suite.vectorClient, cfg, "hidden_1", nil, 2)
	suite.NoError(err)
	suite.Len(hiddenScores, 2)
	for _, score := range hiddenScores {
		suite.NotEqual("hidden_1", score.Id)
	}

	// non-hidden item should never get hidden item in similarity results
	visibleScores, err := QueryItemToItem(suite.T().Context(), suite.dataClient, suite.vectorClient, cfg, "visible_1", nil, 2)
	suite.NoError(err)
	suite.Len(visibleScores, 1)
	for _, score := range visibleScores {
		suite.NotEqual("hidden_1", score.Id)
	}
}

func (suite *ItemToItemTestSuite) TestTags() {
	timestamp := time.Now()
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.ItemToItemConfig{Name: "tags", Type: "tags", Column: "item.Labels"}
	item2item, err := newTagsItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: suite.T().Context(), VectorClient: suite.vectorClient,
	}, idf)
	suite.NoError(err)

	for i := range 100 {
		labels := make(map[string]any)
		for j := 1; j <= 100-i; j++ {
			labels[strconv.Itoa(j)] = []dataset.ID{dataset.ID(j)}
		}
		suite.NoError(item2item.Add(&data.Item{
			ItemId: strconv.Itoa(i),
			Labels: labels,
		}, nil))
	}
	suite.NoError(item2item.Clean())

	scores, err := QueryItemToItem(suite.T().Context(), nil, suite.vectorClient, cfg, "0", nil, 10)
	suite.NoError(err)
	suite.Len(scores, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i), scores[i-1].Id)
	}
}

func (suite *ItemToItemTestSuite) TestUsers() {
	timestamp := time.Now()
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.ItemToItemConfig{Name: "users", Type: "users"}
	item2item, err := newUsersItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: suite.T().Context(), VectorClient: suite.vectorClient,
	}, idf)
	suite.NoError(err)

	for i := range 100 {
		feedback := make([]int32, 0, 100-i)
		for j := 1; j <= 100-i; j++ {
			feedback = append(feedback, int32(j))
		}
		suite.NoError(item2item.Add(&data.Item{ItemId: strconv.Itoa(i)}, feedback))
	}
	suite.NoError(item2item.Clean())

	scores, err := QueryItemToItem(suite.T().Context(), nil, suite.vectorClient, cfg, "0", nil, 10)
	suite.NoError(err)
	suite.Len(scores, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i), scores[i-1].Id)
	}
}

func (suite *ItemToItemTestSuite) TestAuto() {
	timestamp := time.Now()
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.ItemToItemConfig{Name: "auto", Type: "auto"}
	item2item, err := newAutoItemToItem(cfg, timestamp, &ItemToItemOptions{
		Context: suite.T().Context(), VectorClient: suite.vectorClient,
	}, idf, idf)
	suite.NoError(err)

	for i := range 100 {
		item := &data.Item{ItemId: strconv.Itoa(i)}
		feedback := make([]int32, 0, 100-i)
		if i%2 == 0 {
			labels := make(map[string]any)
			for j := 1; j <= 100-i; j++ {
				labels[strconv.Itoa(j)] = []dataset.ID{dataset.ID(j)}
			}
			item.Labels = labels
		} else {
			for j := 1; j <= 100-i; j++ {
				feedback = append(feedback, int32(j))
			}
		}
		suite.NoError(item2item.Add(item, feedback))
	}
	suite.NoError(item2item.Clean())

	scores0, err := QueryItemToItem(suite.T().Context(), nil, suite.vectorClient, cfg, "0", nil, 10)
	suite.NoError(err)
	suite.Len(scores0, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i*2), scores0[i-1].Id)
	}

	scores1, err := QueryItemToItem(suite.T().Context(), nil, suite.vectorClient, cfg, "1", nil, 10)
	suite.NoError(err)
	suite.Len(scores1, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i*2+1), scores1[i-1].Id)
	}
}

type describedCollection struct {
	vectors.Database
	info vectors.CollectionInfo
}

func (db describedCollection) DescribeCollection(context.Context, string) (*vectors.CollectionInfo, error) {
	return &db.info, nil
}

func (suite *ItemToItemTestSuite) TestReuseCollection() {
	ctx := suite.T().Context()
	for _, tc := range []struct {
		name      string
		dimension int
		kind      vectors.QuantizationType
		bits      int
	}{
		{"legacy_empty", -1, vectors.QuantizationNone, 0},
		{"sq_default", 2, vectors.QuantizationSQ, 8},
		{"pq_default", 2, vectors.QuantizationPQ, 8},
		{"rq_default", 2, vectors.QuantizationRQ, 8},
	} {
		suite.Run(tc.name, func() {
			cfg := config.ItemToItemConfig{Name: tc.name, Type: "embedding", Column: "item.Labels.v"}
			name := vectors.ItemToItemCollection(cfg.Name)
			now := time.Now().UTC()
			suite.Require().NoError(suite.vectorClient.AddCollection(ctx, name, 2, vectors.Euclidean, vectors.VectorConfig{}))
			db := describedCollection{suite.vectorClient, vectors.CollectionInfo{Dimension: tc.dimension, Distance: vectors.Euclidean, VectorConfig: vectors.VectorConfig{Type: tc.kind, Bits: tc.bits}}}
			vc := vectors.VectorConfig{Type: tc.kind}
			item := data.Item{ItemId: "incremental", Labels: map[string]any{"v": []float32{1, 2}}}
			suite.Require().NoError(RefreshItemEmbeddings(ctx, db, cfg, vc, []string{item.ItemId}, map[string]data.Item{item.ItemId: item}, now))
			writer := newSimilarityVectorWriter(ctx, db, name, vectors.Euclidean, vc, now, time.Time{}, 1, false)
			suite.Require().NoError(writer.Add(vectors.Vector{Id: "full", Values: []float32{3, 4}, Timestamp: now}))
			got, err := db.GetVectors(ctx, name, []string{"incremental", "full"})
			suite.Require().NoError(err)
			suite.Len(got, 2)
		})
	}
}

func TestItemToItem(t *testing.T) {
	suite.Run(t, new(ItemToItemTestSuite))
}
