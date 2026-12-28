// Copyright 2026 gorse Project Authors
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

package vectors

import (
	"context"
	"strings"
	"time"
)

// prefixedDatabase prepends the table prefix to collection names and hides
// collections without it.
type prefixedDatabase struct {
	Database
	prefix string
}

func withTablePrefix(database Database, prefix string) Database {
	if prefix == "" {
		return database
	}
	return &prefixedDatabase{Database: database, prefix: prefix}
}

func (db *prefixedDatabase) Optimize(ctx context.Context, name string) error {
	return db.Database.Optimize(ctx, db.prefix+name)
}

func (db *prefixedDatabase) ListCollections(ctx context.Context) ([]string, error) {
	collections, err := db.Database.ListCollections(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(collections))
	for _, collection := range collections {
		if name, ok := strings.CutPrefix(collection, db.prefix); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

func (db *prefixedDatabase) DescribeCollection(ctx context.Context, name string) (*CollectionInfo, error) {
	info, err := db.Database.DescribeCollection(ctx, db.prefix+name)
	if err != nil {
		return nil, err
	}
	// The original is cached by the underlying database.
	renamed := *info
	renamed.Name = strings.TrimPrefix(info.Name, db.prefix)
	return &renamed, nil
}

func (db *prefixedDatabase) AddCollection(ctx context.Context, name string, dimensions int, distance Distance, config VectorConfig) error {
	return db.Database.AddCollection(ctx, db.prefix+name, dimensions, distance, config)
}

func (db *prefixedDatabase) DeleteCollection(ctx context.Context, name string) error {
	return db.Database.DeleteCollection(ctx, db.prefix+name)
}

func (db *prefixedDatabase) CountVectors(ctx context.Context, collection string) (int64, error) {
	return db.Database.CountVectors(ctx, db.prefix+collection)
}

func (db *prefixedDatabase) AddVectors(ctx context.Context, collection string, vectors []Vector) error {
	return db.Database.AddVectors(ctx, db.prefix+collection, vectors)
}

func (db *prefixedDatabase) GetVectors(ctx context.Context, collection string, ids []string) ([]Vector, error) {
	return db.Database.GetVectors(ctx, db.prefix+collection, ids)
}

func (db *prefixedDatabase) DeleteVectors(ctx context.Context, collection string, timestamp time.Time) error {
	return db.Database.DeleteVectors(ctx, db.prefix+collection, timestamp)
}

func (db *prefixedDatabase) QueryVectors(ctx context.Context, collection string, q Vector, categories []string, topK int) ([]ScoredVector, error) {
	return db.Database.QueryVectors(ctx, db.prefix+collection, q, categories, topK)
}
