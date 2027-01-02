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
	"strconv"
	"strings"
	"testing"
	"time"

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

func (suite *PostgresTestSuite) TestCategoriesIndex() {
	ctx := suite.T().Context()
	db := suite.Database.(*SQLDatabase)
	items := make([]Item, 200)
	for i := range items {
		items[i] = Item{ItemId: strconv.Itoa(i), Categories: []string{"common", strconv.Itoa(i)}, Timestamp: time.Unix(int64(i), 0)}
	}
	suite.NoError(db.BatchInsertItems(ctx, items))

	// upgrade a table without the index
	suite.NoError(db.gormDB.Exec("DROP INDEX " + categoriesIndexName).Error)
	suite.NoError(db.Init())

	// the planner has statistics about categories
	var count int64
	suite.NoError(db.gormDB.Raw("SELECT COUNT(*) FROM pg_stats WHERE tablename = ?", categoriesIndexName).Scan(&count).Error)
	suite.Equal(int64(1), count)

	// the index supports the category filter
	tx, err := db.client.BeginTx(ctx, nil)
	suite.NoError(err)
	defer func() { suite.NoError(tx.Rollback()) }()
	_, err = tx.Exec("SET LOCAL enable_seqscan = off")
	suite.NoError(err)
	rows, err := tx.Query("EXPLAIN SELECT item_id FROM " + db.ItemsTable() + ` WHERE is_hidden = false AND categories::jsonb @> '["7"]'::jsonb`)
	suite.NoError(err)
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		suite.NoError(rows.Scan(&line))
		plan.WriteString(line + "\n")
	}
	suite.Contains(plan.String(), categoriesIndexName)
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
