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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/pprof"
	"reflect"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/araddon/dateparse"
	mapset "github.com/deckarep/golang-set/v2"
	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/heap"
	"github.com/gorse-io/gorse/common/jsonutil"
	"github.com/gorse-io/gorse/common/log"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/logics"
	"github.com/gorse-io/gorse/storage"
	"github.com/gorse-io/gorse/storage/cache"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/gorse-io/gorse/storage/vectors"
	"github.com/pkg/errors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/samber/lo"
	"github.com/sashabaranov/go-openai"
	"github.com/swaggest/swgui/v5emb"
	"github.com/vmihailenco/msgpack/v5"
	"github.com/vmihailenco/msgpack/v5/msgpcode"
	"go.opentelemetry.io/contrib/instrumentation/github.com/emicklei/go-restful/otelrestful"
	"go.uber.org/zap"
)

const (
	HealthAPITag         = "health"
	UsersAPITag          = "users"
	ItemsAPITag          = "items"
	FeedbackAPITag       = "feedback"
	RecommendationAPITag = "recommendation"
	MeasurementsAPITag   = "measurements"
	DetractedAPITag      = "deprecated"
	apiDocsPath          = "/apidocs/"

	mimeMsgpack  = "application/msgpack"
	mimeXMsgpack = "application/x-msgpack"
)

func init() {
	restful.RegisterEntityAccessor(restful.MIME_JSON, jsonAccessor{restful.NewEntityAccessorJSON(restful.MIME_JSON)})

	// REST timestamps use RFC3339 text rather than MessagePack extensions.
	msgpack.Register(time.Time{}, func(enc *msgpack.Encoder, v reflect.Value) error {
		text, err := v.Interface().(time.Time).MarshalText()
		if err != nil {
			return err
		}
		return enc.EncodeString(string(text))
	}, func(dec *msgpack.Decoder, v reflect.Value) error {
		text, err := dec.DecodeString()
		if err != nil {
			return err
		}
		return v.Addr().Interface().(*time.Time).UnmarshalText([]byte(text))
	})
	// DecodeFloat64 in msgpack v5.4.1 casts uint64 through int64, flipping large values negative.
	msgpack.Register(float64(0), nil, func(dec *msgpack.Decoder, v reflect.Value) error {
		code, err := dec.PeekCode()
		if err != nil {
			return err
		}
		if code == msgpcode.Uint64 {
			n, err := dec.DecodeUint64()
			v.SetFloat(float64(n))
			return err
		}
		n, err := dec.DecodeFloat64()
		v.SetFloat(n)
		return err
	})
	for _, mime := range []string{mimeMsgpack, mimeXMsgpack} {
		restful.RegisterEntityAccessor(mime, msgpackAccessor(mime))
	}
}

// Keep go-restful's JSON writer but decode numbers in labels as float64.
type jsonAccessor struct {
	restful.EntityReaderWriter
}

func (jsonAccessor) Read(req *restful.Request, v any) error {
	return json.NewDecoder(req.Request.Body).Decode(v)
}

type msgpackAccessor string

// Check the wire structure before the decoder allocates slices from untrusted lengths.
func checkMsgpackValue(dec *msgpack.Decoder, depth int) error {
	if depth > 128 {
		return errors.New("MessagePack nesting too deep")
	}
	code, err := dec.PeekCode()
	if err != nil {
		return err
	}
	var n int
	switch {
	case msgpcode.IsFixedArray(code), code == msgpcode.Array16, code == msgpcode.Array32:
		n, err = dec.DecodeArrayLen()
	case msgpcode.IsFixedMap(code), code == msgpcode.Map16, code == msgpcode.Map32:
		n, err = dec.DecodeMapLen()
		n *= 2
	default:
		return dec.Skip()
	}
	if err != nil {
		return err
	}
	for range n {
		if err := checkMsgpackValue(dec, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (msgpackAccessor) Read(req *restful.Request, dst any) error {
	var body bytes.Buffer
	dec := msgpack.NewDecoder(io.TeeReader(req.Request.Body, &body))
	if err := checkMsgpackValue(dec, 0); err != nil {
		return err
	}
	if _, err := dec.PeekCode(); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("expected one MessagePack entity")
	}
	dec.Reset(&body)
	dec.SetCustomStructTag("json")
	dec.UseLooseInterfaceDecoding(true)
	return dec.Decode(dst)
}

func (mime msgpackAccessor) Write(resp *restful.Response, status int, v any) error {
	if v == nil {
		resp.WriteHeader(status)
		return nil
	}
	var body bytes.Buffer
	enc := msgpack.NewEncoder(&body)
	enc.SetCustomStructTag("json")
	if err := enc.EncodeValue(reflect.ValueOf(v)); err != nil {
		return err
	}
	resp.Header().Set("Content-Type", string(mime))
	resp.WriteHeader(status)
	_, err := resp.Write(body.Bytes())
	return err
}

// RestServer implements a REST-ful API server.
type RestServer struct {
	Config       *config.Config
	CacheClient  cache.Database
	DataClient   data.Database
	VectorClient vectors.Database

	HttpHost string
	HttpPort int

	DisableLog bool
	WebService *restful.WebService
	HttpServer *http.Server
}

type CountingReadCloser struct {
	io.ReadCloser
	bytesRead int64
}

func NewCountingReadCloser(r io.ReadCloser) *CountingReadCloser {
	return &CountingReadCloser{
		ReadCloser: r,
	}
}

func (r *CountingReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.bytesRead += int64(n)
	return n, err
}

// StartHttpServer starts the REST-ful API server.
func (s *RestServer) StartHttpServer(container *restful.Container) {
	// register restful APIs
	s.CreateWebService()
	container.Add(s.WebService)
	// register swagger UI
	specConfig := restfulspec.Config{
		WebServices: []*restful.WebService{s.WebService},
		APIPath:     "/apidocs.json",
	}
	container.Add(restfulspec.NewOpenAPIService(specConfig))
	container.Handle(apiDocsPath, v5emb.New(
		"Gorse REST API",
		"/apidocs.json",
		apiDocsPath,
	))
	// register prometheus
	container.Handle("/metrics", promhttp.Handler())
	// register pprof
	container.Handle("/debug/pprof/", http.HandlerFunc(pprof.Index))
	container.Handle("/debug/pprof/cmdline", http.HandlerFunc(pprof.Cmdline))
	container.Handle("/debug/pprof/profile", http.HandlerFunc(pprof.Profile))
	container.Handle("/debug/pprof/symbol", http.HandlerFunc(pprof.Symbol))
	container.Handle("/debug/pprof/trace", http.HandlerFunc(pprof.Trace))
	container.Handle("/debug/pprof/allocs", pprof.Handler("allocs"))
	container.Handle("/debug/pprof/block", pprof.Handler("block"))
	container.Handle("/debug/pprof/goroutine", pprof.Handler("goroutine"))
	container.Handle("/debug/pprof/goroutineleak", pprof.Handler("goroutineleak"))
	container.Handle("/debug/pprof/heap", pprof.Handler("heap"))
	container.Handle("/debug/pprof/mutex", pprof.Handler("mutex"))
	container.Handle("/debug/pprof/threadcreate", pprof.Handler("threadcreate"))

	// Add container filter to enable CORS
	cors := restful.CrossOriginResourceSharing{
		AllowedHeaders: []string{"Content-Type", "Accept", "X-API-Key"},
		AllowedDomains: s.Config.Master.HttpCorsDomains,
		AllowedMethods: s.Config.Master.HttpCorsMethods,
		CookiesAllowed: false,
		Container:      container}
	container.Filter(cors.Filter)

	log.Logger().Info("start http server",
		zap.String("url", fmt.Sprintf("http://%s:%d", s.HttpHost, s.HttpPort)),
		zap.Strings("cors_methods", s.Config.Master.HttpCorsMethods),
		zap.Strings("cors_domains", s.Config.Master.HttpCorsDomains),
	)
	s.HttpServer = &http.Server{
		Addr:    fmt.Sprintf("%s:%d", s.HttpHost, s.HttpPort),
		Handler: container,
	}
	if err := s.HttpServer.ListenAndServe(); err != http.ErrServerClosed {
		log.Logger().Fatal("failed to start http server", zap.Error(err))
	}
}

func (s *RestServer) LogFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	// generate request id
	requestId := uuid.NewV4().String()
	resp.AddHeader("X-Request-ID", requestId)

	var requestReader *CountingReadCloser
	if req.Request.Body != nil {
		requestReader = NewCountingReadCloser(req.Request.Body)
		req.Request.Body = requestReader
	}
	start := time.Now()
	chain.ProcessFilter(req, resp)
	responseTime := time.Since(start)

	// Log access
	if !s.DisableLog && req.Request.URL.Path != "/api/dashboard/cluster" &&
		req.Request.URL.Path != "/api/dashboard/tasks" {
		route := req.SelectedRoute().Path()
		var requestBytes int64
		if requestReader != nil {
			requestBytes = requestReader.bytesRead
		}
		log.AccessLogger().Info(fmt.Sprintf("%s %s", req.Request.Method, req.Request.URL.Path),
			zap.String("request_id", requestId),
			zap.Int("status_code", resp.StatusCode()),
			zap.Duration("response_time", responseTime),
			zap.String("remote_addr", req.Request.RemoteAddr))
		log.Event("request",
			zap.String("request_id", requestId),
			zap.String("method", req.Request.Method),
			zap.String("route", route),
			zap.Int64("request_bytes", requestBytes),
			zap.Int64("response_bytes", int64(resp.ContentLength())),
			zap.Int("status_code", resp.StatusCode()),
			zap.Duration("response_time", responseTime),
			zap.String("remote_addr", req.Request.RemoteAddr))
	}
}

func (s *RestServer) AuthFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	if strings.HasPrefix(req.SelectedRoute().Path(), "/api/health/") {
		// Health check APIs don't need API key,
		chain.ProcessFilter(req, resp)
		return
	}
	if s.Config.Server.APIKey == "" {
		chain.ProcessFilter(req, resp)
		return
	}
	apikey := req.HeaderParameter("X-API-Key")
	if apikey == s.Config.Server.APIKey {
		chain.ProcessFilter(req, resp)
		return
	}
	log.ResponseLogger(resp).Error("unauthorized",
		zap.String("api_key", s.Config.Server.APIKey),
		zap.String("X-API-Key", apikey))
	if err := resp.WriteError(http.StatusUnauthorized, fmt.Errorf("unauthorized")); err != nil {
		log.ResponseLogger(resp).Error("failed to write error", zap.Error(err))
	}
}

func (s *RestServer) MetricsFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	startTime := time.Now()
	chain.ProcessFilter(req, resp)
	if req.SelectedRoute() != nil && resp.StatusCode() == http.StatusOK {
		routePath := req.SelectedRoutePath()
		if !strings.HasPrefix(routePath, "/api/dashboard") {
			RestAPIRequestSecondsVec.WithLabelValues(fmt.Sprintf("%s %s", req.Request.Method, routePath)).
				Observe(time.Since(startTime).Seconds())
		}
	}
}

// CreateWebService creates web service.
func (s *RestServer) CreateWebService() {
	// Create a server
	ws := s.WebService
	ws.Path("/api/").
		Consumes(restful.MIME_JSON, mimeMsgpack, mimeXMsgpack).
		Produces(restful.MIME_JSON, mimeMsgpack, mimeXMsgpack).
		Filter(s.LogFilter).
		Filter(s.AuthFilter).
		Filter(s.MetricsFilter).
		Filter(otelrestful.OTelFilter("gorse"))

	/* Health check */
	ws.Route(ws.GET("/health/live").To(s.checkLive).
		Doc("Probe the liveness of this node. Return OK once the server starts.").
		Metadata(restfulspec.KeyOpenAPITags, []string{HealthAPITag}).
		Returns(http.StatusOK, "OK", HealthStatus{}).
		Writes(HealthStatus{}))
	ws.Route(ws.GET("/health/ready").To(s.checkReady).
		Doc("Probe the readiness of this node. Return OK if the server is able to handle requests.").
		Metadata(restfulspec.KeyOpenAPITags, []string{HealthAPITag}).
		Returns(http.StatusOK, "OK", HealthStatus{}).
		Writes(HealthStatus{}))

	// Insert a user
	ws.Route(ws.POST("/user").To(s.insertUser).
		Doc("Insert a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads(data.User{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Modify a user
	ws.Route(ws.PATCH("/user/{user-id}").To(s.modifyUser).
		Doc("Modify a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.QueryParameter("mergeLabels", "Merge the Labels field by key").DataType("boolean").DefaultValue("false")).
		Reads(data.UserPatch{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Get a user
	ws.Route(ws.GET("/user/{user-id}").To(s.getUser).
		Doc("Get a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Returns(http.StatusOK, "OK", data.User{}).
		Writes(data.User{}))
	// Insert users
	ws.Route(ws.POST("/users").To(s.insertUsers).
		Doc("Insert users.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads([]data.User{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Get users
	ws.Route(ws.GET("/users").To(s.getUsers).
		Doc("List users.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned users").DataType("integer")).
		Param(ws.QueryParameter("cursor", "Cursor for the next page").DataType("string")).
		Returns(http.StatusOK, "OK", UserIterator{}).
		Writes(UserIterator{}))
	// Delete a user
	ws.Route(ws.DELETE("/user/{user-id}").To(s.deleteUser).
		Doc("Delete a user. His or her feedback will also be deleted.").
		Metadata(restfulspec.KeyOpenAPITags, []string{UsersAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))

	// Insert an item
	ws.Route(ws.POST("/item").To(s.insertItem).
		Doc("Insert an item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads(data.Item{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Modify an item
	ws.Route(ws.PATCH("/item/{item-id}").To(s.modifyItem).
		Doc("Modify an item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.QueryParameter("mergeLabels", "Merge the Labels field by key").DataType("boolean").DefaultValue("false")).
		Reads(data.ItemPatch{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Get items
	ws.Route(ws.GET("/items").To(s.getItems).
		Doc("List or search items.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("cursor", "Cursor for the next page").DataType("string")).
		Param(ws.QueryParameter("q", "Search query. Without index, requires [recommend.search].columns to be configured.").DataType("string")).
		Param(ws.QueryParameter("index", "Optional embedding item-to-item recommender name for vector search using the configured OpenAI embedding model. Only used with a non-empty q.").DataType("string")).
		Returns(http.StatusOK, "OK", ItemIterator{}).
		Writes(ItemIterator{}))
	// Get item
	ws.Route(ws.GET("/item/{item-id}").To(s.getItem).
		Doc("Get an item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID.").DataType("string")).
		Returns(http.StatusOK, "OK", data.Item{}).
		Writes(data.Item{}))
	// Insert items
	ws.Route(ws.POST("/items").To(s.insertItems).
		Doc("Insert items.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads([]data.Item{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Delete item
	ws.Route(ws.DELETE("/item/{item-id}").To(s.deleteItem).
		Doc("Delete an item and its feedback.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Insert category
	ws.Route(ws.PUT("/item/{item-id}/category/{category}").To(s.insertItemCategory).
		AllowedMethodsWithoutContentType([]string{http.MethodPut}).
		Doc("Insert a category for a item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.PathParameter("category", "Category to insert").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Delete category
	ws.Route(ws.DELETE("/item/{item-id}/category/{category}").To(s.deleteItemCategory).
		Doc("Delete a category from a item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{ItemsAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.PathParameter("category", "Category to delete").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))

	// Insert feedback
	ws.Route(ws.POST("/feedback").To(s.insertFeedback(false)).
		Doc("Insert feedbacks. Accumulate value if feedback already exists.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads([]data.Feedback{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	ws.Route(ws.PUT("/feedback").To(s.insertFeedback(true)).
		Doc("Insert feedbacks. Existed feedback will be overwritten.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Reads([]data.Feedback{}).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Get feedback
	ws.Route(ws.GET("/feedback").To(s.getFeedback).
		Doc("List feedbacks.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("cursor", "Cursor for the next page").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned feedback").DataType("integer")).
		Returns(http.StatusOK, "OK", FeedbackIterator{}).
		Writes(FeedbackIterator{}))
	ws.Route(ws.GET("/feedback/{user-id}/{item-id}").To(s.getUserItemFeedback).
		Doc("List feedbacks between a user and a item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", []data.Feedback{}).
		Writes([]data.Feedback{}))
	ws.Route(ws.DELETE("/feedback/{user-id}/{item-id}").To(s.deleteUserItemFeedback).
		Doc("Delete feedbacks between a user and a item.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	ws.Route(ws.GET("/feedback/{feedback-type}").To(s.getTypedFeedback).
		Doc("List feedbacks with feedback type.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("feedback-type", "Feedback type").DataType("string")).
		Param(ws.QueryParameter("cursor", "Cursor for the next page").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned feedbacks").DataType("integer")).
		Returns(http.StatusOK, "OK", FeedbackIterator{}).
		Writes(FeedbackIterator{}))
	ws.Route(ws.GET("/feedback/{feedback-type}/{user-id}/{item-id}").To(s.getTypedUserItemFeedback).
		Doc("Get feedbacks between a user and a item with feedback type.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("feedback-type", "Feedback type").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", data.Feedback{}).
		Writes(data.Feedback{}))
	ws.Route(ws.DELETE("/feedback/{feedback-type}/{user-id}/{item-id}").To(s.deleteTypedUserItemFeedback).
		Doc("Delete feedbacks between a user and a item with feedback type.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("feedback-type", "Feedback type").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", Success{}).
		Writes(Success{}))
	// Get feedback by user id
	ws.Route(ws.GET("/user/{user-id}/feedback/{feedback-type}").To(s.getTypedFeedbackByUser).
		Doc("Get feedbacks by user id with feedback type.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("feedback-type", "Feedback type").DataType("string")).
		Returns(http.StatusOK, "OK", []data.Feedback{}).
		Writes([]data.Feedback{}))
	ws.Route(ws.GET("/user/{user-id}/feedback").To(s.getFeedbackByUser).
		Doc("Get feedbacks by user id.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Returns(http.StatusOK, "OK", []data.Feedback{}).
		Writes([]data.Feedback{}))
	// Get feedback by item-id
	ws.Route(ws.GET("/item/{item-id}/feedback/{feedback-type}").To(s.getTypedFeedbackByItem).
		Doc("Get feedbacks by item id with feedback type.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.PathParameter("feedback-type", "Feedback type").DataType("string")).
		Returns(http.StatusOK, "OK", []data.Feedback{}).
		Writes([]data.Feedback{}))
	ws.Route(ws.GET("/item/{item-id}/feedback/").To(s.getFeedbackByItem).
		Doc("Get feedbacks by item id.").
		Metadata(restfulspec.KeyOpenAPITags, []string{FeedbackAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Returns(http.StatusOK, "OK", []data.Feedback{}).
		Writes([]data.Feedback{}))

	// Get collaborative filtering recommendation by user id
	ws.Route(ws.GET("/collaborative-filtering/{user-id}").To(s.getCollaborativeFiltering).
		Doc("Get collaborative filtering recommendation for a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("category", "Category of returned items.").DataType("string")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.GET("/collaborative-filtering/{user-id}/{category}").To(s.getCollaborativeFiltering).
		Deprecate().Doc("Get the collaborative filtering recommendation for a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("category", "Category of returned items.").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	// Get latest items
	ws.Route(ws.GET("/latest").To(s.getLatest).
		Doc("Get latest items.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("category", "Category of returned items").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.GET("/latest/{category}").To(s.getLatest).
		Deprecate().Doc("Get the latest items in category.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("category", "Category of returned items.").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	// Get non-personalized
	ws.Route(ws.GET("/non-personalized/{name}").To(s.getNonPersonalized).
		Doc("Get non-personalized recommendations.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("category", "Category of returned items.").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned users").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned users").DataType("integer")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	// Get item-to-item recommendation
	ws.Route(ws.GET("/item-to-item/{name}/{item-id}").To(s.getItemToItem).
		Doc("Get item-to-item recommendation.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("name", "Name of the item-to-item recommendation").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("category", "Category of returned items").DataType("string")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	// Get user-to-user recommendation
	ws.Route(ws.GET("/user-to-user/{name}/{user-id}").To(s.getUserToUser).
		Doc("Get user-to-user recommendation.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("name", "Name of the user-to-user recommendation").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned users").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned users").DataType("integer")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	// Get neighbors
	ws.Route(ws.GET("/item/{item-id}/neighbors/").To(s.getItemNeighbors).
		Doc("Get neighbors of a item").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("category", "Category of returned items").DataType("string")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.GET("/item/{item-id}/neighbors/{category}").To(s.getItemNeighbors).
		Deprecate().Doc("Get neighbors of a item in category.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("item-id", "Item ID").DataType("string")).
		Param(ws.PathParameter("category", "Category of returned items").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Param(ws.QueryParameter("user-id", "Remove read items of a user").DataType("string")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.GET("/user/{user-id}/neighbors/").To(s.getUserNeighbors).
		Doc("Get neighbors of a user.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned users").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned users").DataType("integer")).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.GET("/recommend/{user-id}").To(s.getRecommend).
		Doc("Get recommendation for user. Set X-API-Version: 2 to return scores.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.HeaderParameter("X-API-Version", "API version (set to 2 to return scores)").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.QueryParameter("category", "Category of the returned items (support multi-categories filtering)").DataType("string")).
		Param(ws.QueryParameter("write-back-type", "Type of write back feedback").DataType("string")).
		Param(ws.QueryParameter("write-back-delay", "Timestamp delay of write back feedback (format 0h0m0s)").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Returns(http.StatusOK, "OK", []string{}).
		Writes([]string{}))
	ws.Route(ws.GET("/recommend/{user-id}/{category}").To(s.getRecommend).
		Deprecate().Doc("Get recommendation for user. Set X-API-Version: 2 to return scores.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.HeaderParameter("X-API-Version", "API version (set to 2 to return scores)").DataType("string")).
		Param(ws.PathParameter("user-id", "User ID").DataType("string")).
		Param(ws.PathParameter("category", "Category of the returned items").DataType("string")).
		Param(ws.QueryParameter("write-back-type", "Type of write back feedback").DataType("string")).
		Param(ws.QueryParameter("write-back-delay", "Timestamp delay of write back feedback (format 0h0m0s)").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Returns(http.StatusOK, "OK", []string{}).
		Writes([]string{}))
	ws.Route(ws.POST("/session/recommend").To(s.sessionRecommend).
		Doc("Get recommendation for session.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Reads([]Feedback{}).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
	ws.Route(ws.POST("/session/recommend/{category}").To(s.sessionRecommend).
		Deprecate().Doc("Get recommendation for session.").
		Metadata(restfulspec.KeyOpenAPITags, []string{RecommendationAPITag}).
		Param(ws.HeaderParameter("X-API-Key", "API key").DataType("string")).
		Param(ws.PathParameter("category", "Category of the returned items").DataType("string")).
		Param(ws.QueryParameter("n", "Number of returned items").DataType("integer")).
		Param(ws.QueryParameter("offset", "Offset of returned items").DataType("integer")).
		Reads([]Feedback{}).
		Returns(http.StatusOK, "OK", []cache.Score{}).
		Writes([]cache.Score{}))
}

// ParseInt parses integers from the query parameter.
func ParseInt(request *restful.Request, name string, fallback int) (value int, err error) {
	valueString := request.QueryParameter(name)
	value, err = strconv.Atoi(valueString)
	if err != nil && valueString == "" {
		value = fallback
		err = nil
	}
	return
}

// ParseDuration parses duration from the query parameter.
func ParseDuration(request *restful.Request, name string) (time.Duration, error) {
	valueString := request.QueryParameter(name)
	if valueString == "" {
		return 0, nil
	}
	return time.ParseDuration(valueString)
}

func (s *RestServer) SearchDocuments(collection, subset string, categories []string,
	iteratee func(item cache.Score) (any, error),
	request *restful.Request, response *restful.Response,
) {
	var (
		ctx    = request.Request.Context()
		n      int
		offset int
		userId string
		err    error
	)

	// parse arguments
	if offset, err = ParseInt(request, "offset", 0); err != nil {
		BadRequest(response, err)
		return
	}
	if n, err = ParseInt(request, "n", s.Config.Server.DefaultN); err != nil {
		BadRequest(response, err)
		return
	}
	userId = request.QueryParameter("user-id")

	readItems := mapset.NewSet[string]()
	if userId != "" {
		feedback, err := s.DataClient.GetUserFeedback(ctx, userId, s.Config.Now())
		if err != nil {
			InternalServerError(response, err)
			return
		}
		for _, f := range feedback {
			readItems.Add(f.ItemId)
		}
	}

	end := offset + n
	if end > 0 && readItems.Cardinality() > 0 {
		end += readItems.Cardinality()
	}

	// Get the sorted list
	items, err := s.CacheClient.SearchScores(ctx, collection, subset, categories, offset, end)
	if err != nil {
		InternalServerError(response, err)
		return
	}

	// Remove read items
	if userId != "" {
		prunedItems := make([]cache.Score, 0, len(items))
		for _, item := range items {
			if !readItems.Contains(item.Id) {
				prunedItems = append(prunedItems, item)
			}
		}
		items = prunedItems
	}

	// Send result
	if n > 0 && len(items) > n {
		items = items[:n]
	}
	if iteratee != nil {
		var results []any
		for _, item := range items {
			result, err := iteratee(item)
			if err != nil {
				InternalServerError(response, err)
				return
			}
			results = append(results, result)
		}
		Ok(response, results)
	} else {
		Ok(response, items)
	}
}

func (s *RestServer) getLatest(request *restful.Request, response *restful.Response) {
	var (
		offset int
		n      int
		err    error
	)
	ctx := request.Request.Context()
	if offset, err = ParseInt(request, "offset", 0); err != nil {
		BadRequest(response, errors.Errorf("invalid offset parameter: %v", err))
		return
	}
	if n, err = ParseInt(request, "n", s.Config.Server.DefaultN); err != nil {
		BadRequest(response, errors.Errorf("invalid n parameter: %v", err))
		return
	}
	categories := ReadCategories(request, nil)
	userId := request.QueryParameter("user-id")

	readItems := mapset.NewSet[string]()
	if userId != "" {
		feedback, err := s.DataClient.GetUserFeedback(ctx, userId, s.Config.Now())
		if err != nil {
			InternalServerError(response, err)
			return
		}
		for _, f := range feedback {
			readItems.Add(f.ItemId)
		}
	}

	limit := offset + n
	if readItems.Cardinality() > 0 {
		limit += readItems.Cardinality()
	}

	var after *time.Time
	if s.Config.Recommend.DataSource.ItemTTL > 0 {
		after = new(time.Now().AddDate(0, 0, -int(s.Config.Recommend.DataSource.ItemTTL)))
	}
	items, err := s.DataClient.GetLatestItems(ctx, limit, categories, after)
	if err != nil {
		InternalServerError(response, err)
		return
	}

	if readItems.Cardinality() > 0 {
		filtered := make([]data.Item, 0, len(items))
		for _, item := range items {
			if !readItems.Contains(item.ItemId) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}

	items = items[min(offset, len(items)):]
	if n > 0 && len(items) > n {
		items = items[:n]
	}

	Ok(response, lo.Map(items, func(item data.Item, _ int) cache.Score {
		return cache.Score{
			Id:    item.ItemId,
			Score: float64(item.Timestamp.Unix()),
		}
	}))
}

func (s *RestServer) getNonPersonalized(request *restful.Request, response *restful.Response) {
	name := request.PathParameter("name")
	categories := ReadCategories(request, []string{""})
	log.ResponseLogger(response).Debug("get leaderboard", zap.String("name", name))
	s.SetLastModified(request, response, cache.Key(cache.NonPersonalizedUpdateTime, name))
	s.SearchDocuments(cache.NonPersonalized, name, categories, nil, request, response)
}

func (s *RestServer) getItemToItem(request *restful.Request, response *restful.Response) {
	name := request.PathParameter("name")
	itemId := request.PathParameter("item-id")
	categories := ReadCategories(request, nil)
	itemToItemConfig := s.Config.Recommend.GetItemToItemConfig(name)
	if itemToItemConfig == nil {
		PageNotFound(response, errors.Errorf("item-to-item recommender %s not found", name))
		return
	}
	s.SearchItemToItem(*itemToItemConfig, itemId, categories, request, response)
}

// FilterVisibleItemsByCategories removes hidden items and items that don't contain all required categories.
func FilterVisibleItemsByCategories(ctx context.Context, dataClient data.Database, scores []cache.Score, categories []string) ([]cache.Score, error) {
	items, err := dataClient.BatchGetItems(ctx, cache.ConvertDocumentsToValues(scores), data.GetOptions{})
	if err != nil {
		return nil, err
	}
	visibleItems := mapset.NewSet[string]()
	for _, item := range items {
		categoryMatched := len(categories) == 0 || lo.EveryBy(categories, func(category string) bool {
			return lo.Contains(item.Categories, category)
		})
		if !item.IsHidden && categoryMatched {
			visibleItems.Add(item.ItemId)
		}
	}
	return lo.Filter(scores, func(score cache.Score, _ int) bool {
		return visibleItems.Contains(score.Id)
	}), nil
}

func (s *RestServer) SearchItemToItem(itemToItemConfig config.ItemToItemConfig, itemId string, categories []string, request *restful.Request, response *restful.Response) {
	ctx := request.Request.Context()
	offset, err := ParseInt(request, "offset", 0)
	if err != nil {
		BadRequest(response, err)
		return
	}
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	readItems := mapset.NewSet[string]()
	if userId := request.QueryParameter("user-id"); userId != "" {
		feedback, err := s.DataClient.GetUserFeedback(ctx, userId, s.Config.Now())
		if err != nil {
			InternalServerError(response, err)
			return
		}
		for _, f := range feedback {
			readItems.Add(f.ItemId)
		}
	}
	queryN := max(offset+n+readItems.Cardinality(), s.Config.Recommend.CacheSize)
	results, err := logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, itemToItemConfig, itemId, nil, queryN)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	results, err = FilterVisibleItemsByCategories(ctx, s.DataClient, results, categories)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	results = lo.Filter(results, func(result cache.Score, _ int) bool {
		return !readItems.Contains(result.Id)
	})
	if offset < len(results) {
		results = results[offset:]
	} else {
		results = nil
	}
	if n > 0 && len(results) > n {
		results = results[:n]
	}
	Ok(response, results)
}

func (s *RestServer) getUserToUser(request *restful.Request, response *restful.Response) {
	name := request.PathParameter("name")
	userId := request.PathParameter("user-id")
	userToUserConfig := s.Config.Recommend.GetUserToUserConfig(name)
	if userToUserConfig == nil {
		PageNotFound(response, errors.Errorf("user-to-user recommender %s not found", name))
		return
	}
	s.SearchUserToUser(*userToUserConfig, userId, request, response)
}

func (s *RestServer) SearchUserToUser(userToUserConfig config.UserToUserConfig, userId string, request *restful.Request, response *restful.Response) {
	offset, err := ParseInt(request, "offset", 0)
	if err != nil {
		BadRequest(response, err)
		return
	}
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	results, err := logics.QueryUserToUser(request.Request.Context(), s.DataClient, s.VectorClient, userToUserConfig, userId, offset+n)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	if offset < len(results) {
		results = results[offset:]
	} else {
		results = nil
	}
	if n > 0 && len(results) > n {
		results = results[:n]
	}
	Ok(response, results)
}

func (s *RestServer) SetLastModified(request *restful.Request, response *restful.Response, key string) {
	lastModified, err := s.CacheClient.Get(request.Request.Context(), key).Time()
	if err != nil {
		log.ResponseLogger(response).Error("failed to get last modified time", zap.Error(err))
		return
	}
	response.AddHeader("Last-Modified", lastModified.Format(time.RFC1123))
}

// get feedback by item-id with feedback type
func (s *RestServer) getTypedFeedbackByItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	feedbackType := request.PathParameter("feedback-type")
	itemId := request.PathParameter("item-id")
	feedback, err := s.DataClient.GetItemFeedback(ctx, itemId, feedbackType)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, feedback)
}

// get feedback by item-id
func (s *RestServer) getFeedbackByItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	itemId := request.PathParameter("item-id")
	feedback, err := s.DataClient.GetItemFeedback(ctx, itemId)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, feedback)
}

// getItemNeighbors gets neighbors of a item from database.
func (s *RestServer) getItemNeighbors(request *restful.Request, response *restful.Response) {
	// Get item id
	itemId := request.PathParameter("item-id")
	categories := ReadCategories(request, nil)
	if len(s.Config.Recommend.ItemToItem) == 0 {
		PageNotFound(response, errors.New("item-to-item recommendation is not enabled"))
		return
	} else {
		itemToItemConfig := s.Config.Recommend.ItemToItem[0]
		s.SearchItemToItem(itemToItemConfig, itemId, categories, request, response)
	}
}

// getUserNeighbors gets neighbors of a user from database.
func (s *RestServer) getUserNeighbors(request *restful.Request, response *restful.Response) {
	// Get item id
	userId := request.PathParameter("user-id")
	if len(s.Config.Recommend.UserToUser) == 0 {
		PageNotFound(response, errors.New("user-to-user recommendation is not enabled"))
		return
	} else {
		s.SearchUserToUser(s.Config.Recommend.UserToUser[0], userId, request, response)
	}
}

// getCollaborativeFiltering gets cached recommended items from database.
func (s *RestServer) getCollaborativeFiltering(request *restful.Request, response *restful.Response) {
	if strings.EqualFold(s.Config.Recommend.Collaborative.Type, "none") {
		PageNotFound(response, errors.New("collaborative filtering recommendation is disabled"))
		return
	}
	// Get user id
	userId := request.PathParameter("user-id")
	categories := ReadCategories(request, nil)
	s.SetLastModified(request, response, cache.Key(cache.RecommendUpdateTime, userId))
	s.SearchDocuments(cache.Recommend, userId, categories, nil, request, response)
}

func (s *RestServer) getRecommend(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// parse arguments
	userId := request.PathParameter("user-id")
	apiVersion := strings.TrimSpace(request.HeaderParameter("X-API-Version"))
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	categories := ReadCategories(request, nil)
	offset, err := ParseInt(request, "offset", 0)
	if err != nil {
		BadRequest(response, err)
		return
	}
	writeBackFeedback := request.QueryParameter("write-back-type")
	writeBackDelay, err := ParseDuration(request, "write-back-delay")
	if err != nil {
		BadRequest(response, err)
		return
	}
	// online recommendation
	recommender, err := logics.NewRecommender(s.Config.Recommend, s.CacheClient, s.DataClient, s.VectorClient, true, userId, categories)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	scores, err := recommender.Recommend(ctx, n+offset)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	if len(scores) > offset {
		scores = scores[offset:]
	} else {
		scores = []cache.Score{}
	}
	results := lo.Map(scores, func(item cache.Score, index int) string {
		return item.Id
	})
	// write back
	if writeBackFeedback != "" {
		startTime := time.Now()
		for _, itemId := range results {
			// insert to data store
			feedback := data.Feedback{
				UserId:       userId,
				ItemId:       itemId,
				FeedbackType: writeBackFeedback,
				Timestamp:    startTime.Add(writeBackDelay),
			}
			err = s.DataClient.BatchInsertFeedback(ctx, []data.Feedback{feedback}, false, false, false)
			if err != nil {
				InternalServerError(response, err)
				return
			}
		}
	}
	// Send result
	if apiVersion == "2" {
		Ok(response, scores)
		return
	}
	Ok(response, results)
}

func (s *RestServer) sessionRecommend(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if len(s.Config.Recommend.ItemToItem) == 0 {
		PageNotFound(response, errors.New("item-to-item recommendation is not enabled"))
		return
	}
	itemToItemConfig := s.Config.Recommend.ItemToItem[0]

	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// parse arguments
	var feedbacks []Feedback
	if err := request.ReadEntity(&feedbacks); err != nil {
		BadRequest(response, err)
		return
	}
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	category := request.PathParameter("category")
	var categories []string
	if category != "" {
		categories = []string{category}
	}
	offset, err := ParseInt(request, "offset", 0)
	if err != nil {
		BadRequest(response, err)
		return
	}

	// pre-process feedback
	dataFeedback := make([]data.Feedback, len(feedbacks))
	for i := range dataFeedback {
		var err error
		dataFeedback[i], err = feedbacks[i].ToDataFeedback()
		if err != nil {
			BadRequest(response, err)
			return
		}
	}
	data.SortFeedbacks(dataFeedback)

	// item-based recommendation
	var excludeSet = mapset.NewSet[string]()
	var userFeedback []data.Feedback
	for _, feedback := range dataFeedback {
		excludeSet.Add(feedback.ItemId)
		if expression.MatchFeedbackTypeExpressions(s.Config.Recommend.DataSource.PositiveFeedbackTypes, feedback.FeedbackType, feedback.Value) {
			userFeedback = append(userFeedback, feedback)
		}
	}
	// collect candidates
	candidates := make(map[string]float64)
	usedFeedbackCount := 0
	for _, feedback := range userFeedback {
		// load similar items
		similarItems, err := logics.QueryItemToItem(ctx, s.DataClient, s.VectorClient, itemToItemConfig, feedback.ItemId, nil, s.Config.Recommend.CacheSize)
		if err != nil {
			BadRequest(response, err)
			return
		}
		similarItems, err = FilterVisibleItemsByCategories(ctx, s.DataClient, similarItems, categories)
		if err != nil {
			InternalServerError(response, err)
			return
		}
		// add unseen items
		// similarItems = s.FilterOutHiddenScores(response, similarItems, "")
		for _, item := range similarItems {
			if !excludeSet.Contains(item.Id) {
				candidates[item.Id] += item.Score
			}
		}
		// finish recommendation if the number of used feedbacks is enough
		if len(similarItems) > 0 {
			usedFeedbackCount++
			if usedFeedbackCount >= s.Config.Recommend.ContextSize {
				break
			}
		}
	}
	// collect top k
	filter := heap.NewTopKFilter[string, float64](n + offset)
	for id, score := range candidates {
		filter.Push(id, score)
	}
	scores := filter.PopAll()
	result := lo.Map(scores, func(score heap.Elem[string, float64], _ int) cache.Score {
		return cache.Score{
			Id:    score.Value,
			Score: score.Weight,
		}
	})
	if len(result) > offset {
		result = result[offset:]
	} else {
		result = nil
	}
	result = result[:min(len(result), n)]
	// Send result
	Ok(response, result)
}

// Success is the returned data structure for data insert operations.
type Success struct {
	RowAffected int
}

func (s *RestServer) checkLabelsSize(labels any) error {
	limit := s.Config.Quota.MaxLabelsSize
	if limit <= 0 || labels == nil {
		return nil
	}
	buf := jsonutil.MustMarshal(labels)
	if len(buf) > limit {
		return errors.Errorf("labels size exceeds limit (%d > %d bytes)", len(buf), limit)
	}
	return nil
}

func (s *RestServer) checkCategoriesSize(categories []string) error {
	countLimit := s.Config.Quota.MaxCategoriesCount
	if countLimit > 0 && len(categories) > countLimit {
		return errors.Errorf("item categories count exceeds limit (%d > %d)",
			len(categories), countLimit)
	}
	sizeLimit := s.Config.Quota.MaxCategoriesSize
	if sizeLimit <= 0 {
		return nil
	}
	for _, category := range categories {
		if len(category) > sizeLimit {
			return errors.Errorf("category size exceeds limit (%d > %d bytes)", len(category), sizeLimit)
		}
	}
	return nil
}

func (s *RestServer) checkCommentSize(comment string) error {
	limit := s.Config.Quota.MaxCommentSize
	if limit > 0 && len(comment) > limit {
		return errors.Errorf("comment size exceeds limit (%d > %d bytes)", len(comment), limit)
	}
	return nil
}

func (s *RestServer) checkItemSize(item data.Item) error {
	if err := s.checkLabelsSize(item.Labels); err != nil {
		return err
	}
	if err := s.checkCommentSize(item.Comment); err != nil {
		return err
	}
	if err := s.checkCategoriesSize(item.Categories); err != nil {
		return err
	}
	return nil
}

func (s *RestServer) checkUserSize(user data.User) error {
	if err := s.checkLabelsSize(user.Labels); err != nil {
		return err
	}
	if err := s.checkCommentSize(user.Comment); err != nil {
		return err
	}
	return nil
}

func (s *RestServer) checkUserCountLimit(ctx context.Context, userIds []string) error {
	limit := s.Config.Quota.MaxUsersCount
	if limit <= 0 {
		return nil
	}
	totalUsers, err := s.DataClient.CountUsers(ctx)
	if err != nil {
		log.Logger().Warn("failed to check user count limit", zap.Error(err))
		return nil
	}
	if totalUsers+len(userIds) > limit {
		return errors.Errorf("users count exceeds limit (%d > %d)", totalUsers+len(userIds), limit)
	}
	return nil
}

func (s *RestServer) checkItemCountLimit(ctx context.Context, itemIds []string) error {
	limit := s.Config.Quota.MaxItemsCount
	if limit <= 0 {
		return nil
	}
	totalItems, err := s.DataClient.CountItems(ctx)
	if err != nil {
		log.Logger().Warn("failed to check item count limit", zap.Error(err))
		return nil
	}
	if totalItems+len(itemIds) > limit {
		return errors.Errorf("items count exceeds limit (%d > %d)", totalItems+len(itemIds), limit)
	}
	return nil
}

func (s *RestServer) insertUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	temp := data.User{}
	// get userInfo from request and put into temp
	if err := request.ReadEntity(&temp); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	if err := data.ValidateLabels(temp.Labels); err != nil {
		BadRequest(response, err)
		return
	}
	if err := s.checkUserSize(temp); err != nil {
		TooManyRequests(response, err)
		return
	}
	if err := s.checkUserCountLimit(ctx, []string{temp.UserId}); err != nil {
		TooManyRequests(response, err)
		return
	}
	if err := s.DataClient.BatchInsertUsers(ctx, []data.User{temp}); err != nil {
		InternalServerError(response, err)
		return
	}
	// insert modify timestamp
	if err := s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, temp.UserId), time.Now())); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: 1})
}

func (s *RestServer) modifyUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// get user id
	userId := request.PathParameter("user-id")
	// modify user
	var mergeLabels bool
	if values := request.QueryParameters("mergeLabels"); len(values) > 0 {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			BadRequest(response, errors.New("mergeLabels must be true or false"))
			return
		}
		mergeLabels = values[0] == "true"
	}
	var patch data.UserPatch
	if err := request.ReadEntity(&patch); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	if err := data.ValidateLabels(patch.Labels); err != nil {
		BadRequest(response, err)
		return
	}
	if err := s.checkLabelsSize(patch.Labels); err != nil {
		TooManyRequests(response, err)
		return
	}
	if patch.Comment != nil {
		if err := s.checkCommentSize(*patch.Comment); err != nil {
			TooManyRequests(response, err)
			return
		}
	}
	if err := s.DataClient.ModifyUser(ctx, userId, patch, mergeLabels); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			PageNotFound(response, err)
		case errors.Is(err, storage.ErrInvalidArgument):
			BadRequest(response, err)
		default:
			InternalServerError(response, err)
		}
		return
	}
	// insert modify timestamp
	if err := s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyUserTime, userId), time.Now())); err != nil {
		log.ResponseLogger(response).Warn("failed to cache modification time", zap.Error(err))
	}
	Ok(response, Success{RowAffected: 1})
}

func (s *RestServer) getUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// get user id
	userId := request.PathParameter("user-id")
	// get user
	user, err := s.DataClient.GetUser(ctx, userId)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			PageNotFound(response, err)
		} else {
			InternalServerError(response, err)
		}
		return
	}
	Ok(response, user)
}

func (s *RestServer) insertUsers(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	var temp []data.User
	// get param from request and put into temp
	if err := request.ReadEntity(&temp); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	for _, user := range temp {
		if err := data.ValidateLabels(user.Labels); err != nil {
			BadRequest(response, err)
			return
		}
		if err := s.checkUserSize(user); err != nil {
			TooManyRequests(response, err)
			return
		}
	}
	if err := s.checkUserCountLimit(ctx, lo.Map(temp, func(user data.User, index int) string {
		return user.UserId
	})); err != nil {
		TooManyRequests(response, err)
		return
	}
	// range temp and achieve user
	if err := s.DataClient.BatchInsertUsers(ctx, temp); err != nil {
		InternalServerError(response, err)
		return
	}
	// insert modify timestamp
	values := make([]cache.Value, len(temp))
	for i, user := range temp {
		values[i] = cache.Time(cache.Key(cache.LastModifyUserTime, user.UserId), time.Now())
	}
	if err := s.CacheClient.Set(ctx, values...); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: len(temp)})
}

type UserIterator struct {
	Cursor string
	Users  []data.User
}

func (s *RestServer) getUsers(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	cursor := request.QueryParameter("cursor")
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	// get all users
	cursor, users, err := s.DataClient.GetUsers(ctx, cursor, n)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, UserIterator{Cursor: cursor, Users: users})
}

// delete a user by user-id
func (s *RestServer) deleteUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// get user-id and put into temp
	userId := request.PathParameter("user-id")
	if err := s.DataClient.DeleteUser(ctx, userId); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: 1})
}

// get feedback by user-id with feedback type
func (s *RestServer) getTypedFeedbackByUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	feedbackType := request.PathParameter("feedback-type")
	var feednackTypeExpr expression.FeedbackTypeExpression
	if err := feednackTypeExpr.FromString(feedbackType); err != nil {
		BadRequest(response, err)
		return
	}
	userId := request.PathParameter("user-id")
	feedback, err := s.DataClient.GetUserFeedback(ctx, userId, s.Config.Now(), feednackTypeExpr)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, feedback)
}

// get feedback by user-id
func (s *RestServer) getFeedbackByUser(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	userId := request.PathParameter("user-id")
	feedback, err := s.DataClient.GetUserFeedback(ctx, userId, s.Config.Now())
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, feedback)
}

// Item is the data structure for the item but stores the timestamp using string.
type Item struct {
	ItemId     string
	IsHidden   bool
	Categories []string
	Timestamp  string
	Labels     any
	Comment    string
}

func (s *RestServer) batchInsertItems(ctx context.Context, response *restful.Response, temp []Item) {
	var (
		count                int
		items                = make([]data.Item, 0, len(temp))
		loadExistedItemsTime time.Duration
		parseTimesatmpTime   time.Duration
		insertItemsTime      time.Duration
		insertCacheTime      time.Duration
	)
	// load existed items
	start := time.Now()
	existedItems, err := s.DataClient.BatchGetItems(ctx, lo.Map(temp, func(t Item, i int) string {
		return t.ItemId
	}), data.GetOptions{})
	if err != nil {
		InternalServerError(response, err)
		return
	}
	existedItemsSet := make(map[string]data.Item)
	for _, item := range existedItems {
		existedItemsSet[item.ItemId] = item
	}
	if err = s.checkItemCountLimit(ctx, lo.Map(temp, func(item Item, index int) string {
		return item.ItemId
	})); err != nil {
		TooManyRequests(response, err)
		return
	}
	loadExistedItemsTime = time.Since(start)

	start = time.Now()
	for _, item := range temp {
		// parse datetime
		var timestamp time.Time
		var err error
		if item.Timestamp != "" {
			if timestamp, err = dateparse.ParseAny(item.Timestamp); err != nil {
				BadRequest(response, err)
				return
			}
		}
		dataItem := data.Item{
			ItemId:     item.ItemId,
			IsHidden:   item.IsHidden,
			Categories: item.Categories,
			Timestamp:  timestamp,
			Labels:     item.Labels,
			Comment:    item.Comment,
		}
		if err = s.checkItemSize(dataItem); err != nil {
			TooManyRequests(response, err)
			return
		}
		items = append(items, dataItem)
		// update items cache
		if err = s.CacheClient.UpdateScores(ctx, cache.ItemCache, nil, item.ItemId, cache.ScorePatch{
			Categories: withWildCard(item.Categories),
			IsHidden:   &item.IsHidden,
		}); err != nil {
			InternalServerError(response, err)
			return
		}
		count++
	}
	parseTimesatmpTime = time.Since(start)

	// insert items
	start = time.Now()
	if err = s.DataClient.BatchInsertItems(ctx, items); err != nil {
		InternalServerError(response, err)
		return
	}
	insertItemsTime = time.Since(start)

	// insert modify timestamp
	start = time.Now()
	values := make([]cache.Value, len(items))
	for i, item := range items {
		values[i] = cache.Time(cache.Key(cache.LastModifyItemTime, item.ItemId), time.Now())
	}
	if err = s.CacheClient.Set(ctx, values...); err != nil {
		InternalServerError(response, err)
		return
	}

	insertCacheTime = time.Since(start)
	log.ResponseLogger(response).Info("batch insert items",
		zap.Duration("load_existed_items_time", loadExistedItemsTime),
		zap.Duration("parse_timestamp_time", parseTimesatmpTime),
		zap.Duration("insert_items_time", insertItemsTime),
		zap.Duration("insert_cache_time", insertCacheTime))
	Ok(response, Success{RowAffected: count})
}

func (s *RestServer) insertItems(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	var items []Item
	if err := request.ReadEntity(&items); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	for _, user := range items {
		if err := data.ValidateLabels(user.Labels); err != nil {
			BadRequest(response, err)
			return
		}
	}
	// Insert items
	s.batchInsertItems(ctx, response, items)
}

func (s *RestServer) insertItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	var item Item
	var err error
	if err = request.ReadEntity(&item); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	if err := data.ValidateLabels(item.Labels); err != nil {
		BadRequest(response, err)
		return
	}
	s.batchInsertItems(ctx, response, []Item{item})
}

func (s *RestServer) modifyItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	itemId := request.PathParameter("item-id")
	var mergeLabels bool
	if values := request.QueryParameters("mergeLabels"); len(values) > 0 {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			BadRequest(response, errors.New("mergeLabels must be true or false"))
			return
		}
		mergeLabels = values[0] == "true"
	}
	var patch data.ItemPatch
	if err := request.ReadEntity(&patch); err != nil {
		BadRequest(response, err)
		return
	}
	// validate labels
	if err := data.ValidateLabels(patch.Labels); err != nil {
		BadRequest(response, err)
		return
	}
	if err := s.checkLabelsSize(patch.Labels); err != nil {
		TooManyRequests(response, err)
		return
	}
	if patch.Comment != nil {
		if err := s.checkCommentSize(*patch.Comment); err != nil {
			TooManyRequests(response, err)
			return
		}
	}
	if patch.Categories != nil {
		if err := s.checkCategoriesSize(patch.Categories); err != nil {
			TooManyRequests(response, err)
			return
		}
	}
	// remove hidden item from cache
	if patch.IsHidden != nil {
		if err := s.CacheClient.UpdateScores(ctx, cache.ItemCache, nil, itemId, cache.ScorePatch{IsHidden: patch.IsHidden}); err != nil {
			InternalServerError(response, err)
			return
		}
	}
	// update categories in cache
	if patch.Categories != nil {
		if err := s.CacheClient.UpdateScores(ctx, cache.ItemCache, nil, itemId, cache.ScorePatch{Categories: withWildCard(patch.Categories)}); err != nil {
			InternalServerError(response, err)
			return
		}
	}
	// modify item
	if err := s.DataClient.ModifyItem(ctx, itemId, patch, mergeLabels); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			PageNotFound(response, err)
		case errors.Is(err, storage.ErrInvalidArgument):
			BadRequest(response, err)
		default:
			InternalServerError(response, err)
		}
		return
	}
	// insert modify timestamp
	if err := s.CacheClient.Set(ctx, cache.Time(cache.Key(cache.LastModifyItemTime, itemId), time.Now())); err != nil {
		log.ResponseLogger(response).Warn("failed to cache modification time", zap.Error(err))
	}
	Ok(response, Success{RowAffected: 1})
}

// ItemIterator is the iterator for items.
type ItemIterator struct {
	Cursor string
	Items  []data.Item
}

func (s *RestServer) getItems(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	query := request.QueryParameter("q")
	if query != "" {
		if index := request.QueryParameter("index"); index != "" {
			s.searchEmbedding(ctx, response, query, index, n)
		} else {
			s.searchFullText(ctx, response, query, n)
		}
		return
	}
	cursor := request.QueryParameter("cursor")
	cursor, items, err := s.DataClient.GetItems(ctx, cursor, n, nil)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, ItemIterator{Cursor: cursor, Items: items})
}

func (s *RestServer) searchEmbedding(ctx context.Context, response *restful.Response, query, index string, n int) {
	indexConfig := s.Config.Recommend.GetItemToItemConfig(index)
	if indexConfig == nil {
		BadRequest(response, errors.Errorf("item search index %s not found", index))
		return
	}
	if indexConfig.Type != "embedding" {
		BadRequest(response, errors.Errorf("item search index %s must be an embedding item-to-item recommender", index))
		return
	}
	if n <= 0 {
		Ok(response, ItemIterator{Items: []data.Item{}})
		return
	}
	clientConfig := openai.DefaultConfig(s.Config.OpenAI.AuthToken)
	clientConfig.BaseURL = s.Config.OpenAI.BaseURL
	client := openai.NewClientWithConfig(clientConfig)
	embedding, err := client.CreateEmbeddings(ctx, openai.EmbeddingRequest{
		Input:      query,
		Model:      openai.EmbeddingModel(s.Config.OpenAI.EmbeddingModel),
		Dimensions: s.Config.OpenAI.EmbeddingDimensions,
	})
	if err != nil {
		InternalServerError(response, err)
		return
	}
	if len(embedding.Data) == 0 || len(embedding.Data[0].Embedding) == 0 {
		InternalServerError(response, errors.New("embedding response contains no embedding"))
		return
	}
	results, err := s.VectorClient.QueryVectors(ctx, vectors.ItemToItemCollection(index), vectors.Vector{
		Values: embedding.Data[0].Embedding,
	}, nil, n)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	items, err := s.DataClient.BatchGetItems(ctx, lo.Map(results, func(result vectors.ScoredVector, _ int) string {
		return result.Id
	}), data.GetOptions{})
	if err != nil {
		InternalServerError(response, err)
		return
	}
	byID := lo.KeyBy(items, func(item data.Item) string { return item.ItemId })
	ordered := make([]data.Item, 0, len(results))
	for _, result := range results {
		if item, exists := byID[result.Id]; exists && !item.IsHidden {
			ordered = append(ordered, item)
		}
	}
	Ok(response, ItemIterator{Items: ordered})
}

func (s *RestServer) searchFullText(ctx context.Context, response *restful.Response, query string, n int) {
	if len(s.Config.Recommend.Search.Columns) == 0 {
		BadRequest(response, errors.New("item search is not supported because [recommend.search].columns is empty"))
		return
	}
	scoredItems, err := s.DataClient.SearchItems(ctx, query, n)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	items := lo.Map(scoredItems, func(item data.ScoredItem, _ int) data.Item {
		return item.Item
	})
	Ok(response, ItemIterator{Items: items})
}

func (s *RestServer) getItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Get item id
	itemId := request.PathParameter("item-id")
	// Get item
	item, err := s.DataClient.GetItem(ctx, itemId)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			PageNotFound(response, err)
		} else {
			InternalServerError(response, err)
		}
		return
	}
	Ok(response, item)
}

func (s *RestServer) deleteItem(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	itemId := request.PathParameter("item-id")
	// delete item from database
	if err := s.DataClient.DeleteItem(ctx, itemId); err != nil {
		InternalServerError(response, err)
		return
	}
	// delete item from cache
	if err := s.CacheClient.DeleteScores(ctx, cache.ItemCache, cache.ScoreCondition{Id: &itemId}); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: 1})
}

func (s *RestServer) insertItemCategory(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// fetch item id and category
	itemId := request.PathParameter("item-id")
	category := request.PathParameter("category")
	// fetch item
	item, err := s.DataClient.GetItem(ctx, itemId)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	if !lo.Contains(item.Categories, category) {
		item.Categories = append(item.Categories, category)
	}
	if err = s.checkItemSize(item); err != nil {
		TooManyRequests(response, err)
		return
	}
	// insert category to database
	if err = s.DataClient.BatchInsertItems(ctx, []data.Item{item}); err != nil {
		InternalServerError(response, err)
		return
	}
	// insert category to cache
	if err = s.CacheClient.UpdateScores(ctx, cache.ItemCache, nil, itemId, cache.ScorePatch{Categories: withWildCard(item.Categories)}); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: 1})
}

func (s *RestServer) deleteItemCategory(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// fetch item id and category
	itemId := request.PathParameter("item-id")
	category := request.PathParameter("category")
	// fetch item
	item, err := s.DataClient.GetItem(ctx, itemId)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	categories := make([]string, 0, len(item.Categories))
	for _, cat := range item.Categories {
		if cat != category {
			categories = append(categories, cat)
		}
	}
	item.Categories = categories
	// delete category from cache
	if err = s.CacheClient.UpdateScores(ctx, cache.ItemCache, nil, itemId, cache.ScorePatch{Categories: withWildCard(categories)}); err != nil {
		InternalServerError(response, err)
		return
	}
	// delete category from database
	if err = s.DataClient.BatchInsertItems(ctx, []data.Item{item}); err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, Success{RowAffected: 1})
}

// Feedback is the data structure for the feedback but stores the timestamp using string.
type Feedback struct {
	data.FeedbackKey
	Value     float64
	Timestamp string
	Labels    any
	Comment   string
}

func (f Feedback) ToDataFeedback() (data.Feedback, error) {
	if math.IsNaN(f.Value) || math.IsInf(f.Value, 0) {
		return data.Feedback{}, errors.New("feedback value must be finite")
	}
	var feedback data.Feedback
	feedback.FeedbackKey = f.FeedbackKey
	feedback.Value = f.Value
	feedback.Labels = f.Labels
	feedback.Comment = f.Comment
	if f.Timestamp != "" {
		var err error
		feedback.Timestamp, err = dateparse.ParseAny(f.Timestamp)
		if err != nil {
			return data.Feedback{}, err
		}
	}
	return feedback, nil
}

func (s *RestServer) insertFeedback(overwrite bool) func(request *restful.Request, response *restful.Response) {
	return func(request *restful.Request, response *restful.Response) {
		ctx := context.Background()
		if request != nil && request.Request != nil {
			ctx = request.Request.Context()
		}
		// add ratings
		var feedbackLiterTime []Feedback
		if err := request.ReadEntity(&feedbackLiterTime); err != nil {
			BadRequest(response, err)
			return
		}
		// parse datetime
		var err error
		feedback := make([]data.Feedback, len(feedbackLiterTime))
		users := mapset.NewSet[string]()
		items := mapset.NewSet[string]()
		for i := range feedback {
			users.Add(feedbackLiterTime[i].UserId)
			items.Add(feedbackLiterTime[i].ItemId)
			feedback[i], err = feedbackLiterTime[i].ToDataFeedback()
			if err != nil {
				BadRequest(response, err)
				return
			}
			if err = data.ValidateLabels(feedback[i].Labels); err != nil {
				BadRequest(response, err)
				return
			}
			if err = s.checkLabelsSize(feedback[i].Labels); err != nil {
				TooManyRequests(response, err)
				return
			}
			if err = s.checkCommentSize(feedback[i].Comment); err != nil {
				TooManyRequests(response, err)
				return
			}
		}
		if s.Config.Server.AutoInsertUser {
			if err = s.checkUserCountLimit(ctx, users.ToSlice()); err != nil {
				TooManyRequests(response, err)
				return
			}
		}
		if s.Config.Server.AutoInsertItem {
			if err = s.checkItemCountLimit(ctx, items.ToSlice()); err != nil {
				TooManyRequests(response, err)
				return
			}
		}
		// insert feedback to data store
		err = s.DataClient.BatchInsertFeedback(ctx, feedback,
			s.Config.Server.AutoInsertUser,
			s.Config.Server.AutoInsertItem, overwrite)
		if err != nil {
			InternalServerError(response, err)
			return
		}
		values := make([]cache.Value, 0, users.Cardinality()+items.Cardinality())
		for _, userId := range users.ToSlice() {
			values = append(values, cache.Time(cache.Key(cache.LastModifyUserTime, userId), time.Now()))
		}
		for _, itemId := range items.ToSlice() {
			values = append(values, cache.Time(cache.Key(cache.LastModifyItemTime, itemId), time.Now()))
		}
		if err = s.CacheClient.Set(ctx, values...); err != nil {
			InternalServerError(response, err)
			return
		}
		log.ResponseLogger(response).Info("Insert feedback successfully", zap.Int("num_feedback", len(feedback)))
		Ok(response, Success{RowAffected: len(feedback)})
	}
}

// FeedbackIterator is the iterator for feedback.
type FeedbackIterator struct {
	Cursor   string
	Feedback []data.Feedback
}

func (s *RestServer) getFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	cursor := request.QueryParameter("cursor")
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	cursor, feedback, err := s.DataClient.GetFeedback(ctx, cursor, n, nil, s.Config.Now())
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, FeedbackIterator{Cursor: cursor, Feedback: feedback})
}

func (s *RestServer) getTypedFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	feedbackType := request.PathParameter("feedback-type")
	cursor := request.QueryParameter("cursor")
	n, err := ParseInt(request, "n", s.Config.Server.DefaultN)
	if err != nil {
		BadRequest(response, err)
		return
	}
	cursor, feedback, err := s.DataClient.GetFeedback(ctx, cursor, n, nil, s.Config.Now(), feedbackType)
	if err != nil {
		InternalServerError(response, err)
		return
	}
	Ok(response, FeedbackIterator{Cursor: cursor, Feedback: feedback})
}

func (s *RestServer) getUserItemFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	userId := request.PathParameter("user-id")
	itemId := request.PathParameter("item-id")
	if feedback, err := s.DataClient.GetUserItemFeedback(ctx, userId, itemId); err != nil {
		InternalServerError(response, err)
	} else {
		Ok(response, feedback)
	}
}

func (s *RestServer) deleteUserItemFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	userId := request.PathParameter("user-id")
	itemId := request.PathParameter("item-id")
	if deleteCount, err := s.DataClient.DeleteUserItemFeedback(ctx, userId, itemId); err != nil {
		InternalServerError(response, err)
	} else {
		Ok(response, Success{RowAffected: deleteCount})
	}
}

func (s *RestServer) getTypedUserItemFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	feedbackType := request.PathParameter("feedback-type")
	userId := request.PathParameter("user-id")
	itemId := request.PathParameter("item-id")
	if feedback, err := s.DataClient.GetUserItemFeedback(ctx, userId, itemId, feedbackType); err != nil {
		InternalServerError(response, err)
	} else if len(feedback) == 0 {
		Ok(response, struct{}{})
	} else {
		Ok(response, feedback[0])
	}
}

func (s *RestServer) deleteTypedUserItemFeedback(request *restful.Request, response *restful.Response) {
	ctx := context.Background()
	if request != nil && request.Request != nil {
		ctx = request.Request.Context()
	}
	// Parse parameters
	feedbackType := request.PathParameter("feedback-type")
	userId := request.PathParameter("user-id")
	itemId := request.PathParameter("item-id")
	if deleteCount, err := s.DataClient.DeleteUserItemFeedback(ctx, userId, itemId, feedbackType); err != nil {
		InternalServerError(response, err)
	} else {
		Ok(response, Success{deleteCount})
	}
}

type HealthStatus struct {
	Ready               bool
	DataStoreError      error
	CacheStoreError     error
	DataStoreConnected  bool
	CacheStoreConnected bool
}

func (s *RestServer) checkHealth() HealthStatus {
	healthStatus := HealthStatus{}
	healthStatus.DataStoreError = s.DataClient.Ping()
	healthStatus.CacheStoreError = s.CacheClient.Ping()
	healthStatus.DataStoreConnected = healthStatus.DataStoreError == nil
	healthStatus.CacheStoreConnected = healthStatus.CacheStoreError == nil
	healthStatus.Ready = healthStatus.DataStoreConnected && healthStatus.CacheStoreConnected
	return healthStatus
}

func (s *RestServer) checkReady(_ *restful.Request, response *restful.Response) {
	healthStatus := s.checkHealth()
	if healthStatus.Ready {
		Ok(response, healthStatus)
	} else {
		errReason, err := json.Marshal(healthStatus)
		if err != nil {
			Error(response, http.StatusInternalServerError, err)
		} else {
			Error(response, http.StatusServiceUnavailable, errors.New(string(errReason)))
		}
	}
}

func (s *RestServer) checkLive(_ *restful.Request, response *restful.Response) {
	healthStatus := s.checkHealth()
	Ok(response, healthStatus)
}

// BadRequest returns a bad request error.
func BadRequest(response *restful.Response, err error) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	log.ResponseLogger(response).Error("bad request", zap.Error(err))
	if err = response.WriteError(http.StatusBadRequest, err); err != nil {
		log.ResponseLogger(response).Error("failed to write error", zap.Error(err))
	}
}

// TooManyRequests returns a too many requests error.
func TooManyRequests(response *restful.Response, err error) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	log.ResponseLogger(response).Error("too many requests", zap.Error(err))
	if err = response.WriteError(http.StatusTooManyRequests, err); err != nil {
		log.ResponseLogger(response).Error("failed to write error", zap.Error(err))
	}
}

// InternalServerError returns a internal server error.
func InternalServerError(response *restful.Response, err error) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	log.ResponseLogger(response).Error("internal server error", zap.Error(err))
	if err = response.WriteError(http.StatusInternalServerError, err); err != nil {
		log.ResponseLogger(response).Error("failed to write error", zap.Error(err))
	}
}

// PageNotFound returns a not found error.
func PageNotFound(response *restful.Response, err error) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	if err := response.WriteError(http.StatusNotFound, err); err != nil {
		log.ResponseLogger(response).Error("failed to write error", zap.Error(err))
	}
}

// Ok sends a successful entity in the negotiated representation.
func Ok(response *restful.Response, content any) {
	response.AddHeader("Access-Control-Allow-Origin", "*")
	response.Header().Add("Vary", "Accept")
	writer, ok := response.EntityWriter()
	if !ok {
		// Standalone responses (without a selected route) historically use JSON.
		writer = restful.NewEntityAccessorJSON(restful.MIME_JSON)
	}
	if err := writer.Write(response, http.StatusOK, content); err != nil {
		InternalServerError(response, err)
	}
}

func Error(response *restful.Response, httpStatus int, responseError error) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	if err := response.WriteError(httpStatus, responseError); err != nil {
		log.ResponseLogger(response).Error("failed to write error", zap.Error(err))
	}
}

// Text returns a plain text.
func Text(response *restful.Response, content string) {
	response.Header().Set("Access-Control-Allow-Origin", "*")
	if _, err := response.Write([]byte(content)); err != nil {
		log.ResponseLogger(response).Error("failed to write text", zap.Error(err))
	}
}

func withWildCard(categories []string) []string {
	result := make([]string, len(categories), len(categories)+1)
	copy(result, categories)
	result = append(result, "")
	return result
}

// ReadCategories tries to read categories from the request. If the category is not found, it returns an empty string.
func ReadCategories(request *restful.Request, defaultCategories []string) []string {
	if pathValue := request.PathParameter("category"); pathValue != "" {
		return []string{pathValue}
	} else if queryValues := request.QueryParameters("category"); len(queryValues) > 0 {
		return lo.Filter(queryValues, func(cat string, _ int) bool {
			return len(cat) > 0
		})
	} else {
		return defaultCategories
	}
}
