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
package data

import (
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"github.com/gorse-io/gorse/common/log"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.mongodb.org/mongo-driver/bson"
)

var (
	mongoUri string
)

func init() {
	// os.Setenv("MONGO_URI", "mongodb://root:password@127.0.0.1:27017/")
	mongoUri = os.Getenv("MONGO_URI")
}

type MongoTestSuite struct {
	baseTestSuite
}

func (suite *MongoTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	ctx := suite.T().Context()
	var err error
	// create database
	suite.Database, err = Open(mongoUri, "gorse_")
	suite.NoError(err)
	dbName := "gorse_data_test"
	databaseComm := suite.getMongoDB()
	err = databaseComm.client.Database(dbName).Drop(ctx)
	if err == nil {
		suite.T().Log("delete existed database:", dbName)
	}
	err = suite.Close()
	suite.NoError(err)
	// create schema
	suite.Database, err = Open(mongoUri+dbName+"?authSource=admin&connect=direct", "gorse_")
	suite.NoError(err)
	err = suite.Init()
	suite.NoError(err)
}

func (suite *MongoTestSuite) getMongoDB() *MongoDB {
	var mongoDatabase *MongoDB
	var ok bool
	mongoDatabase, ok = suite.Database.(*MongoDB)
	suite.True(ok)
	return mongoDatabase
}

func TestMongo(t *testing.T) {
	if mongoUri == "" {
		t.Skip("MONGO_URI is not set, skipping MongoDB test")
	}
	suite.Run(t, new(MongoTestSuite))
}

// Shortest float64 formatting can print the requested JSON integer even
// though the binary BSON value differs. Inspect the stored number, not JSON.
func (s *MongoTestSuite) TestPatchStoresExactInteger() {
	t := s.T()
	ctx := t.Context()
	require.NoError(t, s.BatchInsertUsers(ctx, []User{{UserId: "id"}}))
	require.NoError(t, s.ModifyUser(ctx, "id", UserPatch{Merge: true, Labels: json.RawMessage(`1000000000000000100.0`)}))
	db := s.getMongoDB()
	raw, err := db.client.Database(db.dbName).Collection(db.UsersTable()).FindOne(ctx, bson.M{"userid": "id"}).Raw()
	require.NoError(t, err)
	n := raw.Lookup("labels")
	if f, ok := n.DoubleOK(); ok {
		require.Equal(t, int64(1000000000000000100), int64(f))
	}
	user, err := s.GetUser(ctx, "id")
	require.NoError(t, err)
	encoded, err := json.Marshal(user.Labels)
	require.NoError(t, err)
	got, ok := new(big.Rat).SetString(string(encoded))
	require.True(t, ok)
	require.Equal(t, new(big.Rat).SetInt64(1000000000000000100), got)
}

func (s *MongoTestSuite) TestUnrepresentablePatchedNumber() {
	t := s.T()
	ctx := t.Context()
	require.NoError(t, s.BatchInsertUsers(ctx, []User{{UserId: "id", Labels: "original"}}))
	before, err := s.GetUser(ctx, "id")
	require.NoError(t, err)
	comment := "changed comment"
	err = s.ModifyUser(ctx, "id", UserPatch{Merge: true, Comment: &comment, Labels: json.RawMessage(`{"nested":[12345678901234567890123456789012345]}`)})
	require.ErrorIs(t, err, ErrInvalidLabelsPatch)
	after, err := s.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func BenchmarkMongo_CountItems(b *testing.B) {
	if mongoUri == "" {
		b.Skip("MONGO_URI is not set, skipping MongoDB benchmark")
	}
	ctx := b.Context()
	var err error

	// create database
	database, err := Open(mongoUri, "gorse_")
	require.NoError(b, err)
	dbName := "gorse_data_test"
	databaseComm := database.(*MongoDB)
	err = databaseComm.client.Database(dbName).Drop(ctx)
	require.NoError(b, err)
	database, err = Open(mongoUri+dbName+"?authSource=admin&connect=direct", "gorse_")
	require.NoError(b, err)
	err = database.Init()
	require.NoError(b, err)

	// benchmark
	benchmarkCountItems(b, database)

	// close database
	err = database.Close()
	require.NoError(b, err)
}

func (s *MongoTestSuite) TestGetPatchedNumbers() { testGetPatchedNumbers(s.T(), s.Database) }
