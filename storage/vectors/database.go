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
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/gorse-io/gorse/common/floats"
	"github.com/gorse-io/gorse/storage"
	"github.com/pkg/errors"
	"github.com/samber/lo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Distance int

const (
	Cosine Distance = iota
	Euclidean
	Dot
)

// QuantizationType represents a vector quantization type.
type QuantizationType string

const (
	QuantizationNone QuantizationType = ""   // No quantization (float32)
	QuantizationSQ   QuantizationType = "sq" // Scalar quantization
	QuantizationPQ   QuantizationType = "pq" // Product quantization
	QuantizationRQ   QuantizationType = "rq" // Rotational quantization/RaBitQ/TurboQuant

	CollaborativeFiltering = "collaborative_filtering"
	ItemToItemPrefix       = "item_to_item"
	UserToUserPrefix       = "user_to_user"
)

func CollaborativeFilteringCollection(id int64) string {
	return CollaborativeFiltering + "_" + strconv.FormatInt(id, 10)
}

func ItemToItemCollection(name string) string {
	return ItemToItemPrefix + "_" + name
}

func UserToUserCollection(name string) string {
	return UserToUserPrefix + "_" + name
}

func (q QuantizationType) String() string {
	switch q {
	case QuantizationNone:
		return ""
	case QuantizationSQ:
		return "sq"
	case QuantizationPQ:
		return "pq"
	case QuantizationRQ:
		return "rq"
	default:
		return "unknown"
	}
}

// VectorConfig configures vector storage.
type VectorConfig struct {
	// Type configures the vector quantization type.
	Type QuantizationType // "" | sq | pq | rq
	// Bits is the number of quantization bits. 0 uses the backend default.
	Bits int
}

// CollectionInfo describes a vector collection.
type CollectionInfo struct {
	Name      string
	Dimension int
	Distance  Distance
	VectorConfig
}

type Vector struct {
	Id         string
	Values     []float32
	HValues    []uint16 // IEEE 754 FP16 bits; takes precedence over Values when non-empty.
	Indices    []uint32
	IsHidden   bool      `json:"-"`
	Categories []string  `json:"-" gorm:"type:text;serializer:json"`
	Timestamp  time.Time `json:"-"`
}

// Float32Values returns dense vector values as FP32.
func (v Vector) Float32Values() []float32 {
	if len(v.HValues) > 0 {
		return floats.ToFloat32(v.HValues)
	}
	return v.Values
}

// Float16Values returns dense vector values as IEEE 754 FP16 bits.
func (v Vector) Float16Values() []uint16 {
	if len(v.HValues) > 0 {
		return v.HValues
	}
	return floats.FromFloat32(v.Values)
}

// IsSparse reports whether the vector contains sparse values.
func (v Vector) IsSparse() bool {
	return len(v.HValues) == 0 && len(v.Indices) > 0
}

// Len returns the number of vector dimensions.
func (v Vector) Len() int {
	if len(v.HValues) > 0 {
		return len(v.HValues)
	}
	return len(v.Values)
}

// Float16Bytes reinterprets IEEE 754 FP16 bits as bytes.
func Float16Bytes(values []uint16) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(values))), len(values)*2)
}

// Float16Values reinterprets bytes as IEEE 754 FP16 bits.
func Float16Values(values []byte) []uint16 {
	return unsafe.Slice((*uint16)(unsafe.Pointer(unsafe.SliceData(values))), len(values)/2)
}

// ScoredVector is a query result. For Euclidean collections, Score is the
// Euclidean distance (not squared), and smaller is nearer.
// For Dot, Score is the inner product; for Cosine, it is the cosine similarity.
// In both cases, larger scores indicate greater similarity.
type ScoredVector struct {
	Vector
	Score float32
}

type Database interface {
	Init() error
	Optimize(ctx context.Context, name string) error
	Close() error
	ListCollections(ctx context.Context) ([]string, error)
	DescribeCollection(ctx context.Context, name string) (*CollectionInfo, error)
	AddCollection(ctx context.Context, name string, dimensions int, distance Distance, config VectorConfig) error
	DeleteCollection(ctx context.Context, name string) error
	CountVectors(ctx context.Context, collection string) (int64, error)
	AddVectors(ctx context.Context, collection string, vectors []Vector) error
	GetVectors(ctx context.Context, collection string, ids []string) ([]Vector, error)
	DeleteVectors(ctx context.Context, collection string, timestamp time.Time) error
	QueryVectors(ctx context.Context, collection string, q Vector, categories []string, topK int) ([]ScoredVector, error)
}

// Purge deletes all collections from a vector database.
func Purge(ctx context.Context, database Database) error {
	collections, err := database.ListCollections(ctx)
	if err != nil {
		return errors.WithStack(err)
	}
	for _, collection := range collections {
		if err = database.DeleteCollection(ctx, collection); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func orderVectors(ids []string, vectors []Vector) []Vector {
	byID := lo.KeyBy(vectors, func(vector Vector) string {
		return vector.Id
	})
	ordered := make([]Vector, 0, len(vectors))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		if vector, exists := byID[id]; exists {
			ordered = append(ordered, vector)
		}
	}
	return ordered
}

// Creator creates a database instance.
type Creator func(path, tablePrefix string, opts ...storage.Option) (Database, error)

var creators = make(map[string]Creator)

// Register a database creator.
func Register(prefixes []string, creator Creator) {
	for _, p := range prefixes {
		creators[p] = creator
	}
}

// Open a connection to a database.
func Open(path, tablePrefix string, opts ...storage.Option) (Database, error) {
	for prefix, creator := range creators {
		if strings.HasPrefix(path, prefix) {
			return creator(path, tablePrefix, opts...)
		}
	}
	return nil, errors.Errorf("Unknown database: %s", path)
}

// A vector backend's credentials, limits and query parameters belong to
// Gorse, not to the caller of the recommendation API.
func backendError(err error) error {
	switch status.Code(err) {
	case codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument,
		codes.FailedPrecondition, codes.OutOfRange, codes.ResourceExhausted,
		codes.Aborted, codes.AlreadyExists:
		return status.Errorf(codes.Internal, "vector backend: %v", err)
	default:
		return errors.WithStack(err)
	}
}
