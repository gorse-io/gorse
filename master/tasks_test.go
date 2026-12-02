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

package master

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"time"

	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/logics"
	"github.com/gorse-io/gorse/model/cf"
	"github.com/gorse-io/gorse/model/ctr"
	"github.com/gorse-io/gorse/storage/blob"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/meta"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/samber/lo"
)

type failOnceBlobStore struct {
	blob.Store
	name   string
	failed bool
}

func (s *failOnceBlobStore) Remove(name string) error {
	if name == s.name && !s.failed {
		s.failed = true
		return fmt.Errorf("failed to remove %s", name)
	}
	return s.Store.Remove(name)
}

type failOnceVectorDatabase struct {
	vectors.Database
	name   string
	failed bool
}

func (d *failOnceVectorDatabase) DeleteCollection(ctx context.Context, name string) error {
	if name == d.name && !d.failed {
		d.failed = true
		return fmt.Errorf("failed to delete %s", name)
	}
	return d.Database.DeleteCollection(ctx, name)
}

func (s *MasterTestSuite) TestRemoveOutOfDateModels() {
	ctx := s.T().Context()
	s.blobStore = &failOnceBlobStore{Store: blob.NewPOSIX(s.T().TempDir()), name: "50"}
	s.collaborativeFilteringMeta = meta.Model[cf.Score]{ID: 100}
	s.clickThroughRateMeta = meta.Model[ctr.Score]{ID: 150}

	for _, id := range []int64{50, 100, 150, 200, 300, 400} {
		w, done, err := s.blobStore.Create(strconv.FormatInt(id, 10))
		s.Require().NoError(err)
		_, err = w.Write([]byte("model"))
		s.Require().NoError(err)
		s.Require().NoError(w.Close())
		<-done
	}
	w, done, err := s.blobStore.Create("invalid")
	s.Require().NoError(err)
	_, err = w.Write([]byte("model"))
	s.Require().NoError(err)
	s.Require().NoError(w.Close())
	<-done
	for _, id := range []int64{100, 200, 300, 400, 500} {
		s.Require().NoError(s.VectorClient.AddCollection(ctx,
			vectors.CollaborativeFilteringCollection(id), 2, vectors.Dot, vectors.VectorConfig{}))
	}
	s.Require().NoError(s.VectorClient.AddCollection(ctx, "collaborative_filtering_invalid", 2, vectors.Dot, vectors.VectorConfig{}))
	s.Require().NoError(s.VectorClient.AddCollection(ctx, "unrelated", 2, vectors.Dot, vectors.VectorConfig{}))

	s.removeOutOfDateModels(ctx)
	s.removeOutOfDateModels(ctx)

	collections, err := s.VectorClient.ListCollections(ctx)
	s.Require().NoError(err)
	s.ElementsMatch([]string{
		vectors.CollaborativeFilteringCollection(100),
		vectors.CollaborativeFilteringCollection(300),
		vectors.CollaborativeFilteringCollection(400),
		"collaborative_filtering_invalid",
		"unrelated",
	}, collections)
	files, err := s.blobStore.List()
	s.Require().NoError(err)
	s.ElementsMatch([]string{"100", "150", "300", "400", "invalid"}, files)
}

func (s *MasterTestSuite) TestRemoveOutOfDateModelsRetry() {
	ctx := s.T().Context()
	s.blobStore = &failOnceBlobStore{Store: blob.NewPOSIX(s.T().TempDir()), name: "200"}
	s.VectorClient = &failOnceVectorDatabase{
		Database: s.VectorClient,
		name:     vectors.CollaborativeFilteringCollection(200),
	}
	s.collaborativeFilteringMeta = meta.Model[cf.Score]{ID: 100}
	s.clickThroughRateMeta = meta.Model[ctr.Score]{ID: 150}

	for _, id := range []int64{100, 150, 200, 300, 400} {
		w, done, err := s.blobStore.Create(strconv.FormatInt(id, 10))
		s.Require().NoError(err)
		_, err = w.Write([]byte("model"))
		s.Require().NoError(err)
		s.Require().NoError(w.Close())
		<-done
	}
	for _, id := range []int64{100, 200, 300, 400} {
		s.Require().NoError(s.VectorClient.AddCollection(ctx,
			vectors.CollaborativeFilteringCollection(id), 2, vectors.Dot, vectors.VectorConfig{}))
	}

	s.removeOutOfDateModels(ctx)
	s.removeOutOfDateModels(ctx)
	s.removeOutOfDateModels(ctx)

	collections, err := s.VectorClient.ListCollections(ctx)
	s.Require().NoError(err)
	s.NotContains(collections, vectors.CollaborativeFilteringCollection(200))
	files, err := s.blobStore.List()
	s.Require().NoError(err)
	s.NotContains(files, "200")
}

func (s *MasterTestSuite) TestFindItemToItem() {
	ctx := s.T().Context()
	// create config
	s.Config = &config.Config{}
	s.Config.Recommend.CacheSize = 3
	s.Config.Master.NumJobs = 4
	// collect similar
	items := []data.Item{
		{ItemId: "0", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{"a", "b", "c", "d"}, Comment: ""},
		{ItemId: "1", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{}, Comment: ""},
		{ItemId: "2", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{"b", "c", "d"}, Comment: ""},
		{ItemId: "3", IsHidden: false, Categories: nil, Timestamp: time.Now(), Labels: []string{}, Comment: ""},
		{ItemId: "4", IsHidden: false, Categories: nil, Timestamp: time.Now(), Labels: []string{"b", "c"}, Comment: ""},
		{ItemId: "5", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{}, Comment: ""},
		{ItemId: "6", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{"c"}, Comment: ""},
		{ItemId: "7", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{}, Comment: ""},
		{ItemId: "8", IsHidden: false, Categories: []string{"*"}, Timestamp: time.Now(), Labels: []string{"a", "b", "c", "d", "e"}, Comment: ""},
		{ItemId: "9", IsHidden: false, Categories: nil, Timestamp: time.Now(), Labels: []string{}, Comment: ""},
	}
	feedbacks := make([]data.Feedback, 0)
	for i := range 10 {
		for j := 0; j <= i; j++ {
			if i%2 == 1 {
				feedbacks = append(feedbacks, data.Feedback{
					ItemId:       strconv.Itoa(i),
					UserId:       strconv.Itoa(j),
					FeedbackType: "FeedbackType",
					Timestamp:    time.Now(),
				})
			}
		}
	}
	var err error
	err = s.DataClient.BatchInsertItems(ctx, items)
	s.NoError(err)
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, true, true, true)
	s.NoError(err)

	// insert hidden item
	err = s.DataClient.BatchInsertItems(ctx, []data.Item{{
		ItemId:   "10",
		Labels:   []string{"a", "b", "c", "d", "e"},
		IsHidden: true,
	}})
	s.NoError(err)
	for i := 0; i <= 10; i++ {
		err = s.DataClient.BatchInsertFeedback(ctx, []data.Feedback{{
			UserId: strconv.Itoa(i), ItemId: "10", FeedbackType: "FeedbackType",
		}}, true, true, true)
		s.NoError(err)
	}

	// load mock dataset
	_, dataSet, err := s.LoadDataFromDatabase(s.T().Context(), s.DataClient,
		[]expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("FeedbackType")},
		nil, nil, 0, 0, NewOnlineEvaluator(nil, nil), nil)
	s.NoError(err)

	// similar items (common users)
	s.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "users", Type: "users"}}
	s.NoError(s.updateItemToItem(s.T().Context(), dataSet))
	similar, err := logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "9", nil, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"7", "5", "3"}, cache.ConvertDocumentsToValues(similar))
	// similar items in category (common users)
	similar, err = logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "9", []string{"*"}, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"7", "5", "1"}, cache.ConvertDocumentsToValues(similar))

	// similar items (common labels)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyItemTime, "8"), time.Now()))
	s.NoError(err)
	s.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "tags", Type: "tags", Column: "item.Labels"}}
	s.NoError(s.updateItemToItem(s.T().Context(), dataSet))
	similar, err = logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "8", nil, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"0", "2", "4"}, cache.ConvertDocumentsToValues(similar))
	// similar items in category (common labels)
	similar, err = logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "8", []string{"*"}, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"0", "2", "6"}, cache.ConvertDocumentsToValues(similar))

	// similar items (auto)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyItemTime, "8"), time.Now()))
	s.NoError(err)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyItemTime, "9"), time.Now()))
	s.NoError(err)
	s.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "auto", Type: "auto"}}
	s.NoError(s.updateItemToItem(s.T().Context(), dataSet))
	similar, err = logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "8", nil, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"0", "2", "4"}, cache.ConvertDocumentsToValues(similar))
	similar, err = logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.ItemToItem[0], "9", nil, s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"7", "5", "3"}, cache.ConvertDocumentsToValues(similar))
}

type vectorsRecorder struct {
	vectors.Database
	ids  []string
	fail bool
}

func (d *vectorsRecorder) AddVectors(ctx context.Context, name string, batch []vectors.Vector) error {
	for _, v := range batch {
		d.ids = append(d.ids, v.Id)
	}
	if d.fail {
		d.fail = false
		return fmt.Errorf("injected write failure")
	}
	return d.Database.AddVectors(ctx, name, batch)
}

func (s *MasterTestSuite) TestItemToItemIncrementalEmbedding() {
	ctx := s.T().Context()
	db := &vectorsRecorder{Database: s.VectorClient}
	s.VectorClient = db
	cfg := config.ItemToItemConfig{Name: "incremental", Type: "embedding", Column: "item.Labels.a"}
	s.Config.Recommend.ItemToItem = []config.ItemToItemConfig{cfg}
	start := time.Unix(1000, 0)
	labels := map[string]any{"a": []any{1.0, 2.0}, "b": []any{2.0, 1.0}}
	old := data.Item{ItemId: "old", UpdateAt: start.Add(-time.Hour), Labels: labels}
	changed := data.Item{ItemId: "changed", UpdateAt: start, Labels: labels}
	unknown := data.Item{ItemId: "unknown", Labels: labels}

	// The first scan writes every embedding and saves the scan time as its checkpoint.
	d := dataset.NewDataset(start, 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)
	updateAt := cache.Key(cache.GlobalMeta, cache.ItemToItemUpdateAt, cfg.Hash(&s.Config.Recommend))
	checkpoint, err := s.CacheClient.Get(ctx, updateAt).Time()
	s.Require().NoError(err)
	s.True(checkpoint.Equal(start))

	// The next scan rewrites items updated exactly at the checkpoint or with no update time.
	db.ids = nil
	d = dataset.NewDataset(start.Add(time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"changed", "unknown"}, db.ids)
	// The older embedding survives both scans.
	name := vectors.ItemToItemCollection(cfg.Name)
	stored, err := db.GetVectors(ctx, name, []string{"old"})
	s.Require().NoError(err)
	s.Len(stored, 1)

	// A failed batch flush preserves the last successful scan's checkpoint.
	db.fail = true
	db.ids = nil
	changed.UpdateAt = start.Add(time.Hour)
	d = dataset.NewDataset(start.Add(2*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().ErrorContains(s.updateItemToItem(ctx, d), "injected write failure")
	checkpoint, err = s.CacheClient.Get(ctx, updateAt).Time()
	s.Require().NoError(err)
	s.True(checkpoint.Equal(start.Add(time.Hour)))

	// The retry resumes from that checkpoint and writes the same two embeddings.
	db.ids = nil
	d = dataset.NewDataset(start.Add(3*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"changed", "unknown"}, db.ids)

	// Switching the embedding column gives the recommender a new checkpoint key and triggers a full scan.
	s.Config.Recommend.ItemToItem[0].Column = "item.Labels.b"
	db.ids = nil
	changed.UpdateAt = start
	d = dataset.NewDataset(start.Add(4*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)

	// A deleted collection must be rebuilt with every embedding, even when a checkpoint exists.
	s.Require().NoError(db.DeleteCollection(ctx, name))
	db.ids = nil
	d = dataset.NewDataset(start.Add(5*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)

	// Temporarily disabling the recommender should preserve its checkpoint.
	enabled := s.Config.Recommend.ItemToItem
	s.Config.Recommend.ItemToItem = nil
	db.ids = nil
	d = dataset.NewDataset(start.Add(6*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))

	// Re-enabling the same configuration rewrites only the item with no update time.
	s.Config.Recommend.ItemToItem = enabled
	db.ids = nil
	d = dataset.NewDataset(start.Add(7*time.Hour), 0, 3)
	d.AddItem(old)
	d.AddItem(changed)
	d.AddItem(unknown)
	s.Require().NoError(s.updateItemToItem(ctx, d))
	s.ElementsMatch([]string{"unknown"}, db.ids)
}

func (s *MasterTestSuite) TestUserToUserIncrementalEmbedding() {
	ctx := s.T().Context()
	db := &vectorsRecorder{Database: s.VectorClient}
	s.VectorClient = db
	cfg := config.UserToUserConfig{Name: "incremental", Type: "embedding", Column: "user.Labels.a"}
	s.Config.Recommend.UserToUser = []config.UserToUserConfig{cfg}
	start := time.Unix(1000, 0)
	labels := map[string]any{"a": []any{1.0, 2.0}, "b": []any{2.0, 1.0}}
	old := data.User{UserId: "old", UpdateAt: start.Add(-time.Hour), Labels: labels}
	changed := data.User{UserId: "changed", UpdateAt: start, Labels: labels}
	unknown := data.User{UserId: "unknown", Labels: labels}

	// The first scan writes every embedding and saves the scan time as its checkpoint.
	d := dataset.NewDataset(start, 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)
	updateAt := cache.Key(cache.GlobalMeta, cache.UserToUserUpdateAt, cfg.Hash(&s.Config.Recommend))
	checkpoint, err := s.CacheClient.Get(ctx, updateAt).Time()
	s.Require().NoError(err)
	s.True(checkpoint.Equal(start))

	// The next scan rewrites users updated exactly at the checkpoint or with no update time.
	db.ids = nil
	d = dataset.NewDataset(start.Add(time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"changed", "unknown"}, db.ids)
	// The older embedding survives both scans.
	name := vectors.UserToUserCollection(cfg.Name)
	stored, err := db.GetVectors(ctx, name, []string{"old"})
	s.Require().NoError(err)
	s.Len(stored, 1)

	// A failed batch flush preserves the last successful scan's checkpoint.
	db.fail = true
	db.ids = nil
	changed.UpdateAt = start.Add(time.Hour)
	d = dataset.NewDataset(start.Add(2*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().ErrorContains(s.updateUserToUser(ctx, d), "injected write failure")
	checkpoint, err = s.CacheClient.Get(ctx, updateAt).Time()
	s.Require().NoError(err)
	s.True(checkpoint.Equal(start.Add(time.Hour)))

	// The retry resumes from that checkpoint and writes the same two embeddings.
	db.ids = nil
	d = dataset.NewDataset(start.Add(3*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"changed", "unknown"}, db.ids)

	// Switching the embedding column gives the recommender a new checkpoint key and triggers a full scan.
	s.Config.Recommend.UserToUser[0].Column = "user.Labels.b"
	db.ids = nil
	changed.UpdateAt = start
	d = dataset.NewDataset(start.Add(4*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)

	// A deleted collection must be rebuilt with every embedding, even when a checkpoint exists.
	s.Require().NoError(db.DeleteCollection(ctx, name))
	db.ids = nil
	d = dataset.NewDataset(start.Add(5*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"old", "changed", "unknown"}, db.ids)

	// Temporarily disabling the recommender should preserve its checkpoint.
	enabled := s.Config.Recommend.UserToUser
	s.Config.Recommend.UserToUser = nil
	db.ids = nil
	d = dataset.NewDataset(start.Add(6*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))

	// Re-enabling the same configuration rewrites only the user with no update time.
	s.Config.Recommend.UserToUser = enabled
	db.ids = nil
	d = dataset.NewDataset(start.Add(7*time.Hour), 3, 0)
	d.AddUser(old)
	d.AddUser(changed)
	d.AddUser(unknown)
	s.Require().NoError(s.updateUserToUser(ctx, d))
	s.ElementsMatch([]string{"unknown"}, db.ids)

	// An unreadable checkpoint must not be treated as the first scan.
	updateAt = cache.Key(cache.GlobalMeta, cache.UserToUserUpdateAt, enabled[0].Hash(&s.Config.Recommend))
	s.Require().NoError(s.CacheClient.Set(ctx, cache.String(updateAt, "not-a-time")))
	db.ids = nil
	s.Require().Error(s.updateUserToUser(ctx, d))
	s.Empty(db.ids)
}

func (s *MasterTestSuite) TestUserToUser() {
	ctx := s.T().Context()
	// create config
	s.Config = &config.Config{}
	s.Config.Recommend.CacheSize = 3
	s.Config.Master.NumJobs = 4
	// collect similar
	users := []data.User{
		{UserId: "0", Labels: []string{"a", "b", "c", "d"}, Comment: ""},
		{UserId: "1", Labels: []string{}, Comment: ""},
		{UserId: "2", Labels: []string{"b", "c", "d"}, Comment: ""},
		{UserId: "3", Labels: []string{}, Comment: ""},
		{UserId: "4", Labels: []string{"b", "c"}, Comment: ""},
		{UserId: "5", Labels: []string{}, Comment: ""},
		{UserId: "6", Labels: []string{"c"}, Comment: ""},
		{UserId: "7", Labels: []string{}, Comment: ""},
		{UserId: "8", Labels: []string{"a", "b", "c", "d", "e"}, Comment: ""},
		{UserId: "9", Labels: []string{}, Comment: ""},
	}
	feedbacks := make([]data.Feedback, 0)
	for i := range 10 {
		for j := 0; j <= i; j++ {
			if i%2 == 1 {
				feedbacks = append(feedbacks, data.Feedback{
					ItemId:       strconv.Itoa(j),
					UserId:       strconv.Itoa(i),
					FeedbackType: "FeedbackType",
					Timestamp:    time.Now(),
				})
			}
		}
	}
	var err error
	err = s.DataClient.BatchInsertUsers(ctx, users)
	s.NoError(err)
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, true, true, true)
	s.NoError(err)
	_, dataSet, err := s.LoadDataFromDatabase(s.T().Context(), s.DataClient,
		[]expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("FeedbackType")},
		nil, nil, 0, 0, NewOnlineEvaluator(nil, nil), nil)
	s.NoError(err)

	// similar items (common users)
	s.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "items", Type: "items"}}
	collection := vectors.UserToUserCollection("items")
	s.NoError(s.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{}))
	s.NoError(s.VectorClient.AddVectors(ctx, collection, []vectors.Vector{{Id: "stale", IsHidden: true, Indices: []uint32{0}, Values: []float32{1}, Timestamp: dataSet.GetTimestamp().Add(-time.Hour)}}))
	s.NoError(s.updateUserToUser(s.T().Context(), dataSet))
	stale, err := s.VectorClient.GetVectors(ctx, collection, []string{"stale"})
	s.NoError(err)
	s.Require().Len(stale, 1)
	s.Equal("stale", stale[0].Id)
	similar, err := logics.QueryUserToUser(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.UserToUser[0], "9", s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"7", "5", "3"}, cache.ConvertDocumentsToValues(similar))

	// similar items (common labels)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "8"), time.Now()))
	s.NoError(err)
	s.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "tags", Type: "tags", Column: "user.Labels"}}
	s.NoError(s.updateUserToUser(s.T().Context(), dataSet))
	similar, err = logics.QueryUserToUser(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.UserToUser[0], "8", s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"0", "2", "4"}, cache.ConvertDocumentsToValues(similar))

	// similar items (auto)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "8"), time.Now()))
	s.NoError(err)
	err = s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, "9"), time.Now()))
	s.NoError(err)
	s.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "auto", Type: "auto"}}
	s.NoError(s.updateUserToUser(s.T().Context(), dataSet))
	similar, err = logics.QueryUserToUser(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.UserToUser[0], "8", s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"0", "2", "4"}, cache.ConvertDocumentsToValues(similar))
	similar, err = logics.QueryUserToUser(ctx, s.DataClient, s.VectorClient, s.Config.Recommend.UserToUser[0], "9", s.Config.Recommend.CacheSize)
	s.NoError(err)
	s.Equal([]string{"7", "5", "3"}, cache.ConvertDocumentsToValues(similar))
}

func (s *MasterTestSuite) TestLoadEvent() {
	ctx := s.T().Context()
	s.Config = &config.Config{}
	s.Config.Master.NumJobs = 1
	s.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("positive"),
	}
	s.Config.Recommend.DataSource.NegativeFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("negative"),
	}

	users := []data.User{{UserId: "0"}, {UserId: "1"}}
	items := []data.Item{{ItemId: "0"}, {ItemId: "1"}}
	feedbacks := []data.Feedback{
		{FeedbackType: "positive", UserId: "0", ItemId: "0"},
		{FeedbackType: "negative", UserId: "0", ItemId: "0"},
	}
	s.NoError(s.DataClient.BatchInsertUsers(ctx, users))
	s.NoError(s.DataClient.BatchInsertItems(ctx, items))
	s.NoError(s.DataClient.BatchInsertFeedback(ctx, feedbacks, false, false, false))
	for i := range users {
		stored, err := s.DataClient.GetUser(ctx, users[i].UserId)
		s.Require().NoError(err)
		users[i] = stored
	}
	for i := range items {
		stored, err := s.DataClient.GetItem(ctx, items[i].ItemId)
		s.Require().NoError(err)
		items[i] = stored
	}

	type loadEvent struct {
		timestamp time.Time
		fields    map[string]any
	}
	loads := make(chan loadEvent, 1)
	log.SetEventHandler(func(name string, timestamp time.Time, fields map[string]any) {
		if name != "load" {
			return
		}
		select {
		case loads <- loadEvent{timestamp: timestamp, fields: fields}:
		case <-ctx.Done():
		}
	})
	s.T().Cleanup(func() { log.SetEventHandler(nil) })

	dataSource := s.Config.Recommend.DataSource
	clickDataset, _, err := s.LoadDataFromDatabase(ctx, s.DataClient,
		dataSource.PositiveFeedbackTypes, dataSource.NegativeFeedbackTypes, dataSource.ReadFeedbackTypes,
		dataSource.ItemTTL, dataSource.PositiveFeedbackTTL,
		NewOnlineEvaluator(dataSource.PositiveFeedbackTypes, dataSource.ReadFeedbackTypes), nil)
	s.Require().NoError(err)
	s.Equal(1, clickDataset.Count())

	select {
	case event := <-loads:
		fields := event.fields
		s.Equal(int64(len(users)), fields["user_count"])
		s.Equal(deepSize(users), fields["user_bytes"])
		s.Equal(int64(len(items)), fields["item_count"])
		s.Equal(deepSize(items), fields["item_bytes"])
		s.Equal(int64(len(feedbacks)), fields["feedback_count"])
		s.Equal(deepSize(feedbacks), fields["feedback_bytes"])
		s.NotContains(fields, "timestamp")
		s.False(event.timestamp.IsZero())
	case <-time.After(time.Second):
		s.Fail("load event was not emitted")
	}
}

func (s *MasterTestSuite) TestLoadDataFromDatabase() {
	ctx := s.T().Context()
	// create config
	s.Config = &config.Config{}
	s.Config.Recommend.CacheSize = 3
	s.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("positive")}
	s.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("negative")}
	s.Config.Master.NumJobs = runtime.NumCPU()

	// insert items
	var items []data.Item
	for i := range 9 {
		items = append(items, data.Item{
			ItemId:     strconv.Itoa(i),
			Timestamp:  time.Date(2000+i, 1, 1, 1, 1, 0, 0, time.UTC),
			Labels:     []any{strconv.Itoa(i % 3), strconv.Itoa(i*10 + 10)},
			Categories: []string{strconv.Itoa(i % 3)},
		})
	}
	err := s.DataClient.BatchInsertItems(ctx, items)
	s.NoError(err)
	err = s.DataClient.BatchInsertItems(ctx, []data.Item{{
		ItemId:    "9",
		Timestamp: time.Date(2020, 1, 1, 1, 1, 0, 0, time.UTC),
		IsHidden:  true,
	}})
	s.NoError(err)

	// insert users
	var users []data.User
	for i := 0; i <= 10; i++ {
		users = append(users, data.User{
			UserId: strconv.Itoa(i),
			Labels: []string{strconv.Itoa(i % 5), strconv.Itoa(i*10 + 10)},
		})
	}
	err = s.DataClient.BatchInsertUsers(ctx, users)
	s.NoError(err)

	// insert feedback
	feedbacks := make([]data.Feedback, 0)
	for i := range 10 {
		// positive feedback
		// item 0: user 0
		// ...
		// item 9: user 0 ... user 9
		for j := 0; j <= i; j++ {
			feedbacks = append(feedbacks, data.Feedback{
				ItemId:       strconv.Itoa(i),
				UserId:       strconv.Itoa(j),
				FeedbackType: "positive",
				Timestamp:    time.Now(),
			})
		}
		// negative feedback
		// item 0: user 1 .. user 10
		// ...
		// item 9: user 10
		for j := i + 1; j < 11; j++ {
			feedbacks = append(feedbacks, data.Feedback{
				ItemId:       strconv.Itoa(i),
				UserId:       strconv.Itoa(j),
				FeedbackType: "negative",
				Timestamp:    time.Now(),
			})
		}
	}
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, false, false, true)
	s.NoError(err)

	// load dataset
	datasets, err := s.loadDataset(ctx)
	s.NoError(err)
	s.Equal(11, datasets.rankingTrainSet.CountUsers())
	s.Equal(10, datasets.rankingTrainSet.CountItems())
	s.Equal(11, datasets.rankingTestSet.CountUsers())
	s.Equal(10, datasets.rankingTestSet.CountItems())
	s.Equal(55, datasets.rankingTrainSet.CountFeedback()+datasets.rankingTestSet.CountFeedback())
	s.Equal(11, datasets.clickTrainSet.CountUsers())
	s.Equal(10, datasets.clickTrainSet.CountItems())
	s.Equal(11, datasets.clickTestSet.CountUsers())
	s.Equal(10, datasets.clickTestSet.CountItems())
	s.Equal(int32(3), datasets.clickTrainSet.Index.CountItemLabels())
	s.Equal(int32(5), datasets.clickTrainSet.Index.CountUserLabels())
	s.Equal(int32(3), datasets.clickTestSet.Index.CountItemLabels())
	s.Equal(int32(5), datasets.clickTestSet.Index.CountUserLabels())
	s.Equal(110, datasets.clickTrainSet.Count()+datasets.clickTestSet.Count())
	s.Equal(55, datasets.clickTrainSet.PositiveCount+datasets.clickTestSet.PositiveCount)
	s.Equal(55, datasets.clickTrainSet.NegativeCount+datasets.clickTestSet.NegativeCount)

	// check latest items
	latest, err := s.DataClient.GetLatestItems(ctx, 3, nil, nil)
	s.NoError(err)
	for i := range latest {
		s.False(latest[i].UpdateAt.IsZero())
		latest[i].UpdateAt = time.Time{}
	}
	s.Equal([]data.Item{
		items[8],
		items[7],
		items[6],
	}, latest)
	latest, err = s.DataClient.GetLatestItems(ctx, 3, []string{"2"}, nil)
	s.NoError(err)
	for i := range latest {
		s.False(latest[i].UpdateAt.IsZero())
		latest[i].UpdateAt = time.Time{}
	}
	s.Equal([]data.Item{
		items[8],
		items[5],
		items[2],
	}, latest)

	// check categories
	categoryScores, err := s.CacheClient.SearchScores(ctx, cache.ItemCategories, "", nil, 0, -1)
	s.NoError(err)
	categories := make([]string, len(categoryScores))
	for i, score := range categoryScores {
		categories[i] = score.Id
	}
	s.Equal([]string{"0", "1", "2"}, categories)
}

func (s *MasterTestSuite) TestNegativeFeedbackPriority() {
	ctx := s.T().Context()
	// create config
	s.Config = &config.Config{}
	s.Config.Recommend.CacheSize = 3
	s.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("positive")}
	s.Config.Recommend.DataSource.NegativeFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("dislike")}
	s.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("read")}
	s.Config.Master.NumJobs = runtime.NumCPU()

	// insert items
	var items []data.Item
	for i := range 5 {
		items = append(items, data.Item{
			ItemId:    strconv.Itoa(i),
			Timestamp: time.Date(2000+i, 1, 1, 1, 1, 0, 0, time.UTC),
		})
	}
	err := s.DataClient.BatchInsertItems(ctx, items)
	s.NoError(err)

	// insert users
	var users []data.User
	for i := 0; i < 3; i++ {
		users = append(users, data.User{
			UserId: strconv.Itoa(i),
		})
	}
	err = s.DataClient.BatchInsertUsers(ctx, users)
	s.NoError(err)

	// insert feedback
	feedbacks := []data.Feedback{
		// User 0: positive on item 0, 1; negative on item 2; read on item 3, 4
		{UserId: "0", ItemId: "0", FeedbackType: "positive", Timestamp: time.Now()},
		{UserId: "0", ItemId: "1", FeedbackType: "positive", Timestamp: time.Now()},
		{UserId: "0", ItemId: "2", FeedbackType: "dislike", Timestamp: time.Now()},
		{UserId: "0", ItemId: "3", FeedbackType: "read", Timestamp: time.Now()},
		{UserId: "0", ItemId: "4", FeedbackType: "read", Timestamp: time.Now()},
		// User 1: positive AND negative on item 0 (should be negative due to priority)
		{UserId: "1", ItemId: "0", FeedbackType: "positive", Timestamp: time.Now()},
		{UserId: "1", ItemId: "0", FeedbackType: "dislike", Timestamp: time.Now()},
		{UserId: "1", ItemId: "1", FeedbackType: "positive", Timestamp: time.Now()},
		// User 2: positive, then negative on item 2 (should be negative due to priority)
		{UserId: "2", ItemId: "2", FeedbackType: "positive", Timestamp: time.Now().Add(-time.Hour)},
		{UserId: "2", ItemId: "2", FeedbackType: "dislike", Timestamp: time.Now()},
		{UserId: "2", ItemId: "3", FeedbackType: "positive", Timestamp: time.Now()},
	}
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, false, false, true)
	s.NoError(err)

	// load dataset
	datasets, err := s.loadDataset(ctx)
	s.NoError(err)

	// Verify the dataset
	// User 0: 2 positive (0,1), 1 negative feedback (2), 2 read (3,4) = 2 pos + 3 neg = 5 samples
	// User 1: item 0 is negative (due to dislike priority), item 1 is positive = 1 pos + 1 neg = 2 samples
	// User 2: item 2 is negative (due to dislike priority), item 3 is positive = 1 pos + 1 neg = 2 samples
	s.Equal(9, datasets.clickTrainSet.Count()+datasets.clickTestSet.Count())
	s.Equal(4, datasets.clickTrainSet.PositiveCount+datasets.clickTestSet.PositiveCount)
	s.Equal(5, datasets.clickTrainSet.NegativeCount+datasets.clickTestSet.NegativeCount)

	// Verify negative feedback items are excluded from recommendations
	recommender, err := logics.NewRecommender(s.Config.Recommend, s.CacheClient, s.DataClient, s.VectorClient, true, "1", nil)
	s.NoError(err)
	excludeSet := recommender.ExcludeSet()
	// User 1 should have item 0 in exclude set (due to dislike)
	s.True(excludeSet.Contains("0"), "item 0 should be excluded due to dislike feedback")
}

func (s *MasterTestSuite) TestNonPersonalizedRecommend() {
	ctx := s.T().Context()
	// create config
	s.Config = &config.Config{}
	s.Config.Recommend.CacheSize = 3
	s.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("positive")}
	s.Config.Recommend.DataSource.ReadFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("negative")}
	s.Config.Recommend.NonPersonalized = []config.NonPersonalizedConfig{{Name: "latest", Score: "item.Timestamp.Unix()"}}
	s.Config.Master.NumJobs = runtime.NumCPU()

	// insert items
	var items []data.Item
	for i := range 10 {
		items = append(items, data.Item{
			ItemId:    strconv.Itoa(i),
			Timestamp: time.Date(2000+i%2, 1, 1, i, 1, 0, 0, time.UTC),
		})
	}
	err := s.DataClient.BatchInsertItems(ctx, items)
	s.NoError(err)

	// insert users
	var users []data.User
	for i := range 10 {
		users = append(users, data.User{
			UserId: strconv.Itoa(i),
		})
	}
	err = s.DataClient.BatchInsertUsers(ctx, users)
	s.NoError(err)

	// insert feedback
	feedbacks := make([]data.Feedback, 0)
	for i := range 10 {
		// positive feedback
		// item 0: user 0
		// ...
		// item 8: user 0 ... user 8
		if i%2 == 0 {
			for j := 0; j <= i; j++ {
				feedbacks = append(feedbacks, data.Feedback{
					ItemId:       strconv.Itoa(i),
					UserId:       strconv.Itoa(j),
					FeedbackType: "positive",
					Timestamp:    time.Now(),
				})
			}
		}
	}
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, false, false, true)
	s.NoError(err)

	// load dataset
	_, err = s.loadDataset(ctx)
	s.NoError(err)

	// check latest items
	latest, err := s.CacheClient.SearchScores(ctx, cache.NonPersonalized, "latest", []string{""}, 0, 3)
	s.NoError(err)
	s.Equal([]cache.Score{
		{Id: items[9].ItemId, Score: float64(items[9].Timestamp.Unix())},
		{Id: items[7].ItemId, Score: float64(items[7].Timestamp.Unix())},
		{Id: items[5].ItemId, Score: float64(items[5].Timestamp.Unix())},
	}, lo.Map(latest, func(document cache.Score, _ int) cache.Score {
		return cache.Score{Id: document.Id, Score: document.Score}
	}))

	// check digest
	digest, err := s.CacheClient.Get(ctx, cache.Key(cache.NonPersonalizedDigest, "latest")).String()
	s.NoError(err)
	s.Equal(s.Config.Recommend.NonPersonalized[0].Hash(), digest)
}

func (s *MasterTestSuite) TestGarbageCollection() {
	// create config
	s.Config = &config.Config{}
	s.Config.Master.NumJobs = 1
	s.Config.Recommend.NonPersonalized = []config.NonPersonalizedConfig{{Name: "custom", Score: "1"}}

	// insert items
	ctx := s.T().Context()
	err := s.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "1", Timestamp: time.Now(), Categories: []string{"*"}, Labels: []string{"a", "b", "c", "d"}, Comment: ""},
		{ItemId: "2", Timestamp: time.Now(), Categories: []string{"*"}, Labels: []string{}, Comment: ""},
	})
	s.NoError(err)

	// insert users
	err = s.DataClient.BatchInsertUsers(ctx, []data.User{
		{UserId: "1", Labels: []string{"a", "b", "c", "d"}, Comment: ""},
		{UserId: "2", Labels: []string{}, Comment: ""},
	})
	s.NoError(err)

	// insert non-personalized cache
	timestamp := time.Now().Add(time.Hour)
	err = s.CacheClient.AddScores(ctx, cache.NonPersonalized, "custom", []cache.Score{
		{Id: "1", Score: 1, Categories: []string{""}, Timestamp: timestamp},
		{Id: "2", Score: 2, Categories: []string{""}, Timestamp: timestamp},
	})
	s.NoError(err)
	err = s.CacheClient.AddScores(ctx, cache.NonPersonalized, "unknown", []cache.Score{
		{Id: "1", Score: 1, Categories: []string{""}, Timestamp: timestamp},
		{Id: "2", Score: 2, Categories: []string{""}, Timestamp: timestamp},
	})
	s.NoError(err)

	// insert collaborative filtering cache
	err = s.CacheClient.AddScores(ctx, cache.CollaborativeFiltering, "1", []cache.Score{
		{Id: "1", Score: 1, Categories: []string{""}},
		{Id: "2", Score: 2, Categories: []string{""}},
	})
	s.NoError(err)
	err = s.CacheClient.AddScores(ctx, cache.CollaborativeFiltering, "3", []cache.Score{
		{Id: "1", Score: 1, Categories: []string{""}},
		{Id: "2", Score: 2, Categories: []string{""}},
	})
	s.NoError(err)

	// load dataset and run garbage collection
	datasets, err := s.loadDataset(ctx)
	s.NoError(err)
	err = s.collectGarbage(ctx, datasets.rankingDataset)
	s.NoError(err)

	// check non-personalized cache
	np, err := s.CacheClient.SearchScores(ctx, cache.NonPersonalized, "custom", nil, 0, 100)
	s.NoError(err)
	s.Equal([]string{"2", "1"}, cache.ConvertDocumentsToValues(np))
	np, err = s.CacheClient.SearchScores(ctx, cache.NonPersonalized, "unknown", nil, 0, 100)
	s.NoError(err)
	s.Empty(np)

	// check collaborative filtering cache
	cf, err := s.CacheClient.SearchScores(ctx, cache.CollaborativeFiltering, "1", nil, 0, 100)
	s.NoError(err)
	s.Equal([]string{"2", "1"}, cache.ConvertDocumentsToValues(cf))
	cf, err = s.CacheClient.SearchScores(ctx, cache.CollaborativeFiltering, "3", nil, 0, 100)
	s.NoError(err)
	s.Empty(cf)
}

func (s *MasterTestSuite) TestLoadDataFromDatabaseInParallel() {
	ctx := s.T().Context()
	s.Config = config.GetDefaultConfig()
	s.Config.Master.NumJobs = 16
	s.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("positive"),
	}
	s.Config.Recommend.DataSource.NegativeFeedbackTypes = nil
	s.Config.Recommend.DataSource.ReadFeedbackTypes = nil

	const numItems = 12000
	items := make([]data.Item, 0, numItems)
	feedbacks := make([]data.Feedback, 0, numItems)
	for i := range numItems {
		itemID := fmt.Sprintf("item-%05d", i)
		items = append(items, data.Item{
			ItemId:    itemID,
			Timestamp: time.Unix(int64(i), 0),
		})
		feedbacks = append(feedbacks, data.Feedback{
			FeedbackType: "positive",
			UserId:       "hot-user",
			ItemId:       itemID,
			Timestamp:    time.Unix(int64(i), 0),
		})
	}

	err := s.DataClient.BatchInsertUsers(ctx, []data.User{{UserId: "hot-user"}})
	s.NoError(err)
	err = s.DataClient.BatchInsertItems(ctx, items)
	s.NoError(err)
	err = s.DataClient.BatchInsertFeedback(ctx, feedbacks, false, false, true)
	s.NoError(err)

	datasets, err := s.loadDataset(ctx)
	s.NoError(err)
	s.Equal(1, datasets.rankingTrainSet.CountUsers())
	s.Equal(1, datasets.rankingTestSet.CountUsers())
	s.Equal(numItems, datasets.rankingTrainSet.CountFeedback()+datasets.rankingTestSet.CountFeedback())
	s.Equal(numItems, datasets.clickTrainSet.Count()+datasets.clickTestSet.Count())
	s.Equal(numItems, datasets.clickTrainSet.PositiveCount+datasets.clickTestSet.PositiveCount)
	s.Equal(0, datasets.clickTrainSet.NegativeCount+datasets.clickTestSet.NegativeCount)
}
