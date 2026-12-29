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
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/jaswdr/faker"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	positiveFeedbackType  = "positiveFeedbackType"
	positiveFeedbackType1 = "positiveFeedbackType1"
	positiveFeedbackType2 = "positiveFeedbackType2"
	negativeFeedbackType  = "negativeFeedbackType"
	duplicateFeedbackType = "duplicateFeedbackType"
)

type baseTestSuite struct {
	suite.Suite
	Database
}

func (suite *baseTestSuite) getUsers(ctx context.Context, batchSize int) []User {
	users := make([]User, 0)
	var err error
	var data []User
	cursor := ""
	for {
		cursor, data, err = suite.GetUsers(ctx, cursor, batchSize)
		suite.NoError(err)
		users = append(users, data...)
		if cursor == "" {
			suite.LessOrEqual(len(data), batchSize)
			return users
		} else {
			suite.Equal(batchSize, len(data))
		}
	}
}

func (suite *baseTestSuite) getUsersStream(ctx context.Context, batchSize int) []User {
	var users []User
	userChan, errChan := suite.GetUserStream(ctx, batchSize)
	for batchUsers := range userChan {
		users = append(users, batchUsers...)
	}
	suite.NoError(<-errChan)
	return users
}

func (suite *baseTestSuite) getItems(ctx context.Context, batchSize int) []Item {
	items := make([]Item, 0)
	var err error
	var data []Item
	cursor := ""
	for {
		cursor, data, err = suite.GetItems(ctx, cursor, batchSize, nil)
		suite.NoError(err)
		items = append(items, data...)
		if cursor == "" {
			suite.LessOrEqual(len(data), batchSize)
			return items
		} else {
			suite.Equal(batchSize, len(data))
		}
	}
}

func (suite *baseTestSuite) getItemStream(ctx context.Context, batchSize int) []Item {
	var items []Item
	itemChan, errChan := suite.GetItemStream(ctx, batchSize, nil)
	for batchUsers := range itemChan {
		items = append(items, batchUsers...)
	}
	suite.NoError(<-errChan)
	return items
}

func (suite *baseTestSuite) getFeedback(ctx context.Context, batchSize int, beginTime, endTime *time.Time, feedbackTypes ...string) []Feedback {
	feedback := make([]Feedback, 0)
	var err error
	var data []Feedback
	cursor := ""
	for {
		cursor, data, err = suite.GetFeedback(ctx, cursor, batchSize, beginTime, endTime, feedbackTypes...)
		suite.NoError(err)
		feedback = append(feedback, data...)
		if cursor == "" {
			suite.LessOrEqual(len(data), batchSize)
			return feedback
		} else {
			suite.Equal(batchSize, len(data))
		}
	}
}

func (suite *baseTestSuite) getFeedbackStream(ctx context.Context, batchSize int, scanOptions ...ScanOption) []Feedback {
	var feedbacks []Feedback
	feedbackChan, errChan := suite.GetFeedbackStream(ctx, batchSize, scanOptions...)
	for batchFeedback := range feedbackChan {
		feedbacks = append(feedbacks, batchFeedback...)
	}
	suite.NoError(<-errChan)
	return feedbacks
}

func (suite *baseTestSuite) analyzeTables() {
	sqlDatabase, ok := suite.Database.(*SQLDatabase)
	if ok && sqlDatabase.driver == Postgres {
		sqlDatabase := suite.Database.(*SQLDatabase)
		err := sqlDatabase.gormDB.Exec(fmt.Sprintf("ANALYZE %s", sqlDatabase.ItemsTable())).Error
		suite.NoError(err)
		err = sqlDatabase.gormDB.Exec(fmt.Sprintf("ANALYZE %s", sqlDatabase.UsersTable())).Error
		suite.NoError(err)
		err = sqlDatabase.gormDB.Exec(fmt.Sprintf("ANALYZE %s", sqlDatabase.FeedbackTable())).Error
		suite.NoError(err)
	}
}

func (suite *baseTestSuite) TearDownSuite() {
	err := suite.Close()
	suite.NoError(err)
}

func (suite *baseTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	err := suite.Ping()
	suite.NoError(err)
	err = suite.Purge()
	suite.NoError(err)
}

func (suite *baseTestSuite) TearDownTest() {
	err := suite.Purge()
	suite.NoError(err)
}

func (suite *baseTestSuite) TestInit() {
	err := suite.Init()
	suite.NoError(err)
}

func (suite *baseTestSuite) TestUsers() {
	ctx := suite.T().Context()
	// Insert users
	var insertedUsers []User
	fake := faker.New()
	for i := 9; i >= 0; i-- {
		insertedUsers = append(insertedUsers, User{
			UserId: strconv.Itoa(i),
			Labels: map[string]any{
				"color": fake.Color().ColorName(),
				"company": lo.Map(lo.Range(3), func(_, _ int) any {
					return fake.Genre().Name()
				}),
			},
			Comment: fmt.Sprintf("comment %d", i),
		})
	}
	err := suite.BatchInsertUsers(ctx, insertedUsers)
	suite.NoError(err)
	// Count users
	suite.analyzeTables()
	count, err := suite.CountUsers(ctx)
	suite.NoError(err)
	suite.Equal(10, count)
	// Get users
	users := suite.getUsers(ctx, 3)
	suite.Equal(10, len(users))
	for i := range users {
		suite.False(users[i].UpdateAt.IsZero())
		users[i].UpdateAt = time.Time{}
		suite.Equal(insertedUsers[9-i], users[i])
	}
	// Get user stream
	usersFromStream := suite.getUsersStream(ctx, 3)
	for i := range usersFromStream {
		suite.False(usersFromStream[i].UpdateAt.IsZero())
		usersFromStream[i].UpdateAt = time.Time{}
	}
	suite.ElementsMatch(insertedUsers, usersFromStream)
	// Get this user
	user, err := suite.GetUser(ctx, "0")
	suite.NoError(err)
	suite.Equal("0", user.UserId)
	// Delete this user
	err = suite.DeleteUser(ctx, "0")
	suite.NoError(err)
	_, err = suite.GetUser(ctx, "0")
	suite.Equal(codes.NotFound, status.Code(err))
	// test override
	user, err = suite.GetUser(ctx, "1")
	suite.NoError(err)
	previousUpdateAt := user.UpdateAt
	// MongoDB stores timestamps with millisecond precision.
	time.Sleep(time.Millisecond)
	err = suite.BatchInsertUsers(ctx, []User{{UserId: "1", Comment: "override"}})
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	user, err = suite.GetUser(ctx, "1")
	suite.NoError(err)
	suite.Greater(user.UpdateAt, previousUpdateAt, "UpdateAt should increase after overwriting a user")
	suite.Equal("override", user.Comment)
	// test modify
	previousUpdateAt = user.UpdateAt
	time.Sleep(time.Millisecond)
	err = suite.ModifyUser(ctx, "1", UserPatch{Comment: new("modify")}, false)
	suite.NoError(err)
	err = suite.ModifyUser(ctx, "1", UserPatch{Labels: []string{"a", "b", "c"}}, false)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	user, err = suite.GetUser(ctx, "1")
	suite.NoError(err)
	suite.Greater(user.UpdateAt, previousUpdateAt, "UpdateAt should increase after modifying a user")
	suite.Equal("modify", user.Comment)
	suite.Equal([]any{"a", "b", "c"}, user.Labels)

	// test insert empty
	err = suite.BatchInsertUsers(ctx, nil)
	suite.NoError(err)

	// insert duplicate users
	err = suite.BatchInsertUsers(ctx, []User{{UserId: "1"}, {UserId: "1"}})
	suite.NoError(err)
}

func (suite *baseTestSuite) TestGetUserFeedbackCreatedAfter() {
	ctx := suite.T().Context()
	end := time.Now().UTC().Truncate(time.Second)
	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"view", "u", "first"}, Timestamp: end},
	}, true, true, true))

	// Separate the writes even on stores with millisecond precision.
	time.Sleep(time.Millisecond)
	future := end.Add(time.Hour)
	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"view", "u", "second"}, Timestamp: end.Add(-2 * time.Hour)},
		{FeedbackKey: FeedbackKey{"view", "u", "future"}, Timestamp: future},
	}, true, true, true))

	feedback, err := suite.GetUserFeedback(ctx, "u", nil, &end)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 2)
	SortFeedbacks(feedback)
	suite.Require().Equal("first", feedback[0].ItemId)
	suite.Require().Equal("second", feedback[1].ItemId)
	createdAfter := feedback[1].CreatedAt
	suite.Require().Greater(createdAfter, feedback[0].CreatedAt)

	// The second write is included at the exact cutoff despite its earlier event time.
	feedback, err = suite.GetUserFeedback(ctx, "u", &createdAfter, &end)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.Equal("second", feedback[0].ItemId)
	feedback, err = suite.GetUserFeedback(ctx, "u", &createdAfter, nil)
	suite.Require().NoError(err)
	suite.ElementsMatch([]string{"second", "future"}, lo.Map(feedback, func(f Feedback, _ int) string { return f.ItemId }))

	// A delayed write becomes visible exactly at its timestamp, even when
	// the snapshot was taken after the write.
	cutoff := future.Add(-time.Minute)
	feedback, err = suite.GetUserFeedback(ctx, "u", &cutoff, &cutoff)
	suite.Require().NoError(err)
	suite.Empty(feedback)
	feedback, err = suite.GetUserFeedback(ctx, "u", &cutoff, &future)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.Equal("future", feedback[0].ItemId)
	suite.True(feedback[0].CreatedAt.Equal(future))
}

func (suite *baseTestSuite) TestFeedbackCreatedAtOnConflict() {
	ctx := suite.T().Context()
	now := time.Now().UTC().Truncate(time.Second)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	key := FeedbackKey{"view", "u", "i"}

	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: key, Timestamp: future},
	}, true, true, false))
	feedback, err := suite.GetUserFeedback(ctx, "u", nil, nil)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.True(feedback[0].CreatedAt.Equal(future))

	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: key, Timestamp: future.Add(time.Hour)},
	}, true, true, false))
	feedback, err = suite.GetUserFeedback(ctx, "u", nil, nil)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.True(feedback[0].CreatedAt.Equal(future))
	suite.True(feedback[0].Updated.Equal(future.Add(time.Hour)))

	// A merge can move the event earlier without changing the creation time.
	for _, timestamp := range []time.Time{past, future} {
		suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
			{FeedbackKey: key, Timestamp: timestamp},
		}, true, true, false))
		feedback, err = suite.GetUserFeedback(ctx, "u", nil, nil)
		suite.Require().NoError(err)
		suite.Require().Len(feedback, 1)
		suite.True(feedback[0].Timestamp.Equal(past))
		suite.True(feedback[0].CreatedAt.Equal(future))
	}
	feedback, err = suite.GetUserFeedback(ctx, "u", &now, &now)
	suite.Require().NoError(err)
	suite.Len(feedback, 1)

	// Overwriting starts a new creation time. A later merge must preserve it.
	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: key, Timestamp: past},
	}, true, true, true))
	feedback, err = suite.GetUserFeedback(ctx, "u", nil, nil)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.GreaterOrEqual(feedback[0].CreatedAt, now)
	suite.Less(feedback[0].CreatedAt, future)
	createdAt := feedback[0].CreatedAt

	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: key, Timestamp: future},
	}, true, true, false))
	feedback, err = suite.GetUserFeedback(ctx, "u", nil, nil)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.True(feedback[0].CreatedAt.Equal(createdAt))

	suite.Require().NoError(suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: key, Timestamp: future},
	}, true, true, true))
	feedback, err = suite.GetUserFeedback(ctx, "u", nil, nil)
	suite.Require().NoError(err)
	suite.Require().Len(feedback, 1)
	suite.True(feedback[0].CreatedAt.Equal(future))
}

func (suite *baseTestSuite) TestFeedback() {
	ctx := suite.T().Context()
	// users that already exists
	err := suite.BatchInsertUsers(ctx, []User{{UserId: "0", Labels: []string{"a"}, Comment: "comment"}})
	suite.NoError(err)
	// items that already exists
	err = suite.BatchInsertItems(ctx, []Item{{ItemId: "0", Labels: []string{"b"}, Timestamp: time.Date(1996, 4, 8, 10, 0, 0, 0, time.UTC)}})
	suite.NoError(err)
	// insert feedbacks
	timestamp := time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)
	feedback := []Feedback{
		{FeedbackKey: FeedbackKey{positiveFeedbackType1, "0", "8"}, Value: 1, Timestamp: timestamp, Labels: []string{"positive"}, Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType1, "1", "6"}, Value: 1, Timestamp: timestamp, Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType2, "2", "4"}, Value: 1, Timestamp: timestamp, Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType2, "3", "2"}, Value: 1, Timestamp: timestamp, Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType2, "4", "0"}, Value: 1, Timestamp: timestamp, Comment: "comment"},
	}
	err = suite.BatchInsertFeedback(ctx, feedback, true, true, true)
	suite.NoError(err)
	// set Updated for comparison
	for i := range feedback {
		feedback[i].Updated = feedback[i].Timestamp
	}
	feedback[0].Labels = []any{"positive"}
	// other type
	err = suite.BatchInsertFeedback(ctx, []Feedback{{FeedbackKey: FeedbackKey{negativeFeedbackType, "0", "2"}}}, true, true, true)
	suite.NoError(err)
	err = suite.BatchInsertFeedback(ctx, []Feedback{{FeedbackKey: FeedbackKey{negativeFeedbackType, "2", "4"}}}, true, true, true)
	suite.NoError(err)
	// future feedback
	futureFeedback := []Feedback{
		{FeedbackKey: FeedbackKey{duplicateFeedbackType, "0", "0"}, Value: 0, Timestamp: time.Now().Add(time.Hour), Comment: "comment"},
		{FeedbackKey: FeedbackKey{duplicateFeedbackType, "1", "2"}, Value: 0, Timestamp: time.Now().Add(time.Hour), Comment: "comment"},
		{FeedbackKey: FeedbackKey{duplicateFeedbackType, "2", "4"}, Value: 0, Timestamp: time.Now().Add(time.Hour), Comment: "comment"},
		{FeedbackKey: FeedbackKey{duplicateFeedbackType, "3", "6"}, Value: 0, Timestamp: time.Now().Add(time.Hour), Comment: "comment"},
		{FeedbackKey: FeedbackKey{duplicateFeedbackType, "4", "8"}, Value: 0, Timestamp: time.Now().Add(time.Hour), Comment: "comment"},
	}
	err = suite.BatchInsertFeedback(ctx, futureFeedback, true, true, true)
	suite.NoError(err)
	// Count feedback
	suite.analyzeTables()
	count, err := suite.CountFeedback(ctx)
	suite.NoError(err)
	suite.Equal(12, count)
	// Get feedback
	ret := suite.getFeedback(ctx, 3, nil, new(time.Now()), positiveFeedbackType1, positiveFeedbackType2)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.Equal(feedback, ret)
	ret = suite.getFeedback(ctx, 2, nil, new(time.Now()))
	suite.Equal(len(feedback)+2, len(ret))
	ret = suite.getFeedback(ctx, 2, new(timestamp.Add(time.Second)), new(time.Now()))
	suite.Empty(ret)
	// Get feedback stream
	feedbackFromStream := suite.getFeedbackStream(ctx, 3,
		WithEndTime(time.Now()),
		WithFeedbackTypes(
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType1),
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType2)))
	for i := range feedbackFromStream {
		suite.NotZero(feedbackFromStream[i].CreatedAt)
		feedbackFromStream[i].CreatedAt = time.Time{}
	}
	suite.ElementsMatch(feedback, feedbackFromStream)
	feedbackFromStream = suite.getFeedbackStream(ctx, 3, WithEndTime(time.Now()))
	suite.Equal(len(feedback)+2, len(feedbackFromStream))
	feedbackFromStream = suite.getFeedbackStream(ctx, 3, WithBeginTime(timestamp.Add(time.Second)), WithEndTime(time.Now()))
	suite.Empty(feedbackFromStream)
	feedbackFromStream = suite.getFeedbackStream(ctx, 3,
		WithBeginUserId("1"),
		WithEndUserId("3"),
		WithEndTime(time.Now()),
		WithFeedbackTypes(
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType1),
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType2)))
	for i := range feedbackFromStream {
		suite.NotZero(feedbackFromStream[i].CreatedAt)
		feedbackFromStream[i].CreatedAt = time.Time{}
	}
	suite.Equal(feedback[1:4], feedbackFromStream)
	feedbackFromStream = suite.getFeedbackStream(ctx, 3,
		WithBeginItemId("2"),
		WithEndItemId("6"),
		WithEndTime(time.Now()),
		WithFeedbackTypes(
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType1),
			expression.MustParseFeedbackTypeExpression(positiveFeedbackType2)),
		WithOrderByItemId())
	for i := range feedbackFromStream {
		suite.NotZero(feedbackFromStream[i].CreatedAt)
		feedbackFromStream[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{feedback[3], feedback[2], feedback[1]}, feedbackFromStream)
	// Get items
	err = suite.Optimize()
	suite.NoError(err)
	items := suite.getItems(ctx, 3)
	suite.Equal(5, len(items))
	for i, item := range items {
		suite.Equal(strconv.Itoa(i*2), item.ItemId)
		if item.ItemId != "0" {
			suite.Zero(item.Timestamp)
			suite.Empty(item.Labels)
			suite.Empty(item.Comment)
		}
	}
	// Get users
	users := suite.getUsers(ctx, 2)
	suite.Equal(5, len(users))
	for i, user := range users {
		suite.Equal(strconv.Itoa(i), user.UserId)
		if user.UserId != "0" {
			suite.Empty(user.Labels)
			suite.Empty(user.Comment)
		}
	}
	// check users that already exists
	user, err := suite.GetUser(ctx, "0")
	suite.NoError(err)
	suite.False(user.UpdateAt.IsZero())
	user.UpdateAt = time.Time{}
	suite.Equal(User{UserId: "0", Labels: []any{"a"}, Comment: "comment"}, user)
	// check items that already exists
	item, err := suite.GetItem(ctx, "0")
	suite.NoError(err)
	suite.False(item.UpdateAt.IsZero())
	item.UpdateAt = time.Time{}
	suite.Equal(Item{ItemId: "0", Labels: []any{"b"}, Timestamp: time.Date(1996, 4, 8, 10, 0, 0, 0, time.UTC)}, item)
	// Get typed feedback by user
	ret, err = suite.GetUserFeedback(ctx, "2", nil, new(time.Now()),
		expression.MustParseFeedbackTypeExpression(positiveFeedbackType1),
		expression.MustParseFeedbackTypeExpression(positiveFeedbackType2))
	suite.NoError(err)
	if suite.Equal(1, len(ret)) {
		suite.Equal("2", ret[0].UserId)
		suite.Equal("4", ret[0].ItemId)
	}
	// Get all feedback by user
	ret, err = suite.GetUserFeedback(ctx, "2", nil, new(time.Now()))
	suite.NoError(err)
	suite.Equal(2, len(ret))
	// Get typed feedback by item
	ret, err = suite.GetItemFeedback(ctx, "4", positiveFeedbackType1, positiveFeedbackType2)
	suite.NoError(err)
	suite.Equal(1, len(ret))
	suite.Equal("2", ret[0].UserId)
	suite.Equal("4", ret[0].ItemId)
	// Get all feedback by item
	ret, err = suite.GetItemFeedback(ctx, "4")
	suite.NoError(err)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.Equal(2, len(ret))
	// test override
	err = suite.BatchInsertFeedback(ctx, []Feedback{{
		FeedbackKey: FeedbackKey{positiveFeedbackType, "0", "8"},
		Value:       100,
		Timestamp:   time.Date(1996, 4, 8, 0, 0, 0, 0, time.UTC),
		Labels:      []string{"override"},
		Comment:     "override",
	}}, true, true, true)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	// Get feedback by user with value filter
	ret, err = suite.GetUserFeedback(ctx, "0", nil, new(time.Now()),
		expression.FeedbackTypeExpression{FeedbackType: positiveFeedbackType, Value: 50, ExprType: expression.Greater})
	suite.NoError(err)
	suite.Equal(1, len(ret))
	suite.Equal(float64(100), ret[0].Value)
	ret, err = suite.GetUserFeedback(ctx, "0", nil, new(time.Now()), expression.MustParseFeedbackTypeExpression(positiveFeedbackType))
	suite.NoError(err)
	suite.Equal(1, len(ret))
	suite.Equal(float64(100), ret[0].Value)
	suite.Equal(time.Date(1996, 4, 8, 0, 0, 0, 0, time.UTC), ret[0].Timestamp)
	suite.Equal([]any{"override"}, ret[0].Labels)
	suite.Equal("override", ret[0].Comment)
	// test not overwrite
	err = suite.BatchInsertFeedback(ctx, []Feedback{{
		FeedbackKey: FeedbackKey{positiveFeedbackType, "0", "8"},
		Value:       80,
		Timestamp:   time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC),
		Labels:      []string{"not_override"},
		Comment:     "not_override",
	}}, true, true, false)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	ret, err = suite.GetUserFeedback(ctx, "0", nil, new(time.Now()), expression.MustParseFeedbackTypeExpression(positiveFeedbackType))
	suite.NoError(err)
	suite.Equal(1, len(ret))
	suite.Equal(float64(180), ret[0].Value)
	suite.False(ret[0].CreatedAt.IsZero())
	suite.Equal(time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), ret[0].Timestamp)
	suite.Equal([]any{"not_override"}, ret[0].Labels)
	suite.Equal("not_override", ret[0].Comment)

	// insert no feedback
	err = suite.BatchInsertFeedback(ctx, nil, true, true, true)
	suite.NoError(err)

	// not insert users or items
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"a", "100", "200"}},
		{FeedbackKey: FeedbackKey{"a", "0", "200"}},
		{FeedbackKey: FeedbackKey{"a", "100", "8"}},
	}, false, false, false)
	suite.NoError(err)
	result, err := suite.GetUserItemFeedback(ctx, "100", "200")
	suite.NoError(err)
	suite.Empty(result)
	result, err = suite.GetUserItemFeedback(ctx, "0", "200")
	suite.NoError(err)
	suite.Empty(result)
	result, err = suite.GetUserItemFeedback(ctx, "100", "8")
	suite.NoError(err)
	suite.Empty(result)

	// insert valid feedback and invalid feedback at the same time
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"a", "0", "8"}},
		{FeedbackKey: FeedbackKey{"a", "100", "200"}},
	}, false, false, false)
	suite.NoError(err)

	// insert duplicate feedback
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 1, Timestamp: timestamp},
		{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 1, Timestamp: timestamp},
	}, true, true, true)
	suite.NoError(err)
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 1, Timestamp: timestamp},
	}, true, true, false)
	suite.NoError(err)
	// check duplicate feedback
	ret, err = suite.GetUserItemFeedback(ctx, "0", "0", "a")
	suite.NoError(err)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 2, Timestamp: timestamp, Updated: timestamp, Comment: ""}}, ret)
	// put duplicate feedback
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 1, Timestamp: timestamp},
	}, true, true, true)
	suite.NoError(err)
	// check duplicate feedback again
	ret, err = suite.GetUserItemFeedback(ctx, "0", "0", "a")
	suite.NoError(err)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{{FeedbackKey: FeedbackKey{"a", "0", "0"}, Value: 1, Timestamp: timestamp, Updated: timestamp, Comment: ""}}, ret)
}

func (suite *baseTestSuite) TestItems() {
	ctx := suite.T().Context()
	// Items
	items := []Item{
		{
			ItemId:     "0",
			IsHidden:   true,
			Categories: []string{"a"},
			Timestamp:  time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []any{"a"},
			Comment:    "comment 0",
		},
		{
			ItemId:     "2",
			Categories: []string{"b"},
			Timestamp:  time.Date(1997, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []any{"a"},
			Comment:    "comment 2",
		},
		{
			ItemId:     "4",
			IsHidden:   true,
			Categories: []string{"a"},
			Timestamp:  time.Date(1998, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []any{"a", "b"},
			Comment:    "comment 4",
		},
		{
			ItemId:     "6",
			Categories: []string{"b"},
			Timestamp:  time.Date(1999, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []any{"b"},
			Comment:    "comment 6",
		},
		{
			ItemId:     "8",
			IsHidden:   true,
			Categories: []string{"a"},
			Timestamp:  time.Date(2000, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []any{"b"},
			Comment:    "comment 8",
		},
	}
	// Insert item
	err := suite.BatchInsertItems(ctx, items)
	suite.NoError(err)
	// Count items
	suite.analyzeTables()
	count, err := suite.CountItems(ctx)
	suite.NoError(err)
	suite.Equal(5, count)
	// Get items
	totalItems := suite.getItems(ctx, 3)
	for i := range totalItems {
		suite.False(totalItems[i].UpdateAt.IsZero())
		totalItems[i].UpdateAt = time.Time{}
	}
	suite.Equal(items, totalItems)
	// Get item stream
	itemsFromStream := suite.getItemStream(ctx, 3)
	for i := range itemsFromStream {
		suite.False(itemsFromStream[i].UpdateAt.IsZero())
		itemsFromStream[i].UpdateAt = time.Time{}
	}
	suite.ElementsMatch(items, itemsFromStream)
	// Get item
	for _, item := range items {
		ret, err := suite.GetItem(ctx, item.ItemId)
		suite.NoError(err)
		suite.False(ret.UpdateAt.IsZero())
		ret.UpdateAt = time.Time{}
		suite.Equal(item, ret)
	}
	// batch get items
	batchItem, err := suite.BatchGetItems(ctx, []string{"2", "6"}, GetOptions{})
	suite.NoError(err)
	for i := range batchItem {
		suite.False(batchItem[i].UpdateAt.IsZero())
		batchItem[i].UpdateAt = time.Time{}
	}
	suite.Equal([]Item{items[1], items[3]}, batchItem)
	// Test GetLatestItems
	latestItems, err := suite.GetLatestItems(ctx, 3, nil, nil)
	suite.NoError(err)
	for i := range latestItems {
		suite.False(latestItems[i].UpdateAt.IsZero())
		latestItems[i].UpdateAt = time.Time{}
	}
	suite.Equal([]Item{items[3], items[1]}, latestItems)
	latestItemsWithCategory, err := suite.GetLatestItems(ctx, 3, []string{"b"}, nil)
	suite.NoError(err)
	for i := range latestItemsWithCategory {
		suite.False(latestItemsWithCategory[i].UpdateAt.IsZero())
		latestItemsWithCategory[i].UpdateAt = time.Time{}
	}
	suite.Equal([]Item{items[3], items[1]}, latestItemsWithCategory)
	// Test GetLatestItems with after time filter
	afterTime := time.Date(1998, 1, 1, 0, 0, 0, 0, time.UTC)
	latestItemsAfter, err := suite.GetLatestItems(ctx, 3, nil, &afterTime)
	suite.NoError(err)
	for i := range latestItemsAfter {
		suite.False(latestItemsAfter[i].UpdateAt.IsZero())
		latestItemsAfter[i].UpdateAt = time.Time{}
	}
	suite.Equal([]Item{items[3]}, latestItemsAfter) // only the newest item has timestamp > afterTime
	// Delete item
	err = suite.DeleteItem(ctx, "0")
	suite.NoError(err)
	_, err = suite.GetItem(ctx, "0")
	suite.Equal(codes.NotFound, status.Code(err))

	// test override
	item, err := suite.GetItem(ctx, "4")
	suite.NoError(err)
	previousUpdateAt := item.UpdateAt
	// MongoDB stores timestamps with millisecond precision.
	time.Sleep(time.Millisecond)
	err = suite.BatchInsertItems(ctx, []Item{{ItemId: "4", IsHidden: false, Categories: []string{"b"}, Labels: []string{"o"}, Comment: "override"}})
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	item, err = suite.GetItem(ctx, "4")
	suite.NoError(err)
	suite.Greater(item.UpdateAt, previousUpdateAt, "UpdateAt should increase after overwriting an item")
	suite.False(item.IsHidden)
	suite.Equal([]string{"b"}, item.Categories)
	suite.Equal([]any{"o"}, item.Labels)
	suite.Equal("override", item.Comment)

	// test modify
	item, err = suite.GetItem(ctx, "2")
	suite.NoError(err)
	previousUpdateAt = item.UpdateAt
	time.Sleep(time.Millisecond)
	timestamp := time.Date(2000, 1, 1, 1, 1, 1, 0, time.UTC)
	err = suite.ModifyItem(ctx, "2", ItemPatch{IsHidden: new(true)}, false)
	suite.NoError(err)
	err = suite.ModifyItem(ctx, "2", ItemPatch{Categories: []string{"a"}}, false)
	suite.NoError(err)
	err = suite.ModifyItem(ctx, "2", ItemPatch{Comment: new("modify")}, false)
	suite.NoError(err)
	err = suite.ModifyItem(ctx, "2", ItemPatch{Labels: []string{"a", "b", "c"}}, false)
	suite.NoError(err)
	err = suite.ModifyItem(ctx, "2", ItemPatch{Timestamp: &timestamp}, false)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	item, err = suite.GetItem(ctx, "2")
	suite.NoError(err)
	suite.Greater(item.UpdateAt, previousUpdateAt, "UpdateAt should increase after modifying an item")
	suite.True(item.IsHidden)
	suite.Equal([]string{"a"}, item.Categories)
	suite.Equal("modify", item.Comment)
	suite.Equal([]any{"a", "b", "c"}, item.Labels)
	suite.Equal(timestamp, item.Timestamp)

	// test insert empty
	err = suite.BatchInsertItems(ctx, nil)
	suite.NoError(err)
	// test get empty
	items, err = suite.BatchGetItems(ctx, nil, GetOptions{})
	suite.NoError(err)
	suite.Empty(items)

	// test insert duplicate items
	err = suite.BatchInsertItems(ctx, []Item{{ItemId: "1"}, {ItemId: "1"}})
	suite.NoError(err)
}

func (suite *baseTestSuite) TestBatchGetItems() {
	ctx := suite.T().Context()

	// Insert test items
	items := []Item{
		{ItemId: "1", IsHidden: false, Categories: []string{"a"}, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)},
		{ItemId: "2", IsHidden: false, Categories: []string{"b"}, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)},
		{ItemId: "3", IsHidden: true, Categories: []string{"c"}, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)},
		{ItemId: "4", IsHidden: false, Categories: []string{"a", "b"}, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)},
	}
	err := suite.BatchInsertItems(ctx, items)
	suite.NoError(err)

	// Test basic batch get
	gotItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3"}, GetOptions{})
	suite.NoError(err)
	suite.Len(gotItems, 3)

	// Test batch get with empty list
	emptyItems, err := suite.BatchGetItems(ctx, []string{}, GetOptions{})
	suite.NoError(err)
	suite.Empty(emptyItems)

	// Test batch get with non-existent items
	nonExistent, err := suite.BatchGetItems(ctx, []string{"999", "1000"}, GetOptions{})
	suite.NoError(err)
	suite.Empty(nonExistent)

	// Test batch get with category filter (AND logic - must contain all specified categories)
	categoryItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3", "4"}, GetOptions{Categories: []string{"a"}})
	suite.NoError(err)
	suite.Len(categoryItems, 2) // items 1 and 4 have category "a"

	// Test batch get with multiple category filter (AND logic - must contain both "a" AND "b")
	multiCategoryItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3", "4"}, GetOptions{Categories: []string{"a", "b"}})
	suite.NoError(err)
	suite.Len(multiCategoryItems, 1) // only item 4 has both "a" and "b"

	// Test batch get with category filter that matches nothing
	noMatchItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3"}, GetOptions{Categories: []string{"z"}})
	suite.NoError(err)
	suite.Empty(noMatchItems)

	// Test batch get with SkipHidden filter
	visibleItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3"}, GetOptions{SkipHidden: true})
	suite.NoError(err)
	suite.Len(visibleItems, 2) // items 1 and 2 are not hidden, item 3 is hidden

	// Test batch get with both category and SkipHidden filter
	visibleCategoryItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3", "4"}, GetOptions{Categories: []string{"a"}, SkipHidden: true})
	suite.NoError(err)
	suite.Len(visibleCategoryItems, 2) // items 1 and 4 have category "a", both are not hidden

	// Test batch get with ReturnId filter
	idOnlyItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3"}, GetOptions{ReturnId: true})
	suite.NoError(err)
	suite.Len(idOnlyItems, 3)
	for _, item := range idOnlyItems {
		suite.NotEmpty(item.ItemId)
		suite.Empty(item.Categories) // other fields should be empty
	}

	// Test batch get with After time filter (cutoff at item timestamp)
	afterTime := time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC)
	afterItems, err := suite.BatchGetItems(ctx, []string{"1", "2", "3", "4"}, GetOptions{After: &afterTime})
	suite.NoError(err)
	suite.Len(afterItems, 0) // all items have timestamp exactly at 1996-03-15, so none are strictly after

	// Test batch get with After time filter (cutoff before item timestamps)
	cutoffBeforeItems := time.Date(1996, 3, 14, 0, 0, 0, 0, time.UTC)
	itemsAfterCutoff, err := suite.BatchGetItems(ctx, []string{"1", "2", "3", "4"}, GetOptions{After: &cutoffBeforeItems})
	suite.NoError(err)
	suite.Len(itemsAfterCutoff, 4) // all requested items have timestamp after 1996-03-14
}

func (suite *baseTestSuite) TestDeleteUser() {
	ctx := suite.T().Context()
	// Insert ret
	feedback := []Feedback{
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "a", "0"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "a", "2"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "a", "4"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "a", "6"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "a", "8"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
	}
	err := suite.BatchInsertFeedback(ctx, feedback, true, true, true)
	suite.NoError(err)
	// Delete user
	err = suite.DeleteUser(ctx, "a")
	suite.NoError(err)
	_, err = suite.GetUser(ctx, "a")
	suite.NotNil(err, "failed to delete user")
	ret, err := suite.GetUserFeedback(ctx, "a", nil, new(time.Now()), expression.MustParseFeedbackTypeExpression(positiveFeedbackType))
	suite.NoError(err)
	suite.Equal(0, len(ret))
	_, ret, err = suite.GetFeedback(ctx, "", 100, nil, new(time.Now()), positiveFeedbackType)
	suite.NoError(err)
	suite.Empty(ret)
}

func (suite *baseTestSuite) TestDeleteItem() {
	ctx := suite.T().Context()
	// Insert ret
	feedbacks := []Feedback{
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "0", "b"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "1", "b"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "2", "b"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "3", "b"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{positiveFeedbackType, "4", "b"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
	}
	err := suite.BatchInsertFeedback(ctx, feedbacks, true, true, true)
	suite.NoError(err)
	// Delete item
	err = suite.DeleteItem(ctx, "b")
	suite.NoError(err)
	_, err = suite.GetItem(ctx, "b")
	suite.Error(err, "failed to delete item")
	ret, err := suite.GetItemFeedback(ctx, "b", positiveFeedbackType)
	suite.NoError(err)
	suite.Equal(0, len(ret))
	_, ret, err = suite.GetFeedback(ctx, "", 100, nil, new(time.Now()), positiveFeedbackType)
	suite.NoError(err)
	suite.Empty(ret)
}

func (suite *baseTestSuite) TestDeleteFeedback() {
	ctx := suite.T().Context()
	feedbacks := []Feedback{
		{FeedbackKey: FeedbackKey{"type1", "2", "3"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type2", "2", "3"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type3", "2", "3"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type1", "2", "4"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type1", "1", "3"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
	}
	err := suite.BatchInsertFeedback(ctx, feedbacks, true, true, true)
	suite.NoError(err)
	// set Updated for comparison
	for i := range feedbacks {
		feedbacks[i].Updated = feedbacks[i].Timestamp
	}
	// get user-item feedback
	ret, err := suite.GetUserItemFeedback(ctx, "2", "3")
	suite.NoError(err)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.ElementsMatch([]Feedback{feedbacks[0], feedbacks[1], feedbacks[2]}, ret)
	feedbackType2 := "type2"
	ret, err = suite.GetUserItemFeedback(ctx, "2", "3", feedbackType2)
	suite.NoError(err)
	for i := range ret {
		suite.NotZero(ret[i].CreatedAt)
		ret[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{feedbacks[1]}, ret)
	// delete user-item feedback
	deleteCount, err := suite.DeleteUserItemFeedback(ctx, "2", "3")
	suite.NoError(err)
	suite.Equal(3, deleteCount)
	err = suite.Optimize()
	suite.NoError(err)
	ret, err = suite.GetUserItemFeedback(ctx, "2", "3")
	suite.NoError(err)
	suite.Empty(ret)
	feedbackType1 := "type1"
	deleteCount, err = suite.DeleteUserItemFeedback(ctx, "1", "3", feedbackType1)
	suite.NoError(err)
	suite.Equal(1, deleteCount)
	ret, err = suite.GetUserItemFeedback(ctx, "1", "3", feedbackType2)
	suite.NoError(err)
	suite.Empty(ret)
}

func (suite *baseTestSuite) TestTimeLimit() {
	ctx := suite.T().Context()
	// insert items
	items := []Item{
		{
			ItemId:    "0",
			Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []any{"a"},
			Comment:   "comment 0",
		},
		{
			ItemId:    "2",
			Timestamp: time.Date(1997, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []any{"a"},
			Comment:   "comment 2",
		},
		{
			ItemId:    "4",
			Timestamp: time.Date(1998, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []any{"a", "b"},
			Comment:   "comment 4",
		},
		{
			ItemId:    "6",
			Timestamp: time.Date(1999, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []any{"b"},
			Comment:   "comment 6",
		},
		{
			ItemId:    "8",
			Timestamp: time.Date(2000, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []any{"b"},
			Comment:   "comment 8",
		},
	}
	err := suite.BatchInsertItems(ctx, items)
	suite.NoError(err)
	timeLimit := time.Date(1998, 1, 1, 0, 0, 0, 0, time.UTC)
	_, ret, err := suite.GetItems(ctx, "", 100, &timeLimit)
	suite.NoError(err)
	for i := range ret {
		suite.False(ret[i].UpdateAt.IsZero())
		ret[i].UpdateAt = time.Time{}
	}
	suite.Equal([]Item{items[2], items[3], items[4]}, ret)

	// insert feedback
	feedbacks := []Feedback{
		{FeedbackKey: FeedbackKey{"type1", "2", "3"}, Value: 0, Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type2", "2", "3"}, Value: 0, Timestamp: time.Date(1997, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type3", "2", "3"}, Value: 0, Timestamp: time.Date(1998, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type1", "2", "4"}, Value: 0, Timestamp: time.Date(1999, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
		{FeedbackKey: FeedbackKey{"type1", "1", "3"}, Value: 0, Timestamp: time.Date(2000, 3, 15, 0, 0, 0, 0, time.UTC), Comment: "comment"},
	}
	err = suite.BatchInsertFeedback(ctx, feedbacks, true, true, true)
	suite.NoError(err)
	// set Updated for comparison
	for i := range feedbacks {
		feedbacks[i].Updated = feedbacks[i].Timestamp
	}
	_, retFeedback, err := suite.GetFeedback(ctx, "", 100, &timeLimit, new(time.Now()))
	suite.NoError(err)
	for i := range retFeedback {
		suite.NotZero(retFeedback[i].CreatedAt)
		retFeedback[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{feedbacks[4], feedbacks[3], feedbacks[2]}, retFeedback)
	typeFilter := "type1"
	_, retFeedback, err = suite.GetFeedback(ctx, "", 100, &timeLimit, new(time.Now()), typeFilter)
	suite.NoError(err)
	for i := range retFeedback {
		suite.NotZero(retFeedback[i].CreatedAt)
		retFeedback[i].CreatedAt = time.Time{}
	}
	suite.Equal([]Feedback{feedbacks[4], feedbacks[3]}, retFeedback)

	// get user feedback with time limit
	for i := 0; i < 100; i++ {
		err := suite.BatchInsertFeedback(ctx, []Feedback{{
			FeedbackKey: FeedbackKey{"type", "user_2", "item_" + strconv.Itoa(i)},
			Timestamp:   time.Now(),
			Updated:     time.Now(),
		}}, true, true, true)
		suite.Require().NoError(err)
		feedback, err := suite.GetUserFeedback(ctx, "user_2", nil, new(time.Now()), expression.MustParseFeedbackTypeExpression("type"))
		suite.Require().NoError(err)
		suite.Require().Equal(i+1, len(feedback))
	}
}

func (suite *baseTestSuite) TestTimezone() {
	ctx := suite.T().Context()
	loc, err := time.LoadLocation("Asia/Tokyo")
	suite.NoError(err)
	// insert feedbacks
	err = suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"read", "1", "1"}, Timestamp: time.Now().Add(-time.Second).In(loc)},
		{FeedbackKey: FeedbackKey{"read", "1", "2"}, Timestamp: time.Now().Add(-time.Second).In(loc)},
		{FeedbackKey: FeedbackKey{"read", "2", "2"}, Timestamp: time.Now().Add(-time.Second).In(loc)},
		{FeedbackKey: FeedbackKey{"like", "1", "1"}, Timestamp: time.Now().Add(time.Hour).In(loc)},
		{FeedbackKey: FeedbackKey{"like", "1", "2"}, Timestamp: time.Now().Add(time.Hour).In(loc)},
		{FeedbackKey: FeedbackKey{"like", "2", "2"}, Timestamp: time.Now().Add(time.Hour).In(loc)},
	}, true, true, true)
	suite.NoError(err)
	// get feedback stream
	feedback := suite.getFeedback(ctx, 10, nil, new(time.Now()))
	suite.Equal(3, len(feedback))
	// get feedback
	_, feedback, err = suite.GetFeedback(ctx, "", 10, nil, new(time.Now()))
	suite.NoError(err)
	suite.Equal(3, len(feedback))
	// get user feedback
	feedback, err = suite.GetUserFeedback(ctx, "1", nil, new(time.Now()))
	suite.NoError(err)
	suite.Equal(2, len(feedback))
	// get item feedback
	feedback, err = suite.GetItemFeedback(ctx, "2") // no future feedback by default
	suite.NoError(err)
	suite.Equal(2, len(feedback))
	// get user item feedback
	feedback, err = suite.GetUserItemFeedback(ctx, "1", "1") // return future feedback by default
	suite.NoError(err)
	suite.Equal(2, len(feedback))

	// insert items
	now := time.Now().In(loc)
	err = suite.BatchInsertItems(ctx, []Item{{ItemId: "100", Timestamp: now}, {ItemId: "200"}})
	suite.NoError(err)
	err = suite.ModifyItem(ctx, "200", ItemPatch{Timestamp: &now}, false)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)
	switch database := suite.Database.(type) {
	case *SQLDatabase:
		switch suite.Database.(*SQLDatabase).driver {
		case Postgres:
			item, err := suite.GetItem(ctx, "100")
			suite.NoError(err)
			suite.Equal(now.Round(time.Microsecond).In(time.UTC), item.Timestamp)
			item, err = suite.GetItem(ctx, "200")
			suite.NoError(err)
			suite.Equal(now.Round(time.Microsecond).In(time.UTC), item.Timestamp)
		case SQLite:
			item, err := suite.GetItem(ctx, "100")
			suite.NoError(err)
			suite.Equal(now.In(time.UTC), item.Timestamp.In(time.UTC))
			item, err = suite.GetItem(ctx, "200")
			suite.NoError(err)
			suite.Equal(now.In(time.UTC), item.Timestamp.In(time.UTC))
		default:
			suite.T().Skipf("unknown sql database: %v", database.driver)
		}
	case *MongoDB:
		item, err := suite.GetItem(ctx, "100")
		suite.NoError(err)
		suite.Equal(now.Truncate(time.Millisecond).In(time.UTC), item.Timestamp)
		item, err = suite.GetItem(ctx, "200")
		suite.NoError(err)
		suite.Equal(now.Truncate(time.Millisecond).In(time.UTC), item.Timestamp)
	default:
		suite.T().Skipf("unknown database: %v", reflect.TypeOf(suite.Database))
	}
}

func (suite *baseTestSuite) TestCollation() {
	ctx := suite.T().Context()
	err := suite.BatchInsertFeedback(ctx, []Feedback{
		{FeedbackKey: FeedbackKey{"type", "user", "A"}},
		{FeedbackKey: FeedbackKey{"type", "user", "a"}},
		{FeedbackKey: FeedbackKey{"type", "user", "B"}},
		{FeedbackKey: FeedbackKey{"type", "user", "b"}},
	}, true, true, true)
	suite.NoError(err)
	feedbacks := suite.getFeedbackStream(ctx, 10, WithBeginItemId("a"), WithEndItemId("B"))
	suite.Empty(feedbacks)
}

func (suite *baseTestSuite) TestSearch() {
	ctx := suite.T().Context()
	err := suite.Reconcile(config.SearchConfig{Columns: []string{
		"item.ItemId",
		"item.Categories",
		"item.Labels.brand",
		"item.Comment",
	}})
	suite.NoError(err)

	items := []Item{
		{
			ItemId:     "running-shoes",
			Categories: []string{"sports", "shoes"},
			Labels: map[string]any{
				"brand": "acme",
			},
			Comment: "Lightweight running shoes for marathon training",
		},
		{
			ItemId:     "trail-watch",
			Categories: []string{"sports", "electronics"},
			Labels: map[string]any{
				"brand": "chrono",
			},
			Comment: "GPS watch for trail running and hiking",
		},
		{
			ItemId:     "coffee-grinder",
			Categories: []string{"kitchen"},
			Labels: map[string]any{
				"brand": "acme",
			},
			Comment: "Burr grinder for espresso and pour over coffee",
		},
		{
			ItemId:     "office-chair",
			Categories: []string{"office"},
			Labels: map[string]any{
				"brand": "ergon",
			},
			Comment: "Ergonomic chair with lumbar support",
		},
		{
			ItemId:     "gorse-io:gorse",
			Categories: []string{"repository"},
			Labels: map[string]any{
				"brand": "gorse",
			},
			Comment: "Open source recommender system",
		},
	}
	err = suite.BatchInsertItems(ctx, items)
	suite.NoError(err)
	err = suite.Optimize()
	suite.NoError(err)

	searchItemIDs := func(query string, n int) []string {
		result, err := suite.SearchItems(ctx, query, n)
		suite.NoError(err)
		return lo.Map(result, func(item ScoredItem, _ int) string {
			return item.ItemId
		})
	}

	suite.ElementsMatch([]string{"gorse-io:gorse"}, searchItemIDs("gorse-io:gorse", 10))
	suite.ElementsMatch([]string{"running-shoes", "trail-watch"}, searchItemIDs("running", 10))
	suite.ElementsMatch([]string{"coffee-grinder"}, searchItemIDs("coffee", 10))
	suite.ElementsMatch([]string{"running-shoes", "trail-watch", "coffee-grinder"}, searchItemIDs("running coffee", 10))
	suite.ElementsMatch([]string{"trail-watch"}, searchItemIDs("electronics", 10))
	suite.ElementsMatch([]string{"running-shoes", "coffee-grinder"}, searchItemIDs("acme", 10))
	suite.Len(searchItemIDs("running", 1), 1)
	result, err := suite.SearchItems(ctx, "coffee", 10)
	suite.NoError(err)
	for _, item := range result {
		suite.NotZero(item.Score)
	}
}

func (suite *baseTestSuite) TestPurge() {
	ctx := suite.T().Context()
	// insert data
	err := suite.BatchInsertFeedback(ctx, lo.Map(lo.Range(100), func(t int, i int) Feedback {
		return Feedback{
			FeedbackType: "click",
			UserId:       strconv.Itoa(t),
			ItemId:       strconv.Itoa(t)}
	}), true, true, true)
	suite.NoError(err)
	_, users, err := suite.GetUsers(ctx, "", 100)
	suite.NoError(err)
	suite.Equal(100, len(users))
	_, items, err := suite.GetItems(ctx, "", 100, nil)
	suite.NoError(err)
	suite.Equal(100, len(items))
	_, feedbacks, err := suite.GetFeedback(ctx, "", 100, nil, new(time.Now()))
	suite.NoError(err)
	suite.Equal(100, len(feedbacks))
	// purge data
	err = suite.Purge()
	suite.NoError(err)
	_, users, err = suite.GetUsers(ctx, "", 100)
	suite.NoError(err)
	suite.Empty(users)
	_, items, err = suite.GetItems(ctx, "", 100, nil)
	suite.NoError(err)
	suite.Empty(items)
	_, feedbacks, err = suite.GetFeedback(ctx, "", 100, nil, new(time.Now()))
	suite.NoError(err)
	suite.Empty(feedbacks)
	// purge empty database
	err = suite.Purge()
	suite.NoError(err)
}

func (suite *baseTestSuite) TestPatchLabels() {
	t := suite.T()
	ctx := t.Context()
	original := map[string]any{"keep": "old"}
	require.NoError(t, suite.BatchInsertUsers(ctx, []User{{UserId: "id", Labels: original, Comment: "user comment"}}))
	require.NoError(t, suite.BatchInsertItems(ctx, []Item{{ItemId: "id", Labels: original, IsHidden: true, Categories: []string{"category"}, Timestamp: time.Unix(100, 0).UTC(), Comment: "item comment"}}))
	beforeUser, err := suite.GetUser(ctx, "id")
	require.NoError(t, err)
	beforeItem, err := suite.GetItem(ctx, "id")
	require.NoError(t, err)

	// Invalid JSON should return an error.
	userPatch := UserPatch{Labels: true, Comment: new("A")}
	itemPatch := ItemPatch{Labels: true, Comment: new("B")}
	require.Error(t, suite.ModifyUser(ctx, "id", userPatch, true))
	require.Error(t, suite.ModifyItem(ctx, "id", itemPatch, true))
	user, err := suite.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, beforeUser, user)
	item, err := suite.GetItem(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, beforeItem, item)

	// Merge new labels into existing ones.
	delta := map[string]any{"x": "value"}
	userPatch.Labels, itemPatch.Labels = delta, delta
	require.NoError(t, suite.ModifyUser(ctx, "id", userPatch, true))
	require.NoError(t, suite.ModifyItem(ctx, "id", itemPatch, true))
	user, err = suite.GetUser(ctx, "id")
	require.NoError(t, err)
	item, err = suite.GetItem(ctx, "id")
	require.NoError(t, err)
	want := map[string]any{"keep": "old", "x": "value"}
	require.Equal(t, want, user.Labels)
	require.Equal(t, want, item.Labels)
	require.Equal(t, "A", user.Comment)
	require.Equal(t, "B", item.Comment)

	// Omitted labels preserve the value while another field changes.
	require.NoError(t, suite.ModifyUser(ctx, "id", UserPatch{Comment: &beforeUser.Comment}, true))
	require.NoError(t, suite.ModifyItem(ctx, "id", ItemPatch{Comment: &beforeItem.Comment}, true))
	user, err = suite.GetUser(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, want, user.Labels)
	require.Equal(t, beforeUser.Comment, user.Comment)
	item, err = suite.GetItem(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, want, item.Labels)
	require.Equal(t, beforeItem.Comment, item.Comment)
}

func TestSortFeedbacks(t *testing.T) {
	feedback := []Feedback{
		{FeedbackKey: FeedbackKey{"star", "1", "1"}, Timestamp: time.Date(2000, 10, 1, 0, 0, 0, 0, time.UTC)},
		{FeedbackKey: FeedbackKey{"like", "1", "1"}, Timestamp: time.Date(2001, 10, 1, 0, 0, 0, 0, time.UTC)},
		{FeedbackKey: FeedbackKey{"read", "1", "1"}, Timestamp: time.Date(2002, 10, 1, 0, 0, 0, 0, time.UTC)},
	}
	SortFeedbacks(feedback)
	assert.Equal(t, []Feedback{
		{FeedbackKey: FeedbackKey{"read", "1", "1"}, Timestamp: time.Date(2002, 10, 1, 0, 0, 0, 0, time.UTC)},
		{FeedbackKey: FeedbackKey{"like", "1", "1"}, Timestamp: time.Date(2001, 10, 1, 0, 0, 0, 0, time.UTC)},
		{FeedbackKey: FeedbackKey{"star", "1", "1"}, Timestamp: time.Date(2000, 10, 1, 0, 0, 0, 0, time.UTC)},
	}, feedback)
}

func TestValidateLabels(t *testing.T) {
	assert.NoError(t, ValidateLabels(nil))
	assert.NoError(t, ValidateLabels(1.0))
	assert.NoError(t, ValidateLabels("label"))
	assert.NoError(t, ValidateLabels([]any{1.0, 2.0, 3.0}))
	assert.NoError(t, ValidateLabels([]any{"1", "2", "3"}))
	assert.NoError(t, ValidateLabels(map[string]any{"city": 1.0, "tags": []any{1.0, 2.0, 3.0}}))
	assert.NoError(t, ValidateLabels(map[string]any{"city": "wenzhou", "tags": []any{"1", "2", "3"}}))
	assert.NoError(t, ValidateLabels(map[string]any{"address": map[string]any{"province": 1.0, "city": 2.0}}))
	assert.NoError(t, ValidateLabels(map[string]any{"address": map[string]any{"province": "zhejiang", "city": "wenzhou"}}))

	assert.Error(t, ValidateLabels(map[string]any{"price": 100.0, "tags": []any{1.0, "2", "3"}}))
	assert.Error(t, ValidateLabels(map[string]any{"city": "wenzhou", "tags": []any{"1", 2.0, "3"}}))
	assert.Error(t, ValidateLabels(map[string]any{"city": "wenzhou", "tags": []any{"1", "2", 3.0}}))
}

func benchmarkCountItems(b *testing.B, db Database) {
	ctx := b.Context()
	// Insert 10,000 items
	items := make([]Item, 100000)
	for i := range items {
		items[i] = Item{ItemId: strconv.Itoa(i)}
	}
	err := db.BatchInsertItems(ctx, items)
	require.NoError(b, err)
	// Benchmark count items
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := db.CountItems(ctx)
		require.NoError(b, err)
		require.Equal(b, 100000, n)
	}
}

func TestMergeLabels(t *testing.T) {
	// Merge nested fields, delete null-valued keys, and replace arrays.
	const original = `{"nested":{"drop":"x","keep":"y"},"tags":["old"]}`
	current := []byte(original)
	doc := `{"nested":{"drop":null,"id":42},"tags":["new"]}`
	got, err := MergeLabels(current, json.RawMessage(doc))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"nested": map[string]any{"id": 42.0, "keep": "y"}, "tags": []any{"new"}}, got)
	require.Equal(t, original, string(current))

	// With empty input bytes, return the patch as supplied.
	delta := json.RawMessage(`{"drop":null}`)
	got, err = MergeLabels(nil, delta)
	require.NoError(t, err)
	require.Equal(t, delta, got)

	// A top-level null patch clears the labels.
	got, err = MergeLabels([]byte(`"value"`), json.RawMessage(`null`))
	require.NoError(t, err)
	require.Nil(t, got)
}

func (suite *baseTestSuite) TestInvalidCursor() {
	ctx := suite.T().Context()
	_, _, err := suite.GetItems(ctx, "!!!", 1, nil)
	suite.Equal(codes.InvalidArgument, status.Code(err))
	_, _, err = suite.GetUsers(ctx, "!!!", 1)
	suite.Equal(codes.InvalidArgument, status.Code(err))
	_, _, err = suite.GetFeedback(ctx, "!!!", 1, nil, nil)
	suite.Equal(codes.InvalidArgument, status.Code(err))
}
