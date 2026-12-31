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
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/bits-and-blooms/bloom/v3"
	mapset "github.com/deckarep/golang-set/v2"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/floats"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/common/monitor"
	"github.com/gorse-io/gorse/common/parallel"
	"github.com/gorse-io/gorse/common/util"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/logics"
	"github.com/gorse-io/gorse/model/ctr"
	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/pkg/errors"
	"github.com/samber/lo"
	"go.uber.org/atomic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"modernc.org/strutil"
)

// compressLabelsEmbeddings recursively processes Labels and compresses embedding vectors to FP16.
// This saves memory when storing items in ItemCache.
func compressLabelsEmbeddings(pool *strutil.GoPool, labels any) any {
	if labels == nil {
		return nil
	}
	switch typed := labels.(type) {
	case map[string]any:
		return lo.MapEntries(typed, func(k string, v any) (string, any) {
			return pool.Align(k), compressLabelsEmbeddings(pool, v)
		})
	case []any:
		// Try to compress as embedding vector
		if values, ok := floats.FromAny(typed); ok {
			return values
		}
		// Otherwise recursively process each element
		return lo.Map(typed, func(v any, _ int) any {
			return compressLabelsEmbeddings(pool, v)
		})
	case []float32:
		return floats.FromFloat32(typed)
	case []float64:
		return floats.FromFloat32(lo.Map(typed, func(f float64, _ int) float32 { return float32(f) }))
	case []uint16:
		return typed // Already FP16
	case string:
		return pool.Align(typed)
	default:
		return labels
	}
}

// itemSize estimates the memory used by a cached item in bytes.
func itemSize(item *data.Item) int64 {
	const cacheEntrySize = 64
	v := reflect.ValueOf(item).Elem()
	return cacheEntrySize + int64(v.Type().Size()) + referencedSize(v)
}

// referencedSize estimates the memory referenced by v in bytes, not including v itself. It uses reflection because
// labels read from MongoDB may contain BSON types.
func referencedSize(v reflect.Value) int64 {
	switch v.Kind() {
	case reflect.String:
		return int64(v.Len())
	case reflect.Interface:
		if v.IsNil() {
			return 0
		}
		return int64(v.Elem().Type().Size()) + referencedSize(v.Elem())
	case reflect.Slice:
		size := int64(v.Len()) * int64(v.Type().Elem().Size())
		switch v.Type().Elem().Kind() {
		case reflect.String, reflect.Interface, reflect.Slice, reflect.Struct, reflect.Map:
			for i := range v.Len() {
				size += referencedSize(v.Index(i))
			}
		}
		return size
	case reflect.Struct:
		var size int64
		for i := range v.NumField() {
			size += referencedSize(v.Field(i))
		}
		return size
	case reflect.Map:
		// The number of slots is a power of two, and maps with more than 8 slots are at most 7/8 full.
		slots := 8
		for v.Len() > 8 && v.Len() > slots/8*7 {
			slots *= 2
		}
		size := 48 + int64(slots)*int64(v.Type().Key().Size()+v.Type().Elem().Size())
		for iter := v.MapRange(); iter.Next(); {
			size += referencedSize(iter.Key()) + referencedSize(iter.Value())
		}
		return size
	default:
		return 0
	}
}

type Pipeline struct {
	Config                   *config.Config
	CacheClient              cache.Database
	DataClient               data.Database
	VectorClient             vectors.Database
	Tracer                   *monitor.Monitor
	Jobs                     int
	MatrixFactorizationId    int64
	MatrixFactorizationUsers *logics.MatrixFactorizationUsers
	MatrixFactorizationMutex sync.RWMutex
	ClickThroughRateModel    ctr.FactorizationMachines
	dontskipColdStartUsers   bool
}

func (p *Pipeline) UpdateMatrixFactorization(
	ctx context.Context,
	id int64,
	users *logics.MatrixFactorizationUsers,
) error {
	if _, err := p.VectorClient.DescribeCollection(ctx, vectors.CollaborativeFilteringCollection(id)); err != nil {
		return errors.WithStack(err)
	}
	p.MatrixFactorizationMutex.Lock()
	p.MatrixFactorizationUsers = users
	p.MatrixFactorizationId = id
	p.MatrixFactorizationMutex.Unlock()
	return nil
}

func (p *Pipeline) GetMatrixFactorizationId() int64 {
	p.MatrixFactorizationMutex.RLock()
	defer p.MatrixFactorizationMutex.RUnlock()
	return p.MatrixFactorizationId
}

func (p *Pipeline) GetMatrixFactorization() (*logics.MatrixFactorizationUsers, int64) {
	p.MatrixFactorizationMutex.RLock()
	defer p.MatrixFactorizationMutex.RUnlock()
	if p.MatrixFactorizationUsers == nil {
		return nil, 0
	}
	return p.MatrixFactorizationUsers, p.MatrixFactorizationId
}

func (p *Pipeline) Recommend(ctx context.Context, users []data.User, progress func(completed, throughput int)) {
	startRecommendTime := time.Now()
	itemCache := NewItemCache(p.DataClient)
	log.Logger().Info("ranking recommendation",
		zap.Int("n_working_users", len(users)),
		zap.Int("n_jobs", p.Jobs),
		zap.Int("cache_size", p.Config.Recommend.CacheSize))

	// progress tracker
	completed := make(chan struct{}, 1000)
	var wg sync.WaitGroup
	_, span := p.Tracer.Start(ctx, "Generate recommendation", len(users))

	wg.Go(func() {
		defer util.CheckPanic()
		completedCount, previousCount := 0, 0
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case _, ok := <-completed:
				if !ok {
					span.End()
					if progress != nil {
						progress(completedCount, completedCount-previousCount)
					}
					return
				}
				completedCount++
			case <-ticker.C:
				throughput := completedCount - previousCount
				span.Add(throughput)
				if progress != nil {
					progress(completedCount, completedCount-previousCount)
				}
				previousCount = completedCount
			}
		}
	})

	// recommendation
	startTime := time.Now()
	var (
		updateUserCount               atomic.Float64
		collaborativeRecommendSeconds atomic.Float64
		userBasedRecommendSeconds     atomic.Float64
		itemBasedRecommendSeconds     atomic.Float64
		latestRecommendSeconds        atomic.Float64
		popularRecommendSeconds       atomic.Float64
	)

	defer MemoryInuseBytesVec.WithLabelValues("user_feedback_cache").Set(0)
	maxDetached := p.Jobs
	if err := parallel.Detachable(ctx, len(users), p.Jobs, maxDetached, func(pCtx *parallel.Context, jobId int) {
		defer func() {
			completed <- struct{}{}
		}()
		user := users[jobId]
		userId := user.UserId
		// Skip inactive users and users with fresh recommendations.
		if !p.checkUserActiveTime(ctx, userId) || !p.checkRecommendCacheOutOfDate(ctx, userId) {
			return
		}
		updateUserCount.Add(1)

		recommendTime := time.Now()
		recommender, err := logics.NewRecommender(p.Config.Recommend, p.CacheClient, p.DataClient, p.VectorClient, false, userId, nil)
		if err != nil {
			log.Logger().Error("failed to create recommender", zap.String("user_id", userId), zap.Error(err))
			return
		}
		if err := p.buildReadBloomFilter(ctx, userId, recommender); err != nil {
			log.Logger().Error("failed to cache read Bloom filter", zap.String("user_id", userId), zap.Error(err))
		}
		if !p.dontskipColdStartUsers && recommender.IsColdStart() {
			// skip cold-start users without any positive feedback
			return
		}

		// Update collaborative filtering recommendation.
		if matrixFactorizationUsers, matrixFactorizationID := p.GetMatrixFactorization(); !strings.EqualFold(p.Config.Recommend.Collaborative.Type, "none") && matrixFactorizationUsers != nil {
			if userEmbedding, ok := matrixFactorizationUsers.Get(userId); ok {
				if err := p.updateCollaborativeRecommend(ctx, matrixFactorizationID, userId, userEmbedding, recommender.ExcludeSet()); err != nil {
					log.Logger().Error("failed to recommend by collaborative filtering",
						zap.String("user_id", userId), zap.Error(err))
					return
				}
			} else if !p.dontskipColdStartUsers {
				// skip users without collaborative filtering embeddings
				return
			}
		}

		// Generate recommendation from recommenders.
		var (
			scores           []cache.Score
			digest           string
			recommenderNames []string
		)
		if len(p.Config.Recommend.Ranker.Recommenders) > 0 {
			recommenderNames = p.Config.Recommend.Ranker.Recommenders
		} else {
			recommenderNames = p.Config.Recommend.ListRecommenders()
		}
		scores, digest, err = recommender.RecommendSequential(ctx, scores, 0, recommenderNames...)
		if err != nil {
			log.Logger().Error("failed to recommend items", zap.String("user_id", userId), zap.Error(err))
			return
		}

		candidates := make([]cache.Score, 0, len(scores))
		candidateSet := mapset.NewSet[string]()
		items, err := itemCache.GetMap(ctx, cache.ScoreIDs(scores))
		if err != nil {
			log.Logger().Error("failed to download items", zap.String("user_id", userId), zap.Error(err))
			return
		}
		for _, score := range scores {
			if _, exist := items[score.Id]; exist {
				score.Timestamp = recommendTime
				candidates = append(candidates, score)
				candidateSet.Add(score.Id)
			}
		}

		// Insert replacement items into the candidate set before ranking so all rankers can order them.
		var replacementPositiveItems, replacementNegativeItems mapset.Set[string]
		if p.Config.Recommend.Replacement.EnableReplacement && p.Config.Recommend.Ranker.Type != "none" {
			candidates, replacementPositiveItems, replacementNegativeItems, err = p.addReplacementCandidates(
				ctx, candidates, candidateSet, recommender.UserFeedback(), itemCache, recommendTime,
			)
			if err != nil {
				log.Logger().Error("failed to prepare replacement candidates", zap.Error(err))
				return
			}
		}

		// rank by click-through-rate
		var results []cache.Score
		if p.Config.Recommend.Ranker.Type == "fm" && p.ClickThroughRateModel != nil && !p.ClickThroughRateModel.Invalid() {
			results, err = p.rankByClickTroughRate(ctx, p.ClickThroughRateModel, &user, candidates, itemCache, recommendTime)
			if err != nil {
				log.Logger().Error("failed to rank items", zap.Error(err))
				return
			}
		} else if p.Config.Recommend.Ranker.Type == "reranker" {
			ranker, err := logics.NewReranker(p.Config.Recommend.Ranker.RerankerAPI)
			if err != nil {
				log.Logger().Error("failed to create reranker", zap.Error(err))
				return
			}
			results, err = p.rankByReranker(ctx, pCtx, ranker, &user, recommender.UserFeedback(), candidates, itemCache, recommendTime)
			if err != nil {
				log.Logger().Error("failed to rank items by reranker", zap.Error(err))
				return
			}
		} else if p.Config.Recommend.Ranker.Type == "decision" {
			ranker, err := logics.NewDecision(p.Config.Recommend.Ranker.DecisionAPI)
			if err != nil {
				log.Logger().Error("failed to create decision ranker", zap.Error(err))
				return
			}
			results, err = p.rankByDecision(ctx, pCtx, ranker, &user, recommender.UserFeedback(), candidates, itemCache, recommendTime)
			if err != nil {
				log.Logger().Error("failed to rank items by decision", zap.Error(err))
				return
			}
		} else {
			results = candidates
		}

		// Apply replacement decay after ranking so weights don't bypass the ranker ordering.
		if p.Config.Recommend.Replacement.EnableReplacement && p.Config.Recommend.Ranker.Type != "none" {
			results = p.applyReplacementDecay(results, replacementPositiveItems, replacementNegativeItems)
		}

		// cache recommendation
		if err = p.CacheClient.AddScores(ctx, cache.Recommend, userId, results); err != nil {
			log.Logger().Error("failed to cache recommendation", zap.Error(err))
			return
		}
		if err = p.CacheClient.DeleteScores(ctx, []string{cache.Recommend}, cache.ScoreCondition{
			Before: &recommendTime,
			Subset: new(userId),
		}); err != nil {
			log.Logger().Error("failed to delete stale recommendation", zap.Error(err))
			return
		}
		if err = p.CacheClient.Set(ctx,
			cache.Time(cache.Key(cache.RecommendUpdateTime, userId), recommendTime),
			cache.String(cache.Key(cache.RecommendDigest, userId), digest),
		); err != nil {
			log.Logger().Error("failed to cache recommendation time", zap.Error(err))
		}
	}); err != nil {
		log.Logger().Error("recommendation was cancelled", zap.Error(err))
	}
	close(completed)
	wg.Wait()
	log.Logger().Info("complete ranking recommendation",
		zap.String("used_time", time.Since(startTime).String()))
	UpdateUserRecommendTotal.Set(updateUserCount.Load())
	OfflineRecommendTotalSeconds.Set(time.Since(startRecommendTime).Seconds())
	OfflineRecommendStepSecondsVec.WithLabelValues("collaborative_recommend").Set(collaborativeRecommendSeconds.Load())
	OfflineRecommendStepSecondsVec.WithLabelValues("item_based_recommend").Set(itemBasedRecommendSeconds.Load())
	OfflineRecommendStepSecondsVec.WithLabelValues("user_based_recommend").Set(userBasedRecommendSeconds.Load())
	OfflineRecommendStepSecondsVec.WithLabelValues("latest_recommend").Set(latestRecommendSeconds.Load())
	OfflineRecommendStepSecondsVec.WithLabelValues("popular_recommend").Set(popularRecommendSeconds.Load())
}

func (p *Pipeline) buildReadBloomFilter(ctx context.Context, userId string, recommender *logics.Recommender) error {
	// Before recommendation, the offline exclude set contains only historical feedback items.
	items := recommender.ExcludeSet()
	filter := bloom.NewWithEstimates(uint(max(8, items.Cardinality())), 0.01)
	for id := range mapset.Elements(items) {
		filter.AddString(id)
	}
	buf, err := filter.MarshalBinary()
	if err != nil {
		return err
	}
	raw, err := proto.Marshal(&protocol.ReadBloomFilter{
		// Overlap the snapshot to cover clock skew and writes still in flight.
		CutoffTime: timestamppb.New(recommender.FeedbackCutoff().Add(-p.Config.Server.ClockError)),
		Filter:     buf,
	})
	if err != nil {
		return err
	}
	return p.CacheClient.Set(ctx, cache.Bytes(cache.Key(cache.ReadBloomFilter, userId), raw))
}

// checkUserActiveTime checks if a user is active based on their last modification time.
func (p *Pipeline) checkUserActiveTime(ctx context.Context, userId string) bool {
	if p.Config.Recommend.ActiveUserTTL == 0 {
		return true
	}
	// read active time
	activeTime, err := p.CacheClient.Get(ctx, cache.Key(cache.LastModifyUserTime, userId)).Time()
	if err != nil {
		log.Logger().Error("failed to read last modify user time", zap.String("user_id", userId), zap.Error(err))
		return true
	}
	if activeTime.IsZero() {
		return true
	}
	// check active time
	if time.Since(activeTime) < time.Duration(p.Config.Recommend.ActiveUserTTL*24)*time.Hour {
		return true
	}
	// remove recommend cache for inactive users
	if err := p.CacheClient.DeleteScores(ctx, []string{cache.Recommend},
		cache.ScoreCondition{Subset: new(userId)}); err != nil {
		log.Logger().Error("failed to delete recommend cache", zap.String("user_id", userId), zap.Error(err))
	}
	return false
}

// checkRecommendCacheOutOfDate checks if recommend cache stale.
func (p *Pipeline) checkRecommendCacheOutOfDate(ctx context.Context, userId string) bool {
	var (
		activeTime    time.Time
		recommendTime time.Time
		err           error
	)

	// 1. If cache is empty, stale.
	items, err := p.CacheClient.SearchScores(ctx, cache.Recommend, userId, nil, 0, -1)
	if err != nil {
		log.Logger().Error("failed to load offline recommendation", zap.String("user_id", userId), zap.Error(err))
		return true
	} else if len(items) == 0 {
		return true
	}

	// 2. If digest is empty or not match, stale.
	digest, err := p.CacheClient.Get(ctx, cache.Key(cache.RecommendDigest, userId)).String()
	if err != nil {
		log.Logger().Error("failed to read offline recommendation digest", zap.String("user_id", userId), zap.Error(err))
		return true
	}
	if digest == "" {
		return true
	}
	if digest != p.Config.Recommend.Hash() {
		return true
	}

	// read active time
	activeTime, err = p.CacheClient.Get(ctx, cache.Key(cache.LastModifyUserTime, userId)).Time()
	if err != nil {
		log.Logger().Error("failed to read last modify user time", zap.String("user_id", userId), zap.Error(err))
	}

	// 3. If update time is empty, stale.
	recommendTime, err = p.CacheClient.Get(ctx, cache.Key(cache.RecommendUpdateTime, userId)).Time()
	if err != nil {
		log.Logger().Error("failed to read last update user recommend time", zap.Error(err))
		return true
	}

	// 4. If update time + cache expire > current time, not stale.
	if recommendTime.Before(time.Now().Add(-p.Config.Recommend.CacheExpire)) {
		return true
	}

	// 5. If active time > recommend time, not stale.
	if activeTime.Before(recommendTime) {
		timeoutTime := recommendTime.Add(p.Config.Recommend.Ranker.CacheExpire)
		return timeoutTime.Before(time.Now())
	}
	return true
}

func (p *Pipeline) updateCollaborativeRecommend(
	ctx context.Context,
	matrixFactorizationID int64,
	userID string,
	userEmbedding []float32,
	excludeSet mapset.Set[string],
) error {
	localStartTime := time.Now()
	scoredVectors, err := p.VectorClient.QueryVectors(
		ctx,
		vectors.CollaborativeFilteringCollection(matrixFactorizationID),
		vectors.Vector{Values: userEmbedding},
		nil,
		p.Config.Recommend.CacheSize+excludeSet.Cardinality(),
	)
	if err != nil {
		return errors.WithStack(err)
	}
	recommend := lo.FilterMap(scoredVectors, func(vector vectors.ScoredVector, _ int) (cache.Score, bool) {
		return cache.Score{
			Id:         vector.Id,
			Score:      float64(vector.Score),
			Categories: vector.Categories,
			Timestamp:  localStartTime,
		}, !excludeSet.Contains(vector.Id)
	})
	if err := p.CacheClient.AddScores(ctx, cache.CollaborativeFiltering, userID, recommend); err != nil {
		log.Logger().Error("failed to cache collaborative filtering recommendation result", zap.String("user_id", userID), zap.Error(err))
		return errors.WithStack(err)
	}
	if err := p.CacheClient.Set(ctx,
		cache.Time(cache.Key(cache.CollaborativeFilteringUpdateTime, userID), localStartTime),
		cache.String(cache.Key(cache.CollaborativeFilteringDigest, userID), p.Config.Recommend.Collaborative.Hash(&p.Config.Recommend)),
	); err != nil {
		log.Logger().Error("failed to cache collaborative filtering recommendation time", zap.String("user_id", userID), zap.Error(err))
		return errors.WithStack(err)
	}
	if err := p.CacheClient.DeleteScores(ctx, []string{cache.CollaborativeFiltering}, cache.ScoreCondition{Before: &localStartTime, Subset: new(userID)}); err != nil {
		log.Logger().Error("failed to delete stale collaborative filtering recommendation result", zap.String("user_id", userID), zap.Error(err))
		return errors.WithStack(err)
	}
	return nil
}

// rankByClickTroughRate ranks items by predicted click-through-rate.
func (p *Pipeline) rankByClickTroughRate(
	ctx context.Context,
	predictor ctr.FactorizationMachines,
	user *data.User,
	candidates []cache.Score,
	itemCache *ItemCache,
	recommendTime time.Time,
) ([]cache.Score, error) {
	// download items
	items, err := itemCache.GetSlice(ctx, cache.ScoreIDs(candidates))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// rank by CTR
	topItems := make([]cache.Score, 0, len(items))
	if batchPredictor, ok := predictor.(ctr.BatchInference); ok {
		inputs := make([]lo.Tuple4[string, string, []ctr.Label, []ctr.Label], len(items))
		embeddings := make([][]ctr.Embedding, len(items))
		for i, item := range items {
			inputs[i].A = user.UserId
			inputs[i].B = item.ItemId
			inputs[i].C = ctr.ConvertLabels(user.Labels)
			inputs[i].D = ctr.ConvertLabels(item.Labels)
			embeddings[i] = ctr.ConvertEmbeddings(item.Labels)
		}
		output := batchPredictor.BatchPredict(inputs, embeddings, p.Jobs)
		for i, score := range output {
			topItems = append(topItems, cache.Score{
				Id:         items[i].ItemId,
				Score:      float64(score),
				Categories: items[i].Categories,
				Timestamp:  recommendTime,
			})
		}
	} else {
		for _, item := range items {
			topItems = append(topItems, cache.Score{
				Id:         item.ItemId,
				Score:      float64(predictor.Predict(user.UserId, item.ItemId, ctr.ConvertLabels(user.Labels), ctr.ConvertLabels(item.Labels))),
				Categories: item.Categories,
				Timestamp:  recommendTime,
			})
		}
	}
	cache.SortDocuments(topItems)
	return topItems, nil
}

func (p *Pipeline) rankByReranker(
	ctx context.Context,
	pCtx *parallel.Context,
	ranker *logics.Reranker,
	user *data.User,
	feedback []data.Feedback,
	candidates []cache.Score,
	itemCache *ItemCache,
	recommendTime time.Time,
) ([]cache.Score, error) {
	return p.rankByAPI(ctx, pCtx, ranker, user, feedback, candidates, itemCache, recommendTime)
}

func (p *Pipeline) rankByDecision(
	ctx context.Context,
	pCtx *parallel.Context,
	ranker *logics.Decision,
	user *data.User,
	feedback []data.Feedback,
	candidates []cache.Score,
	itemCache *ItemCache,
	recommendTime time.Time,
) ([]cache.Score, error) {
	return p.rankByAPI(ctx, pCtx, ranker, user, feedback, candidates, itemCache, recommendTime)
}

func (p *Pipeline) rankByAPI(
	ctx context.Context,
	pCtx *parallel.Context,
	ranker interface {
		Rank(context.Context, *data.User, []*logics.FeedbackItem, []*data.Item) ([]cache.Score, error)
	},
	user *data.User,
	feedback []data.Feedback,
	candidates []cache.Score,
	itemCache *ItemCache,
	recommendTime time.Time,
) ([]cache.Score, error) {
	// download items
	items, err := itemCache.GetSlice(ctx, cache.ScoreIDs(candidates))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// convert feedback
	data.SortFeedbacks(feedback)
	contextUserFeedback := make([]data.Feedback, 0, p.Config.Recommend.ContextSize)
	for _, f := range feedback {
		if p.Config.Recommend.ContextSize <= len(contextUserFeedback) {
			break
		}
		if expression.MatchFeedbackTypeExpressions(p.Config.Recommend.DataSource.PositiveFeedbackTypes, f.FeedbackType, f.Value) {
			contextUserFeedback = append(contextUserFeedback, f)
		}
	}
	itemMap, err := itemCache.GetMap(ctx, lo.Map(contextUserFeedback, func(fb data.Feedback, _ int) string {
		return fb.ItemId
	}))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	feedbackItems := lo.FilterMap(contextUserFeedback, func(fb data.Feedback, _ int) (*logics.FeedbackItem, bool) {
		item, exists := itemMap[fb.ItemId]
		if !exists {
			return nil, false
		}
		return &logics.FeedbackItem{FeedbackType: fb.FeedbackType, Item: *item}, true
	})
	// rank by API
	pCtx.Detach()
	parsed, err := ranker.Rank(ctx, user, feedbackItems, items)
	pCtx.Attach()
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// construct scores
	var topItems []cache.Score
	itemCategories := make(map[string][]string, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		itemCategories[item.ItemId] = item.Categories
	}
	for _, item := range parsed {
		topItems = append(topItems, cache.Score{
			Id:         item.Id,
			Score:      item.Score,
			Timestamp:  recommendTime,
			Categories: itemCategories[item.Id],
		})
	}
	return topItems, nil
}

// replacement inserts historical items back to recommendation.
// It now adds the replacement items before ranking, then applies decay after ranking.
func (p *Pipeline) addReplacementCandidates(
	ctx context.Context,
	candidates []cache.Score,
	candidateSet mapset.Set[string],
	feedbacks []data.Feedback,
	itemCache *ItemCache,
	recommendTime time.Time,
) ([]cache.Score, mapset.Set[string], mapset.Set[string], error) {
	positiveItems := mapset.NewSet[string]()
	distinctItems := mapset.NewSet[string]()
	for _, feedback := range feedbacks {
		if expression.MatchFeedbackTypeExpressions(p.Config.Recommend.DataSource.PositiveFeedbackTypes, feedback.FeedbackType, feedback.Value) {
			positiveItems.Add(feedback.ItemId)
			distinctItems.Add(feedback.ItemId)
		} else if expression.MatchFeedbackTypeExpressions(p.Config.Recommend.DataSource.ReadFeedbackTypes, feedback.FeedbackType, feedback.Value) {
			distinctItems.Add(feedback.ItemId)
		}
	}

	if distinctItems.Cardinality() == 0 {
		return candidates, positiveItems, mapset.NewSet[string](), nil
	}

	items, err := itemCache.GetSlice(ctx, distinctItems.ToSlice())
	if err != nil {
		return nil, nil, nil, errors.WithStack(err)
	}
	// Only keep items that exist and aren't hidden in the cache.
	for _, item := range items {
		if candidateSet.Contains(item.ItemId) {
			continue
		}
		candidates = append(candidates, cache.Score{Id: item.ItemId, Categories: item.Categories, Timestamp: recommendTime})
		candidateSet.Add(item.ItemId)
	}

	// Build negative items set from distinct minus positive, filtered by existence.
	existingSet := mapset.NewSet(lo.Map(items, func(it *data.Item, _ int) string { return it.ItemId })...)
	positiveExisting := positiveItems.Intersect(existingSet)
	negativeItems := distinctItems.Difference(positiveItems).Intersect(existingSet)

	return candidates, positiveExisting, negativeItems, nil
}

func (p *Pipeline) applyReplacementDecay(
	results []cache.Score,
	positiveItems mapset.Set[string],
	negativeItems mapset.Set[string],
) []cache.Score {
	if (positiveItems == nil || positiveItems.Cardinality() == 0) && (negativeItems == nil || negativeItems.Cardinality() == 0) {
		return results
	}

	updated := make([]cache.Score, len(results))
	copy(updated, results)
	changed := false
	for i := range updated {
		switch {
		case positiveItems != nil && positiveItems.Contains(updated[i].Id):
			updated[i].Score *= p.Config.Recommend.Replacement.PositiveReplacementDecay
			changed = true
		case negativeItems != nil && negativeItems.Contains(updated[i].Id):
			updated[i].Score *= p.Config.Recommend.Replacement.ReadReplacementDecay
			changed = true
		}
	}
	if changed {
		cache.SortDocuments(updated)
	}
	return updated
}

// maxItemCacheBytes limits the estimated size of the items kept by an ItemCache.
const maxItemCacheBytes = 512 << 20

type cachedItem struct {
	*data.Item
	size int64
}

// itemCacheGeneration holds cached items and the pool that deduplicates their labels.
type itemCacheGeneration struct {
	items map[string]cachedItem
	pool  *strutil.GoPool
	size  int64
}

func newItemCacheGeneration() *itemCacheGeneration {
	return &itemCacheGeneration{
		items: make(map[string]cachedItem),
		pool:  strutil.NewGoPool(),
	}
}

// ItemCache caches items in two generations. Once the current generation holds half of maxBytes, it becomes the
// previous one and the old previous generation is dropped along with its string pool. Items found in the previous
// generation move to the current one, so frequently used items stay cached.
type ItemCache struct {
	client   data.Database
	maxBytes int64
	mu       sync.RWMutex
	current  *itemCacheGeneration
	previous *itemCacheGeneration
}

// NewItemCache creates a new ItemCache.
func NewItemCache(client data.Database) *ItemCache {
	return &ItemCache{
		client:   client,
		maxBytes: maxItemCacheBytes,
		current:  newItemCacheGeneration(),
		previous: newItemCacheGeneration(),
	}
}

// store adds items to the current generation.
func (c *ItemCache) store(items []cachedItem) {
	if len(items) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range items {
		if _, exists := c.current.items[item.ItemId]; exists {
			continue
		}
		if len(c.current.items) > 0 && c.current.size+item.size > c.maxBytes/2 {
			c.previous, c.current = c.current, newItemCacheGeneration()
		}
		c.current.items[item.ItemId] = item
		c.current.size += item.size
	}
}

func (c *ItemCache) GetSlice(ctx context.Context, itemIds []string) ([]*data.Item, error) {
	// Items may be evicted at any time, so collect them here instead of reading them back from the cache.
	items := make(map[string]*data.Item, len(itemIds))
	var requests []string
	var stores []cachedItem
	c.mu.RLock()
	pool := c.current.pool
	for _, itemId := range itemIds {
		if item, exists := c.current.items[itemId]; exists {
			items[itemId] = item.Item
		} else if item, exists = c.previous.items[itemId]; exists {
			items[itemId] = item.Item
			stores = append(stores, item)
		} else {
			requests = append(requests, itemId)
		}
	}
	c.mu.RUnlock()
	response, err := c.client.BatchGetItems(ctx, requests, data.GetOptions{})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, item := range response {
		item.Labels = compressLabelsEmbeddings(pool, item.Labels)
		items[item.ItemId] = &item
		stores = append(stores, cachedItem{Item: &item, size: itemSize(&item)})
	}
	c.store(stores)
	return lo.FilterMap(itemIds, func(itemId string, _ int) (*data.Item, bool) {
		item, exists := items[itemId]
		return item, exists && !item.IsHidden
	}), nil
}

func (c *ItemCache) GetMap(ctx context.Context, itemIds []string) (map[string]*data.Item, error) {
	items, err := c.GetSlice(ctx, itemIds)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return lo.KeyBy(items, func(item *data.Item) string {
		return item.ItemId
	}), nil
}
