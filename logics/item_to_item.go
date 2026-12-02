// Copyright 2024 gorse Project Authors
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
	"github.com/gorse-io/gorse/storage"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

type ItemToItemOptions struct {
	Context      context.Context
	VectorClient vectors.Database
	VectorConfig vectors.VectorConfig
	BatchSize    int
	LastUpdateAt time.Time
	TagsIDF      []float32
	UsersIDF     []float32
}

type ItemToItem interface {
	Add(item *data.Item, feedback []int32) error
	Clean() error
}

func QueryItemToItem(ctx context.Context, dataClient data.Database, vectorClient vectors.Database, itemToItemConfig config.ItemToItemConfig, itemId string, categories []string, n int) ([]cache.Score, error) {
	collection := vectors.ItemToItemCollection(itemToItemConfig.Name)
	var query vectors.Vector
	if itemToItemConfig.Type == "embedding" {
		item, err := dataClient.GetItem(ctx, itemId)
		if errors.Is(err, storage.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
		columnFunc, err := expr.Compile(itemToItemConfig.Column, expr.Env(map[string]any{"item": data.Item{}}))
		if err != nil {
			return nil, errors.WithStack(err)
		}
		embedding, ok := ExtractItemEmbedding(&item, columnFunc)
		if !ok || len(embedding) == 0 {
			return nil, nil
		}
		query.HValues = embedding
	} else {
		queries, err := vectorClient.GetVectors(ctx, collection, []string{itemId})
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if len(queries) == 0 {
			return nil, nil
		}
		query = queries[0]
	}
	neighbors, err := vectorClient.QueryVectors(ctx, collection, query, categories, n+1)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	distance := vectors.Dot
	if itemToItemConfig.Type == "embedding" {
		distance = vectors.Euclidean
	}
	scoreScale := 1.0
	if itemToItemConfig.Type == "auto" {
		scoreScale = .5
	}
	scores := make([]cache.Score, 0, min(n, len(neighbors)))
	for _, neighbor := range neighbors {
		if neighbor.Id == itemId || distance == vectors.Dot && neighbor.Score <= 0 {
			continue
		}
		score := float64(neighbor.Score) * scoreScale
		if distance == vectors.Euclidean {
			score = 1 / (1 - score)
		}
		scores = append(scores, cache.Score{Id: neighbor.Id, Score: score, Categories: neighbor.Categories})
		if len(scores) == n {
			break
		}
	}
	return scores, nil
}

func NewItemToItem(cfg config.ItemToItemConfig, scanTime time.Time, opts *ItemToItemOptions) (ItemToItem, error) {
	if opts == nil || opts.VectorClient == nil {
		return nil, errors.New("vector database is required for item-to-item")
	}
	switch cfg.Type {
	case "embedding":
		return newEmbeddingItemToItem(cfg, scanTime, opts)
	case "tags":
		if opts.TagsIDF == nil {
			return nil, errors.New("tags IDF is required for tags item-to-item")
		}
		return newTagsItemToItem(cfg, scanTime, opts, opts.TagsIDF)
	case "users":
		if opts.UsersIDF == nil {
			return nil, errors.New("users IDF is required for users item-to-item")
		}
		return newUsersItemToItem(cfg, scanTime, opts, opts.UsersIDF)
	case "auto":
		if opts.TagsIDF == nil || opts.UsersIDF == nil {
			return nil, errors.New("tags and users IDF are required for auto item-to-item")
		}
		return newAutoItemToItem(cfg, scanTime, opts, opts.TagsIDF, opts.UsersIDF)
	default:
		return nil, errors.New("invalid item-to-item type")
	}
}

func newItemToItemVectorWriter(cfg config.ItemToItemConfig, scanTime, lastUpdateAt time.Time, opts *ItemToItemOptions, sparse bool) *VectorWriter {
	distance := vectors.Euclidean
	if sparse {
		distance = vectors.Dot
	}
	return newSimilarityVectorWriter(opts.Context, opts.VectorClient, vectors.ItemToItemCollection(cfg.Name), distance,
		opts.VectorConfig, scanTime, lastUpdateAt, opts.BatchSize, sparse)
}

type embeddingItemToItem struct {
	*VectorWriter
	columnFunc *vm.Program
}

func newEmbeddingItemToItem(cfg config.ItemToItemConfig, scanTime time.Time, opts *ItemToItemOptions) (*embeddingItemToItem, error) {
	columnFunc, err := expr.Compile(cfg.Column, expr.Env(map[string]any{"item": data.Item{}}))
	if err != nil {
		return nil, err
	}
	return &embeddingItemToItem{
		VectorWriter: newItemToItemVectorWriter(cfg, scanTime, opts.LastUpdateAt, opts, false),
		columnFunc:   columnFunc,
	}, nil
}

func (e *embeddingItemToItem) Add(item *data.Item, _ []int32) error {
	v, ok := itemEmbeddingVector(item, e.columnFunc, item.UpdateAt)
	if !ok {
		return nil
	}
	return e.VectorWriter.Add(v)
}

func itemEmbeddingVector(item *data.Item, column *vm.Program, timestamp time.Time) (vectors.Vector, bool) {
	embedding, ok := ExtractItemEmbedding(item, column)
	if !ok || len(embedding) == 0 {
		return vectors.Vector{}, false
	}
	return vectors.Vector{
		Id:         item.ItemId,
		HValues:    embedding,
		IsHidden:   item.IsHidden,
		Categories: item.Categories,
		Timestamp:  timestamp,
	}, true
}

func RefreshItemEmbeddings(ctx context.Context, db vectors.Database, cfg config.ItemToItemConfig, vc vectors.VectorConfig, ids []string, items map[string]data.Item, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	column, err := expr.Compile(cfg.Column, expr.Env(map[string]any{"item": data.Item{}}))
	if err != nil {
		return err
	}
	collection := vectors.ItemToItemCollection(cfg.Name)
	info, err := db.DescribeCollection(ctx, collection)
	if errors.Is(err, storage.ErrNotFound) {
		info = nil
	} else if err != nil {
		return err
	}
	if info != nil && (info.Distance != vectors.Euclidean || !info.VectorConfig.Matches(vc) || info.Dimension == 0) {
		return errors.Errorf("collection %s requires full rebuild", collection)
	}
	var upserts []vectors.Vector
	var removed []string
	for _, id := range ids {
		if item, ok := items[id]; ok {
			if v, ok := itemEmbeddingVector(&item, column, now); ok {
				upserts = append(upserts, v)
				continue
			}
		}
		removed = append(removed, id)
	}
	if info == nil {
		if len(upserts) == 0 {
			return nil
		}
		dim := preferredDimension(upserts)
		if err := db.AddCollection(ctx, collection, dim, vectors.Euclidean, vc); err != nil {
			return err
		}
		info = &vectors.CollectionInfo{Dimension: dim}
	}
	dimension := info.Dimension
	if dimension == vectors.UnknownDenseDimension && len(upserts) > 0 {
		dimension = preferredDimension(upserts)
	}
	valid := upserts[:0]
	for _, v := range upserts {
		if v.Len() != dimension {
			removed = append(removed, v.Id)
		} else {
			valid = append(valid, v)
		}
	}
	if len(valid) > 0 {
		if err := db.AddVectors(ctx, collection, valid); err != nil {
			return err
		}
	}
	if len(removed) > 0 {
		return db.DeleteVectors(ctx, collection, removed)
	}
	return nil
}

func ExtractItemEmbedding(item *data.Item, columnFunc *vm.Program) ([]uint16, bool) {
	result, err := expr.Run(columnFunc, map[string]any{"item": item})
	if err != nil {
		log.Logger().Error("failed to evaluate column expression", zap.Any("item", item), zap.Error(err))
		return nil, false
	}
	v, ok := floats.FromAny(result)
	if !ok {
		log.Logger().Error("failed to convert column to FP16 slice", zap.Any("column", result))
		return nil, false
	}
	return v, true
}

type tagsItemToItem struct {
	*VectorWriter
	columnFunc *vm.Program
	idf        []float32
}

func newTagsItemToItem(cfg config.ItemToItemConfig, timestamp time.Time, opts *ItemToItemOptions, idf []float32) (ItemToItem, error) {
	columnFunc, err := expr.Compile(cfg.Column, expr.Env(map[string]any{"item": data.Item{}}))
	if err != nil {
		return nil, err
	}
	return &tagsItemToItem{VectorWriter: newItemToItemVectorWriter(cfg, timestamp, time.Time{}, opts, true), columnFunc: columnFunc, idf: idf}, nil
}

func (t *tagsItemToItem) Add(item *data.Item, _ []int32) error {
	result, err := expr.Run(t.columnFunc, map[string]any{"item": item})
	if err != nil {
		log.Logger().Error("failed to evaluate column expression", zap.Any("item", item), zap.Error(err))
		return nil
	}
	tags := mapset.NewSet[dataset.ID]()
	flatten(result, tags)
	ids := tags.ToSlice()
	slices.Sort(ids)
	vector := newSparseVector(ids, t.idf, 0)
	vector.Id = item.ItemId
	vector.IsHidden = item.IsHidden
	vector.Categories = item.Categories
	vector.Timestamp = t.scanTime
	return t.VectorWriter.Add(vector)
}

type usersItemToItem struct {
	*VectorWriter
	idf []float32
}

func newUsersItemToItem(cfg config.ItemToItemConfig, timestamp time.Time, opts *ItemToItemOptions, idf []float32) (ItemToItem, error) {
	if cfg.Column != "" {
		return nil, errors.New("column is not supported in users item-to-item")
	}
	return &usersItemToItem{VectorWriter: newItemToItemVectorWriter(cfg, timestamp, time.Time{}, opts, true), idf: idf}, nil
}

func (u *usersItemToItem) Add(item *data.Item, feedback []int32) error {
	slices.Sort(feedback)
	vector := newSparseVector(feedback, u.idf, 0)
	vector.Id = item.ItemId
	vector.IsHidden = item.IsHidden
	vector.Categories = item.Categories
	vector.Timestamp = u.scanTime
	return u.VectorWriter.Add(vector)
}

type autoItemToItem struct {
	*VectorWriter
	tagsIDF  []float32
	usersIDF []float32
}

func newAutoItemToItem(cfg config.ItemToItemConfig, timestamp time.Time, opts *ItemToItemOptions, tagsIDF, usersIDF []float32) (ItemToItem, error) {
	return &autoItemToItem{VectorWriter: newItemToItemVectorWriter(cfg, timestamp, time.Time{}, opts, true), tagsIDF: tagsIDF, usersIDF: usersIDF}, nil
}

func (a *autoItemToItem) Add(item *data.Item, feedback []int32) error {
	tags := mapset.NewSet[dataset.ID]()
	flatten(item.Labels, tags)
	tagIDs := tags.ToSlice()
	slices.Sort(tagIDs)
	slices.Sort(feedback)
	vector := newSparseVector(tagIDs, a.tagsIDF, 0)
	vector = appendSparseVector(vector, feedback, a.usersIDF, uint32(len(a.tagsIDF)))
	vector.Id = item.ItemId
	vector.IsHidden = item.IsHidden
	vector.Categories = item.Categories
	vector.Timestamp = a.scanTime
	return a.VectorWriter.Add(vector)
}

type IDF[T dataset.ID | int32] []float32

func flatten(o any, tags mapset.Set[dataset.ID]) {
	switch value := o.(type) {
	case dataset.ID:
		tags.Add(value)
	case []dataset.ID:
		tags.Append(value...)
	case map[string]any:
		for _, child := range value {
			flatten(child, tags)
		}
	}
}
