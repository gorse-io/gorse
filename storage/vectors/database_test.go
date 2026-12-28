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
	"encoding/hex"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/floats"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

const defaultVectorSize = 4

func TestHalfBytes(t *testing.T) {
	values := []uint16{0x0001, 0x3c00, 0x7e01, 0xffff}
	encoded := Float16Bytes(values)
	assert.Equal(t, "0100003c017effff", hex.EncodeToString(encoded))
	decoded := Float16Values(encoded)
	assert.Equal(t, values, decoded)
	assert.Zero(t, testing.AllocsPerRun(100, func() {
		_ = Float16Bytes(values)
	}))
	assert.Zero(t, testing.AllocsPerRun(100, func() {
		_ = Float16Values(encoded)
	}))

	values[0] = 0x1234
	assert.Equal(t, []byte{0x34, 0x12}, encoded[:2])
	decoded[1] = 0xabcd
	assert.Equal(t, uint16(0xabcd), values[1])
}

type vectorsTestSuite struct {
	suite.Suite
	Database
}

func (suite *vectorsTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	suite.NoError(Purge(suite.T().Context(), suite.Database))
}

func (suite *vectorsTestSuite) TestPurge() {
	ctx := suite.T().Context()
	suite.NoError(suite.AddCollection(ctx, "a", defaultVectorSize, Cosine, VectorConfig{}))
	suite.NoError(suite.AddCollection(ctx, "b", defaultVectorSize, Cosine, VectorConfig{}))
	suite.NoError(Purge(ctx, suite.Database))

	collections, err := suite.ListCollections(ctx)
	suite.NoError(err)
	suite.Empty(collections)
}

func (suite *vectorsTestSuite) TestCollections() {
	ctx := suite.T().Context()
	// list collections
	collections, err := suite.ListCollections(ctx)
	suite.NoError(err)
	suite.Empty(collections)
	// create collection
	err = suite.AddCollection(ctx, "test", defaultVectorSize, Cosine, VectorConfig{})
	suite.NoError(err)
	// describe collection
	info, err := suite.DescribeCollection(ctx, "test")
	suite.NoError(err)
	suite.Equal("test", info.Name)
	if info.Dimension > 0 {
		suite.Equal(defaultVectorSize, info.Dimension)
	}
	suite.Equal(Cosine, info.Distance)
	suite.Equal(QuantizationNone, info.Type)
	suite.Zero(info.Bits)
	// list collections
	collections, err = suite.ListCollections(ctx)
	suite.NoError(err)
	suite.Equal([]string{"test"}, collections)
	// delete collection
	err = suite.DeleteCollection(ctx, "test")
	suite.NoError(err)
	// describe deleted collection
	_, err = suite.DescribeCollection(ctx, "test")
	suite.ErrorIs(err, storage.ErrNotFound)
	// list collections
	collections, err = suite.ListCollections(ctx)
	suite.NoError(err)
	suite.Empty(collections)
	// delete non-existent collection
	err = suite.DeleteCollection(ctx, "non-existent")
	suite.Error(err)
}

func (suite *vectorsTestSuite) testTablePrefix(uri string) {
	ctx := suite.T().Context()
	other, err := Open(uri, "Other_")
	suite.Require().NoError(err)
	defer func() { suite.NoError(other.Close()) }()
	suite.Require().NoError(Purge(ctx, other))

	// Both databases use the same collection name.
	for _, database := range []Database{suite.Database, other} {
		suite.Require().NoError(database.AddCollection(ctx, "test", defaultVectorSize, Cosine, VectorConfig{}))
		collections, err := database.ListCollections(ctx)
		suite.NoError(err)
		suite.Equal([]string{"test"}, collections)
		info, err := database.DescribeCollection(ctx, "test")
		suite.NoError(err)
		suite.Equal("test", info.Name)
	}
	suite.NoError(suite.AddVectors(ctx, "test", []Vector{{Id: "a", Values: []float32{1, 0, 0, 0}, Timestamp: time.Now()}}))
	count, err := other.CountVectors(ctx, "test")
	suite.NoError(err)
	suite.Zero(count)

	// Purging one database keeps the collections of the other.
	suite.NoError(Purge(ctx, other))
	collections, err := suite.ListCollections(ctx)
	suite.NoError(err)
	suite.Equal([]string{"test"}, collections)
	count, err = suite.CountVectors(ctx, "test")
	suite.NoError(err)
	suite.EqualValues(1, count)
}

func (suite *vectorsTestSuite) TestVectors() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test", defaultVectorSize, Cosine, VectorConfig{})
	suite.NoError(err)
	count, err := suite.CountVectors(ctx, "test")
	suite.NoError(err)
	suite.Zero(count)

	vectorA := make([]float32, defaultVectorSize)
	vectorA[0] = 1
	vectorB := make([]float32, defaultVectorSize)
	vectorB[0] = 0.9
	vectorB[1] = 0.1

	err = suite.AddVectors(ctx, "test", []Vector{
		{
			Id:         "a",
			Values:     vectorA,
			Categories: []string{"cat-a", "common"},
		},
		{
			Id:         "b",
			Values:     vectorB,
			Categories: []string{"cat-b", "common"},
		},
	})
	suite.NoError(err)
	count, err = suite.CountVectors(ctx, "test")
	suite.NoError(err)
	suite.Equal(int64(2), count)

	results, err := suite.QueryVectors(ctx, "test", Vector{Values: vectorA}, []string{"cat-a"}, 10)
	suite.NoError(err)
	suite.Len(results, 1)
	suite.Equal("a", results[0].Id)
	suite.NotEmpty(results[0].Categories)

	results, err = suite.QueryVectors(ctx, "test", Vector{Values: vectorA}, []string{"common"}, 10)
	suite.NoError(err)
	suite.Len(results, 2)
	suite.Equal("a", results[0].Id)
	suite.Equal("b", results[1].Id)
	suite.Greater(results[0].Score, results[1].Score)
	for _, result := range results {
		suite.NotEmpty(result.Categories)
	}

	results, err = suite.QueryVectors(ctx, "test", Vector{Values: vectorA}, []string{"cat-a", "common"}, 10)
	suite.NoError(err)
	suite.Len(results, 1)
	suite.Equal("a", results[0].Id)

	results, err = suite.QueryVectors(ctx, "test", Vector{Values: vectorA}, nil, 1)
	suite.NoError(err)
	suite.NotEmpty(results)
	for _, result := range results {
		suite.NotEmpty(result.Categories)
	}

	queryVectors, err := suite.GetVectors(ctx, "test", []string{"a"})
	suite.NoError(err)
	suite.Require().Len(queryVectors, 1)
	results, err = suite.QueryVectors(ctx, "test", queryVectors[0], nil, 10)
	suite.NoError(err)
	suite.Require().Len(results, 2)
	suite.Equal("a", results[0].Id)
	suite.Equal("b", results[1].Id)
}

func (suite *vectorsTestSuite) TestHalfVectors() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test_half", defaultVectorSize, Cosine, VectorConfig{})
	suite.Require().NoError(err)

	vectorA := []float32{1, 0, 0, 0}
	vectorB := []float32{0, 1, 0, 0}
	err = suite.AddVectors(ctx, "test_half", []Vector{
		{Id: "a", Values: []float32{0}, HValues: floats.FromFloat32(vectorA), Indices: []uint32{1}},
		{Id: "b", HValues: floats.FromFloat32(vectorB)},
	})
	suite.Require().NoError(err)

	vectors, err := suite.GetVectors(ctx, "test_half", []string{"a", "b"})
	suite.Require().NoError(err)
	suite.Require().Len(vectors, 2)
	suite.InDeltaSlice(vectorA, vectors[0].Values, 0.001)
	suite.InDeltaSlice(vectorB, vectors[1].Values, 0.001)

	results, err := suite.QueryVectors(ctx, "test_half", Vector{
		Values:  []float32{0},
		HValues: floats.FromFloat32(vectorA),
		Indices: []uint32{1},
	}, nil, 2)
	suite.Require().NoError(err)
	suite.Require().Len(results, 2)
	suite.Equal("a", results[0].Id)
	suite.Equal("b", results[1].Id)
}

func (suite *vectorsTestSuite) TestGetVectors() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test", defaultVectorSize, Cosine, VectorConfig{})
	suite.Require().NoError(err)

	timestampA := time.Now().UTC().Truncate(time.Millisecond)
	timestampB := timestampA.Add(time.Second)
	vectorA := Vector{
		Id:         "a",
		Values:     []float32{1, 0, 0, 0},
		Categories: []string{"cat-a", "common"},
		Timestamp:  timestampA,
	}
	vectorB := Vector{
		Id:         "b",
		Values:     []float32{0, 1, 0, 0},
		IsHidden:   true,
		Categories: []string{"cat-b", "common"},
		Timestamp:  timestampB,
	}
	err = suite.AddVectors(ctx, "test", []Vector{vectorA, vectorB})
	suite.Require().NoError(err)

	results, err := suite.GetVectors(ctx, "test", []string{"b", "missing", "a", "b"})
	suite.Require().NoError(err)
	suite.Equal([]Vector{vectorB, vectorA}, results)

	results, err = suite.GetVectors(ctx, "test", nil)
	suite.Require().NoError(err)
	suite.Empty(results)
}

func (suite *vectorsTestSuite) TestSparse() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test_sparse", 0, Dot, VectorConfig{})
	suite.Require().NoError(err)

	info, err := suite.DescribeCollection(ctx, "test_sparse")
	suite.Require().NoError(err)
	suite.Zero(info.Dimension)
	suite.Equal(Dot, info.Distance)

	cutoff := time.Now().UTC().Truncate(time.Millisecond)
	err = suite.AddVectors(ctx, "test_sparse", []Vector{
		{Id: "old", Indices: []uint32{1, 100}, Values: []float32{1, 1}, Timestamp: cutoff.Add(-time.Hour)},
		{Id: "match", Indices: []uint32{1, 100}, Values: []float32{1, 2}, Timestamp: cutoff},
		{Id: "other", Indices: []uint32{2, 200}, Values: []float32{1, 2}, Timestamp: cutoff},
	})
	suite.Require().NoError(err)

	count, err := suite.CountVectors(ctx, "test_sparse")
	suite.Require().NoError(err)
	suite.Equal(int64(3), count)

	vectors, err := suite.GetVectors(ctx, "test_sparse", []string{"match", "missing"})
	suite.Require().NoError(err)
	suite.Require().Len(vectors, 1)
	suite.Equal("match", vectors[0].Id)
	suite.Equal([]uint32{1, 100}, vectors[0].Indices)
	suite.Equal([]float32{1, 2}, vectors[0].Values)
	suite.Equal(cutoff, vectors[0].Timestamp)

	results, err := suite.QueryVectors(ctx, "test_sparse", Vector{
		Indices: []uint32{1, 100},
		Values:  []float32{1, 2},
	}, nil, 10)
	suite.Require().NoError(err)
	suite.Require().Len(results, 2)
	suite.Equal("match", results[0].Id)

	err = suite.DeleteVectors(ctx, "test_sparse", cutoff)
	suite.Require().NoError(err)
	count, err = suite.CountVectors(ctx, "test_sparse")
	suite.Require().NoError(err)
	suite.Equal(int64(2), count)

	err = suite.DeleteCollection(ctx, "test_sparse")
	suite.Require().NoError(err)
	_, err = suite.DescribeCollection(ctx, "test_sparse")
	suite.ErrorIs(err, storage.ErrNotFound)
}

func (suite *vectorsTestSuite) TestHidden() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test_hidden", defaultVectorSize, Cosine, VectorConfig{})
	suite.Require().NoError(err)

	query := []float32{1, 0, 0, 0}
	err = suite.AddVectors(ctx, "test_hidden", []Vector{
		{Id: "visible", Values: []float32{0.9, 0.1, 0, 0}, Categories: []string{"common", "quo'te"}},
		{Id: "hidden", Values: query, IsHidden: true, Categories: []string{"common", "quo'te"}},
	})
	suite.Require().NoError(err)

	count, err := suite.CountVectors(ctx, "test_hidden")
	suite.Require().NoError(err)
	suite.Equal(int64(2), count)

	results, err := suite.QueryVectors(ctx, "test_hidden", Vector{Values: query}, nil, 10)
	suite.Require().NoError(err)
	suite.Require().Len(results, 1)
	suite.Equal("visible", results[0].Id)

	results, err = suite.QueryVectors(ctx, "test_hidden", Vector{Values: query}, []string{"common"}, 10)
	suite.Require().NoError(err)
	suite.Require().Len(results, 1)
	suite.Equal("visible", results[0].Id)

	results, err = suite.QueryVectors(ctx, "test_hidden", Vector{Values: query}, []string{"quo'te"}, 10)
	suite.Require().NoError(err)
	suite.Require().Len(results, 1)
	suite.Equal("visible", results[0].Id)
}

func (suite *vectorsTestSuite) TestCosine() {
	ctx := suite.T().Context()
	const name = "test_cosine"
	suite.Require().NoError(suite.AddCollection(ctx, name, defaultVectorSize, Cosine, VectorConfig{}))
	suite.Require().NoError(suite.AddVectors(ctx, name, []Vector{
		{Id: "parallel", Values: []float32{3, 0, 0, 0}},
		{Id: "orthogonal", Values: []float32{0, 1, 0, 0}},
		{Id: "opposite", Values: []float32{-2, 0, 0, 0}},
	}))
	results, err := suite.QueryVectors(ctx, name, Vector{Values: []float32{2, 0, 0, 0}}, nil, 3)
	suite.Require().NoError(err)
	suite.Require().Len(results, 3)
	for i, id := range []string{"parallel", "orthogonal", "opposite"} {
		suite.Equal(id, results[i].Id)
		suite.InDelta([]float32{1, 0, -1}[i], results[i].Score, 1e-5)
	}
}

func (suite *vectorsTestSuite) TestDot() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test_dot", defaultVectorSize, Dot, VectorConfig{})
	suite.Require().NoError(err)

	query := []float32{1, 0, 0, 0}
	err = suite.AddVectors(ctx, "test_dot", []Vector{
		{Id: "a", Values: []float32{2, 0, 0, 0}},
		{Id: "b", Values: []float32{1, 1, 0, 0}},
	})
	suite.Require().NoError(err)

	results, err := suite.QueryVectors(ctx, "test_dot", Vector{Values: query}, nil, 2)
	suite.Require().NoError(err)
	suite.Require().Len(results, 2)
	suite.Equal("a", results[0].Id)
	suite.Equal("b", results[1].Id)
	suite.Greater(results[0].Score, results[1].Score)
}

func (suite *vectorsTestSuite) TestEuclidean() {
	ctx := suite.T().Context()
	suite.Require().NoError(suite.AddCollection(ctx, "test_euclidean", defaultVectorSize, Euclidean, VectorConfig{}))
	suite.Require().NoError(suite.AddVectors(ctx, "test_euclidean", []Vector{
		{Id: "same", Values: []float32{0, 0, 0, 0}},
		{Id: "near", Values: []float32{0.5, 0, 0, 0}},
		{Id: "unit", Values: []float32{1, 0, 0, 0}},
		{Id: "far", Values: []float32{2, 0, 0, 0}},
	}))
	results, err := suite.QueryVectors(ctx, "test_euclidean", Vector{Values: []float32{0, 0, 0, 0}}, nil, 4)
	suite.Require().NoError(err)
	suite.Require().Len(results, 4)
	suite.Equal(float32(0), results[0].Score)
	suite.InDelta(0.5, results[1].Score, 1e-5)
	suite.InDelta(1, results[2].Score, 1e-5)
	suite.InDelta(2, results[3].Score, 1e-5)
	for i, id := range []string{"same", "near", "unit", "far"} {
		suite.Equal(id, results[i].Id)
		if i > 0 {
			suite.Less(results[i-1].Score, results[i].Score)
		}
	}
}

func (suite *vectorsTestSuite) TestDeleteVectors() {
	ctx := suite.T().Context()
	err := suite.AddCollection(ctx, "test", defaultVectorSize, Cosine, VectorConfig{})
	suite.NoError(err)

	vectorA := make([]float32, defaultVectorSize)
	vectorA[0] = 1
	vectorB := make([]float32, defaultVectorSize)
	vectorB[0] = 0.9
	vectorB[1] = 0.1

	cutoff := time.Now().UTC().Truncate(time.Millisecond)
	err = suite.AddVectors(ctx, "test", []Vector{
		{
			Id:         "old",
			Values:     vectorA,
			Categories: []string{"common"},
			Timestamp:  cutoff.Add(-time.Hour),
		},
		{
			Id:         "new",
			Values:     vectorB,
			Categories: []string{"common"},
			Timestamp:  cutoff,
		},
	})
	suite.NoError(err)

	err = suite.DeleteVectors(ctx, "test", cutoff)
	suite.NoError(err)
	count, err := suite.CountVectors(ctx, "test")
	suite.NoError(err)
	suite.Equal(int64(1), count)

	results, err := suite.QueryVectors(ctx, "test", Vector{Values: vectorA}, []string{"common"}, 10)
	suite.NoError(err)
	suite.Len(results, 1)
	suite.Equal("new", results[0].Id)
}

func (suite *vectorsTestSuite) testQuantization(quantization QuantizationType, bits int) {
	suite.T().Helper()
	ctx := suite.T().Context()

	err := suite.AddCollection(ctx, "test_quantization", defaultVectorSize, Cosine, VectorConfig{
		Type: quantization,
		Bits: bits,
	})
	suite.Require().NoError(err)

	cfg, err := suite.DescribeCollection(ctx, "test_quantization")
	suite.NoError(err)
	suite.Equal(quantization, cfg.Type)
	if bits > 0 {
		suite.Equal(bits, cfg.Bits)
	}

	vectorA := make([]float32, defaultVectorSize)
	vectorA[0] = 1
	vectorB := make([]float32, defaultVectorSize)
	vectorB[0] = 0.9
	vectorB[1] = 0.1

	err = suite.AddVectors(ctx, "test_quantization", []Vector{
		{
			Id:         "a",
			Values:     vectorA,
			Categories: []string{"cat-a", "common"},
		},
		{
			Id:         "b",
			Values:     vectorB,
			Categories: []string{"cat-b", "common"},
		},
	})
	suite.NoError(err)

	results, err := suite.QueryVectors(ctx, "test_quantization", Vector{Values: vectorA}, []string{"common"}, 10)
	suite.NoError(err)
	suite.Len(results, 2)

	err = suite.DeleteCollection(ctx, "test_quantization")
	suite.NoError(err)
}
