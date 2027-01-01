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

package worker

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorse-io/gorse/common/floats"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/common/monitor"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/model/ctr"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"modernc.org/strutil"
)

type PipelineTestSuite struct {
	suite.Suite
	dataClient data.Database
}

func (suite *PipelineTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
}

func (suite *PipelineTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	suite.dataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.NoError(err)
	err = suite.dataClient.Init()
	suite.NoError(err)

	// insert items
	err = suite.dataClient.BatchInsertItems(suite.T().Context(), []data.Item{
		{ItemId: "1"},
		{ItemId: "2"},
		{ItemId: "3"},
		{ItemId: "4"},
		{ItemId: "5"},
	})
	suite.NoError(err)
}

func (suite *PipelineTestSuite) TearDownSuite() {
	err := suite.dataClient.Close()
	suite.NoError(err)
}

func (suite *PipelineTestSuite) TestGetSlice() {
	c := NewItemCache(suite.dataClient)
	items, err := c.GetSlice(suite.T().Context(), []string{"1", "2", "3", "4", "5", "6"})
	suite.NoError(err)
	suite.Equal(5, len(items))
}

func (suite *PipelineTestSuite) TestGetMap() {
	c := NewItemCache(suite.dataClient)
	items, err := c.GetMap(suite.T().Context(), []string{"1", "2", "3", "4", "5", "6"})
	suite.NoError(err)
	suite.Equal(5, len(items))
}

// itemClient generates items and records how often each of them is fetched.
type itemClient struct {
	data.Database
	mu      sync.Mutex
	fetched map[string]int
}

func (c *itemClient) BatchGetItems(_ context.Context, itemIds []string, _ data.GetOptions) ([]data.Item, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fetched == nil {
		c.fetched = make(map[string]int)
	}
	items := make([]data.Item, 0, len(itemIds))
	for _, itemId := range itemIds {
		c.fetched[itemId]++
		if itemId == "missing" {
			continue
		}
		items = append(items, data.Item{
			ItemId:   itemId,
			IsHidden: itemId == "hidden",
			Labels:   map[string]any{"title": "title of " + itemId, "embedding": make([]float32, 512)},
		})
	}
	return items, nil
}

func newTestItemCache(client data.Database, maxItems int) *ItemCache {
	item := data.Item{ItemId: "item-0000", Labels: map[string]any{"title": "title of item-0000", "embedding": make([]uint16, 512)}}
	c := NewItemCache(client)
	c.maxBytes = int64(maxItems) * itemSize(&item)
	return c
}

func TestItemCacheEviction(t *testing.T) {
	client := new(itemClient)
	c := newTestItemCache(client, 20)
	for i := range 200 {
		itemId := fmt.Sprintf("item-%04d", i)
		items, err := c.GetSlice(t.Context(), []string{"hot", itemId})
		assert.NoError(t, err)
		if assert.Len(t, items, 2) {
			assert.Equal(t, "hot", items[0].ItemId)
			assert.Equal(t, itemId, items[1].ItemId)
			assert.Equal(t, "title of "+itemId, items[1].Labels.(map[string]any)["title"])
		}
		assert.LessOrEqual(t, c.current.size+c.previous.size, c.maxBytes)
		assert.LessOrEqual(t, c.current.pool.Count()+c.previous.pool.Count(), 2*(20+2))
	}
	// frequently used items stay, recently used items stay, old items are dropped
	_, err := c.GetSlice(t.Context(), []string{"hot", "item-0199", "item-0000"})
	assert.NoError(t, err)
	assert.Equal(t, 1, client.fetched["hot"])
	assert.Equal(t, 1, client.fetched["item-0199"])
	assert.Equal(t, 2, client.fetched["item-0000"])
}

func TestItemCacheSmallerThanRequest(t *testing.T) {
	itemIds := []string{"hidden", "missing"}
	for i := range 100 {
		itemIds = append(itemIds, fmt.Sprintf("item-%04d", i))
	}
	for _, maxItems := range []int{0, 1, 10} {
		c := newTestItemCache(new(itemClient), maxItems)
		for range 2 {
			items, err := c.GetSlice(t.Context(), itemIds)
			assert.NoError(t, err)
			assert.Equal(t, itemIds[2:], lo.Map(items, func(item *data.Item, _ int) string { return item.ItemId }))
		}
	}
}

func TestItemCacheConcurrent(t *testing.T) {
	c := newTestItemCache(new(itemClient), 20)
	var wg sync.WaitGroup
	for job := range 8 {
		wg.Go(func() {
			for i := range 200 {
				itemIds := []string{"hot", fmt.Sprintf("item-%04d", (i+job*7)%50)}
				items, err := c.GetMap(t.Context(), itemIds)
				assert.NoError(t, err)
				assert.Len(t, items, 2)
			}
		})
	}
	wg.Wait()
	// every item is counted once, also when several jobs stored it at the same time
	for _, generation := range []*itemCacheGeneration{c.current, c.previous} {
		assert.Equal(t, lo.SumBy(lo.Values(generation.items), func(item cachedItem) int64 { return item.size }), generation.size)
	}
	assert.LessOrEqual(t, c.current.size+c.previous.size, c.maxBytes)
}

func TestItemSize(t *testing.T) {
	empty := itemSize(&data.Item{})
	assert.Positive(t, empty)
	for name, tc := range map[string]struct {
		item data.Item
		size int64
	}{
		"comment":          {data.Item{Comment: strings.Repeat("x", 1000)}, 1000},
		"categories":       {data.Item{Categories: []string{strings.Repeat("x", 1000)}}, 1000},
		"embedding":        {data.Item{Labels: make([]uint16, 1000)}, 2000},
		"nested embedding": {data.Item{Labels: map[string]any{"a": map[string]any{"b": make([]uint16, 1000)}}}, 2000},
		"list of strings":  {data.Item{Labels: []any{strings.Repeat("x", 1000), strings.Repeat("y", 1000)}}, 2000},
		"number":           {data.Item{Labels: 1.5}, 8},
		"BSON document": {data.Item{Labels: []any{
			primitive.D{{Key: "text", Value: strings.Repeat("x", 1000)}, {Key: "embedding", Value: primitive.A{1.0, 2.0}}},
			primitive.Binary{Data: make([]byte, 1000)},
		}}, 2000},
	} {
		t.Run(name, func(t *testing.T) {
			assert.GreaterOrEqual(t, itemSize(&tc.item)-empty, tc.size)
		})
	}
}

func TestPipeline(t *testing.T) {
	suite.Run(t, new(PipelineTestSuite))
}

func TestCompressLabelsEmbeddings(t *testing.T) {
	pool := strutil.NewGoPool()

	// Test nil input
	assert.Nil(t, compressLabelsEmbeddings(pool, nil))

	// Test direct string input
	inputString := "tag"
	outputString := compressLabelsEmbeddings(pool, inputString)
	assert.IsType(t, "", outputString)
	assert.Equal(t, inputString, outputString)

	// Test map input preserves keys and values after compression/alignment
	inputMap := map[string]any{
		"category": "books",
		"score":    1.0,
	}
	outputMap := compressLabelsEmbeddings(pool, inputMap)
	assert.IsType(t, map[string]any{}, outputMap)
	compressedMap := outputMap.(map[string]any)
	assert.Contains(t, compressedMap, "category")
	assert.Contains(t, compressedMap, "score")
	assert.Equal(t, "books", compressedMap["category"])
	assert.Equal(t, 1.0, compressedMap["score"])

	// Test embedding vector as []any
	input := []any{1.0, 2.0, 3.0}
	output := compressLabelsEmbeddings(pool, input)
	assert.IsType(t, []uint16{}, output)
	assert.Equal(t, floats.FromFloat32([]float32{1, 2, 3}), output)

	// Test embedding vector as []float32
	input32 := []float32{1.0, 2.0, 3.0}
	output32 := compressLabelsEmbeddings(pool, input32)
	assert.IsType(t, []uint16{}, output32)
	assert.Equal(t, floats.FromFloat32(input32), output32)

	// Test embedding vector as []float64
	input64 := []float64{1.0, 2.0, 3.0}
	output64 := compressLabelsEmbeddings(pool, input64)
	assert.IsType(t, []uint16{}, output64)
	assert.Equal(t, floats.FromFloat32([]float32{1, 2, 3}), output64)

	// Test already compressed []uint16
	inputU16 := floats.FromFloat32([]float32{1, 2, 3})
	outputU16 := compressLabelsEmbeddings(pool, inputU16)
	assert.Equal(t, inputU16, outputU16)

	// Test map with embedding
	mapInput := map[string]any{
		"title":     "test item",
		"embedding": []any{1.0, 2.0, 3.0},
	}
	mapOutput := compressLabelsEmbeddings(pool, mapInput)
	assert.IsType(t, []uint16{}, mapOutput.(map[string]any)["embedding"])
	assert.Equal(t, "test item", mapOutput.(map[string]any)["title"])

	// Test nested map
	nestedInput := map[string]any{
		"features": map[string]any{
			"embedding": []float32{1.0, 2.0},
		},
	}
	nestedOutput := compressLabelsEmbeddings(pool, nestedInput)
	assert.IsType(t, []uint16{}, nestedOutput.(map[string]any)["features"].(map[string]any)["embedding"])

	// Test non-embedding []any (strings)
	strSlice := []any{"tag1", "tag2"}
	strOutput := compressLabelsEmbeddings(pool, strSlice)
	assert.IsType(t, []any{}, strOutput)
	assert.Equal(t, strSlice, strOutput)
}

type sleepFactorizationMachine struct {
	mockFactorizationMachine
}

func (m sleepFactorizationMachine) Predict(userID, itemID string, userFeatures, itemFeatures []ctr.Label) float32 {
	time.Sleep(time.Second)
	return m.mockFactorizationMachine.Predict(userID, itemID, userFeatures, itemFeatures)
}

type ProgressTestSuite struct {
	suite.Suite
	pipeline    *Pipeline
	dataClient  data.Database
	cacheClient cache.Database
}

func (s *ProgressTestSuite) SetupTest() {
	t := s.T()
	log.SetTestLogger(t)
	dir := t.TempDir()
	var err error
	s.dataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", dir), "")
	s.Require().NoError(err)
	s.Require().NoError(s.dataClient.Init())

	s.cacheClient, err = cache.Open(fmt.Sprintf("sqlite://%s/cache.db", dir), "")
	s.Require().NoError(err)
	s.Require().NoError(s.cacheClient.Init())

	cfg := config.GetDefaultConfig()
	cfg.Recommend.Ranker.Type = "fm"
	cfg.Recommend.Ranker.Recommenders = []string{"latest"}
	s.pipeline = &Pipeline{
		Config:                 cfg,
		DataClient:             s.dataClient,
		CacheClient:            s.cacheClient,
		Tracer:                 monitor.NewTracer(t.Name()),
		Jobs:                   1,
		dontskipColdStartUsers: true,
		ClickThroughRateModel:  &sleepFactorizationMachine{},
	}
}

func (s *ProgressTestSuite) SetupSubTest() {
	log.SetTestLogger(s.T())
	s.pipeline.Tracer = monitor.NewTracer(s.T().Name())
}

func (s *ProgressTestSuite) TearDownTest() {
	s.NoError(s.cacheClient.Close())
	s.NoError(s.dataClient.Close())
}

func (s *ProgressTestSuite) TestFinished() {
	for _, count := range []int{0, 1, 1001} {
		s.Run(fmt.Sprint(count), func() {
			previousCount, finalReports := 0, 0
			s.pipeline.Recommend(s.T().Context(), make([]data.User, count), func(completed, throughput int) {
				s.Equal(completed-previousCount, throughput)
				previousCount = completed
				progress := s.pipeline.Tracer.List()
				if s.Len(progress, 1) && progress[0].Status == monitor.StatusComplete {
					finalReports++
					s.Equal(count, completed)
					s.Equal(count, progress[0].Count)
					s.NotZero(progress[0].FinishTime)
				}
			})
			s.Equal(1, finalReports)
		})
	}
}

func (s *ProgressTestSuite) TestTick() {
	s.Require().NoError(s.dataClient.BatchInsertItems(s.T().Context(), []data.Item{
		{ItemId: "1"}, {ItemId: "2"}, {ItemId: "3"},
		{ItemId: "4"}, {ItemId: "5"}, {ItemId: "6"},
	}))
	var completedCounts, throughputs []int
	var statuses []monitor.Status
	synctest.Test(s.T(), func(t *testing.T) {
		s.pipeline.Recommend(t.Context(), []data.User{{UserId: "first"}, {UserId: "second"}}, func(completed, throughput int) {
			completedCounts = append(completedCounts, completed)
			throughputs = append(throughputs, throughput)
			statuses = append(statuses, s.pipeline.Tracer.List()[0].Status)
		})
	})
	s.Equal([]int{1, 2}, completedCounts)
	s.Equal([]int{1, 1}, throughputs)
	s.Equal([]monitor.Status{monitor.StatusRunning, monitor.StatusComplete}, statuses)
}

func (s *ProgressTestSuite) TestCancel() {
	s.Require().NoError(s.dataClient.BatchInsertItems(s.T().Context(), []data.Item{{ItemId: "1"}}))
	users := []data.User{{UserId: "first"}, {UserId: "second"}, {UserId: "third"}}
	var completedCounts, throughputs []int
	synctest.Test(s.T(), func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// Cancel during the second prediction while the third user is still queued.
		time.AfterFunc(1500*time.Millisecond, cancel)
		s.pipeline.Recommend(ctx, users, func(completed, throughput int) {
			completedCounts = append(completedCounts, completed)
			throughputs = append(throughputs, throughput)
		})
		s.ErrorIs(ctx.Err(), context.Canceled)
	})
	s.Equal([]int{2}, completedCounts)
	s.Equal([]int{2}, throughputs)
	s.Equal(monitor.StatusComplete, s.pipeline.Tracer.List()[0].Status)
}

func (s *ProgressTestSuite) TestAlreadyCanceled() {
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()
	calls := 0
	s.pipeline.Recommend(ctx, []data.User{{UserId: "user"}}, func(completed, throughput int) {
		calls++
		s.Zero(completed)
		s.Zero(throughput)
	})
	s.Equal(1, calls)
}

func (s *ProgressTestSuite) TestNilCallback() {
	s.pipeline.Recommend(s.T().Context(), []data.User{{UserId: "user"}}, nil)
	progress := s.pipeline.Tracer.List()
	s.Require().Len(progress, 1)
	s.Equal(monitor.StatusComplete, progress[0].Status)
	s.Equal(1, progress[0].Count)
}

func TestProgress(t *testing.T) {
	suite.Run(t, new(ProgressTestSuite))
}
