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
	"testing"
	"time"

	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/assert"
)

func TestNoDatabase(t *testing.T) {
	ctx := t.Context()
	var database NoDatabase

	err := database.Close()
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.Optimize()
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.Init()
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.Reconcile(config.SearchConfig{})
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.Ping()
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.Purge()
	assert.ErrorIs(t, err, storage.ErrNoDatabase)

	assert.ErrorIs(t, database.PatchUserLabels(ctx, "", LabelsPatch{}), storage.ErrNoDatabase)
	assert.ErrorIs(t, database.PatchItemLabels(ctx, "", LabelsPatch{}), storage.ErrNoDatabase)
	err = database.BatchInsertItems(ctx, nil)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.BatchGetItems(ctx, nil, GetOptions{})
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.ModifyItem(ctx, "", ItemPatch{})
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.GetItem(ctx, "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.SearchItems(ctx, "", 0)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, _, err = database.GetItems(ctx, "", 0, nil)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.DeleteItem(ctx, "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, c := database.GetItemStream(ctx, 0, nil)
	assert.ErrorIs(t, <-c, storage.ErrNoDatabase)

	err = database.BatchInsertUsers(ctx, nil)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.GetUser(ctx, "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.ModifyUser(ctx, "", UserPatch{})
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, _, err = database.GetUsers(ctx, "", 0)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.DeleteUser(ctx, "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, c = database.GetUserStream(ctx, 0)
	assert.ErrorIs(t, <-c, storage.ErrNoDatabase)

	err = database.BatchInsertFeedback(ctx, nil, false, false, false)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	err = database.BatchInsertFeedback(ctx, nil, false, false, false)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.GetUserFeedback(ctx, "", new(time.Now()))
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.GetItemFeedback(ctx, "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, _, err = database.GetFeedback(ctx, "", 0, nil, new(time.Now()))
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.GetUserItemFeedback(ctx, "", "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.DeleteUserItemFeedback(ctx, "", "")
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, c = database.GetFeedbackStream(ctx, 0)
	assert.ErrorIs(t, <-c, storage.ErrNoDatabase)

	_, err = database.CountUsers(ctx)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.CountItems(ctx)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
	_, err = database.CountFeedback(ctx)
	assert.ErrorIs(t, err, storage.ErrNoDatabase)
}
