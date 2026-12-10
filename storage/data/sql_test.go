// Copyright 2021 gorse Project Authors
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
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

var (
	mySqlDSN    string
	postgresDSN string
)

func init() {
	// os.Setenv("MYSQL_URI", "mysql://root:password@tcp(127.0.0.1:3306)/")
	// os.Setenv("POSTGRES_URI", "postgres://gorse:gorse_pass@127.0.0.1/")
	mySqlDSN = os.Getenv("MYSQL_URI")
	postgresDSN = os.Getenv("POSTGRES_URI")
}

type MySQLTestSuite struct {
	baseTestSuite
}

func (suite *MySQLTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	// create database
	databaseComm, err := sql.Open("mysql", mySqlDSN[len(storage.MySQLPrefix):])
	suite.NoError(err)
	const dbName = "gorse_data_test"
	_, err = databaseComm.Exec("DROP DATABASE IF EXISTS " + dbName)
	suite.NoError(err)
	_, err = databaseComm.Exec("CREATE DATABASE " + dbName)
	suite.NoError(err)
	err = databaseComm.Close()
	suite.NoError(err)
	// connect database
	suite.Database, err = Open(mySqlDSN+dbName, "gorse_")
	suite.NoError(err)
	// create schema
	err = suite.Init()
	suite.NoError(err)
}

func (suite *MySQLTestSuite) TestInit() {
	name, err := storage.ProbeMySQLIsolationVariableName(mySqlDSN[len(storage.MySQLPrefix):])
	suite.NoError(err)
	connection := suite.Database.(*SQLDatabase).client
	assertQuery(suite.T(), connection, fmt.Sprintf("SELECT @@%s", name), "READ-UNCOMMITTED")
	assertQuery(suite.T(), connection, "SELECT @@sql_mode", "ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION")
}

func TestMySQL(t *testing.T) {
	if mySqlDSN == "" {
		t.Skip("MYSQL_URI is not set, skipping MySQL test")
	}
	suite.Run(t, new(MySQLTestSuite))
}

type PostgresTestSuite struct {
	baseTestSuite
}

func (suite *PostgresTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	// create database
	databaseComm, err := sql.Open("postgres", postgresDSN+"?sslmode=disable")
	suite.NoError(err)
	const dbName = "gorse_data_test"
	_, err = databaseComm.Exec("DROP DATABASE IF EXISTS " + dbName)
	suite.NoError(err)
	_, err = databaseComm.Exec("CREATE DATABASE " + dbName)
	suite.NoError(err)
	err = databaseComm.Close()
	suite.NoError(err)
	// connect database
	suite.Database, err = Open(postgresDSN+strings.ToLower(dbName)+"?sslmode=disable", "gorse_")
	suite.NoError(err)
	// create schema
	err = suite.Init()
	suite.NoError(err)
}

func TestPostgres(t *testing.T) {
	if postgresDSN == "" {
		t.Skip("POSTGRES_URI is not set, skipping PostgreSQL test")
	}
	suite.Run(t, new(PostgresTestSuite))
}

type SQLiteTestSuite struct {
	baseTestSuite
}

func (suite *SQLiteTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	// create database
	path := fmt.Sprintf("sqlite://%s/sqlite.db", suite.T().TempDir())
	suite.Database, err = Open(path, "gorse_")
	suite.NoError(err)
	// create schema
	err = suite.Init()
	suite.NoError(err)
}

func (suite *SQLiteTestSuite) TestMergedLabelsSizeLimit() {
	t := suite.T()
	ctx := t.Context()
	original := map[string]any{"keep": "old"}
	require.NoError(t, suite.BatchInsertUsers(ctx, []User{{UserId: "id", Labels: original}}))
	require.NoError(t, suite.BatchInsertItems(ctx, []Item{{ItemId: "id", Labels: original}}))
	beforeUser, err := suite.GetUser(ctx, "id")
	require.NoError(t, err)
	beforeItem, err := suite.GetItem(ctx, "id")
	require.NoError(t, err)

	delta := map[string]any{"x": "value"}
	const mergedSize = len(`{"keep":"old","x":"value"}`)
	comment := "changed"
	userPatch := UserPatch{Merge: true, Labels: delta, Comment: &comment}
	itemPatch := ItemPatch{Merge: true, Labels: delta, Comment: &comment, Categories: []string{"new"}}
	// The delta fits, but the merged value is one byte over the limit.
	limited := WithLabelsSizeLimit(ctx, mergedSize-1)
	require.ErrorIs(t, suite.ModifyUser(limited, "id", userPatch), ErrLabelsTooLarge)
	require.ErrorIs(t, suite.ModifyItem(limited, "id", itemPatch), ErrLabelsTooLarge)
	user, err := suite.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, beforeUser, user)
	item, err := suite.GetItem(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, beforeItem, item)

	limited = WithLabelsSizeLimit(ctx, mergedSize)
	require.NoError(t, suite.ModifyUser(limited, "id", userPatch))
	require.NoError(t, suite.ModifyItem(limited, "id", itemPatch))
	want := map[string]any{"keep": "old", "x": "value"}
	user, err = suite.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, want, user.Labels)
	item, err = suite.GetItem(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, want, item.Labels)
}

func (suite *SQLiteTestSuite) TearDownSuite() {
	suite.NoError(suite.Close())
}

func TestSQLite(t *testing.T) {
	suite.Run(t, new(SQLiteTestSuite))
}

func assertQuery(t *testing.T, connection *sql.DB, sql string, expected string) {
	rows, err := connection.Query(sql)
	assert.NoError(t, err)
	assert.True(t, rows.Next())
	var result string
	err = rows.Scan(&result)
	assert.NoError(t, err)
	assert.Equal(t, expected, result)
}

func BenchmarkMySQL_CountItems(b *testing.B) {
	if mySqlDSN == "" {
		b.Skip("MYSQL_URI is not set, skipping MySQL benchmark")
	}
	// create database
	database, err := Open(mySqlDSN, "gorse_")
	require.NoError(b, err)
	dbName := "gorse_data_test"
	databaseComm := database.(*SQLDatabase)
	_, err = databaseComm.client.Exec("DROP DATABASE IF EXISTS " + dbName)
	require.NoError(b, err)
	_, err = databaseComm.client.Exec("CREATE DATABASE " + dbName)
	require.NoError(b, err)
	database, err = Open(mySqlDSN+dbName, "gorse_")
	require.NoError(b, err)
	err = database.Init()
	require.NoError(b, err)
	// benchmark
	benchmarkCountItems(b, database)
	// close database
	err = database.Close()
	require.NoError(b, err)
}

func BenchmarkPostgres_CountItems(b *testing.B) {
	if postgresDSN == "" {
		b.Skip("POSTGRES_URI is not set, skipping PostgreSQL benchmark")
	}
	// create database
	database, err := Open(postgresDSN+"gorse_data_test?sslmode=disable", "gorse_")
	require.NoError(b, err)
	err = database.Init()
	require.NoError(b, err)
	// benchmark
	benchmarkCountItems(b, database)
	// close database
	err = database.Close()
	require.NoError(b, err)
}

func BenchmarkSQLite_CountItems(b *testing.B) {
	// create database
	database, err := Open("sqlite://"+os.TempDir()+"/sqlite.db", "gorse_")
	require.NoError(b, err)
	err = database.Init()
	require.NoError(b, err)
	// benchmark
	benchmarkCountItems(b, database)
	// close database
	err = database.Close()
	require.NoError(b, err)
}
