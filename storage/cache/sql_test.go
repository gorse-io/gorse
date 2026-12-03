// Copyright 2022 gorse Project Authors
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

package cache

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

type PostgresTestSuite struct {
	baseTestSuite
}

func (suite *PostgresTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	// create database
	databaseComm, err := sql.Open("postgres", postgresDSN+"?sslmode=disable")
	suite.NoError(err)
	const dbName = "gorse_cache_test"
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

type MySQLTestSuite struct {
	baseTestSuite
}

func (suite *MySQLTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	// create database
	databaseComm, err := sql.Open("mysql", mySqlDSN[len(storage.MySQLPrefix):])
	suite.NoError(err)
	const dbName = "gorse_cache_test"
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
	err := suite.Init()
	suite.NoError(err)

	name, err := storage.ProbeMySQLIsolationVariableName(mySqlDSN[len(storage.MySQLPrefix):])
	suite.NoError(err)
	connection := suite.Database.(*SQLDatabase).client
	assertQuery(suite.T(), connection, fmt.Sprintf("SELECT @@%s", name), "READ-UNCOMMITTED")
}

func TestMySQL(t *testing.T) {
	if mySqlDSN == "" {
		t.Skip("MYSQL_URI is not set, skipping MySQL test")
	}
	suite.Run(t, new(MySQLTestSuite))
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

func TestSQLiteBinaryValueMigration(t *testing.T) {
	database, err := Open("sqlite://"+t.TempDir()+"/cache.db", "gorse_")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	db := database.(*SQLDatabase)
	_, err = db.client.Exec(`CREATE TABLE gorse_values (name varchar(256) PRIMARY KEY, value varchar(256) NOT NULL)`)
	require.NoError(t, err)
	const legacy = `café\x4142`
	_, err = db.client.Exec(`INSERT INTO gorse_values VALUES ('key', ?)`, legacy)
	require.NoError(t, err)
	require.NoError(t, db.Init())
	check := func(want string) {
		t.Helper()
		got, err := db.Get(t.Context(), "key").String()
		require.NoError(t, err)
		require.Equal(t, want, got)
		var kind string
		require.NoError(t, db.client.QueryRow(`SELECT typeof(value) FROM gorse_values WHERE name='key'`).Scan(&kind))
		require.Equal(t, "blob", kind)
	}
	check(legacy)
	for _, value := range []string{"", strings.Repeat("\x00\xff", 512), "plain text"} {
		require.NoError(t, db.Set(t.Context(), String("key", value)))
		check(value)
	}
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

func BenchmarkPostgres(b *testing.B) {
	log.CloseLogger()
	// create database
	databaseComm, err := sql.Open("postgres", postgresDSN+"?sslmode=disable")
	assert.NoError(b, err)
	const dbName = "gorse_cache_benchmark"
	_, err = databaseComm.Exec("DROP DATABASE IF EXISTS " + dbName)
	assert.NoError(b, err)
	_, err = databaseComm.Exec("CREATE DATABASE " + dbName)
	assert.NoError(b, err)
	err = databaseComm.Close()
	assert.NoError(b, err)
	// connect database
	database, err := Open(postgresDSN+strings.ToLower(dbName)+"?sslmode=disable", "gorse_")
	assert.NoError(b, err)
	// create schema
	err = database.Init()
	assert.NoError(b, err)
	// benchmark
	benchmark(b, database)
	// close database
	err = database.Close()
	assert.NoError(b, err)
}

func BenchmarkMySQL(b *testing.B) {
	log.CloseLogger()
	// create database
	databaseComm, err := sql.Open("mysql", mySqlDSN[len(storage.MySQLPrefix):])
	assert.NoError(b, err)
	const dbName = "gorse_cache_benchmark"
	_, err = databaseComm.Exec("DROP DATABASE IF EXISTS " + dbName)
	assert.NoError(b, err)
	_, err = databaseComm.Exec("CREATE DATABASE " + dbName)
	assert.NoError(b, err)
	err = databaseComm.Close()
	assert.NoError(b, err)
	// connect database
	database, err := Open(mySqlDSN+dbName, "gorse_")
	assert.NoError(b, err)
	// create schema
	err = database.Init()
	assert.NoError(b, err)
	// benchmark
	benchmark(b, database)
}

func BenchmarkSQLite(b *testing.B) {
	log.CloseLogger()
	// create database
	path := fmt.Sprintf("sqlite://%s/sqlite.db", b.TempDir())
	database, err := Open(path, "gorse_")
	assert.NoError(b, err)
	// create schema
	err = database.Init()
	assert.NoError(b, err)
	// benchmark
	benchmark(b, database)
}
