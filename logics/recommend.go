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
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bits-and-blooms/bloom/v3"
	mapset "github.com/deckarep/golang-set/v2"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/heap"
	"github.com/gorse-io/gorse/common/util"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/pkg/errors"
	"github.com/samber/lo"
	"google.golang.org/protobuf/proto"
)

const (
	LatestRecommender          = "latest"
	NonPersonalizedRecommender = "non-personalized/"
	ItemToItemRecommender      = "item-to-item/"
	UserToUserRecommender      = "user-to-user/"
	ExternalRecommender        = "external/"
	CollaborativeRecommender   = "collaborative"
)

type Recommender struct {
	config       config.RecommendConfig
	cacheClient  cache.Database
	dataClient   data.Database
	vectorClient vectors.Database

	online           bool
	coldstart        bool
	userId           string
	userFeedback     []data.Feedback
	feedbackCutoff   time.Time
	categories       []string
	excludeSet       mapset.Set[string]
	readFilter       *bloom.BloomFilter
	positiveFeedback []data.Feedback
}

type RecommenderFunc func(ctx context.Context) ([]cache.Score, string, error)

func NewRecommender(config config.RecommendConfig, cacheClient cache.Database, dataClient data.Database, vectorClient vectors.Database, online bool, userId string, categories []string) (*Recommender, error) {
	ctx := context.Background()
	now := time.Now()
	var updateAfter, endTime *time.Time
	var readFilter *bloom.BloomFilter
	if online {
		endTime = &now
		if !config.Replacement.EnableReplacement && cacheClient != nil {
			readFilter, updateAfter = loadReadBloomFilter(ctx, cacheClient, userId, now)
		}
	}
	userFeedback, err := dataClient.GetUserFeedback(ctx, userId, updateAfter, endTime)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	cutoff := now
	if !online {
		// Keep delayed writes out of the snapshot but within the next UpdateAt query.
		userFeedback = slices.DeleteFunc(userFeedback, func(f data.Feedback) bool {
			if !f.Timestamp.After(now) {
				return false
			}
			if f.UpdateAt.Before(cutoff) {
				cutoff = f.UpdateAt
			}
			return true
		})
	}
	excludeSet := mapset.NewSet[string]()
	coldstart := true
	for _, feedback := range userFeedback {
		// Online replacement may reintroduce all but negative feedback.
		if !online || !config.Replacement.EnableReplacement ||
			expression.MatchFeedbackTypeExpressions(config.DataSource.NegativeFeedbackTypes, feedback.FeedbackType, feedback.Value) {
			excludeSet.Add(feedback.ItemId)
		}
		if expression.MatchFeedbackTypeExpressions(config.DataSource.PositiveFeedbackTypes, feedback.FeedbackType, feedback.Value) {
			coldstart = false
		}
	}
	return &Recommender{
		config:         config,
		cacheClient:    cacheClient,
		dataClient:     dataClient,
		vectorClient:   vectorClient,
		userId:         userId,
		userFeedback:   userFeedback,
		feedbackCutoff: cutoff,
		online:         online,
		coldstart:      coldstart,
		categories:     categories,
		excludeSet:     excludeSet,
		readFilter:     readFilter,
	}, nil
}

func loadReadBloomFilter(ctx context.Context, client cache.Database, userId string, now time.Time) (*bloom.BloomFilter, *time.Time) {
	raw, err := client.Get(ctx, cache.Key(cache.ReadBloomFilter, userId)).Bytes()
	if err != nil || len(raw) == 0 {
		return nil, nil
	}
	var cached protocol.ReadBloomFilter
	if proto.Unmarshal(raw, &cached) != nil || cached.CutoffTime == nil {
		return nil, nil
	}
	cutoff := cached.CutoffTime.AsTime()
	if !cutoff.After(time.Unix(0, 0)) || cutoff.After(now) {
		return nil, nil
	}
	// The decoder allocates the declared bitset before reading its contents.
	// Check the three uint64 header fields before decoding untrusted cache data.
	buf := cached.Filter
	if len(buf) < 24 {
		return nil, nil
	}
	m, k, bits := binary.BigEndian.Uint64(buf), binary.BigEndian.Uint64(buf[8:]), binary.BigEndian.Uint64(buf[16:])
	if m == 0 || m != bits || k == 0 || k > 64 || bits > uint64(len(buf)-24)*8 {
		return nil, nil
	}
	var filter bloom.BloomFilter
	if filter.UnmarshalBinary(buf) != nil {
		return nil, nil
	}
	return &filter, &cutoff
}

func (r *Recommender) isExcluded(itemId string) bool {
	return r.excludeSet.Contains(itemId) || (r.readFilter != nil && r.readFilter.TestString(itemId))
}

// ExcludeSet returns exact exclusions. Online recommendations may also use a Bloom filter.
func (r *Recommender) ExcludeSet() mapset.Set[string] {
	return r.excludeSet
}

// UserFeedback returns the loaded feedback, which may be incremental online.
func (r *Recommender) UserFeedback() []data.Feedback {
	return r.userFeedback
}

func (r *Recommender) FeedbackCutoff() time.Time {
	return r.feedbackCutoff
}

func (r *Recommender) IsColdStart() bool {
	if r.coldstart && r.readFilter != nil {
		// A user without recent positives can still have older positive feedback.
		if feedback, err := r.getPositiveFeedback(context.Background()); err == nil {
			return len(feedback) == 0
		}
	}
	return r.coldstart
}

func (r *Recommender) Recommend(ctx context.Context, limit int) (result []cache.Score, err error) {
	if !strings.EqualFold(r.config.Ranker.Type, "none") {
		scores, err := r.cacheClient.SearchScores(ctx, cache.Recommend, r.userId, r.categories, 0, r.config.CacheSize)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		result = make([]cache.Score, 0, len(scores))
		for _, score := range scores {
			if !r.isExcluded(score.Id) {
				r.excludeSet.Add(score.Id)
				result = append(result, score)
			}
		}
	} else {
		result, _, err = r.RecommendSequential(ctx, result, r.config.CacheSize, r.config.Ranker.Recommenders...)
		if err != nil {
			return nil, errors.WithStack(err)
		}
	}
	if len(result) >= limit && limit > 0 {
		return result[:limit], nil
	}
	result, _, err = r.RecommendSequential(ctx, result, limit, r.config.Fallback.Recommenders...)
	return result, errors.WithStack(err)
}

// RecommendSequential recommend items from multiple recommenders sequentially util reaching the limit.
// If limit <= 0, all recommendations are returned.
func (r *Recommender) RecommendSequential(ctx context.Context, result []cache.Score, limit int, names ...string) ([]cache.Score, string, error) {
	var digests []string
	for _, name := range names {
		recommenderFunc, err := r.parse(name)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		scores, digest, err := recommenderFunc(ctx)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		for _, score := range scores {
			r.excludeSet.Add(score.Id)
		}
		result = append(result, scores...)
		digests = append(digests, digest)
		if limit > 0 && len(result) >= limit {
			return result[:limit], util.MD5(digests...), nil
		}
	}
	return result, util.MD5(digests...), nil
}

func (r *Recommender) parse(fullname string) (RecommenderFunc, error) {
	if fullname == CollaborativeRecommender {
		return r.recommendCollaborative, nil
	} else if fullname == LatestRecommender {
		return r.recommendLatest, nil
	} else if after, ok := strings.CutPrefix(fullname, NonPersonalizedRecommender); ok {
		name := after
		return r.recommendNonPersonalized(name), nil
	} else if after, ok := strings.CutPrefix(fullname, ItemToItemRecommender); ok {
		name := after
		return r.recommendItemToItem(name), nil
	} else if after, ok := strings.CutPrefix(fullname, UserToUserRecommender); ok {
		name := after
		return r.recommendUserToUser(name), nil
	} else if after, ok := strings.CutPrefix(fullname, ExternalRecommender); ok {
		name := after
		return r.recommendExternal(name), nil
	} else {
		return nil, errors.Errorf("unknown recommender: %s", fullname)
	}
}

func (r *Recommender) recommendLatest(ctx context.Context) ([]cache.Score, string, error) {
	var after *time.Time
	if r.config.DataSource.ItemTTL > 0 {
		after = new(time.Now().AddDate(0, 0, -int(r.config.DataSource.ItemTTL)))
	}
	items, err := r.dataClient.GetLatestItems(ctx, r.config.CacheSize, r.categories, after)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	scores := make([]cache.Score, 0, len(items))
	for _, item := range items {
		if !r.isExcluded(item.ItemId) {
			scores = append(scores, cache.Score{
				Id:         item.ItemId,
				Score:      float64(item.Timestamp.Unix()),
				Categories: item.Categories,
			})
		}
	}
	return scores, "latest", nil
}

func (r *Recommender) recommendNonPersonalized(name string) RecommenderFunc {
	return func(ctx context.Context) ([]cache.Score, string, error) {
		var categories []string
		if len(r.categories) == 0 {
			categories = []string{""}
		} else {
			categories = r.categories
		}
		// fetch items from cache
		items, err := r.cacheClient.SearchScores(ctx, cache.NonPersonalized, name, categories, 0, r.config.CacheSize)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		// read digest
		digest, err := r.cacheClient.Get(ctx, cache.Key(cache.NonPersonalizedDigest, name)).String()
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		// remove excluded items
		return lo.Filter(items, func(item cache.Score, index int) bool {
			return !r.isExcluded(item.Id)
		}), digest, nil
	}
}

func (r *Recommender) recommendCollaborative(ctx context.Context) ([]cache.Score, string, error) {
	// fetch items from cache
	items, err := r.cacheClient.SearchScores(ctx, cache.CollaborativeFiltering, r.userId, r.categories, 0, r.config.CacheSize)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	// read digest
	digest, err := r.cacheClient.Get(ctx, cache.Key(cache.CollaborativeFilteringDigest, r.userId)).String()
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	// remove excluded items
	return lo.Filter(items, func(item cache.Score, index int) bool {
		return !r.isExcluded(item.Id)
	}), digest, nil
}

// getPositiveFeedback loads historical similarity seeds once, even if multiple
// item-to-item recommenders are used with the same incremental feedback.
func (r *Recommender) getPositiveFeedback(ctx context.Context) ([]data.Feedback, error) {
	if r.positiveFeedback != nil {
		return r.positiveFeedback, nil
	}
	feedbacks := r.userFeedback
	types := r.config.DataSource.PositiveFeedbackTypes
	if r.readFilter != nil && len(types) > 0 {
		var err error
		feedbacks, err = r.dataClient.GetUserFeedback(ctx, r.userId, nil, &r.feedbackCutoff, types...)
		if err != nil {
			return nil, err
		}
	}
	data.SortFeedbacks(feedbacks)
	r.positiveFeedback = make([]data.Feedback, 0, min(len(feedbacks), r.config.CacheSize))
	for _, feedback := range feedbacks {
		if expression.MatchFeedbackTypeExpressions(types, feedback.FeedbackType, feedback.Value) {
			r.positiveFeedback = append(r.positiveFeedback, feedback)
			if r.online && r.config.ContextSize <= len(r.positiveFeedback) {
				break
			}
		}
	}
	return r.positiveFeedback, nil
}

func (r *Recommender) recommendItemToItem(name string) RecommenderFunc {
	return func(ctx context.Context) ([]cache.Score, string, error) {
		itemToItemConfig := r.config.GetItemToItemConfig(name)
		if itemToItemConfig == nil {
			return nil, "", fmt.Errorf("item-to-item recommender %s %w", name, storage.ErrNotFound)
		}
		userFeedback, err := r.getPositiveFeedback(ctx)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		scores := make(map[string]float64)
		categories := make(map[string][]string)
		for _, feedback := range userFeedback {
			neighbors, err := QueryItemToItem(ctx, r.dataClient, r.vectorClient, *itemToItemConfig, feedback.ItemId, r.categories, r.config.CacheSize)
			if err != nil {
				return nil, "", errors.WithStack(err)
			}
			for _, neighbor := range neighbors {
				if !r.isExcluded(neighbor.Id) {
					scores[neighbor.Id] += neighbor.Score
					categories[neighbor.Id] = neighbor.Categories
				}
			}
		}
		filter := heap.NewTopKFilter[string, float64](r.config.CacheSize)
		for id, score := range scores {
			filter.Push(id, score)
		}
		elems := filter.PopAll()
		return lo.Map(elems, func(elem heap.Elem[string, float64], _ int) cache.Score {
			return cache.Score{Id: elem.Value, Score: elem.Weight, Categories: categories[elem.Value]}
		}), itemToItemConfig.Hash(&r.config), nil
	}
}

func (r *Recommender) recommendUserToUser(name string) RecommenderFunc {
	return func(ctx context.Context) ([]cache.Score, string, error) {
		userToUserConfig := r.config.GetUserToUserConfig(name)
		if userToUserConfig == nil {
			return nil, "", fmt.Errorf("user-to-user recommender %s %w", name, storage.ErrNotFound)
		}
		scores := make(map[string]float64)
		// load similar users
		similarUsers, err := QueryUserToUser(ctx, r.dataClient, r.vectorClient, *userToUserConfig, r.userId, r.config.CacheSize)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		// aggregate scores
		for _, user := range similarUsers {
			// load historical feedback
			feedbacks, err := r.dataClient.GetUserFeedback(ctx, user.Id, nil, new(time.Now()), r.config.DataSource.PositiveFeedbackTypes...)
			if err != nil {
				return nil, "", errors.WithStack(err)
			}
			// add unseen items
			for _, feedback := range feedbacks {
				if !r.isExcluded(feedback.ItemId) {
					scores[feedback.ItemId] += user.Score
				}
			}
		}
		// collect top k
		filter := heap.NewTopKFilter[string, float64](r.config.CacheSize)
		for id, score := range scores {
			filter.Push(id, score)
		}
		elems := filter.PopAll()
		// filter by categories
		results := make([]cache.Score, 0, len(elems))
		ids := lo.Map(elems, func(elem heap.Elem[string, float64], _ int) string {
			return elem.Value
		})
		var after *time.Time
		if r.config.DataSource.ItemTTL > 0 {
			after = new(time.Now().AddDate(0, 0, -int(r.config.DataSource.ItemTTL)))
		}
		items, err := r.dataClient.BatchGetItems(ctx, ids, data.GetOptions{
			SkipHidden: true,
			After:      after,
		})
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		itemsMap := make(map[string]data.Item)
		for _, item := range items {
			itemsMap[item.ItemId] = item
		}
		for _, elem := range elems {
			if item, ok := itemsMap[elem.Value]; ok && lo.Every(item.Categories, r.categories) {
				results = append(results, cache.Score{
					Id:         item.ItemId,
					Score:      elem.Weight,
					Categories: item.Categories,
				})
			}
		}
		return results, userToUserConfig.Hash(&r.config), nil
	}
}

func (r *Recommender) recommendExternal(name string) RecommenderFunc {
	return func(ctx context.Context) ([]cache.Score, string, error) {
		var externalConfig config.ExternalConfig
		for _, extConfig := range r.config.External {
			if extConfig.Name == name {
				externalConfig = extConfig
				break
			}
		}

		if len(r.categories) > 0 {
			// external recommenders do not support categories
			return nil, externalConfig.Hash(), nil
		}

		external, err := NewExternal(externalConfig)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		defer external.Close()
		items, err := external.Pull(r.userId)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		scores := make([]cache.Score, 0, len(items))
		for _, itemId := range items {
			if !r.isExcluded(itemId) {
				scores = append(scores, cache.Score{
					Id: itemId,
				})
			}
		}
		return scores, externalConfig.Hash(), nil
	}
}
