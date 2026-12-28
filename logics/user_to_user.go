// Copyright 2025 gorse Project Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package logics

import (
	"context"
	"slices"
	"time"

	mapset "github.com/deckarep/golang-set/v2"
	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
	"github.com/gorse-io/gorse/common/floats"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type UserToUserOptions struct {
	Context      context.Context
	VectorClient vectors.Database
	VectorConfig vectors.VectorConfig
	BatchSize    int
	LastUpdateAt time.Time
	TagsIDF      []float32
	ItemsIDF     []float32
}

type UserToUser interface {
	Add(user *data.User, feedback []int32) error
	Clean() error
}

func QueryUserToUser(ctx context.Context, dataClient data.Database, vectorClient vectors.Database, userToUserConfig config.UserToUserConfig, userId string, n int) ([]cache.Score, error) {
	collection := vectors.UserToUserCollection(userToUserConfig.Name)
	var query vectors.Vector
	if userToUserConfig.Type == "embedding" {
		user, err := dataClient.GetUser(ctx, userId)
		if status.Code(err) == codes.NotFound {
			return nil, nil
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
		columnFunc, err := expr.Compile(userToUserConfig.Column, expr.Env(map[string]any{"user": data.User{}}))
		if err != nil {
			return nil, status.Errorf(codes.Internal, "invalid user column expression: %v", err)
		}
		query.HValues = extractUserEmbedding(&user, columnFunc)
		if len(query.HValues) == 0 {
			return nil, nil
		}
	} else {
		queries, err := vectorClient.GetVectors(ctx, collection, []string{userId})
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if len(queries) == 0 {
			return nil, nil
		}
		query = queries[0]
	}
	neighbors, err := vectorClient.QueryVectors(ctx, collection, query, nil, n+1)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	scoreScale := 1.0
	if userToUserConfig.Type == "auto" {
		scoreScale = .5
	}
	scores := make([]cache.Score, 0, min(n, len(neighbors)))
	for _, neighbor := range neighbors {
		if neighbor.Id == userId || userToUserConfig.Type != "embedding" && neighbor.Score <= 0 {
			continue
		}
		score := float64(neighbor.Score) * scoreScale
		scores = append(scores, cache.Score{Id: neighbor.Id, Score: score})
		if len(scores) == n {
			break
		}
	}
	return scores, nil
}

func NewUserToUser(cfg config.UserToUserConfig, scanTime time.Time, opts *UserToUserOptions) (UserToUser, error) {
	if opts == nil || opts.VectorClient == nil {
		return nil, status.Error(codes.Unavailable, "vector database is required for user-to-user")
	}
	switch cfg.Type {
	case "embedding":
		return newEmbeddingUserToUser(cfg, scanTime, opts)
	case "tags":
		if opts.TagsIDF == nil {
			return nil, status.Error(codes.FailedPrecondition, "tags IDF is required for tags user-to-user")
		}
		return newTagsUserToUser(cfg, scanTime, opts, opts.TagsIDF)
	case "items":
		if opts.ItemsIDF == nil {
			return nil, status.Error(codes.FailedPrecondition, "items IDF is required for items user-to-user")
		}
		return newItemsUserToUser(cfg, scanTime, opts, opts.ItemsIDF)
	case "auto":
		if opts.TagsIDF == nil || opts.ItemsIDF == nil {
			return nil, status.Error(codes.FailedPrecondition, "tags IDF and items IDF are required for auto user-to-user")
		}
		return newAutoUserToUser(cfg, scanTime, opts, opts.TagsIDF, opts.ItemsIDF)
	default:
		return nil, status.Error(codes.InvalidArgument, "unknown user-to-user method")
	}
}

func newUserToUserVectorWriter(cfg config.UserToUserConfig, scanTime, lastUpdateAt time.Time, opts *UserToUserOptions, sparse bool) *VectorWriter {
	distance := vectors.Cosine
	if sparse {
		distance = vectors.Dot
	}
	writer := newSimilarityVectorWriter(opts.Context, opts.VectorClient, vectors.UserToUserCollection(cfg.Name), distance,
		opts.VectorConfig, scanTime, lastUpdateAt, opts.BatchSize, sparse)
	writer.increment = cfg.Type == "embedding"
	return writer
}

type embeddingUserToUser struct {
	*VectorWriter
	columnFunc *vm.Program
}

func newEmbeddingUserToUser(cfg config.UserToUserConfig, scanTime time.Time, opts *UserToUserOptions) (UserToUser, error) {
	columnFunc, err := expr.Compile(cfg.Column, expr.Env(map[string]any{"user": data.User{}}))
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid user column expression: %v", err)
	}
	return &embeddingUserToUser{
		VectorWriter: newUserToUserVectorWriter(cfg, scanTime, opts.LastUpdateAt, opts, false),
		columnFunc:   columnFunc,
	}, nil
}

func (e *embeddingUserToUser) Add(user *data.User, _ []int32) error {
	embedding := extractUserEmbedding(user, e.columnFunc)
	if len(embedding) == 0 {
		return nil
	}
	return e.VectorWriter.Add(vectors.Vector{Id: user.UserId, HValues: embedding, Timestamp: user.UpdateAt})
}

func extractUserEmbedding(user *data.User, columnFunc *vm.Program) []uint16 {
	result, err := expr.Run(columnFunc, map[string]any{"user": user})
	if err != nil {
		log.Logger().Error("failed to evaluate column expression", zap.Error(err))
		return nil
	}
	value, ok := floats.FromAny(result)
	if !ok || len(value) == 0 {
		log.Logger().Error("invalid embedding column type", zap.Any("column", result))
		return nil
	}
	return value
}

type tagsUserToUser struct {
	*VectorWriter
	columnFunc *vm.Program
	idf        []float32
}

func newTagsUserToUser(cfg config.UserToUserConfig, timestamp time.Time, opts *UserToUserOptions, idf []float32) (UserToUser, error) {
	columnFunc, err := expr.Compile(cfg.Column, expr.Env(map[string]any{"user": data.User{}}))
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid user column expression: %v", err)
	}
	return &tagsUserToUser{
		VectorWriter: newUserToUserVectorWriter(cfg, timestamp, time.Time{}, opts, true),
		columnFunc:   columnFunc,
		idf:          idf,
	}, nil
}

func (t *tagsUserToUser) Add(user *data.User, _ []int32) error {
	result, err := expr.Run(t.columnFunc, map[string]any{"user": user})
	if err != nil {
		log.Logger().Error("failed to evaluate column expression", zap.Error(err))
		return nil
	}
	tags := mapset.NewSet[dataset.ID]()
	flatten(result, tags)
	ids := tags.ToSlice()
	slices.Sort(ids)
	vector := newSparseVector(ids, t.idf, 0)
	vector.Id = user.UserId
	vector.Timestamp = t.scanTime
	return t.VectorWriter.Add(vector)
}

type itemsUserToUser struct {
	*VectorWriter
	idf []float32
}

func newItemsUserToUser(cfg config.UserToUserConfig, timestamp time.Time, opts *UserToUserOptions, idf []float32) (UserToUser, error) {
	if cfg.Column != "" {
		return nil, status.Error(codes.InvalidArgument, "column is not supported in items user-to-user")
	}
	return &itemsUserToUser{
		VectorWriter: newUserToUserVectorWriter(cfg, timestamp, time.Time{}, opts, true),
		idf:          idf,
	}, nil
}

func (i *itemsUserToUser) Add(user *data.User, feedback []int32) error {
	slices.Sort(feedback)
	vector := newSparseVector(feedback, i.idf, 0)
	vector.Id = user.UserId
	vector.Timestamp = i.scanTime
	return i.VectorWriter.Add(vector)
}

type autoUserToUser struct {
	*VectorWriter
	tagsIDF  []float32
	itemsIDF []float32
}

func newAutoUserToUser(cfg config.UserToUserConfig, timestamp time.Time, opts *UserToUserOptions, tagsIDF, itemsIDF []float32) (UserToUser, error) {
	return &autoUserToUser{
		VectorWriter: newUserToUserVectorWriter(cfg, timestamp, time.Time{}, opts, true),
		tagsIDF:      tagsIDF,
		itemsIDF:     itemsIDF,
	}, nil
}

func (a *autoUserToUser) Add(user *data.User, feedback []int32) error {
	tags := mapset.NewSet[dataset.ID]()
	flatten(user.Labels, tags)
	tagIDs := tags.ToSlice()
	slices.Sort(tagIDs)
	slices.Sort(feedback)
	vector := newSparseVector(tagIDs, a.tagsIDF, 0)
	vector = appendSparseVector(vector, feedback, a.itemsIDF, uint32(len(a.tagsIDF)))
	vector.Id = user.UserId
	vector.Timestamp = a.scanTime
	return a.VectorWriter.Add(vector)
}
