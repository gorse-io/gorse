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
package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/emicklei/go-restful/v3"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/storage"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/samber/lo/mutable"
	"github.com/steinfletcher/apitest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

const apiKey = "test_api_key"

type ServerTestSuite struct {
	suite.Suite
	RestServer
	handler *restful.Container
}

func (suite *ServerTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	// create mock redis server
	var err error
	// open database
	suite.Config = config.GetDefaultConfig()
	suite.DataClient, err = data.Open(fmt.Sprintf("sqlite://%s/data.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.CacheClient, err = cache.Open(fmt.Sprintf("sqlite://%s/cache.db", suite.T().TempDir()), "")
	suite.NoError(err)
	suite.VectorClient, err = vectors.Open(fmt.Sprintf("xvec://%s/vectors", suite.T().TempDir()), "")
	suite.NoError(err)
	// init database
	err = suite.DataClient.Init()
	suite.NoError(err)
	err = suite.CacheClient.Init()
	suite.NoError(err)
	err = suite.VectorClient.Init()
	suite.NoError(err)

	suite.WebService = new(restful.WebService)
	suite.CreateWebService()
	// create handler
	suite.handler = restful.NewContainer()
	suite.handler.Add(suite.WebService)
}

func (suite *ServerTestSuite) TearDownSuite() {
	err := suite.DataClient.Close()
	suite.NoError(err)
	err = suite.CacheClient.Close()
	suite.NoError(err)
	err = suite.VectorClient.Close()
	suite.NoError(err)
}

func (suite *ServerTestSuite) SetupTest() {
	log.SetTestLogger(suite.T())
	err := suite.DataClient.Purge()
	suite.NoError(err)
	err = suite.CacheClient.Purge()
	suite.NoError(err)
	err = vectors.Purge(suite.T().Context(), suite.VectorClient)
	suite.NoError(err)
	// configuration
	suite.Config = config.GetDefaultConfig()
	suite.Config.Server.APIKey = apiKey
	suite.Config.Recommend.Collaborative.Type = "mf"
	suite.Config.Recommend.Ranker.Type = "fm"
	suite.Config.Recommend.Fallback.Recommenders = []string{"latest"}
}

func (suite *ServerTestSuite) marshal(v any) string {
	s, err := json.Marshal(v)
	suite.NoError(err)
	return string(s)
}

func (suite *ServerTestSuite) TestPatchUserLabels() {
	ctx := suite.T().Context()
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{
			"UserId":  "label-test",
			"Labels":  map[string]string{"keep": "ok", "old": "remove"},
			"Comment": "unchanged",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	user, err := suite.DataClient.GetUser(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"keep": "ok", "old": "remove"}, user.Labels)
	suite.Equal("unchanged", user.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{
			"Labels":  map[string]any{"old": nil, "tags": []string{"one"}},
			"Comment": "updated",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	user, err = suite.DataClient.GetUser(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"keep": "ok", "tags": []any{"one"}}, user.Labels)
	suite.Equal("updated", user.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON([]map[string]string{{"op": "remove", "path": "/Labels/keep"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": true}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	user, err = suite.DataClient.GetUser(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"keep": "ok", "tags": []any{"one"}}, user.Labels)
	suite.Equal("updated", user.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test-missing").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]any{}}).
		Expect(suite.T()).
		Status(http.StatusNotFound).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"replacement": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	user, err = suite.DataClient.GetUser(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"replacement": "yes"}, user.Labels)
	suite.Equal("updated", user.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "false").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"second": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	user, err = suite.DataClient.GetUser(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"second": "yes"}, user.Labels)
	suite.Equal("updated", user.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "invalid").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/label-test").
		Query("mergeLabels", "true").
		Query("mergeLabels", "false").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()
}

func (suite *ServerTestSuite) TestPatchItemLabels() {
	ctx := suite.T().Context()
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{
			"ItemId":  "label-test",
			"Labels":  map[string]string{"keep": "ok", "old": "remove"},
			"Comment": "unchanged",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{
			"Labels":  map[string]any{"old": nil, "tags": []string{"one"}},
			"Comment": "updated",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	item, err := suite.DataClient.GetItem(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"keep": "ok", "tags": []any{"one"}}, item.Labels)
	suite.Equal("updated", item.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON([]map[string]string{{"op": "remove", "path": "/Labels/keep"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": true}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	item, err = suite.DataClient.GetItem(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"keep": "ok", "tags": []any{"one"}}, item.Labels)
	suite.Equal("updated", item.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test-missing").
		Query("mergeLabels", "true").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]any{}}).
		Expect(suite.T()).
		Status(http.StatusNotFound).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"replacement": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	item, err = suite.DataClient.GetItem(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"replacement": "yes"}, item.Labels)
	suite.Equal("updated", item.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "false").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"second": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	item, err = suite.DataClient.GetItem(ctx, "label-test")
	suite.Require().NoError(err)
	suite.Equal(map[string]any{"second": "yes"}, item.Labels)
	suite.Equal("updated", item.Comment)

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "invalid").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()

	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/label-test").
		Query("mergeLabels", "true").
		Query("mergeLabels", "false").
		Header("X-API-Key", apiKey).
		JSON(map[string]any{"Labels": map[string]string{"unexpected": "yes"}}).
		Expect(suite.T()).
		Status(http.StatusBadRequest).
		End()
}

func (suite *ServerTestSuite) TestRequestEvent() {
	type requestEvent struct {
		timestamp time.Time
		fields    map[string]any
	}
	requests := make(chan requestEvent, 1)
	ctx := suite.T().Context()
	log.SetEventHandler(func(name string, timestamp time.Time, fields map[string]any) {
		if name != "request" {
			return
		}
		select {
		case requests <- requestEvent{timestamp: timestamp, fields: fields}:
		case <-ctx.Done():
		}
	})
	suite.T().Cleanup(func() { log.SetEventHandler(nil) })

	body := suite.marshal(data.User{UserId: "emit-request"})
	const responseBody = `{"RowAffected":1}`
	before := time.Now()
	result := apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(body).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(responseBody).
		End()
	after := time.Now()
	responseBytes, err := io.ReadAll(result.Response.Body)
	suite.Require().NoError(err)

	requestID := result.Response.Header.Get("X-Request-ID")
	suite.Require().NotEmpty(requestID)
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-requests:
			req := event.fields
			if req["request_id"] != requestID {
				continue
			}
			suite.Equal(requestID, req["request_id"])
			suite.EqualValues(len(body), req["request_bytes"])
			suite.Equal(http.MethodPost, req["method"])
			suite.Equal("/api/user", req["route"])
			suite.EqualValues(http.StatusOK, req["status_code"])
			suite.Positive(req["response_time"])
			suite.EqualValues(len(responseBytes), req["response_bytes"])
			suite.NotContains(req, "timestamp")
			suite.False(event.timestamp.Before(before))
			suite.False(event.timestamp.After(after))
			suite.Empty(req["remote_addr"])
			return
		case <-timer.C:
			suite.Fail("request event was not emitted")
			return
		}
	}
}

func (suite *ServerTestSuite) TestUsers() {
	t := suite.T()
	users := []data.User{
		{UserId: "0"},
		{UserId: "1"},
		{UserId: "2"},
		{UserId: "3"},
		{UserId: "4"},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(users[0]).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected":1}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/user/0").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(users[0])).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/users").
		Header("X-API-Key", apiKey).
		JSON(users[1:]).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected":4}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/users").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"cursor": "",
			"n":      "100",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(UserIterator{
			Cursor: "",
			Users:  users,
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Delete("/api/user/0").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/user/0").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusNotFound).
		End()
	// test modify
	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/1").
		Header("X-API-Key", apiKey).
		JSON(data.UserPatch{Labels: []string{"a", "b", "c"}, Comment: new("modified")}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/user/1").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(data.User{
			UserId:  "1",
			Comment: "modified",
			Labels:  []string{"a", "b", "c"},
		})).
		End()

	// malicious labels
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(data.User{UserId: "malicious", Labels: []any{"price", 100}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/users").
		Header("X-API-Key", apiKey).
		JSON([]data.User{{UserId: "malicious", Labels: []any{"price", 100}}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/malicious").
		Header("X-API-Key", apiKey).
		JSON(data.UserPatch{Labels: []any{"price", 100}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
}

func (suite *ServerTestSuite) TestItems() {
	t := suite.T()
	// Items
	items := []data.Item{
		{
			ItemId:    "0",
			IsHidden:  true,
			Timestamp: time.Date(1996, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []string{"a"},
			Comment:   "comment_0",
		},
		{
			ItemId:     "2",
			Categories: []string{"*"},
			Timestamp:  time.Date(1997, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []string{"a"},
			Comment:    "comment_2",
		},
		{
			ItemId:    "4",
			IsHidden:  true,
			Timestamp: time.Date(1998, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []string{"a", "b"},
			Comment:   "comment_4",
		},
		{
			ItemId:     "6",
			Categories: []string{"*"},
			Timestamp:  time.Date(1999, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:     []string{"b"},
			Comment:    "comment_6",
		},
		{
			ItemId:    "8",
			IsHidden:  true,
			Timestamp: time.Date(2000, 3, 15, 0, 0, 0, 0, time.UTC),
			Labels:    []string{"b"},
			Comment:   "comment_8",
		},
	}
	// insert items
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(items[0]).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	// batch insert items
	apitest.New().
		Handler(suite.handler).
		Post("/api/items").
		Header("X-API-Key", apiKey).
		JSON(items[1:]).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 4}`).
		End()
	// get items
	apitest.New().
		Handler(suite.handler).
		Get("/api/items").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"cursor": "",
			"n":      "100",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(ItemIterator{
			Cursor: "",
			Items:  items,
		})).
		End()
	// get latest items
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[3].ItemId, Score: float64(items[3].Timestamp.Unix())},
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":      "3",
			"offset": "1",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[3].ItemId, Score: float64(items[3].Timestamp.Unix())},
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()
	err := suite.DataClient.BatchInsertFeedback(suite.T().Context(), []data.Feedback{{
		FeedbackType: "read", UserId: "0", ItemId: "6",
		Timestamp: time.Now().Truncate(time.Hour),
	}}, true, true, true)
	suite.NoError(err)
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":       "3",
			"user-id": "0",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()

	// delete item
	apitest.New().
		Handler(suite.handler).
		Delete("/api/item/6").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	// get item
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/6").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusNotFound).
		End()
	// get latest items
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: items[1].ItemId, Score: float64(items[1].Timestamp.Unix())},
		})).
		End()

	// test modify
	timestamp := time.Date(2010, 1, 1, 1, 1, 1, 0, time.UTC)
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/2").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{
			IsHidden:   new(true),
			Categories: []string{"-"},
			Labels:     []string{"a", "b", "c"},
			Comment:    new("modified"),
			Timestamp:  &timestamp,
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/2").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(data.Item{
			ItemId:     "2",
			IsHidden:   true,
			Categories: []string{"-"},
			Comment:    "modified",
			Labels:     []string{"a", "b", "c"},
			Timestamp:  timestamp,
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/2").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{
			IsHidden: new(false),
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	// get latest items
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/-").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "1",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: "2", Score: float64(timestamp.Unix())},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{})).
		End()

	// insert category
	apitest.New().
		Handler(suite.handler).
		Put("/api/item/2/category/@").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(Success{RowAffected: 1})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/2").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(data.Item{
			ItemId:     "2",
			IsHidden:   false,
			Categories: []string{"-", "@"},
			Comment:    "modified",
			Labels:     []string{"a", "b", "c"},
			Timestamp:  timestamp,
		})).
		End()
	// get latest items
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/@").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "1",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: "2", Score: float64(timestamp.Unix())},
		})).
		End()

	// delete category
	apitest.New().
		Handler(suite.handler).
		Delete("/api/item/2/category/@").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(Success{RowAffected: 1})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/2").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(data.Item{
			ItemId:     "2",
			IsHidden:   false,
			Categories: []string{"-"},
			Comment:    "modified",
			Labels:     []string{"a", "b", "c"},
			Timestamp:  timestamp,
		})).
		End()
	// get latest items
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/@").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "1",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{})).
		End()

	// insert items without timestamp
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "256"}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()

	// malicious labels
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "malicious", Labels: []any{"price", 1}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/items").
		Header("X-API-Key", apiKey).
		JSON([]Item{{ItemId: "malicious", Labels: []any{"price", 1}}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/malicious").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{Labels: []any{"price", 1}}).
		Expect(t).
		Status(http.StatusBadRequest).
		End()
}

func (suite *ServerTestSuite) TestQuota() {
	t := suite.T()

	suite.Config.Quota.MaxUsersCount = 1
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(data.User{UserId: "limited-user-1"}).
		Expect(t).
		Status(http.StatusOK).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(data.User{UserId: "limited-user-2"}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxUsersCount = 0

	suite.Config.Quota.MaxItemsCount = 1
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "limited-item-1"}).
		Expect(t).
		Status(http.StatusOK).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "limited-item-2"}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxItemsCount = 0

	suite.Config.Quota.MaxCommentSize = 3
	apittestUser := data.User{UserId: "oversized-user-comment", Comment: "toolong"}
	apitest.New().
		Handler(suite.handler).
		Post("/api/user").
		Header("X-API-Key", apiKey).
		JSON(apittestUser).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	apitest.New().
		Handler(suite.handler).
		Patch("/api/user/oversized-user-comment").
		Header("X-API-Key", apiKey).
		JSON(data.UserPatch{Comment: new("toolong")}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxCommentSize = 0

	suite.Config.Quota.MaxLabelsSize = 5
	apitest.New().
		Handler(suite.handler).
		Post("/api/users").
		Header("X-API-Key", apiKey).
		JSON([]data.User{{UserId: "oversized-user-labels", Labels: []string{"abcdef"}}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxLabelsSize = 0

	suite.Config.Quota.MaxCommentSize = 3
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "oversized-item-comment", Comment: "toolong"}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/oversized-item-comment").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{Comment: new("toolong")}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxCommentSize = 0

	suite.Config.Quota.MaxLabelsSize = 5
	apitest.New().
		Handler(suite.handler).
		Post("/api/items").
		Header("X-API-Key", apiKey).
		JSON([]Item{{ItemId: "oversized-item-labels", Labels: []string{"abcdef"}}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxLabelsSize = 0

	suite.Config.Quota.MaxCategoriesCount = 1
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "too-many-categories", Categories: []string{"a", "b"}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxCategoriesCount = 0

	suite.Config.Quota.MaxCategoriesSize = 5
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "oversized-categories", Categories: []string{"abcdef"}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxCategoriesSize = 0

	suite.Config.Quota.MaxLabelsSize = 5
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON([]Feedback{{FeedbackType: "click", UserId: "u", ItemId: "i", Labels: []string{"abcdef"}}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
	suite.Config.Quota.MaxLabelsSize = 0

	suite.Config.Quota.MaxCommentSize = 3
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON([]Feedback{{FeedbackType: "click", UserId: "u", ItemId: "i", Comment: "toolong"}}).
		Expect(t).
		Status(http.StatusTooManyRequests).
		End()
}

func (suite *ServerTestSuite) TestSearchItems() {
	t := suite.T()

	apitest.New().
		Handler(suite.handler).
		Get("/api/items").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"q": "running",
			"n": "10",
		}).
		Expect(t).
		Status(http.StatusBadRequest).
		Body("item search is not supported because [recommend.search].columns is empty").
		End()

	suite.Config.Recommend.Search.Columns = []string{"item.ItemId", "item.Categories", "item.Labels.brand", "item.Comment"}
	err := suite.DataClient.Reconcile(suite.Config.Recommend.Search)
	suite.NoError(err)

	items := []data.Item{
		{
			ItemId:     "running-shoes",
			Categories: []string{"sports", "shoes"},
			Labels: map[string]any{
				"brand": "acme",
			},
			Comment: "Lightweight running shoes for marathon training",
		},
		{
			ItemId:     "coffee-grinder",
			Categories: []string{"kitchen"},
			Labels: map[string]any{
				"brand": "acme",
			},
			Comment: "Burr grinder for espresso and pour over coffee",
		},
	}
	err = suite.DataClient.BatchInsertItems(t.Context(), items)
	suite.NoError(err)
	err = suite.DataClient.Optimize()
	suite.NoError(err)

	apitest.New().
		Handler(suite.handler).
		Get("/api/items").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"q": "espresso",
			"n": "10",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(ItemIterator{Items: []data.Item{items[1]}})).
		End()
}

func (suite *ServerTestSuite) TestSearchEmbedding() {
	t := suite.T()
	const query = "semantic query 推荐系统"
	embedding := []float32{1, 0}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		suite.Equal(http.MethodPost, r.Method)
		suite.Equal("/v1/embeddings", r.URL.Path)
		suite.Equal("Bearer embedding-token", r.Header.Get("Authorization"))
		var request struct {
			Input      string `json:"input"`
			Model      string `json:"model"`
			Dimensions int    `json:"dimensions"`
		}
		suite.NoError(json.NewDecoder(r.Body).Decode(&request))
		suite.Equal(query, request.Input)
		suite.Equal("test-embedding-model", request.Model)
		suite.Equal(len(embedding), request.Dimensions)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": embedding}},
		})
	}))
	defer endpoint.Close()
	suite.Config.OpenAI.BaseURL = endpoint.URL + "/v1"
	suite.Config.OpenAI.AuthToken = "embedding-token"
	suite.Config.OpenAI.EmbeddingModel = "test-embedding-model"
	suite.Config.OpenAI.EmbeddingDimensions = len(embedding)
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "semantic", Type: "embedding"}}
	suite.Empty(suite.Config.Recommend.Search.Columns)

	items := []data.Item{
		{ItemId: "a-far", Categories: []string{"far"}, Comment: "First alphabetically", Labels: map[string]any{"rank": "far"}},
		{ItemId: "z-near", Categories: []string{"near"}, Comment: "Most similar", Labels: map[string]any{"rank": "near"}},
		{ItemId: "hidden", IsHidden: true},
	}
	suite.Require().NoError(suite.DataClient.BatchInsertItems(t.Context(), items))
	// The aligned item is farther away in Euclidean distance.
	far := []float32{-1, 0}
	near := []float32{8, 0}
	collection := vectors.ItemToItemCollection("semantic")
	suite.Require().NoError(suite.VectorClient.AddCollection(t.Context(), collection, len(embedding), vectors.Cosine, vectors.VectorConfig{}))
	suite.Require().NoError(suite.VectorClient.AddVectors(t.Context(), collection, []vectors.Vector{
		{Id: items[0].ItemId, Values: far},
		{Id: items[1].ItemId, Values: near},
		{Id: items[2].ItemId, Values: embedding, IsHidden: true},
	}))
	apitest.New().
		Handler(suite.handler).
		Get("/api/items").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"q":     query,
			"index": "semantic",
			"n":     "2",
		}).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(ItemIterator{Items: []data.Item{items[1], items[0]}})).End()
}

func (suite *ServerTestSuite) TestFeedback() {
	ctx := suite.T().Context()
	t := suite.T()
	// Insert ret
	feedback := []data.Feedback{
		{FeedbackType: "click", UserId: "0", ItemId: "0", Value: 1.0},
		{FeedbackType: "click", UserId: "1", ItemId: "2", Value: 1.0, Labels: []any{"positive", "mobile"}},
		{FeedbackType: "click", UserId: "2", ItemId: "4", Value: 1.0, Labels: map[string]any{"source": "rest", "rank": 2.0}},
		{FeedbackType: "click", UserId: "3", ItemId: "6", Value: 1.0},
		{FeedbackType: "click", UserId: "4", ItemId: "8", Value: 1.0},
	}
	//BatchInsertFeedback
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 5}`).
		End()
	//Get Feedback
	apitest.New().
		Handler(suite.handler).
		Get("/api/feedback").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"cursor": "",
			"n":      "100",
		}).
		Expect(t).
		Body(suite.marshal(FeedbackIterator{
			Cursor:   "",
			Feedback: feedback,
		})).
		Status(http.StatusOK).
		End()
	// get feedback by user
	apitest.New().
		Handler(suite.handler).
		Get("/api/user/1/feedback").
		Header("X-API-Key", apiKey).
		Expect(t).
		Body(suite.marshal([]data.Feedback{feedback[1]})).
		Status(http.StatusOK).
		End()
	// get feedback by item
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/2/feedback").
		Header("X-API-Key", apiKey).
		Expect(t).
		Body(suite.marshal([]data.Feedback{feedback[1]})).
		Status(http.StatusOK).
		End()
	//Get Items
	apitest.New().
		Handler(suite.handler).
		Get("/api/items").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(ItemIterator{
			Cursor: "",
			Items: []data.Item{
				{ItemId: "0"},
				{ItemId: "2"},
				{ItemId: "4"},
				{ItemId: "6"},
				{ItemId: "8"},
			},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/users").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(UserIterator{
			Cursor: "",
			Users: []data.User{
				{UserId: "0"},
				{UserId: "1"},
				{UserId: "2"},
				{UserId: "3"},
				{UserId: "4"}},
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/user/2/feedback/click").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]data.Feedback{feedback[2]})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/4/feedback/click").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal([]data.Feedback{feedback[2]})).
		End()
	// test overwrite
	apitest.New().
		Handler(suite.handler).
		Put("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON([]data.Feedback{{
			FeedbackType: "click", UserId: "0", ItemId: "0",
			Comment: "override",
		}}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	ret, err := suite.DataClient.GetUserFeedback(ctx, "0", nil, suite.Config.Now(), expression.MustParseFeedbackTypeExpression("click"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(ret))
	assert.Equal(t, "override", ret[0].Comment)
	// test not overwrite
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON([]data.Feedback{{
			FeedbackType: "click", UserId: "0", ItemId: "0",
			Comment: "not_override",
		}}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
	ret, err = suite.DataClient.GetUserFeedback(ctx, "0", nil, suite.Config.Now(), expression.MustParseFeedbackTypeExpression("click"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(ret))
	assert.Equal(t, "not_override", ret[0].Comment)

	// insert feedback without timestamp
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON([]Feedback{{UserId: "100", ItemId: "100", FeedbackType: "Type"}}).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
}

func (suite *ServerTestSuite) TestItemToItem() {
	ctx := suite.T().Context()
	now := time.Unix(0, 0)
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default", Type: "embedding", Column: "item.Labels.embedding"}}
	suite.NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "source", Labels: map[string]any{"embedding": []float32{1, 0}}, Timestamp: now},
		{ItemId: "near", Labels: map[string]any{"embedding": []float32{8, 0}}, Categories: []string{"movie", "drama"}, Timestamp: now},
		{ItemId: "far", Labels: map[string]any{"embedding": []float32{-1, 0}}, Categories: []string{"movie"}, Timestamp: now},
		{ItemId: "hidden", Labels: map[string]any{"embedding": []float32{1, 0}}, Categories: []string{"movie"}, IsHidden: true, Timestamp: now},
	}))
	suite.NoError(suite.VectorClient.AddCollection(ctx, vectors.ItemToItemCollection("default"), 2, vectors.Cosine, vectors.VectorConfig{}))
	suite.NoError(suite.VectorClient.AddVectors(ctx, vectors.ItemToItemCollection("default"), []vectors.Vector{
		{Id: "near", Values: []float32{8, 0}, Categories: []string{"movie", "drama"}, Timestamp: now},
		{Id: "far", Values: []float32{-1, 0}, Categories: []string{"movie"}, Timestamp: now},
		{Id: "hidden", Values: []float32{1, 0}, Categories: []string{"movie"}, IsHidden: true, Timestamp: now},
	}))

	expected := suite.marshal([]cache.Score{
		{Id: "near", Score: 1, Categories: []string{"movie", "drama"}},
		{Id: "far", Score: -1, Categories: []string{"movie"}},
	})
	expectedAllCategories := suite.marshal([]cache.Score{
		{Id: "near", Score: 1, Categories: []string{"movie", "drama"}},
	})
	apitest.New().Handler(suite.handler).Get("/api/item/"+"source"+"/neighbors").
		Query("category", "movie").Header("X-API-Key", apiKey).
		Expect(suite.T()).Status(http.StatusOK).Body(expected).End()
	apitest.New().Handler(suite.handler).Get("/api/item-to-item/default/source").
		Query("category", "movie").Header("X-API-Key", apiKey).
		Expect(suite.T()).Status(http.StatusOK).Body(expected).End()
	apitest.New().Handler(suite.handler).Get("/api/item/"+"source"+"/neighbors").
		QueryCollection(map[string][]string{"category": {"movie", "drama"}}).Header("X-API-Key", apiKey).
		Expect(suite.T()).Status(http.StatusOK).Body(expectedAllCategories).End()
	apitest.New().Handler(suite.handler).Get("/api/item-to-item/default/source").
		QueryCollection(map[string][]string{"category": {"movie", "drama"}}).Header("X-API-Key", apiKey).
		Expect(suite.T()).Status(http.StatusOK).Body(expectedAllCategories).End()
}

func (suite *ServerTestSuite) TestNonPersonalizedRecommend() {
	ctx := suite.T().Context()
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default"}}
	type ListOperator struct {
		Name       string
		Collection string
		Subset     string
		Category   string
		URL        string
	}
	operators := []ListOperator{
		// TODO: Support hide users in the future.
		//{"User Neighbors", cache.Collection(cache.UserNeighbors, "0"), "/api/user/0/neighbors"},
		{"NonPersonalized", cache.NonPersonalized, "trending", "", "/api/non-personalized/trending"},
		{"NonPersonalizedCategory", cache.NonPersonalized, "trending", "0", "/api/non-personalized/trending"},
		{"CollaborativeFiltering", cache.Recommend, "0", "", "/api/collaborative-filtering/0"},
		{"CollaborativeFilteringCategory", cache.Recommend, "0", "0", "/api/collaborative-filtering/0/0"},
	}
	lastModified := time.Now()

	for i, operator := range operators {
		suite.T().Run(operator.Name, func(t *testing.T) {
			// insert documents
			documents := []cache.Score{
				{Id: strconv.Itoa(i) + "0", Score: 100, Categories: []string{operator.Category}},
				{Id: strconv.Itoa(i) + "1", Score: 99, Categories: []string{operator.Category}},
				{Id: strconv.Itoa(i) + "2", Score: 98, Categories: []string{operator.Category}},
				{Id: strconv.Itoa(i) + "3", Score: 97, Categories: []string{operator.Category}},
				{Id: strconv.Itoa(i) + "4", Score: 96, Categories: []string{operator.Category}},
			}
			err := suite.CacheClient.AddScores(ctx, operator.Collection, operator.Subset, documents)
			assert.NoError(t, err)
			err = suite.CacheClient.Set(ctx, cache.Time(cache.Key(operator.Collection+"_update_time", operator.Subset), lastModified))
			assert.NoError(t, err)
			// hidden item
			apitest.New().
				Handler(suite.handler).
				Patch("/api/item/"+strconv.Itoa(i)+"3").
				Header("X-API-Key", apiKey).
				JSON(data.ItemPatch{IsHidden: new(true)}).
				Expect(t).
				Status(http.StatusOK).
				End()
			// insert read feedback
			err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{{
				FeedbackType: "read",
				UserId:       "0",
				ItemId:       strconv.Itoa(i) + "1",
				Timestamp:    time.Now().Add(-time.Hour),
			}}, true, true, true)
			assert.NoError(t, err)

			apitest.New().
				Handler(suite.handler).
				Get(operator.URL).
				Query("category", operator.Category).
				Header("X-API-Key", apiKey).
				Expect(t).
				Status(http.StatusOK).
				HeaderPresent("Last-Modified").
				Body(suite.marshal([]cache.Score{documents[0], documents[1], documents[2], documents[4]})).
				End()
			apitest.New().
				Handler(suite.handler).
				Get(operator.URL).
				Query("category", operator.Category).
				Header("X-API-Key", apiKey).
				QueryParams(map[string]string{
					"offset": "0",
					"n":      "3"}).
				Expect(t).
				Status(http.StatusOK).
				HeaderPresent("Last-Modified").
				Body(suite.marshal([]cache.Score{documents[0], documents[1], documents[2]})).
				End()
			apitest.New().
				Handler(suite.handler).
				Get(operator.URL).
				Query("category", operator.Category).
				Header("X-API-Key", apiKey).
				QueryParams(map[string]string{
					"offset": "1",
					"n":      "3"}).
				Expect(t).
				Status(http.StatusOK).
				HeaderPresent("Last-Modified").
				Body(suite.marshal([]cache.Score{documents[1], documents[2], documents[4]})).
				End()
			apitest.New().
				Handler(suite.handler).
				Get(operator.URL).
				Query("category", operator.Category).
				Header("X-API-Key", apiKey).
				QueryParams(map[string]string{
					"offset": "0",
				}).
				Expect(t).
				Status(http.StatusOK).
				HeaderPresent("Last-Modified").
				Body(suite.marshal([]cache.Score{documents[0], documents[1], documents[2], documents[4]})).
				End()
			apitest.New().
				Handler(suite.handler).
				Get(operator.URL).
				Query("category", operator.Category).
				Header("X-API-Key", apiKey).
				QueryParams(map[string]string{
					"user-id": "0",
					"offset":  "0",
				}).
				Expect(t).
				Status(http.StatusOK).
				HeaderPresent("Last-Modified").
				Body(suite.marshal([]cache.Score{documents[0], documents[2], documents[4]})).
				End()
		})
	}
}

func (suite *ServerTestSuite) TestUserToUser() {
	ctx := suite.T().Context()
	suite.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "default", Type: "items"}}
	collection := vectors.UserToUserCollection("default")
	err := suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "1", Indices: []uint32{0}, Values: []float32{5}},
		{Id: "2", Indices: []uint32{0}, Values: []float32{4}},
		{Id: "3", Indices: []uint32{0}, Values: []float32{3}},
		{Id: "4", Indices: []uint32{0}, Values: []float32{2}},
		{Id: "5", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)

	apitest.New().
		Handler(suite.handler).
		Get("/api/user-to-user/default/0").
		Header("X-API-Key", apiKey).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: "1", Score: 5},
			{Id: "2", Score: 4},
			{Id: "3", Score: 3},
			{Id: "4", Score: 2},
			{Id: "5", Score: 1},
		})).
		End()

	apitest.New().
		Handler(suite.handler).
		Get("/api/user/0/neighbors").
		Header("X-API-Key", apiKey).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{
			{Id: "1", Score: 5},
			{Id: "2", Score: 4},
			{Id: "3", Score: 3},
			{Id: "4", Score: 2},
			{Id: "5", Score: 1},
		})).
		End()
}

func (suite *ServerTestSuite) TestDeleteFeedback() {
	t := suite.T()
	// Get nonexistent typed feedback.
	apitest.New().
		Handler(suite.handler).
		Get("/api/feedback/missing/missing/missing").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body("{}").
		End()
	// Insert feedback
	feedback := []data.Feedback{
		{FeedbackType: "type1", UserId: "2", ItemId: "3"},
		{FeedbackType: "type2", UserId: "2", ItemId: "3"},
		{FeedbackType: "type3", UserId: "2", ItemId: "3"},
		{FeedbackType: "type1", UserId: "1", ItemId: "6"},
		{FeedbackType: "type1", UserId: "4", ItemId: "8"},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 5}`).
		End()
	// Get Feedback
	apitest.New().
		Handler(suite.handler).
		Get("/api/feedback/2/3").
		Header("X-API-Key", apiKey).
		Expect(t).
		Body(suite.marshal([]data.Feedback{feedback[0], feedback[1], feedback[2]})).
		Status(http.StatusOK).
		End()
	// Get typed feedback
	apitest.New().
		Handler(suite.handler).
		Get("/api/feedback/type2/2/3").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(feedback[1])).
		End()
	// delete feedback
	apitest.New().
		Handler(suite.handler).
		Delete("/api/feedback/2/3").
		Header("X-API-Key", apiKey).
		Expect(t).
		Body(`{"RowAffected": 3}`).
		Status(http.StatusOK).
		End()
	// delete typed feedback
	apitest.New().
		Handler(suite.handler).
		Delete("/api/feedback/type1/4/8").
		Header("X-API-Key", apiKey).
		Expect(t).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()
}

func (suite *ServerTestSuite) TestGetRecommends() {
	ctx := suite.T().Context()
	// insert hidden items
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{{Id: "0", Score: 100, Categories: []string{""}}})
	suite.NoError(err)
	// hide item
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/0").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{IsHidden: new(true)}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// insert items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "1"},
		{ItemId: "2"},
		{ItemId: "3"},
		{ItemId: "4"},
		{ItemId: "5"},
		{ItemId: "6"},
		{ItemId: "7"},
		{ItemId: "8"},
	})
	suite.NoError(err)
	// insert recommendation
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 99, Categories: []string{""}},
		{Id: "2", Score: 98, Categories: []string{""}},
		{Id: "3", Score: 97, Categories: []string{""}},
		{Id: "4", Score: 96, Categories: []string{""}},
		{Id: "5", Score: 95, Categories: []string{""}},
		{Id: "6", Score: 94, Categories: []string{""}},
		{Id: "7", Score: 93, Categories: []string{""}},
		{Id: "8", Score: 92, Categories: []string{""}},
	})
	suite.NoError(err)
	// insert feedback
	feedback := []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "2"},
		{FeedbackType: "a", UserId: "0", ItemId: "4"},
		{FeedbackType: "a", UserId: "0", ItemId: "1", Timestamp: time.Now().Add(time.Hour)},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(`{"RowAffected": 3}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "3", "5"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		Header("X-API-Version", "2").
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "1", Score: 99}, {Id: "3", Score: 97}, {Id: "5", Score: 95}})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":      "3",
			"offset": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"6", "7", "8"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":      "3",
			"offset": "10000",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":               "3",
			"write-back-type": "read",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "3", "5"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n":                "3",
			"write-back-type":  "read",
			"write-back-delay": "10m",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"6", "7", "8"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"6", "7", "8"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsCategoryCap() {
	ctx := suite.T().Context()
	suite.Require().NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "ab", Categories: []string{"a", "a", "b"}},
		{ItemId: "fallback", Categories: []string{"d"}},
	}))
	suite.Require().NoError(suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "ab", Score: 5, Categories: []string{"a"}},
		{Id: "a", Score: 4, Categories: []string{"a"}},
		{Id: "b", Score: 3, Categories: []string{"b"}},
		{Id: "c", Score: 2, Categories: []string{"", "c"}},
		{Id: "other", Score: 1, Categories: []string{""}},
	}))

	check := func(query, want string) {
		suite.T().Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/recommend/0"+query, nil)
		request.Header.Set("X-API-Key", apiKey)
		response := httptest.NewRecorder()
		suite.handler.ServeHTTP(response, request)
		suite.Equal(http.StatusOK, response.Code)
		suite.JSONEq(want, response.Body.String())
	}
	check("?n=3", `["ab","a","b"]`)
	suite.Config.Recommend.CategoryCap = 1
	check("?n=3", `["ab","c","other"]`)
	check("?offset=3&n=2", `["fallback","a"]`)
	check("?n=10", `["ab","c","other","fallback","a","b"]`)
	check("?category=a&n=2", `["ab","a"]`)
	suite.Config.Recommend.CategoryCap = 2
	check("?n=3", `["ab","a","b"]`)

	suite.Config.Recommend.CategoryCap = 1
	suite.Config.Recommend.External = []config.ExternalConfig{{Name: "broken", Script: `throw new Error("unavailable")`}}
	suite.Config.Recommend.Fallback.Recommenders = []string{"external/broken"}
	check("?n=4", `["ab","c","other","a"]`)
	suite.Config.Recommend.Fallback.Recommenders = []string{"external/broken", "latest"}
	check("?n=4", `["ab","c","other","fallback"]`)

	// Cached scores still include an item that was hidden and one that changed categories.
	suite.Require().NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "hidden", Categories: []string{"a"}, IsHidden: true},
		{ItemId: "moved", Categories: []string{"d"}},
	}))
	suite.Require().NoError(suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "hidden", Score: 7, Categories: []string{"a"}},
		{Id: "moved", Score: 6, Categories: []string{"a"}},
	}))
	check("?category=a&n=2", `["ab","a"]`)
}

func (suite *ServerTestSuite) TestGetRecommendsMultiCategories() {
	ctx := suite.T().Context()
	// insert recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 1, Categories: []string{""}},
		{Id: "2", Score: 2, Categories: []string{"", "2"}},
		{Id: "3", Score: 3, Categories: []string{"", "3"}},
		{Id: "4", Score: 4, Categories: []string{"", "2"}},
		{Id: "5", Score: 5, Categories: []string{"", "5"}},
		{Id: "6", Score: 6, Categories: []string{"", "2", "3"}},
		{Id: "7", Score: 7, Categories: []string{"", "7"}},
		{Id: "8", Score: 8, Categories: []string{"", "2"}},
		{Id: "9", Score: 9, Categories: []string{"", "3"}},
	})
	suite.NoError(err)
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryCollection(map[string][]string{
			"n":        {"3"},
			"category": {"2", "3"},
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"6"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsReplacement() {
	ctx := suite.T().Context()
	suite.Config.Recommend.Replacement.EnableReplacement = true
	// insert recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "0", Score: 100, Categories: []string{""}},
		{Id: "1", Score: 99, Categories: []string{""}},
		{Id: "2", Score: 98, Categories: []string{""}},
		{Id: "3", Score: 97, Categories: []string{""}},
		{Id: "4", Score: 96, Categories: []string{""}},
		{Id: "5", Score: 95, Categories: []string{""}},
		{Id: "6", Score: 94, Categories: []string{""}},
		{Id: "7", Score: 93, Categories: []string{""}},
		{Id: "8", Score: 92, Categories: []string{""}},
	})
	suite.NoError(err)
	// hide item
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/0").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{IsHidden: new(true)}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// insert feedback
	feedback := []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "2"},
		{FeedbackType: "a", UserId: "0", ItemId: "4"},
		{FeedbackType: "a", UserId: "0", ItemId: "1", Timestamp: time.Now().Add(time.Hour)},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(`{"RowAffected": 3}`).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsFallbackItemToItem() {
	ctx := suite.T().Context()
	suite.Config.Recommend.ContextSize = 4
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("a")}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default"}}
	// insert recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 99},
		{Id: "2", Score: 98},
		{Id: "3", Score: 97},
		{Id: "4", Score: 96}})
	suite.NoError(err)
	// insert feedback
	feedback := []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "1", Timestamp: time.Date(2010, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "2", Timestamp: time.Date(2009, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "3", Timestamp: time.Date(2008, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "4", Timestamp: time.Date(2007, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "5", Timestamp: time.Date(2006, 1, 1, 1, 1, 1, 1, time.UTC)},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(`{"RowAffected": 5}`).
		End()

	// insert item-to-item vectors
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default", Type: "tags", Column: "item.Labels"}}
	collection := vectors.ItemToItemCollection("default")
	err = suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "1", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "2", Indices: []uint32{1}, Values: []float32{1}},
		{Id: "3", Indices: []uint32{2}, Values: []float32{1}},
		{Id: "4", Indices: []uint32{3}, Values: []float32{1}},
		{Id: "5", Indices: []uint32{4}, Values: []float32{1}},
		{Id: "6", Indices: []uint32{3}, Values: []float32{1}},
		{Id: "7", Indices: []uint32{2, 3}, Values: []float32{1, 1}, Categories: []string{"*"}},
		{Id: "8", Indices: []uint32{1, 2, 3}, Values: []float32{1, 1, 1}},
		{Id: "9", Indices: []uint32{0, 1, 2, 3}, Values: []float32{1, 1, 1, 1}, Categories: []string{"*"}},
	})
	suite.NoError(err)

	// test fallback
	suite.Config.Recommend.Fallback.Recommenders = []string{"item-to-item/default"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"9", "8", "7"})).
		End()
	suite.Config.Recommend.Fallback.Recommenders = []string{"item-to-item/default"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"9", "7"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsFallbackUserToUser() {
	ctx := suite.T().Context()
	suite.Config.Recommend.UserToUser = []config.UserToUserConfig{{Name: "default", Type: "items"}}
	// insert recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0",
		[]cache.Score{{Id: "1", Score: 99}, {Id: "2", Score: 98}, {Id: "3", Score: 97}, {Id: "4", Score: 96}})
	suite.NoError(err)
	// insert feedback
	feedback := []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "1"},
		{FeedbackType: "a", UserId: "0", ItemId: "2"},
		{FeedbackType: "a", UserId: "0", ItemId: "3"},
		{FeedbackType: "a", UserId: "0", ItemId: "4"},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/feedback").
		Header("X-API-Key", apiKey).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(`{"RowAffected": 4}`).
		End()
	// insert similar users
	collection := vectors.UserToUserCollection("default")
	err = suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "0", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "1", Indices: []uint32{0}, Values: []float32{2}},
		{Id: "2", Indices: []uint32{0}, Values: []float32{1.5}},
		{Id: "3", Indices: []uint32{0}, Values: []float32{1}},
	})
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "1", ItemId: "11"},
	}, true, true, true)
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "2", ItemId: "12"},
		{FeedbackType: "a", UserId: "2", ItemId: "48"},
	}, true, true, true)
	suite.NoError(err)
	err = suite.DataClient.BatchInsertFeedback(ctx, []data.Feedback{
		{FeedbackType: "a", UserId: "3", ItemId: "13"},
		{FeedbackType: "a", UserId: "3", ItemId: "48"},
	}, true, true, true)
	suite.NoError(err)
	// insert categorized items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "12", Categories: []string{"*"}},
		{ItemId: "48", Categories: []string{"*"}},
	})
	suite.NoError(err)
	// test fallback
	suite.Config.Recommend.Fallback.Recommenders = []string{"user-to-user/default"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"48", "11", "12"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"48", "12"})).
		End()
}

func (suite *ServerTestSuite) TestRecommendFallbackLatest() {
	ctx := suite.T().Context()
	// insert offline recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 99, Categories: []string{"*"}},
		{Id: "2", Score: 98, Categories: []string{"*"}},
		{Id: "3", Score: 97, Categories: []string{"*"}},
		{Id: "4", Score: 96, Categories: []string{"*"}}})
	suite.NoError(err)
	// insert latest items
	err = suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "5", Timestamp: time.Unix(95, 0)},
		{ItemId: "6", Timestamp: time.Unix(94, 0)},
		{ItemId: "7", Timestamp: time.Unix(93, 0)},
		{ItemId: "8", Timestamp: time.Unix(92, 0)},
		{ItemId: "105", Categories: []string{"*"}, Timestamp: time.Unix(85, 0)},
		{ItemId: "106", Categories: []string{"*"}, Timestamp: time.Unix(84, 0)},
		{ItemId: "107", Categories: []string{"*"}, Timestamp: time.Unix(83, 0)},
		{ItemId: "108", Categories: []string{"*"}, Timestamp: time.Unix(82, 0)},
	})
	suite.NoError(err)
	// test latest fallback
	suite.Config.Recommend.Fallback.Recommenders = []string{"latest"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "5", "6", "7", "8"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "105", "106", "107", "108"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsFallbackCollaborativeFiltering() {
	ctx := suite.T().Context()
	// insert offline recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 99, Categories: []string{"*"}},
		{Id: "2", Score: 98, Categories: []string{"*"}},
		{Id: "3", Score: 97, Categories: []string{"*"}},
		{Id: "4", Score: 96, Categories: []string{"*"}}})
	suite.NoError(err)
	// insert collaborative filtering recommendation
	err = suite.CacheClient.AddScores(ctx, cache.CollaborativeFiltering, "0", []cache.Score{
		{Id: "13", Score: 79, Categories: []string{"*"}},
		{Id: "14", Score: 78, Categories: []string{"*"}},
		{Id: "15", Score: 77, Categories: []string{"*"}},
		{Id: "16", Score: 76, Categories: []string{"*"}}})
	suite.NoError(err)
	// test collaborative filtering
	suite.Config.Recommend.Fallback.Recommenders = []string{"collaborative"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "13", "14", "15", "16"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "13", "14", "15", "16"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsFallbackNonPersonalized() {
	ctx := suite.T().Context()
	// insert offline recommendation
	err := suite.CacheClient.AddScores(ctx, cache.Recommend, "0", []cache.Score{
		{Id: "1", Score: 99, Categories: []string{"*"}},
		{Id: "2", Score: 98, Categories: []string{"*"}},
		{Id: "3", Score: 97, Categories: []string{"*"}},
		{Id: "4", Score: 96, Categories: []string{"*"}}})
	suite.NoError(err)
	// insert non-personalized recommendation
	err = suite.CacheClient.AddScores(ctx, cache.NonPersonalized, "popular", []cache.Score{
		{Id: "5", Score: 95, Categories: []string{""}},
		{Id: "6", Score: 94, Categories: []string{""}},
		{Id: "7", Score: 93, Categories: []string{""}},
		{Id: "8", Score: 92, Categories: []string{""}},
		{Id: "105", Score: 91, Categories: []string{"*"}},
		{Id: "106", Score: 90, Categories: []string{"*"}},
		{Id: "107", Score: 89, Categories: []string{"*"}},
		{Id: "108", Score: 88, Categories: []string{"*"}},
	})
	suite.NoError(err)
	// test non-personalized fallback
	suite.Config.Recommend.Fallback.Recommenders = []string{"non-personalized/popular"}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "5", "6", "7", "8"})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "8",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"1", "2", "3", "4", "105", "106", "107", "108"})).
		End()
}

func (suite *ServerTestSuite) TestGetRecommendsLatest() {
	ctx := suite.T().Context()
	err := suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "5", Timestamp: time.Unix(95, 0)},
		{ItemId: "6", Timestamp: time.Unix(94, 0)},
		{ItemId: "7", Timestamp: time.Unix(93, 0)},
		{ItemId: "8", Timestamp: time.Unix(92, 0)},
	})
	suite.NoError(err)
	suite.Config.Recommend.Ranker.Type = "none"
	suite.Config.Recommend.Ranker.Recommenders = []string{"latest"}
	suite.Config.Recommend.Fallback.Recommenders = []string{}
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/0").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "4",
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]string{"5", "6", "7", "8"})).
		End()
}

func (suite *ServerTestSuite) TestSessionRecommendEmbedding() {
	ctx := suite.T().Context()
	cfg := config.ItemToItemConfig{Name: "embedding", Type: "embedding", Column: "item.Labels.embedding"}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{cfg}
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("like")}
	collection := vectors.ItemToItemCollection(cfg.Name)
	suite.Require().NoError(suite.VectorClient.AddCollection(ctx, collection, 2, vectors.Cosine, vectors.VectorConfig{}))
	suite.Require().NoError(suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "a", Values: []float32{1, 0}},
		{Id: "b", Values: []float32{-1, 0}},
	}))
	suite.Require().NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "a", Labels: map[string]any{"embedding": []float32{1, 0}}},
		{ItemId: "b"},
	}))

	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend").
		Header("X-API-Key", apiKey).
		JSON([]data.Feedback{
			{FeedbackType: "like", ItemId: "a"},
			{FeedbackType: "like", ItemId: "missing"},
			{FeedbackType: "like", ItemId: "a"},
		}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "b", Score: -2}})).
		End()
}

func (suite *ServerTestSuite) TestSessionRecommend() {
	ctx := suite.T().Context()
	suite.Config.Recommend.ContextSize = 4
	suite.Config.Recommend.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("a")}
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default", Type: "tags", Column: "item.Labels"}}

	// insert item-to-item vectors
	collection := vectors.ItemToItemCollection("default")
	err := suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	err = suite.VectorClient.AddVectors(ctx, collection, []vectors.Vector{
		{Id: "1", Indices: []uint32{0}, Values: []float32{1}},
		{Id: "2", Indices: []uint32{1}, Values: []float32{1}},
		{Id: "3", Indices: []uint32{2}, Values: []float32{1}},
		{Id: "4", Indices: []uint32{3}, Values: []float32{1}},
		{Id: "5", Indices: []uint32{4}, Values: []float32{1}},
		{Id: "6", Indices: []uint32{3}, Values: []float32{1}},
		{Id: "7", Indices: []uint32{2, 3}, Values: []float32{1, 1}, Categories: []string{"*"}},
		{Id: "8", Indices: []uint32{1, 2, 3}, Values: []float32{1, 1, 1}},
		{Id: "9", Indices: []uint32{0, 1, 2, 3}, Values: []float32{1, 1, 1, 1}, Categories: []string{"*"}},
		{Id: "100", Indices: []uint32{0}, Values: []float32{100}, IsHidden: true},
	})
	suite.NoError(err)
	suite.NoError(suite.DataClient.BatchInsertItems(ctx, []data.Item{
		{ItemId: "6"},
		{ItemId: "7", Categories: []string{"*"}},
		{ItemId: "8"},
		{ItemId: "9", Categories: []string{"*"}},
	}))

	// hide items
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "100", IsHidden: true}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(`{"RowAffected": 1}`).
		End()

	feedback := []data.Feedback{
		{FeedbackType: "a", UserId: "0", ItemId: "1", Timestamp: time.Date(2010, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "2", Timestamp: time.Date(2009, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "3", Timestamp: time.Date(2008, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "4", Timestamp: time.Date(2007, 1, 1, 1, 1, 1, 1, time.UTC)},
		{FeedbackType: "a", UserId: "0", ItemId: "5", Timestamp: time.Date(2006, 1, 1, 1, 1, 1, 1, time.UTC)},
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "9", Score: 4}, {Id: "8", Score: 3}, {Id: "7", Score: 2}})).
		End()

	// Count repeated feedback up to the context limit.
	suite.Config.Recommend.ContextSize = 33
	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend").
		Header("X-API-Key", apiKey).
		JSON(slices.Repeat(feedback[:1], 34)).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "9", Score: 33}})).
		End()

	// Only positive feedback consumes context, even when its vector is missing.
	// Negative feedback takes precedence and only excludes the item.
	suite.Config.Recommend.ContextSize = 4
	suite.Config.Recommend.DataSource.NegativeFeedbackTypes = []expression.FeedbackTypeExpression{
		expression.MustParseFeedbackTypeExpression("a<0")}
	missing := data.Feedback{
		FeedbackType: "a",
		UserId:       "0",
		ItemId:       "missing",
		Timestamp:    time.Date(2010, 1, 1, 2, 1, 1, 1, time.UTC),
	}
	negative := data.Feedback{
		FeedbackType: "a",
		UserId:       "0",
		ItemId:       "7",
		Value:        -1,
		Timestamp:    time.Date(2009, 1, 1, 1, 1, 1, 1, time.UTC),
	}
	skipped := data.Feedback{
		FeedbackType: "skip",
		UserId:       "0",
		ItemId:       "8",
		Timestamp:    time.Date(2006, 1, 1, 1, 1, 1, 1, time.UTC),
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend").
		Header("X-API-Key", apiKey).
		JSON([]data.Feedback{feedback[2], negative, feedback[0], missing, feedback[0], feedback[3], skipped}).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "9", Score: 3}})).
		End()
	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"offset": "100",
		}).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score(nil))).
		End()
	suite.Config.Recommend.Fallback.Recommenders = []string{"item_based"}
	apitest.New().
		Handler(suite.handler).
		Post("/api/session/recommend/*").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		JSON(feedback).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal([]cache.Score{{Id: "9", Score: 4}, {Id: "7", Score: 2}})).
		End()
}

func (suite *ServerTestSuite) TestVisibility() {
	ctx := suite.T().Context()
	suite.Config.Recommend.ItemToItem = []config.ItemToItemConfig{{Name: "default", Type: "tags", Column: "item.Labels"}}
	// insert items: 0, 1, 2, 3, 4
	var items []Item
	for i := range 5 {
		items = append(items, Item{
			ItemId:     strconv.Itoa(i),
			Categories: []string{"a"},
			Timestamp:  time.Date(1989, 6, i+1, 1, 1, 1, 1, time.UTC).String(),
		})
	}
	apitest.New().
		Handler(suite.handler).
		Post("/api/items").
		Header("X-API-Key", apiKey).
		QueryParams(map[string]string{
			"n": "3",
		}).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	// insert cache
	var documents []cache.Score
	for i := range items {
		documents = append(documents, cache.Score{
			Id:         strconv.Itoa(i),
			Score:      float64(time.Date(1989, 6, i+1, 1, 1, 1, 1, time.UTC).Unix()),
			Categories: []string{"", "a"},
		})
	}
	mutable.Reverse(documents)
	collection := vectors.ItemToItemCollection("default")
	err := suite.VectorClient.AddCollection(ctx, collection, 0, vectors.Dot, vectors.VectorConfig{})
	suite.NoError(err)
	values := []vectors.Vector{{Id: "100", Indices: []uint32{0}, Values: []float32{1}}}
	neighborDocuments := make([]cache.Score, 0, len(documents)-1)
	for _, document := range documents[:len(documents)-1] {
		values = append(values, vectors.Vector{Id: document.Id, Indices: []uint32{0}, Values: []float32{float32(document.Score)}, Categories: document.Categories})
		document.Score = float64(float32(document.Score))
		neighborDocuments = append(neighborDocuments, document)
	}
	err = suite.VectorClient.AddVectors(ctx, collection, values)
	suite.NoError(err)
	err = suite.CacheClient.AddScores(ctx, cache.Recommend, "100", documents)
	suite.NoError(err)

	// delete item
	apitest.New().
		Handler(suite.handler).
		Delete("/api/item/0").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// modify item
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/1").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{IsHidden: new(true)}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// overwrite item
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "2", IsHidden: true}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	// recommend
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(documents[:2])).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/100/neighbors/").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(neighborDocuments[:2])).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/100/").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(cache.ConvertDocumentsToValues(documents[:2]))).
		End()

	// insert item
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "0", Timestamp: time.Date(1989, 6, 1, 1, 1, 1, 1, time.UTC).String()}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// modify item
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/1").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{IsHidden: new(false)}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// overwrite item
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "2", IsHidden: false, Timestamp: time.Date(1989, 6, 3, 1, 1, 1, 1, time.UTC).String()}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	// recommend
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(documents)).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/100/neighbors/").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(neighborDocuments)).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/100/").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(cache.ConvertDocumentsToValues(documents))).
		End()

	// delete category
	apitest.New().
		Handler(suite.handler).
		Delete("/api/item/0/category/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// modify category
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/1").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{Categories: []string{}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// overwrite category
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "2", Categories: []string{}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	// recommend
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(documents[:2])).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/100/neighbors/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(neighborDocuments[:2])).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/100/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(cache.ConvertDocumentsToValues(documents[:2]))).
		End()

	// delete category
	apitest.New().
		Handler(suite.handler).
		Put("/api/item/0/category/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// modify category
	apitest.New().
		Handler(suite.handler).
		Patch("/api/item/1").
		Header("X-API-Key", apiKey).
		JSON(data.ItemPatch{Categories: []string{"a"}}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()
	// overwrite category
	apitest.New().
		Handler(suite.handler).
		Post("/api/item").
		Header("X-API-Key", apiKey).
		JSON(Item{ItemId: "2", Categories: []string{"a"}, Timestamp: time.Date(1989, 6, 3, 1, 1, 1, 1, time.UTC).String()}).
		Expect(suite.T()).
		Status(http.StatusOK).
		End()

	// recommend
	apitest.New().
		Handler(suite.handler).
		Get("/api/latest/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(documents)).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/item/100/neighbors/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(neighborDocuments)).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/recommend/100/a").
		Header("X-API-Key", apiKey).
		JSON(items).
		Expect(suite.T()).
		Status(http.StatusOK).
		Body(suite.marshal(cache.ConvertDocumentsToValues(documents))).
		End()
}

func (suite *ServerTestSuite) TestHealth() {
	t := suite.T()
	// ready
	apitest.New().
		Handler(suite.handler).
		Get("/api/health/live").
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(HealthStatus{
			Ready:               true,
			DataStoreError:      nil,
			CacheStoreError:     nil,
			DataStoreConnected:  true,
			CacheStoreConnected: true,
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/health/ready").
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(HealthStatus{
			Ready:               true,
			DataStoreError:      nil,
			CacheStoreError:     nil,
			DataStoreConnected:  true,
			CacheStoreConnected: true,
		})).
		End()

	// not ready
	dataClient, cacheClient := suite.DataClient, suite.CacheClient
	suite.DataClient, suite.CacheClient = data.NoDatabase{}, cache.NoDatabase{}
	apitest.New().
		Handler(suite.handler).
		Get("/api/health/live").
		Expect(t).
		Status(http.StatusOK).
		Body(suite.marshal(HealthStatus{
			Ready:               false,
			DataStoreError:      storage.ErrNoDatabase,
			CacheStoreError:     storage.ErrNoDatabase,
			DataStoreConnected:  false,
			CacheStoreConnected: false,
		})).
		End()
	apitest.New().
		Handler(suite.handler).
		Get("/api/health/ready").
		Expect(t).
		Status(http.StatusServiceUnavailable).
		Body(suite.marshal(HealthStatus{
			Ready:               false,
			DataStoreError:      storage.ErrNoDatabase,
			CacheStoreError:     storage.ErrNoDatabase,
			DataStoreConnected:  false,
			CacheStoreConnected: false,
		})).
		End()
	suite.DataClient, suite.CacheClient = dataClient, cacheClient
}

func TestServer(t *testing.T) {
	suite.Run(t, new(ServerTestSuite))
}
