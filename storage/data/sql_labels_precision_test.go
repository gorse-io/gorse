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

package data

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStoredLabelNumbers(t *testing.T) {
	var labels any
	require.Error(t, decodeStoredLabels([]byte(`1 2`), &labels))
	require.NoError(t, decodeStoredLabels([]byte(`1000000000000000100.0`), &labels))
	require.Equal(t, json.Number("1000000000000000100.0"), labels)
}

func testGetPatchedNumbers(t *testing.T, db Database) {
	ctx := t.Context()
	require.NoError(t, db.BatchInsertUsers(ctx, []User{{UserId: "id"}}))
	require.NoError(t, db.BatchInsertItems(ctx, []Item{{ItemId: "id"}}))
	// Existing embedding consumers expect ordinary JSON numbers as float64.
	require.NoError(t, db.ModifyItem(ctx, "id", ItemPatch{Merge: true, Labels: json.RawMessage(`[1,2.50,1e-2]`)}))
	ordinary, err := db.GetItem(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, []any{1.0, 2.5, 0.01}, ordinary.Labels)
	// Compare the JSON response itself: JSONEq decodes into float64 and would
	// consider different large integers equal.
	for _, tc := range []struct{ patch, want string }{
		{`{"nested":[9007199254740993,12.1234567890123456789]}`, `{"nested":[9007199254740993,12.1234567890123456789]}`},
		{`9007199254740993.0`, `9007199254740993`},
	} {
		p := json.RawMessage(tc.patch)
		require.NoError(t, db.ModifyUser(ctx, "id", UserPatch{Merge: true, Labels: p}))
		require.NoError(t, db.ModifyItem(ctx, "id", ItemPatch{Merge: true, Labels: p}))
		user, err := db.GetUser(ctx, "id")
		require.NoError(t, err)
		item, err := db.GetItem(ctx, "id")
		require.NoError(t, err)
		for name, labels := range map[string]any{"user": user.Labels, "item": item.Labels} {
			raw, err := json.Marshal(labels)
			require.NoError(t, err)
			if got := strings.TrimSuffix(string(raw), ".0"); got != tc.want {
				t.Errorf("%s: got %s, want %s", name, raw, tc.want)
			}
		}
	}
}

func (s *MySQLTestSuite) TestGetPatchedNumbers() {
	t := s.T()
	ctx := t.Context()
	require.NoError(t, s.BatchInsertUsers(ctx, []User{{UserId: "id"}}))
	require.NoError(t, s.ModifyUser(ctx, "id", UserPatch{Merge: true, Labels: json.RawMessage(`{"nested":[9007199254740993.0,2.50]}`)}))
	before, err := s.GetUser(ctx, "id")
	require.NoError(t, err)
	raw, err := json.Marshal(before.Labels)
	require.NoError(t, err)
	require.Equal(t, `{"nested":[9007199254740993,2.5]}`, string(raw))
	comment := "changed comment"
	err = s.ModifyUser(ctx, "id", UserPatch{Merge: true, Comment: &comment, Labels: json.RawMessage(`{"other":12.1234567890123456789}`)})
	if err == nil {
		// Compatible databases that preserve the decimal need not reject it.
		after, err := s.GetUser(ctx, "id")
		require.NoError(t, err)
		raw, err := json.Marshal(after.Labels.(map[string]any)["other"])
		require.NoError(t, err)
		a, ae, ok := numberParts(string(raw))
		require.True(t, ok)
		want, we, _ := numberParts("12.1234567890123456789")
		require.Equal(t, want, a)
		require.Equal(t, we, ae)
		return
	}
	require.ErrorIs(t, err, ErrInvalidLabelsPatch)
	after, err := s.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func (s *SQLiteTestSuite) TestPatchedScalarJSONExtraction() {
	t := s.T()
	ctx := t.Context()
	require.NoError(t, s.BatchInsertUsers(ctx, []User{{UserId: "id"}}))
	require.NoError(t, s.ModifyUser(ctx, "id", UserPatch{Merge: true, Labels: json.RawMessage(`3456`)}))
	db := s.Database.(*SQLDatabase)
	var got int
	err := db.gormDB.Table(db.UsersTable()).Select("json_extract(labels,'$')").Where("user_id = ?", "id").Row().Scan(&got)
	require.NoError(t, err)
	require.Equal(t, 3456, got)
}

func (s *PostgresTestSuite) TestGetPatchedNumbers() { testGetPatchedNumbers(s.T(), s.Database) }
func (s *SQLiteTestSuite) TestGetPatchedNumbers()   { testGetPatchedNumbers(s.T(), s.Database) }
func (s *ProxyTestSuite) TestGetPatchedNumbers()    { testGetPatchedNumbers(s.T(), s.Database) }
func (s *MongoTestSuite) TestGetPatchedNumbers()    { testGetPatchedNumbers(s.T(), s.Database) }
