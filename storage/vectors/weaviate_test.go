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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/log"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"github.com/weaviate/weaviate-go-client/v4/weaviate"
	"github.com/weaviate/weaviate-go-client/v4/weaviate/auth"
)

var (
	weaviateUri string
)

func init() {
	// os.Setenv("WEAVIATE_URI", "weaviate://127.0.0.1:8080")
	weaviateUri = os.Getenv("WEAVIATE_URI")
}

type WeaviateTestSuite struct {
	vectorsTestSuite
}

func (suite *WeaviateTestSuite) TestSparse() {
	suite.T().Skip("sparse vectors are not supported")
}

func (suite *WeaviateTestSuite) SetupSuite() {
	log.SetTestLogger(suite.T())
	var err error
	suite.Database, err = Open(weaviateUri, "gorse_")
	suite.NoError(err)
}

func (suite *WeaviateTestSuite) TestQuantization() {
	suite.testQuantization(QuantizationNone, 0)
	suite.testQuantization(QuantizationSQ, 0)
	suite.testQuantization(QuantizationRQ, 0)
	suite.testQuantization(QuantizationRQ, 1)
	suite.testQuantization(QuantizationRQ, 8)
	suite.testQuantization(QuantizationPQ, 0)
}

func TestWeaviateDescribeCache(t *testing.T) {
	var gets atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/schema", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /v1/schema/Items", func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			return
		}
		gets.Add(1)
		_, _ = io.WriteString(w, `{"class":"Items","vectorIndexConfig":{"distance":"cosine"}}`)
	})
	mux.HandleFunc("DELETE /v1/schema/Items", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := weaviate.NewClient(weaviate.Config{Host: strings.TrimPrefix(server.URL, "http://"), Scheme: "http"})
	require.NoError(t, err)
	db := &Weaviate{client: client}
	ctx := t.Context()
	require.NoError(t, db.AddCollection(ctx, "items", 3, Dot, VectorConfig{}))
	for _, name := range []string{"Items", "items"} {
		info, err := db.DescribeCollection(ctx, name)
		require.NoError(t, err)
		require.Equal(t, name, info.Name)
		require.Equal(t, Dot, info.Distance)
		info.Distance = Euclidean
	}
	require.Zero(t, gets.Load())
	require.NoError(t, db.DeleteCollection(ctx, "Items"))
	gets.Store(0) // The existence check during deletion can also fetch the class.
	for _, name := range []string{"items", "Items"} {
		info, err := db.DescribeCollection(ctx, name)
		require.NoError(t, err)
		require.Equal(t, name, info.Name)
		require.Equal(t, Cosine, info.Distance)
	}
	require.EqualValues(t, 1, gets.Load())
}

func TestWeaviateURL(t *testing.T) {
	config, err := weaviateConfig("weaviate://localhost:8080")
	require.NoError(t, err)
	require.Equal(t, &weaviate.Config{Host: "localhost:8080", Scheme: "http"}, config)

	config, err = weaviateConfig("weaviates://example.com")
	require.NoError(t, err)
	require.Equal(t, &weaviate.Config{Host: "example.com", Scheme: "https"}, config)

	config, err = weaviateConfig("weaviates://[::1]:8443")
	require.NoError(t, err)
	require.Equal(t, &weaviate.Config{Host: "[::1]:8443", Scheme: "https"}, config)

	config, err = weaviateConfig("weaviates://example.com:8443?apiKey=a%2Bb%26c&timeout=1500ms&startupTimeout=5s")
	require.NoError(t, err)
	require.Equal(t, &weaviate.Config{
		Host: "example.com:8443", Scheme: "https", AuthConfig: auth.ApiKey{Value: "a+b&c"},
		Timeout: 1500 * time.Millisecond, StartupTimeout: 5 * time.Second,
	}, config)

	config, err = weaviateConfig("weaviate://localhost:8080?apiKey=&timeout=0s&startupTimeout=0")
	require.NoError(t, err)
	require.Equal(t, &weaviate.Config{Host: "localhost:8080", Scheme: "http"}, config)
}

func TestWeaviate(t *testing.T) {
	if weaviateUri == "" {
		t.Skip("WEAVIATE_URI is not set, skipping Weaviate test")
	}
	suite.Run(t, new(WeaviateTestSuite))
}
