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
	"strconv"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func (suite *UserToUserTestSuite) TestQueryUserToUserEmbeddingScores() {
	t := suite.T()
	ctx := t.Context()
	cfg := config.UserToUserConfig{Name: "embedding", Type: "embedding", Column: "user.Labels.embedding"}
	collection := vectors.UserToUserCollection(cfg.Name)
	require.NoError(t, suite.vectorClient.AddCollection(ctx, collection, 1, vectors.Euclidean, vectors.VectorConfig{}))
	require.NoError(t, suite.vectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "query", Values: []float32{0}},
		{Id: "identical", Values: []float32{0}},
		{Id: "near", Values: []float32{0.5}},
		{Id: "unit", Values: []float32{1}},
		{Id: "far", Values: []float32{2}},
	}))
	require.NoError(t, suite.DataClient.BatchInsertUsers(ctx, []data.User{{UserId: "query", Labels: map[string]any{"embedding": []float32{0}}}}))
	scores, err := QueryUserToUser(ctx, suite.DataClient, suite.vectorClient, cfg, "query", 4)
	require.NoError(t, err)
	require.Len(t, scores, 4)
	for i, id := range []string{"identical", "near", "unit", "far"} {
		require.Equal(t, id, scores[i].Id)
		require.InDelta(t, []float64{1, 2.0 / 3, 0.5, 1.0 / 3}[i], scores[i].Score, 1e-6)
	}
}

type UserToUserTestSuite struct {
	suite.Suite
	DataClient   data.Database
	vectorClient vectors.Database
}

func (suite *UserToUserTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	var err error
	suite.DataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.Require().NoError(err)
	suite.Require().NoError(suite.DataClient.Init())
	suite.vectorClient, err = vectors.Open(fmt.Sprintf("xvec://%s/vectors", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.NoError(suite.vectorClient.Init())
}

func (suite *UserToUserTestSuite) TearDownTest() {
	suite.NoError(suite.DataClient.Close())
	suite.NoError(suite.vectorClient.Close())
}

func (suite *UserToUserTestSuite) TestEmbedding() {
	ctx := suite.T().Context()
	suite.Require().NoError(suite.DataClient.BatchInsertUsers(ctx, []data.User{
		{UserId: "source", Labels: map[string]any{"description": []float32{0, 0, 0}}},
	}))
	timestamp := time.Now()
	opts := &UserToUserOptions{Context: ctx, VectorClient: suite.vectorClient}
	cfg := config.UserToUserConfig{Name: "embedding", Type: "embedding", Column: "user.Labels.description"}
	user2user, err := newEmbeddingUserToUser(cfg, timestamp, opts)
	suite.NoError(err)

	for i := range 100 {
		suite.NoError(user2user.Add(&data.User{
			UserId: strconv.Itoa(i),
			Labels: map[string]any{
				"description": []float32{0.1 * float32(i), 0.2 * float32(i), 0.3 * float32(i)},
			},
		}, nil))
	}

	suite.NoError(user2user.Clean())
	scores, err := QueryUserToUser(ctx, suite.DataClient, opts.VectorClient, cfg, "source", 10)
	suite.Require().NoError(err)
	suite.Require().Len(scores, 10)
	for i, score := range scores {
		suite.Equal(strconv.Itoa(i), score.Id)
	}
}

func (suite *UserToUserTestSuite) TestClean() {
	ctx := suite.T().Context()
	timestamp := time.Now().UTC().Truncate(time.Millisecond)
	cfg := config.UserToUserConfig{Name: "cleanup", Type: "tags", Column: "user.Labels"}
	collection := vectors.UserToUserCollection(cfg.Name)
	suite.Require().NoError(suite.vectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{}))
	suite.Require().NoError(suite.vectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "stale", Indices: []uint32{0}, Values: []float32{1}, Timestamp: timestamp.Add(-time.Hour)},
		{Id: "current", Indices: []uint32{0}, Values: []float32{1}, Timestamp: timestamp},
	}))

	user2user, err := NewUserToUser(cfg, timestamp, &UserToUserOptions{
		Context: ctx, VectorClient: suite.vectorClient, TagsIDF: []float32{1},
	})
	suite.Require().NoError(err)
	suite.Require().NoError(user2user.Add(&data.User{UserId: "new", Labels: []dataset.ID{0}}, nil))
	suite.Require().NoError(user2user.Clean())

	stored, err := suite.vectorClient.GetVectors(ctx, collection, []string{"stale", "current", "new"})
	suite.Require().NoError(err)
	suite.Require().Len(stored, 2)
	suite.Equal("current", stored[0].Id)
	suite.Equal("new", stored[1].Id)
}

func (suite *UserToUserTestSuite) TestTags() {
	timestamp := time.Now()
	opts := &UserToUserOptions{Context: suite.T().Context(), VectorClient: suite.vectorClient}
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.UserToUserConfig{Name: "tags", Type: "tags", Column: "user.Labels"}
	user2user, err := newTagsUserToUser(cfg, timestamp, opts, idf)
	suite.NoError(err)

	for i := range 100 {
		labels := make(map[string]any)
		for j := 1; j <= 100-i; j++ {
			labels[strconv.Itoa(j)] = []dataset.ID{dataset.ID(j)}
		}
		suite.NoError(user2user.Add(&data.User{
			UserId: strconv.Itoa(i),
			Labels: labels,
		}, nil))
	}

	suite.NoError(user2user.Clean())
	scores, err := QueryUserToUser(suite.T().Context(), suite.DataClient, opts.VectorClient, cfg, "0", 10)
	suite.NoError(err)
	suite.Len(scores, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i), scores[i-1].Id)
	}
}

func (suite *UserToUserTestSuite) TestItems() {
	timestamp := time.Now()
	opts := &UserToUserOptions{Context: suite.T().Context(), VectorClient: suite.vectorClient}
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.UserToUserConfig{Name: "items", Type: "items"}
	user2user, err := newItemsUserToUser(cfg, timestamp, opts, idf)
	suite.NoError(err)

	for i := range 100 {
		feedback := make([]int32, 0, 100-i)
		for j := 1; j <= 100-i; j++ {
			feedback = append(feedback, int32(j))
		}
		suite.NoError(user2user.Add(&data.User{UserId: strconv.Itoa(i)}, feedback))
	}

	suite.NoError(user2user.Clean())
	scores, err := QueryUserToUser(suite.T().Context(), suite.DataClient, opts.VectorClient, cfg, "0", 10)
	suite.NoError(err)
	suite.Len(scores, 10)
	for i := 1; i <= 10; i++ {
		suite.Equal(strconv.Itoa(i), scores[i-1].Id)
	}
}

func (suite *UserToUserTestSuite) TestAuto() {
	timestamp := time.Now()
	opts := &UserToUserOptions{Context: suite.T().Context(), VectorClient: suite.vectorClient}
	idf := make([]float32, 101)
	for i := range idf {
		idf[i] = 1
	}
	cfg := config.UserToUserConfig{Name: "auto", Type: "auto"}
	user2user, err := newAutoUserToUser(cfg, timestamp, opts, idf, idf)
	suite.NoError(err)

	for i := range 100 {
		user := &data.User{UserId: strconv.Itoa(i)}
		feedback := make([]int32, 0, 100-i)
		if i%2 == 0 {
			labels := make(map[string]any)
			for j := 1; j <= 100-i; j++ {
				labels[strconv.Itoa(j)] = []dataset.ID{dataset.ID(j)}
			}
			user.Labels = labels
		} else {
			for j := 1; j <= 100-i; j++ {
				feedback = append(feedback, int32(j))
			}
		}
		suite.NoError(user2user.Add(user, feedback))
	}

	suite.NoError(user2user.Clean())
	scores0, err := QueryUserToUser(suite.T().Context(), suite.DataClient, opts.VectorClient, cfg, "0", 10)
	suite.NoError(err)
	suite.Len(scores0, 10)
	scores1, err := QueryUserToUser(suite.T().Context(), suite.DataClient, opts.VectorClient, cfg, "1", 10)
	suite.NoError(err)
	suite.Len(scores1, 10)
}

func TestUserToUser(t *testing.T) {
	suite.Run(t, new(UserToUserTestSuite))
}
