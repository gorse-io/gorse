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
	"testing"

	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type XvecTestSuite struct {
	vectorsTestSuite
	root string
}

func (suite *XvecTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	suite.root = suite.T().TempDir()
	var err error
	suite.Database, err = Open(storage.XvecPrefix+suite.root, "gorse_")
	suite.Require().NoError(err)
	suite.Require().NoError(suite.Init())
}

func (suite *XvecTestSuite) TearDownSuite() {
	suite.NoError(suite.Close())
}

func TestXvecMetadataLifecycle(t *testing.T) {
	ctx := t.Context()
	path := storage.XvecPrefix + t.TempDir()
	open := func() Database {
		db, err := Open(path, "gorse_")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		require.NoError(t, db.Init())
		return db
	}
	db := open()
	require.NoError(t, db.AddCollection(ctx, "items", 3, Cosine, VectorConfig{}))
	info, err := db.DescribeCollection(ctx, "items")
	require.NoError(t, err)
	info.Dimension = 99
	info, err = db.DescribeCollection(ctx, "items")
	require.NoError(t, err)
	require.Equal(t, 3, info.Dimension)
	require.NoError(t, db.Close())
	_, err = db.DescribeCollection(ctx, "items")
	require.EqualError(t, err, "xvec database is closed")
	db = open()
	info, err = db.DescribeCollection(ctx, "items")
	require.NoError(t, err)
	require.Equal(t, 3, info.Dimension)
	require.NoError(t, db.DeleteCollection(ctx, "items"))
	_, err = db.DescribeCollection(ctx, "items")
	require.ErrorIs(t, err, storage.ErrNotFound)
	require.NoError(t, db.AddCollection(ctx, "items", 5, Dot, VectorConfig{}))
	info, err = db.DescribeCollection(ctx, "items")
	require.NoError(t, err)
	require.Equal(t, 5, info.Dimension)
	require.Equal(t, Dot, info.Distance)
}

func TestXvec(t *testing.T) {
	suite.Run(t, new(XvecTestSuite))
}
