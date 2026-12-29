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
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bits-and-blooms/bloom/v3"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type RecommenderTestSuite struct {
	suite.Suite
	dataClient   data.Database
	cacheClient  cache.Database
	vectorClient vectors.Database
}

func (suite *RecommenderTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
}

func (suite *RecommenderTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	// open database
	suite.dataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.cacheClient, err = cache.Open(fmt.Sprintf("sqlite://%s/cache.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.vectorClient, err = vectors.Open(fmt.Sprintf("xvec://%s/vectors", suite.T().TempDir()), "")
	suite.NoError(err)
	// init database
	err = suite.dataClient.Init()
	suite.NoError(err)
	err = suite.cacheClient.Init()
	suite.NoError(err)
	err = suite.vectorClient.Init()
	suite.NoError(err)
}

func (suite *RecommenderTestSuite) TearDownSuite() {
	err := suite.dataClient.Close()
	suite.NoError(err)
	err = suite.cacheClient.Close()
	suite.NoError(err)
	err = suite.vectorClient.Close()
	suite.NoError(err)
}

func (suite *RecommenderTestSuite) TestReadBloomFilter() {
	ctx := suite.T().Context()
	const user = "bloom-user"
	old := time.Now().UTC().Add(-time.Hour)
	cfg := config.RecommendConfig{
		CacheSize: 10,
		DataSource: config.DataSourceConfig{
			NegativeFeedbackTypes: []expression.FeedbackTypeExpression{{FeedbackType: "dislike"}},
		},
		Fallback: config.FallbackConfig{Recommenders: []string{CollaborativeRecommender}},
	}
	suite.Require().NoError(suite.dataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{UserId: user, ItemId: "old", FeedbackType: "view", Timestamp: old},
		{UserId: user, ItemId: "negative", FeedbackType: "dislike", Timestamp: old},
	}, true, true, true))
	cutoff := time.Now().UTC()
	suite.Require().NoError(suite.dataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{UserId: user, ItemId: "backfill", FeedbackType: "view", Timestamp: old},
		{UserId: user, ItemId: "recent", FeedbackType: "like", Timestamp: time.Now()},
		{UserId: user, ItemId: "future", FeedbackType: "view", Timestamp: time.Now().Add(time.Hour)},
	}, true, true, true))
	filter := bloom.NewWithEstimates(8, 0.01)
	filter.AddString("old")
	filter.AddString("negative")
	buf, err := filter.MarshalBinary()
	suite.Require().NoError(err)
	raw, err := proto.Marshal(&protocol.ReadBloomFilter{CutoffTime: timestamppb.New(cutoff), Filter: buf})
	suite.Require().NoError(err)
	key := cache.Key(cache.ReadBloomFilter, user)
	suite.Require().NoError(suite.cacheClient.Set(ctx, cache.Bytes(key, raw)))
	suite.Require().NoError(suite.cacheClient.AddScores(ctx, cache.Recommend, user, []cache.Score{
		{Id: "old", Score: 4}, {Id: "recent", Score: 3}, {Id: "backfill", Score: 2}, {Id: "first", Score: 1},
	}))
	suite.Require().NoError(suite.cacheClient.AddScores(ctx, cache.CollaborativeFiltering, user, []cache.Score{
		{Id: "negative", Score: 4}, {Id: "recent", Score: 3}, {Id: "first", Score: 2}, {Id: "future", Score: 1},
	}))

	r, err := NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, user, nil)
	suite.Require().NoError(err)
	suite.Len(r.UserFeedback(), 2)
	suite.ElementsMatch([]string{"backfill", "recent"}, r.ExcludeSet().ToSlice())
	scores, err := r.Recommend(ctx, 2)
	suite.Require().NoError(err)
	suite.Equal([]string{"first", "future"}, cache.ScoreIDs(scores))

	r, err = NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, false, user, nil)
	suite.Require().NoError(err)
	suite.Len(r.UserFeedback(), 4)
	suite.Nil(r.readFilter)

	cfg.Replacement.EnableReplacement = true
	r, err = NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, user, nil)
	suite.Require().NoError(err)
	suite.Len(r.UserFeedback(), 4)
	suite.False(r.IsExcluded("old"))
	suite.True(r.IsExcluded("negative"))

	cfg.Replacement.EnableReplacement = false
	badFilter, err := proto.Marshal(&protocol.ReadBloomFilter{CutoffTime: timestamppb.New(cutoff), Filter: make([]byte, 24)})
	suite.Require().NoError(err)
	future, err := proto.Marshal(&protocol.ReadBloomFilter{CutoffTime: timestamppb.New(time.Now().Add(time.Hour)), Filter: buf})
	suite.Require().NoError(err)
	missing, err := proto.Marshal(&protocol.ReadBloomFilter{Filter: buf})
	suite.Require().NoError(err)
	for _, invalid := range [][]byte{[]byte("invalid"), badFilter, future, missing} {
		suite.Require().NoError(suite.cacheClient.Set(ctx, cache.Bytes(key, invalid)))
		r, err = NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, user, nil)
		suite.Require().NoError(err)
		suite.Nil(r.readFilter)
		suite.Len(r.UserFeedback(), 4)
		suite.True(r.IsExcluded("old"))
	}
}

func (suite *RecommenderTestSuite) TestItemToItem() {
	ctx := suite.T().Context()
	err := suite.vectorClient.AddCollection(ctx, vectors.ItemToItemCollection("embedding"), 2, vectors.Cosine, vectors.VectorConfig{})
	suite.NoError(err)
	now := time.Unix(0, 0)
	err = suite.dataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "source", Labels: map[string]any{"embedding": []float32{1, 0}}, Timestamp: now},
		{ItemId: "near", Labels: map[string]any{"embedding": []float32{0.1, 0}}, Timestamp: now, Categories: []string{"movie"}},
		{ItemId: "far", Labels: map[string]any{"embedding": []float32{0, 10}, "stars": 4.5}, Timestamp: now, Categories: []string{"movie"}},
		{ItemId: "hidden", Labels: map[string]any{"embedding": []float32{0.05, 0}}, Timestamp: now, Categories: []string{"movie"}, IsHidden: true},
	})
	suite.NoError(err)
	err = suite.vectorClient.AddVectors(ctx, vectors.ItemToItemCollection("embedding"), []vectors.Vector{
		{Id: "source", Values: []float32{0, 10}, Timestamp: now},
		{Id: "near", Values: []float32{0.1, 0}, Categories: []string{"movie"}, Timestamp: now},
		{Id: "far", Values: []float32{0, 10}, Categories: []string{"movie"}, Timestamp: now},
		{Id: "hidden", Values: []float32{0.05, 0}, Categories: []string{"movie"}, IsHidden: true, Timestamp: now},
	})
	suite.NoError(err)
	err = suite.dataClient.BatchInsertFeedback(ctx, []data.Feedback{{
		FeedbackType: "click", UserId: "embedding_user", ItemId: "source",
	}}, true, true, false)
	suite.NoError(err)

	cfg := config.RecommendConfig{
		CacheSize: 2,
		DataSource: config.DataSourceConfig{
			PositiveFeedbackTypes: []expression.FeedbackTypeExpression{{FeedbackType: "click"}},
		},
		ItemToItem: []config.ItemToItemConfig{{Name: "embedding", Type: "embedding", Column: "item.Labels.embedding"}},
	}
	recommender, err := NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "embedding_user", []string{"movie"})
	suite.Require().NoError(err)
	suite.Nil(recommender.readFilter)
	suite.Require().Len(recommender.UserFeedback(), 1)
	suite.Equal("source", recommender.UserFeedback()[0].ItemId)
	suite.False(recommender.IsColdStart())
	scores, digest, err := recommender.recommendItemToItem("embedding")(ctx)
	suite.NoError(err)
	suite.Equal(cfg.ItemToItem[0].Hash(&cfg), digest)
	suite.Require().Equal([]string{"near", "far"}, cache.ScoreIDs(scores))

	cfg.ItemToItem[0].Score = `score + (item.Labels.stars ?? 0)`
	reranked, err := QueryItemToItem(ctx, suite.dataClient, suite.vectorClient, cfg.ItemToItem[0], "source", []string{"movie"}, 1, true)
	suite.Require().NoError(err)
	suite.Require().Len(reranked, 1)
	suite.Equal("far", reranked[0].Id)
	suite.InDelta(scores[1].Score+4.5, reranked[0].Score, 1e-6)
	suite.Equal([]string{"movie"}, reranked[0].Categories)

	cfg.ItemToItem[0].Score = `item.Labels.stars`
	fallback, err := QueryItemToItem(ctx, suite.dataClient, suite.vectorClient, cfg.ItemToItem[0], "source", []string{"movie"}, 2, false)
	suite.Require().NoError(err)
	suite.Equal(scores, fallback)

	for _, score := range []string{"missing", "item.Missing", "item.Comment", "score > 0"} {
		cfg.ItemToItem[0].Score = score
		_, err := QueryItemToItem(ctx, suite.dataClient, suite.vectorClient, cfg.ItemToItem[0], "source", []string{"movie"}, 1, true)
		suite.Equal(codes.InvalidArgument, status.Code(err), score)
		fallback, err := QueryItemToItem(ctx, suite.dataClient, suite.vectorClient, cfg.ItemToItem[0], "source", []string{"movie"}, 2, false)
		suite.Require().NoError(err)
		suite.Equal(scores, fallback)
	}

	collection := vectors.ItemToItemCollection("tags-vector")
	suite.NoError(suite.vectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{}))
	suite.NoError(suite.vectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "source", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "near", Indices: []uint32{0}, Values: []float32{2}},
		{Id: "unrelated", Indices: []uint32{1}, Values: []float32{1}},
	}))
	suite.NoError(suite.dataClient.BatchInsertFeedback(ctx, []data.Feedback{{
		FeedbackType: "click", UserId: "tags-vector-user", ItemId: "source",
	}}, true, true, false))

	cfg = config.RecommendConfig{
		CacheSize: 2,
		DataSource: config.DataSourceConfig{
			PositiveFeedbackTypes: []expression.FeedbackTypeExpression{{FeedbackType: "click"}},
		},
		ItemToItem: []config.ItemToItemConfig{{Name: "tags-vector", Type: "tags", Column: "item.Labels"}},
	}
	recommender, err = NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "tags-vector-user", nil)
	suite.NoError(err)
	scores, digest, err = recommender.recommendItemToItem("tags-vector")(ctx)
	suite.NoError(err)
	suite.Equal(cfg.ItemToItem[0].Hash(&cfg), digest)
	suite.Require().Len(scores, 1)
	suite.Equal("near", scores[0].Id)
	suite.InDelta(2, scores[0].Score, 1e-6)
}

func (suite *RecommenderTestSuite) TestLatest() {
	items := make([]data.Item, 20)
	for i := range 20 {
		items[i] = data.Item{
			ItemId:    fmt.Sprintf("item_%d", i),
			Timestamp: time.Unix(int64(i), 0),
		}
		if i%2 == 0 {
			items[i].Categories = []string{"cat_1"}
		}
	}
	err := suite.dataClient.BatchInsertItems(suite.T().Context(), items)
	suite.NoError(err)

	feedback := make([]data.Feedback, 10)
	for i := range 10 {
		feedback[i] = data.Feedback{
			FeedbackType: "click",
			UserId:       "user_1",
			ItemId:       fmt.Sprintf("item_%d", i),
		}
	}
	err = suite.dataClient.BatchInsertFeedback(suite.T().Context(), feedback, true, true, false)
	suite.NoError(err)

	recommender, err := NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", nil)
	suite.NoError(err)
	scores, digest, err := recommender.recommendLatest(suite.T().Context())
	suite.NoError(err)
	suite.Equal("latest", digest)
	if suite.Equal(10, len(scores)) {
		for i := range 10 {
			suite.Equal(fmt.Sprintf("item_%d", 19-i), scores[i].Id)
			suite.Equal(float64(19-i), scores[i].Score)
		}
	}

	recommender, err = NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", []string{"cat_1"})
	suite.NoError(err)
	scores, digest, err = recommender.recommendLatest(suite.T().Context())
	suite.NoError(err)
	suite.Equal("latest", digest)
	if suite.Equal(5, len(scores)) {
		for i := range 5 {
			suite.Equal(fmt.Sprintf("item_%d", 18-2*i), scores[i].Id)
			suite.Equal(float64(18-2*i), scores[i].Score)
		}
	}
}

func (suite *RecommenderTestSuite) TestCollaborative() {
	recommends := make([]cache.Score, 20)
	for i := range 20 {
		recommends[i] = cache.Score{
			Id:    fmt.Sprintf("item_%d", i),
			Score: float64(i),
		}
		if i%2 == 0 {
			recommends[i].Categories = []string{"cat_1"}
		}
	}
	err := suite.cacheClient.AddScores(suite.T().Context(), cache.CollaborativeFiltering, "user_1", recommends)
	suite.NoError(err)
	err = suite.cacheClient.Set(suite.T().Context(), cache.String(cache.Key(cache.CollaborativeFilteringDigest, "user_1"), "digest"))
	suite.NoError(err)

	feedback := make([]data.Feedback, 10)
	for i := range 10 {
		feedback[i] = data.Feedback{
			FeedbackType: "click",
			UserId:       "user_1",
			ItemId:       fmt.Sprintf("item_%d", i),
		}
	}
	err = suite.dataClient.BatchInsertFeedback(suite.T().Context(), feedback, true, true, false)
	suite.NoError(err)

	recommender, err := NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", nil)
	suite.NoError(err)
	scores, digest, err := recommender.recommendCollaborative(suite.T().Context())
	suite.NoError(err)
	suite.Equal("digest", digest)
	if suite.Equal(10, len(scores)) {
		for i := range 10 {
			suite.Equal(fmt.Sprintf("item_%d", 19-i), scores[i].Id)
			suite.Equal(float64(19-i), scores[i].Score)
		}
	}

	recommender, err = NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", []string{"cat_1"})
	suite.NoError(err)
	scores, digest, err = recommender.recommendCollaborative(suite.T().Context())
	suite.NoError(err)
	suite.Equal("digest", digest)
	if suite.Equal(5, len(scores)) {
		for i := range 5 {
			suite.Equal(fmt.Sprintf("item_%d", 18-2*i), scores[i].Id)
			suite.Equal(float64(18-2*i), scores[i].Score)
		}
	}
}

func (suite *RecommenderTestSuite) TestNonPersonalized() {
	recommends := make([]cache.Score, 20)
	for i := range 20 {
		recommends[i] = cache.Score{
			Id:    fmt.Sprintf("item_%d", i),
			Score: float64(i),
		}
		if i%2 == 0 {
			recommends[i].Categories = []string{"", "cat_1"}
		} else {
			recommends[i].Categories = []string{""}
		}
	}
	err := suite.cacheClient.AddScores(suite.T().Context(), cache.NonPersonalized, "a", recommends)
	suite.NoError(err)
	err = suite.cacheClient.Set(suite.T().Context(), cache.String(cache.Key(cache.NonPersonalizedDigest, "a"), "digest"))
	suite.NoError(err)

	feedback := make([]data.Feedback, 10)
	for i := range 10 {
		feedback[i] = data.Feedback{
			FeedbackType: "click",
			UserId:       "user_1",
			ItemId:       fmt.Sprintf("item_%d", i),
		}
	}
	err = suite.dataClient.BatchInsertFeedback(suite.T().Context(), feedback, true, true, false)
	suite.NoError(err)

	recommender, err := NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", nil)
	suite.NoError(err)
	recommendFunc := recommender.recommendNonPersonalized("a")
	scores, digest, err := recommendFunc(suite.T().Context())
	suite.NoError(err)
	suite.Equal("digest", digest)
	if suite.Equal(10, len(scores)) {
		for i := range 10 {
			suite.Equal(fmt.Sprintf("item_%d", 19-i), scores[i].Id)
			suite.Equal(float64(19-i), scores[i].Score)
		}
	}

	recommender, err = NewRecommender(config.RecommendConfig{CacheSize: 10}, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", []string{"cat_1"})
	suite.NoError(err)
	recommendFunc = recommender.recommendNonPersonalized("a")
	scores, digest, err = recommendFunc(suite.T().Context())
	suite.NoError(err)
	suite.Equal("digest", digest)
	if suite.Equal(5, len(scores)) {
		for i := range 5 {
			suite.Equal(fmt.Sprintf("item_%d", 18-2*i), scores[i].Id)
			suite.Equal(float64(18-2*i), scores[i].Score)
		}
	}
}

func (suite *RecommenderTestSuite) TestExternal() {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userId := r.URL.Query().Get("user_id")
		if userId == "user_1" {
			fmt.Fprintln(w, `["item_1", "item_2", "item_3", "item_100", "item_200", "item_300"]`)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	feedback := make([]data.Feedback, 10)
	for i := range 10 {
		feedback[i] = data.Feedback{
			FeedbackType: "click",
			UserId:       "user_1",
			ItemId:       fmt.Sprintf("item_%d", i),
		}
	}
	err := suite.dataClient.BatchInsertFeedback(suite.T().Context(), feedback, true, true, false)
	suite.NoError(err)

	cfg := config.RecommendConfig{
		CacheSize: 10,
		External: []config.ExternalConfig{{
			Script: fmt.Sprintf(`fetch("%s?user_id=user_1").body`, ts.URL),
			Name:   "test",
		}},
	}
	recommender, err := NewRecommender(cfg, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", nil)
	suite.NoError(err)
	recommendFunc := recommender.recommendExternal("test")
	scores, digest, err := recommendFunc(suite.T().Context())
	suite.NoError(err)
	suite.Equal(cfg.External[0].Hash(), digest)
	suite.Equal([]cache.Score{
		{Id: "item_100", Score: 0},
		{Id: "item_200", Score: 0},
		{Id: "item_300", Score: 0},
	}, scores)
}

func (suite *RecommenderTestSuite) TestUserToUser() {
	items := []data.Item{
		{ItemId: "item_20", Timestamp: time.Now()},
		{ItemId: "item_21", Timestamp: time.Now()},
		{ItemId: "item_22", Timestamp: time.Now(), IsHidden: true},
		{ItemId: "item_23", Timestamp: time.Now().AddDate(0, 0, -10)},
	}
	err := suite.dataClient.BatchInsertItems(suite.T().Context(), items)
	suite.NoError(err)

	feedback := make([]data.Feedback, len(items))
	for i, item := range items {
		feedback[i] = data.Feedback{
			FeedbackType: "click",
			UserId:       "user_2",
			ItemId:       item.ItemId,
		}
	}
	err = suite.dataClient.BatchInsertFeedback(suite.T().Context(), feedback, true, true, false)
	suite.NoError(err)

	suite.Require().NoError(suite.dataClient.BatchInsertUsers(suite.T().Context(), []data.User{
		{UserId: "user_1", Labels: map[string]any{"embedding": []float32{1, 0}}},
	}))
	userToUserConfig := config.UserToUserConfig{Name: "test", Type: "embedding", Column: "user.Labels.embedding"}
	err = suite.vectorClient.AddCollection(suite.T().Context(), vectors.UserToUserCollection("test"), 2, vectors.Cosine, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.vectorClient.AddVectors(suite.T().Context(), vectors.UserToUserCollection("test"), []vectors.Vector{
		{Id: "user_1", Values: []float32{0, 10}},
		{Id: "user_2", Values: []float32{1, 0}},
	})
	suite.NoError(err)

	recommendConfig := config.RecommendConfig{
		CacheSize:  10,
		UserToUser: []config.UserToUserConfig{userToUserConfig},
		DataSource: config.DataSourceConfig{
			PositiveFeedbackTypes: []expression.FeedbackTypeExpression{{FeedbackType: "click"}},
			ItemTTL:               1,
		},
	}
	recommender, err := NewRecommender(recommendConfig, suite.cacheClient, suite.dataClient, suite.vectorClient, true, "user_1", nil)
	suite.NoError(err)
	scores, digest, err := recommender.recommendUserToUser("test")(suite.T().Context())
	suite.NoError(err)
	suite.Equal(userToUserConfig.Hash(&recommendConfig), digest)
	suite.ElementsMatch([]cache.Score{
		{Id: "item_20", Score: 1},
		{Id: "item_21", Score: 1},
	}, scores)
}

func TestRecommenderTestSuite(t *testing.T) {
	suite.Run(t, new(RecommenderTestSuite))
}

func (suite *RecommenderTestSuite) TestRecommenderErrors() {
	now := time.Now()
	_, err := NewItemToItem(config.ItemToItemConfig{}, now, nil)
	suite.Equal(codes.Unavailable, status.Code(err))
	_, err = NewUserToUser(config.UserToUserConfig{}, now, nil)
	suite.Equal(codes.Unavailable, status.Code(err))
	for kind, want := range map[string]codes.Code{"auto": codes.FailedPrecondition, "unknown": codes.InvalidArgument, "embedding": codes.InvalidArgument} {
		_, err = NewItemToItem(config.ItemToItemConfig{Type: kind, Column: "+"}, now, &ItemToItemOptions{VectorClient: suite.vectorClient})
		suite.Equal(want, status.Code(err), kind)
		_, err = NewUserToUser(config.UserToUserConfig{Type: kind, Column: "+"}, now, &UserToUserOptions{VectorClient: suite.vectorClient})
		suite.Equal(want, status.Code(err), kind)
	}
	for _, cfg := range []config.NonPersonalizedConfig{{Score: "+"}, {Score: "true"}, {Score: "1", Filter: "1"}, {Score: "1", Filter: "+"}} {
		_, err = NewNonPersonalized(cfg, 1, now)
		suite.Equal(codes.InvalidArgument, status.Code(err))
	}
	r := &Recommender{config: config.RecommendConfig{External: []config.ExternalConfig{{Name: "bad"}}}}
	_, _, err = r.recommendExternal("missing")(suite.T().Context())
	suite.Equal(codes.NotFound, status.Code(err))
	for _, script := range []string{
		"42", `fetch("/relative").body`, `fetch("ftp://localhost").body`, `fetch("https:///path").body`,
		`fetch("http://localhost", {method: "bad method"}).body`, `fetch({url: 42}).body`,
	} {
		r.config.External[0].Script = script
		_, _, err = r.recommendExternal("bad")(suite.T().Context())
		suite.Equal(codes.Internal, status.Code(err), script)
	}
}
