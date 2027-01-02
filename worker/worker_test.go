// Copyright 2020 gorse Project Authors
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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/bits-and-blooms/bloom/v3"
	"github.com/c-bata/goptuna"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/common/monitor"
	"github.com/gorse-io/gorse/common/reranker"
	"github.com/gorse-io/gorse/common/util"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/logics"
	"github.com/gorse-io/gorse/model"
	"github.com/gorse-io/gorse/model/cf"
	"github.com/gorse-io/gorse/model/ctr"
	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

type WorkerTestSuite struct {
	suite.Suite
	Worker
}

func (suite *WorkerTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	// open database
	var err error
	suite.Tracer = monitor.NewTracer("test")
	suite.Config = config.GetDefaultConfig()
	suite.DataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.CacheClient, err = cache.Open(fmt.Sprintf("sqlite://%s/cache.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.VectorClient, err = vectors.Open(fmt.Sprintf("xvec://%s/vectors", suite.T().TempDir()), "")
	suite.NoError(err)
	// init database
	err = suite.DataClient.Init()
	suite.NoError(err)
	err = suite.CacheClient.Init()
	suite.NoError(err)
	err = suite.VectorClient.Init()
	suite.NoError(err)
}

func (suite *WorkerTestSuite) TearDownSuite() {
	err := suite.DataClient.Close()
	suite.NoError(err)
	err = suite.CacheClient.Close()
	suite.NoError(err)
	err = suite.VectorClient.Close()
	suite.NoError(err)
}

func (suite *WorkerTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	err := suite.DataClient.Purge()
	suite.NoError(err)
	err = suite.CacheClient.Purge()
	suite.NoError(err)
	// configuration
	suite.Config = config.GetDefaultConfig()
	suite.Config.Recommend.Collaborative.Type = "mf"
	suite.Config.Recommend.Fallback.Recommenders = []string{"latest"}
	suite.Jobs = 1
	suite.dontskipColdStartUsers = true
	// reset random generator
	suite.randGenerator = rand.New(rand.NewPCG(0, 0))
	// reset models and vectors
	suite.MatrixFactorizationUsers = nil
	suite.MatrixFactorizationId = 1
	suite.ClickThroughRateModel = nil
	err = vectors.Purge(context.Background(), suite.VectorClient)
	suite.Require().NoError(err)
	err = suite.VectorClient.AddCollection(context.Background(), vectors.CollaborativeFilteringCollection(suite.MatrixFactorizationId), 2, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
}

func (suite *WorkerTestSuite) TestPullUsers() {
	ctx := suite.T().Context()
	// create user index
	err := suite.DataClient.BatchInsertUsers(ctx, []data.User{
		{UserId: "1"},
		{UserId: "2"},
		{UserId: "3"},
		{UserId: "4"},
		{UserId: "5"},
		{UserId: "6"},
		{UserId: "7"},
		{UserId: "8"},
	})
	suite.NoError(err)
	// create nodes
	nodes := []string{"a", "b", "c"}

	users, err := suite.pullUsers(nodes, "b")
	suite.NoError(err)
	for i := range users {
		suite.False(users[i].UpdateAt.IsZero())
		users[i].UpdateAt = time.Time{}
	}
	suite.Equal([]data.User{{UserId: "1"}, {UserId: "3"}, {UserId: "6"}}, users)

	_, err = suite.pullUsers(nodes, "d")
	suite.Error(err)
}

func (suite *WorkerTestSuite) TestCheckRecommendCacheTimeout() {
	ctx := suite.T().Context()

	// empty cache
	suite.True(suite.checkRecommendCacheOutOfDate(ctx, "0"))
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{{Id: "0", Score: 0, Categories: []string{""}}})
	suite.NoError(err)

	// digest mismatch
	suite.True(suite.checkRecommendCacheOutOfDate(ctx, "0"))
	err = suite.CacheClient.Set(ctx, cache.String(cache.Key(cache.RecommendDigest, "0"), suite.Config.Recommend.Hash()))
	suite.NoError(err)

	err = suite.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "0"), time.Now().Add(-time.Hour)))
	suite.NoError(err)
	suite.True(suite.checkRecommendCacheOutOfDate(ctx, "0"))
	err = suite.CacheClient.Set(ctx, cache.Time(cache.Key(cache.RecommendUpdateTime, "0"), time.Now().Add(-time.Hour*100)))
	suite.NoError(err)
	suite.True(suite.checkRecommendCacheOutOfDate(ctx, "0"))
	err = suite.CacheClient.Set(ctx, cache.Time(cache.Key(cache.RecommendUpdateTime, "0"), time.Now().Add(time.Hour*100)))
	suite.NoError(err)
	suite.False(suite.checkRecommendCacheOutOfDate(ctx, "0"))
	err = suite.CacheClient.DeleteScores(ctx, []string{cache.Recommend}, cache.ScoreCondition{Subset: new("0")})
	suite.NoError(err)
	suite.True(suite.checkRecommendCacheOutOfDate(ctx, "0"))
}

func (suite *WorkerTestSuite) TestRecommendCollaborative() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Recommenders = []string{"collaborative"}
	// insert feedbacks
	now := time.Now()
	err := suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "click", UserId: "0", ItemId: "9", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "8", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "7", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "6", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "5", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "4", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "3", Timestamp: now.Add(time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "2", Timestamp: now.Add(time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "1", Timestamp: now.Add(time.Hour)},
		{FeedbackType: "click", UserId: "0", ItemId: "0", Timestamp: now.Add(time.Hour)},
	}, true, true, true)
	suite.NoError(err)

	// insert hidden items and categorized items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "10", IsHidden: true},
		{ItemId: "11", IsHidden: true},
		{ItemId: "3", Categories: []string{"*"}},
		{ItemId: "1", Categories: []string{"*"}},
	})
	suite.NoError(err)

	// create mock model
	matrixFactorizationItemVectors := make([]vectors.Vector, 0, 10)
	for i := range 10 {
		vector := vectors.Vector{Id: strconv.Itoa(i), Values: []float32{float32(i), 1}}
		if i == 1 || i == 3 {
			vector.Categories = []string{"*"}
		}
		matrixFactorizationItemVectors = append(matrixFactorizationItemVectors, vector)
	}
	err = suite.VectorClient.AddVectors(ctx, vectors.CollaborativeFilteringCollection(suite.MatrixFactorizationId), matrixFactorizationItemVectors)
	suite.NoError(err)
	suite.MatrixFactorizationUsers = logics.NewMatrixFactorizationUsers()
	suite.MatrixFactorizationUsers.Add("0", []float32{1, 0})
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)

	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)

	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, -1)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "3", Score: 3, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "2", Score: 2, Categories: []string{}, Timestamp: recommendTime},
		{Id: "1", Score: 1, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "0", Score: 0, Categories: []string{}, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestReadBloomFilter() {
	ctx := suite.T().Context()
	suite.dontskipColdStartUsers = false
	suite.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("view")}
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	suite.Config.Recommend.DataSource.NegativeFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("dislike")}
	err := suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "view", UserId: "a", ItemId: "seen"},
		{FeedbackType: "like", UserId: "a", ItemId: "liked"},
		{FeedbackType: "dislike", UserId: "a", ItemId: "disliked"},
		{FeedbackType: "view", UserId: "a", ItemId: "future", Timestamp: time.Now().Add(time.Hour)},
		{FeedbackType: "other", UserId: "b", ItemId: "other"},
	}, true, true, true)
	suite.Require().NoError(err)
	delayed, err := suite.DataClient.GetUserItemFeedback(ctx, "a", "future")
	suite.Require().NoError(err)
	suite.Require().Len(delayed, 1)
	start := time.Now().Add(-suite.Config.Server.ClockError)
	suite.Recommend(ctx, []data.User{{UserId: "a"}, {UserId: "b"}}, nil)
	end := time.Now().Add(-suite.Config.Server.ClockError)

	rawA, err := suite.CacheClient.Get(ctx, cache.Key(cache.ReadBloomFilter, "a")).Bytes()
	suite.Require().NoError(err)
	var cachedA protocol.ReadBloomFilter
	suite.Require().NoError(proto.Unmarshal(rawA, &cachedA))
	cutoff := cachedA.CutoffTime.AsTime()
	suite.GreaterOrEqual(cutoff, start)
	suite.LessOrEqual(cutoff, end)
	suite.True(delayed[0].CreatedAt.Equal(delayed[0].Timestamp))
	var filterA bloom.BloomFilter
	suite.Require().NoError(filterA.UnmarshalBinary(cachedA.Filter))
	suite.True(filterA.TestString("seen"))
	suite.True(filterA.TestString("liked"))
	suite.True(filterA.TestString("disliked"))
	suite.False(filterA.TestString("other"))
	suite.False(filterA.TestString("future"))

	// A delayed write becomes visible without rebuilding or invalidating the filter.
	feedback, err := suite.DataClient.GetUserFeedback(ctx, "a", &cutoff, &delayed[0].Timestamp)
	suite.Require().NoError(err)
	suite.Contains(lo.Map(feedback, func(f data.Feedback, _ int) string { return f.ItemId }), "future")

	rawB, err := suite.CacheClient.Get(ctx, cache.Key(cache.ReadBloomFilter, "b")).Bytes()
	suite.Require().NoError(err)
	var cachedB protocol.ReadBloomFilter
	suite.Require().NoError(proto.Unmarshal(rawB, &cachedB))
	suite.Require().GreaterOrEqual(cachedB.CutoffTime.AsTime(), start)
	suite.Require().LessOrEqual(cachedB.CutoffTime.AsTime(), end)
	var filterB bloom.BloomFilter
	suite.Require().NoError(filterB.UnmarshalBinary(cachedB.Filter))
	suite.False(filterB.TestString("seen"))
	suite.False(filterB.TestString("liked"))
	suite.False(filterB.TestString("disliked"))
	suite.True(filterB.TestString("other"))
	suite.False(filterB.TestString("future"))
}

func (suite *WorkerTestSuite) TestRecommendColdStart() {
	ctx := suite.T().Context()
	suite.MatrixFactorizationId = 0
	suite.MatrixFactorizationUsers = nil
	suite.dontskipColdStartUsers = false
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("click")}

	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "0", Timestamp: time.Unix(1, 0)},
		{ItemId: "1", Timestamp: time.Unix(2, 0)},
	})
	suite.Require().NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{{
		FeedbackType: "click", UserId: "0", ItemId: "0",
	}}, true, true, true)
	suite.Require().NoError(err)

	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, -1)
	suite.Require().NoError(err)
	suite.Require().NotEmpty(recommends)
	suite.Equal("1", recommends[0].Id)
}

func (suite *WorkerTestSuite) TestRecommendItemToItem() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Recommenders = []string{"item-to-item/default"}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default"}}
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("a")}
	// insert feedback
	err := suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "21"},
		{FeedbackType: "a", UserId: "0", ItemId: "22"},
		{FeedbackType: "a", UserId: "0", ItemId: "23"},
		{FeedbackType: "a", UserId: "0", ItemId: "24"},
	}, true, true, true)
	suite.NoError(err)

	// insert item-to-item vectors
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default", Type: "tags", Column: "item.Labels"}}
	collection := vectors.ItemToItemCollection("default")
	err = suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "21", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "22", Indices: []uint32{1}, Values: []float32{1}},
		{Id: "23", Indices: []uint32{2}, Values: []float32{1}},
		{Id: "24", Indices: []uint32{3}, Values: []float32{1}},
		{Id: "25", Indices: []uint32{0, 1, 2, 3}, Values: []float32{100, 100, 100, 100}, IsHidden: true},
		{Id: "26", Indices: []uint32{3}, Values: []float32{1}, Categories: []string{"*"}},
		{Id: "27", Indices: []uint32{2, 3}, Values: []float32{1, 1}},
		{Id: "28", Indices: []uint32{1, 2, 3}, Values: []float32{1, 1, 1}, Categories: []string{"*"}},
		{Id: "29", Indices: []uint32{0, 1, 2, 3}, Values: []float32{1, 1, 1, 1}},
	})
	suite.NoError(err)

	// insert items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "21"}, {ItemId: "22"}, {ItemId: "23"}, {ItemId: "24"},
		{ItemId: "25"}, {ItemId: "26"}, {ItemId: "27"}, {ItemId: "28"}, {ItemId: "29"}})
	suite.NoError(err)
	// insert hidden items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "25", IsHidden: true}})
	suite.NoError(err)
	// insert categorized items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "26", Categories: []string{"*"}}, {ItemId: "28", Categories: []string{"*"}}})
	suite.NoError(err)
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "29", Score: 4, Categories: []string{}, Timestamp: recommendTime},
		{Id: "28", Score: 3, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "27", Score: 2, Categories: []string{}, Timestamp: recommendTime},
	}, recommends)
	recommends, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{"*"}, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "28", Score: 3, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "26", Score: 1, Categories: []string{"*"}, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestRecommendUserToUser() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Recommenders = []string{"user-to-user/default"}
	suite.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "default", Type: "items"}}
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("a")}
	// insert similar users
	collection := vectors.UserToUserCollection("default")
	err := suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "1", Indices: []uint32{0}, Values: []float32{2}},
		{Id: "2", Indices: []uint32{0}, Values: []float32{1.5}},
		{Id: "3", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)
	// insert feedback
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "1", ItemId: "10"},
		{FeedbackType: "a", UserId: "1", ItemId: "11"},
	}, true, true, true)
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "2", ItemId: "10"},
		{FeedbackType: "a", UserId: "2", ItemId: "12"},
		{FeedbackType: "a", UserId: "2", ItemId: "48"},
	}, true, true, true)
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "3", ItemId: "10"},
		{FeedbackType: "a", UserId: "3", ItemId: "13"},
		{FeedbackType: "a", UserId: "3", ItemId: "48"},
	}, true, true, true)
	suite.NoError(err)
	// insert hidden items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "10", IsHidden: true}})
	suite.NoError(err)
	// insert categorized items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "12", Categories: []string{"*"}},
		{ItemId: "48", Categories: []string{"*"}},
	})
	suite.NoError(err)
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "48", Score: 2.5, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "11", Score: 2, Timestamp: recommendTime},
		{Id: "12", Score: 1.5, Categories: []string{"*"}, Timestamp: recommendTime},
	}, recommends)
	recommends, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{"*"}, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "48", Score: 2.5, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "12", Score: 1.5, Categories: []string{"*"}, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestRecommendLatest() {
	// create mock worker
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Recommenders = []string{"latest"}
	// insert items
	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "21", Timestamp: time.Unix(21, 0)},
		{ItemId: "20", Timestamp: time.Unix(20, 0)},
		{ItemId: "19", Timestamp: time.Unix(19, 0)},
		{ItemId: "18", Timestamp: time.Unix(18, 0)},
		{ItemId: "10", Categories: []string{"*"}, Timestamp: time.Unix(10, 0)},
		{ItemId: "9", Categories: []string{"*"}, Timestamp: time.Unix(9, 0)},
		{ItemId: "8", Categories: []string{"*"}, Timestamp: time.Unix(8, 0)},
	})
	suite.NoError(err)
	// insert hidden items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "21", IsHidden: true}})
	suite.NoError(err)
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "20", Score: 20, Timestamp: recommendTime},
		{Id: "19", Score: 19, Timestamp: recommendTime},
		{Id: "18", Score: 18, Timestamp: recommendTime},
	}, recommends)
	recommends, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{"*"}, 0, -1)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "10", Score: 10, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "9", Score: 9, Categories: []string{"*"}, Timestamp: recommendTime},
		{Id: "8", Score: 8, Categories: []string{"*"}, Timestamp: recommendTime},
	}, recommends)
	// read recommend digest
	digest, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendDigest, "0")).String()
	suite.NoError(err)
	suite.Equal(util.MD5("latest"), digest)
}

func (suite *WorkerTestSuite) TestRecommendNonPersonalized() {
	// create mock worker
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Recommenders = []string{"non-personalized/popular"}
	// insert items
	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "11"},
		{ItemId: "10"},
		{ItemId: "9"},
		{ItemId: "8"},
		{ItemId: "20", Categories: []string{"*"}},
		{ItemId: "19", Categories: []string{"*"}},
		{ItemId: "18", Categories: []string{"*"}},
	})
	suite.NoError(err)
	// insert non-personalized recommendation
	err = suite.CacheClient.AddScores(ctx, cache.NonPersonalized, "popular", []cache.Score{
		{Id: "11", Score: 31, Categories: []string{""}},
		{Id: "10", Score: 30, Categories: []string{""}},
		{Id: "9", Score: 29, Categories: []string{""}},
		{Id: "8", Score: 28, Categories: []string{""}},
		{Id: "20", Score: 20, Categories: []string{"", "*"}},
		{Id: "19", Score: 19, Categories: []string{"", "*"}},
		{Id: "18", Score: 18, Categories: []string{"", "*"}},
	})
	suite.NoError(err)
	// insert hidden items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "11", IsHidden: true}})
	suite.NoError(err)
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "10", Score: 30, Categories: []string{""}, Timestamp: recommendTime},
		{Id: "9", Score: 29, Categories: []string{""}, Timestamp: recommendTime},
		{Id: "8", Score: 28, Categories: []string{""}, Timestamp: recommendTime},
	}, recommends)
	recommends, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{"*"}, 0, -1)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "20", Score: 20, Categories: []string{"", "*"}, Timestamp: recommendTime},
		{Id: "19", Score: 19, Categories: []string{"", "*"}, Timestamp: recommendTime},
		{Id: "18", Score: 18, Categories: []string{"", "*"}, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestRecommend() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Type = "fm"
	suite.Config.Recommend.Ranker.Recommenders = nil
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("a")}
	suite.Config.Recommend.CacheSize = 1
	suite.Config.Recommend.NonPersonalized = []config.NonPersonalizedConfig{{Name: "popular"}}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default"}}
	suite.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "default", Type: "items"}}
	err := suite.VectorClient.AddVectors(ctx, vectors.CollaborativeFilteringCollection(suite.MatrixFactorizationId), []vectors.Vector{{Id: "4", Values: []float32{4, 1}}})
	suite.NoError(err)
	suite.MatrixFactorizationUsers = logics.NewMatrixFactorizationUsers()
	suite.MatrixFactorizationUsers.Add("0", []float32{1, 0})
	suite.ClickThroughRateModel = new(mockFactorizationMachine)

	// insert items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "0", Timestamp: time.Unix(0, 0)},
		{ItemId: "1", Timestamp: time.Unix(1, 0)},
		{ItemId: "2", Timestamp: time.Unix(2, 0)},
		{ItemId: "3", Timestamp: time.Unix(3, 0)},
		{ItemId: "4", Timestamp: time.Unix(4, 0)},
		{ItemId: "5", Categories: []string{"a"}, Timestamp: time.Unix(5, 0)},
	})
	suite.NoError(err)

	// insert feedback
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "0"},
		{FeedbackType: "a", UserId: "1", ItemId: "1"},
	}, true, true, true)
	suite.NoError(err)

	// insert stale recommendation
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{{Id: "999", Score: 999}})
	suite.NoError(err)

	// insert non-personalized recommendation
	err = suite.CacheClient.AddScores(ctx, cache.NonPersonalized, "popular", []cache.Score{{Id: "3", Categories: []string{""}}})
	suite.NoError(err)

	// insert item-to-item vectors
	itemCollection := vectors.ItemToItemCollection("default")
	err = suite.VectorClient.AddCollection(ctx, itemCollection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, itemCollection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "2", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)

	// insert user-to-user vectors
	userCollection := vectors.UserToUserCollection("default")
	err = suite.VectorClient.AddCollection(ctx, userCollection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, userCollection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "1", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)

	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 5)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "5", Score: 5, Timestamp: recommendTime, Categories: []string{"a"}},
		{Id: "4", Score: 4, Timestamp: recommendTime},
		{Id: "3", Score: 3, Timestamp: recommendTime},
		{Id: "2", Score: 2, Timestamp: recommendTime},
		{Id: "1", Score: 1, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestRecommendRankerNone() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Ranker.Type = "none"
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("a")}
	suite.Config.Recommend.CacheSize = 1
	suite.Config.Recommend.NonPersonalized = []config.NonPersonalizedConfig{{Name: "popular"}}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default"}}
	suite.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "default", Type: "items"}}
	err := suite.VectorClient.AddVectors(ctx, vectors.CollaborativeFilteringCollection(suite.MatrixFactorizationId), []vectors.Vector{{Id: "4", Values: []float32{4, 1}}})
	suite.NoError(err)
	suite.MatrixFactorizationUsers = logics.NewMatrixFactorizationUsers()
	suite.MatrixFactorizationUsers.Add("0", []float32{1, 0})
	suite.ClickThroughRateModel = new(mockFactorizationMachine)

	// insert items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "0", Timestamp: time.Unix(0, 0)},
		{ItemId: "1", Timestamp: time.Unix(1, 0)},
		{ItemId: "2", Timestamp: time.Unix(2, 0)},
		{ItemId: "3", Timestamp: time.Unix(3, 0)},
		{ItemId: "4", Timestamp: time.Unix(4, 0)},
		{ItemId: "5", Categories: []string{"a"}, Timestamp: time.Unix(5, 0)},
	})
	suite.NoError(err)

	// insert feedback
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "0"},
		{FeedbackType: "a", UserId: "1", ItemId: "1"},
	}, true, true, true)
	suite.NoError(err)

	// insert non-personalized recommendation
	err = suite.CacheClient.AddScores(ctx, cache.NonPersonalized, "popular", []cache.Score{{Id: "3", Categories: []string{""}}})
	suite.NoError(err)

	// insert item-to-item vectors
	itemCollection := vectors.ItemToItemCollection("default")
	err = suite.VectorClient.AddCollection(ctx, itemCollection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, itemCollection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "2", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)

	// insert user-to-user vectors
	userCollection := vectors.UserToUserCollection("default")
	err = suite.VectorClient.AddCollection(ctx, userCollection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, userCollection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "1", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)

	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 5)
	suite.NoError(err)
	suite.NotEqual([]cache.Score{
		{Id: "5", Score: 5, Timestamp: recommendTime, Categories: []string{"a"}},
		{Id: "4", Score: 4, Timestamp: recommendTime},
		{Id: "3", Score: 3, Timestamp: recommendTime},
		{Id: "2", Score: 2, Timestamp: recommendTime},
		{Id: "1", Score: 1, Timestamp: recommendTime},
	}, recommends)
}

func marshal(t *testing.T, v any) string {
	s, err := json.Marshal(v)
	assert.NoError(t, err)
	return string(s)
}

func newRankingDataset() (*dataset.Dataset, *dataset.Dataset) {
	return dataset.NewDataset(time.Now(), 0, 0), dataset.NewDataset(time.Now(), 0, 0)
}

func newClickDataset() (*ctr.Dataset, *ctr.Dataset) {
	dataSet := &ctr.Dataset{
		Index: dataset.NewUnifiedMapIndexBuilder().Build(),
	}
	return dataSet, dataSet
}

type mockMaster struct {
	protocol.UnimplementedMasterServer
	addr          chan string
	grpcServer    *grpc.Server
	cacheFilePath string
	dataFilePath  string
	meta          *protocol.Meta
	rankingModel  []byte
	clickModel    []byte
	userIndex     []byte
}

func newMockMaster(t *testing.T) *mockMaster {
	cfg := config.GetDefaultConfig()
	cfg.Database.DataStore = fmt.Sprintf("sqlite://%s/data.db", t.TempDir())
	cfg.Database.CacheStore = fmt.Sprintf("sqlite://%s/cache.db", t.TempDir())

	// create click model
	train, test := newClickDataset()
	fm := ctr.NewAFM(model.Params{model.NEpochs: 0})
	fm.Fit(t.Context(), train, test, &ctr.FitConfig{})
	clickModelBuffer := bytes.NewBuffer(nil)
	err := ctr.MarshalModel(clickModelBuffer, fm)
	assert.NoError(t, err)

	// create ranking model
	trainSet, testSet := newRankingDataset()
	bpr := cf.NewBPR(model.Params{model.NEpochs: 0})
	bpr.Fit(t.Context(), trainSet, testSet, cf.NewFitConfig())
	rankingModelBuffer := bytes.NewBuffer(nil)
	err = cf.MarshalModel(rankingModelBuffer, bpr)
	assert.NoError(t, err)

	// create user index
	userIndexBuffer := bytes.NewBuffer(nil)
	err = dataset.MarshalIndex(userIndexBuffer, dataset.NewMapIndex())
	assert.NoError(t, err)

	return &mockMaster{
		addr: make(chan string),
		meta: &protocol.Meta{
			Config:                        marshal(t, cfg),
			ClickThroughRateModelId:       1,
			CollaborativeFilteringModelId: 2,
		},
		cacheFilePath: cfg.Database.CacheStore,
		dataFilePath:  cfg.Database.DataStore,
		userIndex:     userIndexBuffer.Bytes(),
		clickModel:    clickModelBuffer.Bytes(),
		rankingModel:  rankingModelBuffer.Bytes(),
	}
}

func (m *mockMaster) GetMeta(_ context.Context, _ *protocol.NodeInfo) (*protocol.Meta, error) {
	return m.meta, nil
}

func (m *mockMaster) Start(t *testing.T) {
	listen, err := net.Listen("tcp", "localhost:0")
	assert.NoError(t, err)
	m.addr <- listen.Addr().String()
	var opts []grpc.ServerOption
	m.grpcServer = grpc.NewServer(opts...)
	protocol.RegisterMasterServer(m.grpcServer, m)
	err = m.grpcServer.Serve(listen)
	assert.NoError(t, err)
}

func (m *mockMaster) Stop() {
	m.grpcServer.Stop()
}

func TestWorker_Sync(t *testing.T) {
	master := newMockMaster(t)
	go master.Start(t)
	address := <-master.addr
	conn, err := grpc.NewClient("passthrough:///"+address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	assert.NoError(t, err)
	serv := &Worker{
		Config:       config.GetDefaultConfig(),
		CacheClient:  new(cache.NoDatabase),
		DataClient:   new(data.NoDatabase),
		testMode:     true,
		masterClient: protocol.NewMasterClient(conn),
		syncedChan:   make(chan struct{}, 1),
		ticker:       time.NewTicker(time.Minute),
	}

	serv.Sync()
	assert.Equal(t, master.dataFilePath, serv.dataPath)
	assert.Equal(t, master.cacheFilePath, serv.cachePath)
	assert.NoError(t, serv.DataClient.Close())
	assert.NoError(t, serv.CacheClient.Close())
	assert.Equal(t, int64(1), serv.latestClickThroughRateModelId)
	assert.Equal(t, int64(2), serv.latestCollaborativeFilteringModelId)
	assert.Zero(t, serv.clickThroughRateModelId)
	assert.Zero(t, serv.MatrixFactorizationId)
	master.Stop()
}

type mockFactorizationMachine struct {
	ctr.BaseFactorizationMachines
}

func (m mockFactorizationMachine) Complexity() int {
	panic("implement me")
}

func (m mockFactorizationMachine) SuggestParams(_ goptuna.Trial) model.Params {
	panic("implement me")
}

func (m mockFactorizationMachine) Clear() {
	panic("implement me")
}

func (m mockFactorizationMachine) Invalid() bool {
	return false
}

func (m mockFactorizationMachine) Predict(_, itemId string, _, _ []ctr.Label) float32 {
	score, err := strconv.Atoi(itemId)
	if err != nil {
		panic(err)
	}
	return float32(score)
}

func (m mockFactorizationMachine) InternalPredict(_ []int32, _ []float32) float32 {
	panic("implement me")
}

func (m mockFactorizationMachine) Fit(_ context.Context, _, _ dataset.CTRSplit, _ *ctr.FitConfig) ctr.Score {
	panic("implement me")
}

func (m mockFactorizationMachine) Marshal(_ io.Writer) error {
	panic("implement me")
}

func (suite *WorkerTestSuite) TestRankByClickTroughRate() {
	ctx := suite.T().Context()
	// insert a user
	err := suite.DataClient.BatchInsertUsers(ctx, []data.User{{UserId: "1"}})
	suite.NoError(err)
	// insert items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "1"},
		{ItemId: "2"},
		{ItemId: "3"},
		{ItemId: "4"},
		{ItemId: "5"},
	})
	suite.NoError(err)
	// rank items
	itemCache := NewItemCache(suite.DataClient)
	result, err := suite.rankByClickTroughRate(ctx, new(mockFactorizationMachine), &data.User{UserId: "1"},
		[]cache.Score{{Id: "1"}, {Id: "2"}, {Id: "3"}, {Id: "4"}, {Id: "5"}}, itemCache, time.Now())
	suite.NoError(err)
	suite.Equal([]string{"5", "4", "3", "2", "1"}, cache.ScoreIDs(result))
	suite.IsDecreasing(lo.Map(result, func(d cache.Score, _ int) float64 {
		return d.Score
	}))
}

func (suite *WorkerTestSuite) TestRankByReranker() {
	ctx := suite.T().Context()
	mockAI := reranker.NewMockServer()
	go func() {
		_ = mockAI.Start()
	}()
	mockAI.Ready()
	defer mockAI.Close()

	// insert a user
	err := suite.DataClient.BatchInsertUsers(ctx, []data.User{{UserId: "u1"}})
	suite.NoError(err)
	// insert items used by candidates and feedback
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{{ItemId: "1"}, {ItemId: "2"}, {ItemId: "3"}, {ItemId: "4"}, {ItemId: "5"}})
	suite.NoError(err)

	suite.Config.Recommend.Ranker.RerankerAPI = config.RerankerAPIConfig{
		URL:              mockAI.URL(),
		AuthToken:        mockAI.AuthToken(),
		Model:            "v1",
		QueryTemplate:    "{{user.UserId}}",
		DocumentTemplate: "{{item.ItemId}}",
	}
	ranker, err := logics.NewReranker(suite.Config.Recommend.Ranker.RerankerAPI)
	suite.NoError(err)

	itemCache := NewItemCache(suite.DataClient)
	recommendTime := time.Now()
	result, err := suite.rankByReranker(ctx, nil, ranker, &data.User{UserId: "u1"}, []data.Feedback{
		{FeedbackType: "like", UserId: "u1", ItemId: "4"},
		{FeedbackType: "like", UserId: "u1", ItemId: "5"},
	}, []cache.Score{{Id: "1"}, {Id: "2"}, {Id: "3"}}, itemCache, recommendTime)
	suite.NoError(err)
	suite.Equal([]string{"1", "2", "3"}, cache.ScoreIDs(result))
	suite.Equal([]float64{1, 0.5, float64(1) / 3}, lo.Map(result, func(d cache.Score, _ int) float64 {
		return d.Score
	}))
	for _, scored := range result {
		suite.Equal(recommendTime, scored.Timestamp)
	}
}

func (suite *WorkerTestSuite) TestRankByDecision() {
	ctx := suite.T().Context()
	suite.Config.Recommend.ContextSize = 1
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			State     string                     `json:"state"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		suite.Require().NoError(json.NewDecoder(r.Body).Decode(&request))
		suite.Equal("u1: 5", request.State)
		suite.Len(request.Questions, 2)
		_, _ = w.Write([]byte(`{"answers":{"1":{"type":"noul","noul":0.15},"2":{"type":"noul","noul":0.85}}}`))
	}))
	defer server.Close()
	suite.Require().NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "1", Categories: []string{"a"}}, {ItemId: "2", Categories: []string{"b"}},
		{ItemId: "3", IsHidden: true}, {ItemId: "4"}, {ItemId: "5"},
	}))
	ranker, err := logics.NewDecision(config.DecisionAPIConfig{URL: server.URL,
		StateTemplate: "{{user.UserId}}: {% for f in feedback %}{{f.ItemId}}{% endfor %}", InstructionsTemplate: "{{item.ItemId}}"})
	suite.Require().NoError(err)
	now := time.Now()
	result, err := suite.rankByDecision(ctx, nil, ranker, &data.User{UserId: "u1"}, []data.Feedback{
		{FeedbackType: "like", ItemId: "4", Timestamp: now.Add(-time.Hour)},
		{FeedbackType: "like", ItemId: "5", Timestamp: now},
		{FeedbackType: "read", ItemId: "1", Timestamp: now.Add(time.Hour)},
	}, []cache.Score{{Id: "1"}, {Id: "2"}, {Id: "3"}, {Id: "missing"}}, NewItemCache(suite.DataClient), now)
	suite.Require().NoError(err)
	suite.Equal([]cache.Score{
		{Id: "2", Score: 0.85, Categories: []string{"b"}, Timestamp: now},
		{Id: "1", Score: 0.15, Categories: []string{"a"}, Timestamp: now},
	}, result)
}

func (suite *WorkerTestSuite) TestReplacement() {
	ctx := suite.T().Context()
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("p")}
	suite.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("n")}
	suite.Config.Recommend.Ranker.Type = "fm"
	suite.Config.Recommend.Ranker.Recommenders = []string{"collaborative"}
	suite.Config.Recommend.Replacement.EnableReplacement = true
	suite.Config.Recommend.Replacement.PositiveReplacementDecay = 0.8
	suite.Config.Recommend.Replacement.ReadReplacementDecay = 0.7
	suite.ClickThroughRateModel = new(mockFactorizationMachine)

	// 1. Insert historical items into empty recommendation.
	// insert items
	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "10"}, {ItemId: "9"}, {ItemId: "8"}, {ItemId: "7"}, {ItemId: "6"}, {ItemId: "5"},
	})
	suite.NoError(err)
	// insert feedback
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "p", UserId: "0", ItemId: "10"},
		{FeedbackType: "n", UserId: "0", ItemId: "9"},
		{FeedbackType: "i", UserId: "0", ItemId: "8"},
	}, true, false, true)
	suite.NoError(err)
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "10", Score: 8, Timestamp: recommendTime},
		{Id: "9", Score: 6.3, Timestamp: recommendTime},
	}, recommends)

	// 2. Insert historical items into non-empty recommendation.
	suite.Config.Recommend.CacheExpire = 0
	suite.Config.Recommend.Ranker.Recommenders = []string{"latest"}
	suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
	// read recommend time
	recommendTime, err = suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
	suite.NoError(err)
	// read recommend result
	recommends, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, 3)
	suite.NoError(err)
	suite.Equal([]cache.Score{
		{Id: "10", Score: 8, Timestamp: recommendTime},
		{Id: "7", Score: 7, Timestamp: recommendTime},
		{Id: "9", Score: 6.3, Timestamp: recommendTime},
	}, recommends)
}

func (suite *WorkerTestSuite) TestReplacementNegativeScores() {
	ctx := suite.T().Context()
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("p")}
	suite.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("n")}
	suite.Config.Recommend.CacheExpire = 0
	suite.Config.Recommend.Ranker.Type = "fm"
	suite.Config.Recommend.Ranker.Recommenders = []string{"latest"}
	suite.Config.Recommend.Replacement.EnableReplacement = true
	suite.ClickThroughRateModel = new(mockFactorizationMachine)

	// The mock model returns the item id as the score. Items 3, -2 and -6 are new to the user.
	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "3"}, {ItemId: "1"}, {ItemId: "0"}, {ItemId: "-2"}, {ItemId: "-4"}, {ItemId: "-5"}, {ItemId: "-6"},
	})
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "p", UserId: "0", ItemId: "1"},
		{FeedbackType: "n", UserId: "0", ItemId: "0"},
		{FeedbackType: "p", UserId: "0", ItemId: "-4"},
		{FeedbackType: "n", UserId: "0", ItemId: "-4"},
		{FeedbackType: "n", UserId: "0", ItemId: "-5"},
	}, true, false, true)
	suite.NoError(err)

	for _, test := range []struct {
		positiveDecay float64
		readDecay     float64
		expected      []cache.Score
	}{
		// Decay factors less than 1 move historical items down.
		{0.8, 0.5, []cache.Score{
			{Id: "3", Score: 3}, {Id: "1", Score: 0.8}, {Id: "0", Score: 0}, {Id: "-2", Score: -2},
			{Id: "-4", Score: -5}, {Id: "-6", Score: -6}, {Id: "-5", Score: -10},
		}},
		// Decay factors equal to 1 keep the order of the ranker.
		{1, 1, []cache.Score{
			{Id: "3", Score: 3}, {Id: "1", Score: 1}, {Id: "0", Score: 0}, {Id: "-2", Score: -2},
			{Id: "-4", Score: -4}, {Id: "-5", Score: -5}, {Id: "-6", Score: -6},
		}},
		// Decay factors greater than 1 move historical items up.
		{4, 4, []cache.Score{
			{Id: "1", Score: 4}, {Id: "3", Score: 3}, {Id: "0", Score: 0}, {Id: "-4", Score: -1},
			{Id: "-5", Score: -1.25}, {Id: "-2", Score: -2}, {Id: "-6", Score: -6},
		}},
	} {
		suite.Config.Recommend.Replacement.PositiveReplacementDecay = test.positiveDecay
		suite.Config.Recommend.Replacement.ReadReplacementDecay = test.readDecay
		suite.Recommend(ctx, []data.User{{UserId: "0"}}, nil)
		recommendTime, err := suite.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, "0")).Time()
		suite.NoError(err)
		recommends, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", nil, 0, -1)
		suite.NoError(err)
		for i := range test.expected {
			test.expected[i].Timestamp = recommendTime
		}
		suite.Equal(test.expected, recommends)
	}
}

func (suite *WorkerTestSuite) TestUserActivity() {
	ctx := suite.T().Context()
	err := suite.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "0"), time.Now().AddDate(0, 0, -1)))
	suite.NoError(err)
	err = suite.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "1"), time.Now().AddDate(0, 0, -10)))
	suite.NoError(err)
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{{Id: "0", Score: 1, Categories: []string{""}}})
	suite.NoError(err)
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "1", []cache.Score{{Id: "1", Score: 1, Categories: []string{""}}})
	suite.NoError(err)
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "2", []cache.Score{{Id: "2", Score: 1, Categories: []string{""}}})
	suite.NoError(err)

	suite.True(suite.checkUserActiveTime(ctx, "0"))
	suite.True(suite.checkUserActiveTime(ctx, "1"))
	suite.True(suite.checkUserActiveTime(ctx, "2"))
	docs, err := suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{""}, 0, 1)
	suite.NoError(err)
	suite.NotEmpty(docs)
	docs, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "1", []string{""}, 0, 1)
	suite.NoError(err)
	suite.NotEmpty(docs)
	docs, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "2", []string{""}, 0, 1)
	suite.NoError(err)
	suite.NotEmpty(docs)

	suite.Config.Recommend.ActiveUserTTL = 5
	suite.True(suite.checkUserActiveTime(ctx, "0"))
	suite.False(suite.checkUserActiveTime(ctx, "1"))
	suite.True(suite.checkUserActiveTime(ctx, "2"))
	docs, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "0", []string{""}, 0, 1)
	suite.NoError(err)
	suite.NotEmpty(docs)
	docs, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "1", []string{""}, 0, 1)
	suite.NoError(err)
	suite.Empty(docs)
	docs, err = suite.CacheClient.SearchScores(ctx, cache.Recommend, "2", []string{""}, 0, 1)
	suite.NoError(err)
	suite.NotEmpty(docs)
}

func (suite *WorkerTestSuite) TestHealth() {
	req := httptest.NewRequest("GET", "https://example.com/", nil)
	w := httptest.NewRecorder()
	suite.checkLive(w, req)
	suite.Equal(http.StatusOK, w.Code)
	suite.Equal(marshal(suite.T(), HealthStatus{
		Ready:               true,
		DataStoreError:      nil,
		CacheStoreError:     nil,
		DataStoreConnected:  true,
		CacheStoreConnected: true,
	}), w.Body.String())

	w = httptest.NewRecorder()
	suite.checkReady(w, req)
	suite.Equal(http.StatusOK, w.Code)
	suite.Equal(marshal(suite.T(), HealthStatus{
		Ready:               true,
		DataStoreError:      nil,
		CacheStoreError:     nil,
		DataStoreConnected:  true,
		CacheStoreConnected: true,
	}), w.Body.String())

	dataClient, cacheClient := suite.DataClient, suite.CacheClient
	suite.DataClient, suite.CacheClient = data.NoDatabase{}, cache.NoDatabase{}
	w = httptest.NewRecorder()
	suite.checkLive(w, req)
	suite.Equal(http.StatusOK, w.Code)
	suite.Equal(marshal(suite.T(), HealthStatus{
		Ready:               false,
		DataStoreError:      storage.ErrNoDatabase,
		CacheStoreError:     storage.ErrNoDatabase,
		DataStoreConnected:  false,
		CacheStoreConnected: false,
	}), w.Body.String())

	w = httptest.NewRecorder()
	suite.checkReady(w, req)
	suite.Equal(http.StatusServiceUnavailable, w.Code)
	suite.DataClient, suite.CacheClient = dataClient, cacheClient
}

func TestWorker(t *testing.T) {
	suite.Run(t, new(WorkerTestSuite))
}
