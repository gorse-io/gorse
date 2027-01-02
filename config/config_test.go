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

package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/log"
	"github.com/sclevine/yj/convert"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestRedacted(t *testing.T) {
	conf := &Config{
		Database: DatabaseConfig{
			DataStore:   "postgres://localhost/gorse?user=data-user&password=data-password&sslmode=require",
			CacheStore:  "redis://cache:password@localhost:6379?protocol=3",
			VectorStore: "qdrant://localhost:6334?api_key=vector-api-key&timeout=5",
		},
		Master: MasterConfig{
			DashboardPassword: "p",
			AdminAPIKey:       "abcdefg",
		},
		Server: ServerConfig{APIKey: "abcdefgh"},
		OIDC:   OIDCConfig{ClientSecret: "abcdefghi"},
		OpenAI: OpenAIConfig{AuthToken: "abcde"},
		Recommend: RecommendConfig{
			Ranker: RankerConfig{
				DecisionAPI: DecisionAPIConfig{AuthToken: "甲乙丙丁戊己庚辛壬癸"},
				RerankerAPI: RerankerAPIConfig{AuthToken: "abcdefghijk"},
			},
		},
		Blob: BlobConfig{
			S3: S3Config{
				AccessKeyID:     "abcd",
				SecretAccessKey: "abcdefghijkl",
			},
			Azure: AzureBlobConfig{
				AccountKey:       "abcdefghijklm",
				ConnectionString: "abcdefghijklmn",
			},
		},
	}
	masked, err := conf.Redacted()
	assert.NoError(t, err)
	assert.Equal(t, "postgres://localhost/gorse?password=dat******word&sslmode=require&user=dat******user", masked.Database.DataStore)
	assert.Equal(t, "redis://******:pas******word@localhost:6379?protocol=3", masked.Database.CacheStore)
	assert.Equal(t, "qdrant://localhost:6334?api_key=vec******-key&timeout=5", masked.Database.VectorStore)
	assert.Equal(t, "******", masked.Master.DashboardPassword)
	assert.Equal(t, "******", masked.Master.AdminAPIKey)
	assert.Equal(t, "abc******efgh", masked.Server.APIKey)
	assert.Equal(t, "abc******fghi", masked.OIDC.ClientSecret)
	assert.Equal(t, "******", masked.OpenAI.AuthToken)
	assert.Equal(t, "甲乙丙******庚辛壬癸", masked.Recommend.Ranker.DecisionAPI.AuthToken)
	assert.Equal(t, "abc******hijk", masked.Recommend.Ranker.RerankerAPI.AuthToken)
	assert.Equal(t, "******", masked.Blob.S3.AccessKeyID)
	assert.Equal(t, "abc******ijkl", masked.Blob.S3.SecretAccessKey)
	assert.Equal(t, "abc******jklm", masked.Blob.Azure.AccountKey)
	assert.Equal(t, "abc******klmn", masked.Blob.Azure.ConnectionString)
}

func TestRestoreRedactedSecrets(t *testing.T) {
	for _, test := range []struct {
		name, original, posted, expected string
	}{
		{"masked", "abcdefghijk", "abc******hijk", "abcdefghijk"},
		{"short masked", "pass", "******", "pass"},
		{"changed", "abcdefghijk", "replacement-token", "replacement-token"},
		{"cleared", "abcdefghijk", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := &Config{Recommend: RecommendConfig{Ranker: RankerConfig{
				RerankerAPI: RerankerAPIConfig{AuthToken: test.original},
				DecisionAPI: DecisionAPIConfig{AuthToken: test.original},
			}}}
			posted := &Config{Recommend: RecommendConfig{Ranker: RankerConfig{
				RerankerAPI: RerankerAPIConfig{AuthToken: test.posted},
				DecisionAPI: DecisionAPIConfig{AuthToken: test.posted},
			}}}
			posted.RestoreRedactedSecrets(original)
			assert.Equal(t, test.expected, posted.Recommend.Ranker.RerankerAPI.AuthToken)
			assert.Equal(t, test.original, original.Recommend.Ranker.RerankerAPI.AuthToken)
			assert.Equal(t, test.expected, posted.Recommend.Ranker.DecisionAPI.AuthToken)
			assert.Equal(t, test.original, original.Recommend.Ranker.DecisionAPI.AuthToken)
		})
	}
}

func TestUnmarshal(t *testing.T) {
	text := ConfigTOML
	text = strings.ReplaceAll(text, "ssl_mode = false", "ssl_mode = true")
	text = strings.ReplaceAll(text, "ssl_ca = \"\"", "ssl_ca = \"ca.pem\"")
	text = strings.ReplaceAll(text, "ssl_cert = \"\"", "ssl_cert = \"cert.pem\"")
	text = strings.ReplaceAll(text, "ssl_key = \"\"", "ssl_key = \"key.pem\"")
	text = strings.ReplaceAll(text, "dashboard_user_name = \"\"", "dashboard_user_name = \"admin\"")
	text = strings.ReplaceAll(text, "dashboard_password = \"\"", "dashboard_password = \"password\"")
	text = strings.ReplaceAll(text, "admin_api_key = \"\"", "admin_api_key = \"super_api_key\"")
	text = strings.ReplaceAll(text, "api_key = \"\"", "api_key = \"19260817\"")
	text = strings.ReplaceAll(text, "table_prefix = \"\"", "table_prefix = \"gorse_\"")
	text = strings.ReplaceAll(text, "cache_table_prefix = \"gorse_\"", "cache_table_prefix = \"gorse_cache_\"")
	text = strings.ReplaceAll(text, "data_table_prefix = \"gorse_\"", "data_table_prefix = \"gorse_data_\"")
	text = strings.ReplaceAll(text, "http_cors_domains = []", "http_cors_domains = [\".*\"]")
	text = strings.ReplaceAll(text, "http_cors_methods = []", "http_cors_methods = [\"GET\",\"PATCH\",\"POST\"]")
	text = strings.ReplaceAll(text, "issuer = \"\"", "issuer = \"https://accounts.google.com\"")
	text = strings.ReplaceAll(text, "client_id = \"\"", "client_id = \"client_id\"")
	text = strings.ReplaceAll(text, "client_secret = \"\"", "client_secret = \"client_secret\"")
	text = strings.ReplaceAll(text, "redirect_url = \"\"", "redirect_url = \"http://localhost:8088/callback/oauth2\"")
	text = strings.ReplaceAll(text, "auth_token = \"\"", "auth_token = \"<reranker_auth_token>\"")
	text = strings.ReplaceAll(text, "url = \"https://dashscope.aliyuncs.com/compatible-api/v1/reranks\"", "url = \"<reranker_url>\"")
	r, err := convert.TOML{}.Decode(bytes.NewBufferString(text))
	assert.NoError(t, err)

	encodings := []convert.Encoding{convert.TOML{}, convert.YAML{}, convert.JSON{}}
	for _, encoding := range encodings {
		t.Run(encoding.String(), func(t *testing.T) {
			filePath := filepath.Join(os.TempDir(), fmt.Sprintf("config.%s", strings.ToLower(encoding.String())))
			fp, err := os.Create(filePath)
			assert.NoError(t, err)
			err = encoding.Encode(fp, r)
			assert.NoError(t, err)

			config, err := LoadConfig(filePath)
			assert.NoError(t, err)
			// [database]
			assert.Equal(t, "redis://localhost:6379/0", config.Database.CacheStore)
			assert.Equal(t, "mysql://gorse:gorse_pass@tcp(localhost:3306)/gorse", config.Database.DataStore)
			assert.Equal(t, "xvec://vectors", config.Database.VectorStore)
			assert.Equal(t, "gorse_", config.Database.TablePrefix)
			assert.Equal(t, "gorse_cache_", config.Database.CacheTablePrefix)
			assert.Equal(t, "gorse_cache_client", config.Database.CacheClientName)
			assert.Equal(t, "gorse_data_", config.Database.DataTablePrefix)
			assert.Equal(t, "READ-UNCOMMITTED", config.Database.MySQL.IsolationLevel)
			assert.Equal(t, 0, config.Database.MySQL.MaxOpenConns)
			assert.Equal(t, 0, config.Database.MySQL.MaxIdleConns)
			assert.Equal(t, time.Duration(0), config.Database.MySQL.ConnMaxLifetime)
			assert.Equal(t, 64, config.Database.Postgres.MaxOpenConns)
			assert.Equal(t, 64, config.Database.Postgres.MaxIdleConns)
			assert.Equal(t, time.Minute, config.Database.Postgres.ConnMaxLifetime)
			assert.Equal(t, 10000, config.Database.Redis.MaxSearchResults)
			// [master]
			assert.Equal(t, 8086, config.Master.Port)
			assert.Equal(t, "0.0.0.0", config.Master.Host)
			assert.Equal(t, true, config.Master.SSLMode)
			assert.Equal(t, "ca.pem", config.Master.SSLCA)
			assert.Equal(t, "cert.pem", config.Master.SSLCert)
			assert.Equal(t, "key.pem", config.Master.SSLKey)
			assert.Equal(t, 8088, config.Master.HttpPort)
			assert.Equal(t, "0.0.0.0", config.Master.HttpHost)
			assert.Equal(t, []string{".*"}, config.Master.HttpCorsDomains)
			assert.Equal(t, []string{"GET", "PATCH", "POST"}, config.Master.HttpCorsMethods)
			assert.Equal(t, 1, config.Master.NumJobs)
			assert.Equal(t, 10*time.Second, config.Master.MetaTimeout)
			assert.Equal(t, "admin", config.Master.DashboardUserName)
			assert.Equal(t, "password", config.Master.DashboardPassword)
			assert.Equal(t, "super_api_key", config.Master.AdminAPIKey)
			// [server]
			assert.Equal(t, 10, config.Server.DefaultN)
			assert.Equal(t, "19260817", config.Server.APIKey)
			assert.Equal(t, 5*time.Second, config.Server.ClockError)
			assert.True(t, config.Server.AutoInsertUser)
			assert.True(t, config.Server.AutoInsertItem)
			assert.Equal(t, 10*time.Second, config.Server.CacheExpire)
			// [recommend]
			assert.Equal(t, 100, config.Recommend.CacheSize)
			assert.Equal(t, 72*time.Hour, config.Recommend.CacheExpire)
			assert.Equal(t, 100, config.Recommend.ContextSize)
			// [recommend.data_source]
			assert.Equal(t, []expression.FeedbackTypeExpression{
				expression.MustParseFeedbackTypeExpression("star"),
				expression.MustParseFeedbackTypeExpression("like"),
				expression.MustParseFeedbackTypeExpression("read>=3"),
			}, config.Recommend.DataSource.PositiveFeedbackTypes)
			assert.Equal(t, []expression.FeedbackTypeExpression{
				expression.MustParseFeedbackTypeExpression("read"),
			}, config.Recommend.DataSource.ReadFeedbackTypes)
			assert.Equal(t, uint(0), config.Recommend.DataSource.PositiveFeedbackTTL)
			assert.Equal(t, uint(0), config.Recommend.DataSource.ItemTTL)
			// [recommend.non-personalized]
			assert.Len(t, config.Recommend.NonPersonalized, 1)
			assert.Equal(t, "most_starred_weekly", config.Recommend.NonPersonalized[0].Name)
			assert.Equal(t, "count(feedback, .FeedbackType == 'star')", config.Recommend.NonPersonalized[0].Score)
			assert.Equal(t, "(now() - item.Timestamp).Hours() < 168", config.Recommend.NonPersonalized[0].Filter)
			// [recommend.collaborative]
			assert.Equal(t, "mf", config.Recommend.Collaborative.Type)
			assert.Equal(t, 60*time.Minute, config.Recommend.Collaborative.FitPeriod)
			assert.Equal(t, 100, config.Recommend.Collaborative.FitEpoch)
			assert.Equal(t, 360*time.Minute, config.Recommend.Collaborative.OptimizePeriod)
			assert.Equal(t, 10, config.Recommend.Collaborative.OptimizeTrials)
			// [recommend.replacement]
			assert.False(t, config.Recommend.Replacement.EnableReplacement)
			assert.Equal(t, 0.8, config.Recommend.Replacement.PositiveReplacementDecay)
			assert.Equal(t, 0.6, config.Recommend.Replacement.ReadReplacementDecay)
			// [recommend.ranker]
			assert.Equal(t, "fm", config.Recommend.Ranker.Type)
			assert.Equal(t, 120*time.Hour, config.Recommend.Ranker.CacheExpire)
			assert.Equal(t, []string{"latest", "collaborative", "non-personalized/most_starred_weekly", "item-to-item/neighbors", "user-to-user/neighbors"}, config.Recommend.Ranker.Recommenders)
			assert.Equal(t, 60*time.Minute, config.Recommend.Ranker.FitPeriod)
			assert.Equal(t, 100, config.Recommend.Ranker.FitEpoch)
			assert.Equal(t, 360*time.Minute, config.Recommend.Ranker.OptimizePeriod)
			assert.Equal(t, 10, config.Recommend.Ranker.OptimizeTrials)
			assert.Equal(t, "<reranker_auth_token>", config.Recommend.Ranker.RerankerAPI.AuthToken)
			assert.Equal(t, "qwen3-rerank", config.Recommend.Ranker.RerankerAPI.Model)
			assert.Equal(t, "<reranker_url>", config.Recommend.Ranker.RerankerAPI.URL)
			assert.Contains(t, config.Recommend.Ranker.RerankerAPI.QueryTemplate, "{{ repo.Comment }}")
			assert.Contains(t, config.Recommend.Ranker.RerankerAPI.DocumentTemplate, "{{ item.Comment")
			assert.Contains(t, config.Recommend.Ranker.DecisionAPI.StateTemplate, "{{ repo.Comment }}")
			assert.Contains(t, config.Recommend.Ranker.DecisionAPI.InstructionsTemplate, "Would the user be interested")
			// [recommend.fallback]
			assert.Equal(t, []string{"item-to-item/neighbors", "latest"}, config.Recommend.Fallback.Recommenders)
			// [tracing]
			assert.False(t, config.Tracing.EnableTracing)
			assert.Equal(t, "otlp", config.Tracing.Exporter)
			assert.Equal(t, "http://localhost:4317", config.Tracing.CollectorEndpoint)
			assert.Equal(t, "always", config.Tracing.Sampler)
			assert.Equal(t, 1.0, config.Tracing.Ratio)
			// [oauth2]
			assert.Equal(t, "https://accounts.google.com", config.OIDC.Issuer)
			assert.Equal(t, "client_id", config.OIDC.ClientID)
			assert.Equal(t, "client_secret", config.OIDC.ClientSecret)
			assert.Equal(t, "http://localhost:8088/callback/oauth2", config.OIDC.RedirectURL)
			// [openai]
			assert.Equal(t, "http://localhost:11434/v1", config.OpenAI.BaseURL)
			assert.Equal(t, "ollama", config.OpenAI.AuthToken)
			assert.Equal(t, "qwen2.5", config.OpenAI.ChatCompletionModel)
			assert.Equal(t, 15000, config.OpenAI.ChatCompletionRPM)
			assert.Equal(t, 1200000, config.OpenAI.ChatCompletionTPM)
			assert.Equal(t, "mxbai-embed-large", config.OpenAI.EmbeddingModel)
			assert.Equal(t, 1024, config.OpenAI.EmbeddingDimensions)
			assert.Equal(t, 1800, config.OpenAI.EmbeddingRPM)
			assert.Equal(t, 1200000, config.OpenAI.EmbeddingTPM)
		})
	}
}

func TestReloadConfig(t *testing.T) {
	tempDir := t.TempDir()
	firstConfig := filepath.Join(tempDir, "first.toml")
	secondConfig := filepath.Join(tempDir, "second.toml")
	assert.NoError(t, os.WriteFile(firstConfig, []byte("[server]\ndefault_n = 42\n"), 0644))
	assert.NoError(t, os.WriteFile(secondConfig, []byte(""), 0644))

	first, err := LoadConfig(firstConfig)
	assert.NoError(t, err)
	assert.Equal(t, 42, first.Server.DefaultN)

	second, err := LoadConfig(secondConfig)
	assert.NoError(t, err)
	assert.Equal(t, GetDefaultConfig().Server.DefaultN, second.Server.DefaultN)
}

func TestSetDefault(t *testing.T) {
	for _, binding := range bindings {
		t.Setenv(binding.env, "")
	}
	setDefault()
	viper.SetConfigType("toml")
	err := viper.ReadConfig(strings.NewReader(""))
	assert.NoError(t, err)
	var config Config
	err = viper.Unmarshal(&config)
	assert.NoError(t, err)
	assert.Equal(t, GetDefaultConfig(), &config)
}

type environmentVariable struct {
	key   string
	value string
}

func TestBindEnv(t *testing.T) {
	variables := []environmentVariable{
		{"GORSE_CACHE_STORE", "redis://<cache_store>"},
		{"GORSE_DATA_STORE", "mysql://<data_store>"},
		{"GORSE_VECTOR_STORE", "qdrant://<vector_store>"},
		{"GORSE_TABLE_PREFIX", "gorse_"},
		{"GORSE_DATA_TABLE_PREFIX", "gorse_data_"},
		{"GORSE_CACHE_TABLE_PREFIX", "gorse_cache_"},
		{"GORSE_CACHE_CLIENT_NAME", "gorse_cache_client_from_env"},
		{"GORSE_VECTOR_TABLE_PREFIX", "gorse_vector_"},
		{"GORSE_VECTOR_QUANTIZATION_TYPE", "rq"},
		{"GORSE_VECTOR_QUANTIZATION_BITS", "8"},
		{"GORSE_MASTER_PORT", "123"},
		{"GORSE_MASTER_HOST", "<master_host>"},
		{"GORSE_MASTER_SSL_MODE", "true"},
		{"GORSE_MASTER_SSL_CA", "ca.pem"},
		{"GORSE_MASTER_SSL_CERT", "cert.pem"},
		{"GORSE_MASTER_SSL_KEY", "key.pem"},
		{"GORSE_MASTER_HTTP_PORT", "456"},
		{"GORSE_MASTER_HTTP_HOST", "<master_http_host>"},
		{"GORSE_MASTER_JOBS", "789"},
		{"GORSE_DASHBOARD_USER_NAME", "user_name"},
		{"GORSE_DASHBOARD_PASSWORD", "password"},
		{"GORSE_DASHBOARD_AUTH_SERVER", "http://127.0.0.1:8888"},
		{"GORSE_DASHBOARD_REDACTED", "true"},
		{"GORSE_ADMIN_API_KEY", "<admin_api_key>"},
		{"GORSE_SERVER_API_KEY", "<server_api_key>"},
		{"GORSE_OIDC_ENABLE", "true"},
		{"GORSE_OIDC_ISSUER", "https://accounts.google.com"},
		{"GORSE_OIDC_CLIENT_ID", "client_id"},
		{"GORSE_OIDC_CLIENT_SECRET", "client_secret"},
		{"GORSE_OIDC_REDIRECT_URL", "http://localhost:8088/callback/oauth2"},
		{"GORSE_BLOB_URI", "s3://<bucket>/path"},
		{"S3_ENDPOINT", "https://s3.example.com"},
		{"S3_ACCESS_KEY_ID", "<access_key_id>"},
		{"S3_SECRET_ACCESS_KEY", "<secret_access_key>"},
		{"GCS_CREDENTIALS_FILE", "/path/to/credentials.json"},
		{"AZURE_STORAGE_ENDPOINT", "https://<account>.blob.core.windows.net"},
		{"AZURE_STORAGE_ACCOUNT_NAME", "<account_name>"},
		{"AZURE_STORAGE_ACCOUNT_KEY", "<account_key>"},
		{"AZURE_STORAGE_CONNECTION_STRING", "DefaultEndpointsProtocol=https;AccountName=<account>;AccountKey=<key>"},
		{"OPENAI_BASE_URL", "https://api.openai.com/v1"},
		{"OPENAI_AUTH_TOKEN", "<auth_token>"},
		{"OPENAI_CHAT_COMPLETION_MODEL", "gpt-4"},
		{"RERANKER_AUTH_TOKEN", "<reranker_auth_token>"},
		{"RERANKER_URL", "<reranker_url>"},
		{"RERANKER_MODEL", "<reranker_model>"},
		{"DECISION_AUTH_TOKEN", "<decision_auth_token>"},
		{"DECISION_URL", "<decision_url>"},
		{"DECISION_MODEL", "<decision_model>"},
		{"GORSE_QUOTA_MAX_USERS_COUNT", "9"},
		{"GORSE_QUOTA_MAX_ITEMS_COUNT", "10"},
		{"GORSE_QUOTA_MAX_LABELS_SIZE", "11"},
		{"GORSE_QUOTA_MAX_COMMENT_SIZE", "12"},
		{"GORSE_QUOTA_MAX_CATEGORIES_COUNT", "13"},
		{"GORSE_QUOTA_MAX_CATEGORIES_SIZE", "14"},
	}
	for _, variable := range variables {
		t.Setenv(variable.key, variable.value)
	}

	config, err := LoadConfig("config.toml")
	assert.NoError(t, err)
	assert.Equal(t, "redis://<cache_store>", config.Database.CacheStore)
	assert.Equal(t, "mysql://<data_store>", config.Database.DataStore)
	assert.Equal(t, "qdrant://<vector_store>", config.Database.VectorStore)
	assert.Equal(t, "gorse_", config.Database.TablePrefix)
	assert.Equal(t, "gorse_cache_", config.Database.CacheTablePrefix)
	assert.Equal(t, "gorse_cache_client_from_env", config.Database.CacheClientName)
	assert.Equal(t, "gorse_data_", config.Database.DataTablePrefix)
	assert.Equal(t, "gorse_vector_", config.Database.VectorTablePrefix)
	assert.Equal(t, "rq", config.Database.Vector.QuantizationType)
	assert.Equal(t, 8, config.Database.Vector.QuantizationBits)
	assert.Equal(t, 123, config.Master.Port)
	assert.Equal(t, "<master_host>", config.Master.Host)
	assert.Equal(t, true, config.Master.SSLMode)
	assert.Equal(t, "ca.pem", config.Master.SSLCA)
	assert.Equal(t, "cert.pem", config.Master.SSLCert)
	assert.Equal(t, "key.pem", config.Master.SSLKey)
	assert.Equal(t, 456, config.Master.HttpPort)
	assert.Equal(t, "<master_http_host>", config.Master.HttpHost)
	assert.Equal(t, 789, config.Master.NumJobs)
	assert.Equal(t, "user_name", config.Master.DashboardUserName)
	assert.Equal(t, "password", config.Master.DashboardPassword)
	assert.Equal(t, true, config.Master.DashboardRedacted)
	assert.Equal(t, "<admin_api_key>", config.Master.AdminAPIKey)
	assert.Equal(t, "<server_api_key>", config.Server.APIKey)
	assert.Equal(t, true, config.OIDC.Enable)
	assert.Equal(t, "https://accounts.google.com", config.OIDC.Issuer)
	assert.Equal(t, "client_id", config.OIDC.ClientID)
	assert.Equal(t, "client_secret", config.OIDC.ClientSecret)
	assert.Equal(t, "http://localhost:8088/callback/oauth2", config.OIDC.RedirectURL)
	assert.Equal(t, "s3://<bucket>/path", config.Blob.URI)
	assert.Equal(t, "https://s3.example.com", config.Blob.S3.Endpoint)
	assert.Equal(t, "<access_key_id>", config.Blob.S3.AccessKeyID)
	assert.Equal(t, "<secret_access_key>", config.Blob.S3.SecretAccessKey)
	assert.Equal(t, "/path/to/credentials.json", config.Blob.GCS.CredentialsFile)
	assert.Equal(t, "https://<account>.blob.core.windows.net", config.Blob.Azure.Endpoint)
	assert.Equal(t, "<account_name>", config.Blob.Azure.AccountName)
	assert.Equal(t, "<account_key>", config.Blob.Azure.AccountKey)
	assert.Equal(t, "DefaultEndpointsProtocol=https;AccountName=<account>;AccountKey=<key>", config.Blob.Azure.ConnectionString)
	assert.Equal(t, "https://api.openai.com/v1", config.OpenAI.BaseURL)
	assert.Equal(t, "<auth_token>", config.OpenAI.AuthToken)
	assert.Equal(t, "gpt-4", config.OpenAI.ChatCompletionModel)
	assert.Equal(t, "<reranker_auth_token>", config.Recommend.Ranker.RerankerAPI.AuthToken)
	assert.Equal(t, "<reranker_url>", config.Recommend.Ranker.RerankerAPI.URL)
	assert.Equal(t, "<reranker_model>", config.Recommend.Ranker.RerankerAPI.Model)
	assert.Equal(t, "<decision_auth_token>", config.Recommend.Ranker.DecisionAPI.AuthToken)
	assert.Equal(t, "<decision_url>", config.Recommend.Ranker.DecisionAPI.URL)
	assert.Equal(t, "<decision_model>", config.Recommend.Ranker.DecisionAPI.Model)
	assert.Equal(t, 9, config.Quota.MaxUsersCount)
	assert.Equal(t, 10, config.Quota.MaxItemsCount)
	assert.Equal(t, 11, config.Quota.MaxLabelsSize)
	assert.Equal(t, 12, config.Quota.MaxCommentSize)
	assert.Equal(t, 13, config.Quota.MaxCategoriesCount)
	assert.Equal(t, 14, config.Quota.MaxCategoriesSize)

	// check default values
	assert.Equal(t, 100, config.Recommend.CacheSize)
}

func TestTablePrefixCompat(t *testing.T) {
	data, err := os.ReadFile("config.toml")
	assert.NoError(t, err)
	text := string(data)
	text = strings.ReplaceAll(text, "cache_table_prefix = \"\"", "")
	text = strings.ReplaceAll(text, "data_table_prefix = \"\"", "")
	text = strings.ReplaceAll(text, "table_prefix = \"\"", "table_prefix = \"gorse_\"")
	path := filepath.Join(t.TempDir(), "config.toml")
	err = os.WriteFile(path, []byte(text), os.ModePerm)
	assert.NoError(t, err)

	config, err := LoadConfig(path)
	assert.NoError(t, err)
	assert.Equal(t, "gorse_", config.Database.TablePrefix)
	assert.Equal(t, "gorse_", config.Database.CacheTablePrefix)
	assert.Equal(t, "gorse_", config.Database.DataTablePrefix)
}

func TestNonPersonalizedConfig(t *testing.T) {
	a := NonPersonalizedConfig{}
	b := NonPersonalizedConfig{}
	assert.Equal(t, a.Hash(), b.Hash())

	a = NonPersonalizedConfig{Name: "a"}
	b = NonPersonalizedConfig{Name: "b"}
	assert.NotEqual(t, a.Hash(), b.Hash())
	assert.Equal(t, "non-personalized/a", a.FullName())
	assert.Equal(t, "non-personalized/b", b.FullName())

	a = NonPersonalizedConfig{Score: "a"}
	b = NonPersonalizedConfig{Score: "b"}
	assert.NotEqual(t, a.Hash(), b.Hash())

	a = NonPersonalizedConfig{Filter: "a"}
	b = NonPersonalizedConfig{Filter: "b"}
	assert.NotEqual(t, a.Hash(), b.Hash())
}

func TestItemToItemConfig(t *testing.T) {
	a := ItemToItemConfig{}
	b := ItemToItemConfig{}
	assert.Equal(t, a.Hash(nil), b.Hash(nil))

	a = ItemToItemConfig{Name: "a"}
	b = ItemToItemConfig{Name: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))
	assert.Equal(t, "item-to-item/a", a.FullName())
	assert.Equal(t, "item-to-item/b", b.FullName())

	a = ItemToItemConfig{Type: "a"}
	b = ItemToItemConfig{Type: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))

	a = ItemToItemConfig{Column: "a"}
	b = ItemToItemConfig{Column: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))

	c := ItemToItemConfig{Type: "users"}
	d := RecommendConfig{}
	e := RecommendConfig{}
	assert.Equal(t, c.Hash(&d), c.Hash(&e))

	d.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	e.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("star")}
	assert.NotEqual(t, c.Hash(&d), c.Hash(&e))
}

func TestUserToUserConfig(t *testing.T) {
	a := UserToUserConfig{}
	b := UserToUserConfig{}
	assert.Equal(t, a.Hash(nil), b.Hash(nil))

	a = UserToUserConfig{Name: "a"}
	b = UserToUserConfig{Name: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))
	assert.Equal(t, "user-to-user/a", a.FullName())
	assert.Equal(t, "user-to-user/b", b.FullName())

	a = UserToUserConfig{Type: "a"}
	b = UserToUserConfig{Type: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))

	a = UserToUserConfig{Column: "a"}
	b = UserToUserConfig{Column: "b"}
	assert.NotEqual(t, a.Hash(nil), b.Hash(nil))

	c := UserToUserConfig{Type: "items"}
	d := RecommendConfig{}
	e := RecommendConfig{}
	assert.Equal(t, c.Hash(&d), c.Hash(&e))

	d.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	e.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("star")}
	assert.NotEqual(t, c.Hash(&d), c.Hash(&e))
}

func TestCollaborativeConfig(t *testing.T) {
	a := RecommendConfig{}
	b := RecommendConfig{}
	c := CollaborativeConfig{}
	assert.Equal(t, c.Hash(&a), c.Hash(&b))

	a.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	b.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("star")}
	assert.NotEqual(t, c.Hash(&a), c.Hash(&b))
}

func TestExternalConfig(t *testing.T) {
	a := ExternalConfig{}
	b := ExternalConfig{}
	assert.Equal(t, a.Hash(), b.Hash())

	a = ExternalConfig{Name: "a"}
	b = ExternalConfig{Name: "b"}
	assert.NotEqual(t, a.Hash(), b.Hash())
	assert.Equal(t, "external/a", a.FullName())
	assert.Equal(t, "external/b", b.FullName())

	a = ExternalConfig{Script: "a"}
	b = ExternalConfig{Script: "b"}
	assert.NotEqual(t, a.Hash(), b.Hash())
}

func TestRecommendConfig(t *testing.T) {
	a := RecommendConfig{}
	b := RecommendConfig{}
	assert.Equal(t, a.Hash(), b.Hash())

	a.NonPersonalized = []NonPersonalizedConfig{{Name: "a"}}
	b.NonPersonalized = []NonPersonalizedConfig{{Name: "b"}}
	assert.NotEqual(t, a.Hash(), b.Hash())
	a.NonPersonalized = []NonPersonalizedConfig{}
	b.NonPersonalized = []NonPersonalizedConfig{}

	a.ItemToItem = []ItemToItemConfig{{Name: "a"}}
	b.ItemToItem = []ItemToItemConfig{{Name: "b"}}
	assert.NotEqual(t, a.Hash(), b.Hash())
	a.ItemToItem = []ItemToItemConfig{}
	b.ItemToItem = []ItemToItemConfig{}

	a.UserToUser = []UserToUserConfig{{Name: "a"}}
	b.UserToUser = []UserToUserConfig{{Name: "b"}}
	assert.NotEqual(t, a.Hash(), b.Hash())
	a.UserToUser = []UserToUserConfig{}
	b.UserToUser = []UserToUserConfig{}

	a.External = []ExternalConfig{{Name: "a"}}
	b.External = []ExternalConfig{{Name: "b"}}
	assert.NotEqual(t, a.Hash(), b.Hash())
	a.External = []ExternalConfig{}
	b.External = []ExternalConfig{}

	a.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("like")}
	b.DataSource.PositiveFeedbackTypes = []expression.FeedbackTypeExpression{expression.MustParseFeedbackTypeExpression("star")}
	assert.NotEqual(t, a.Hash(), b.Hash())

	a.Ranker.Recommenders = []string{"latest"}
	b.Ranker.Recommenders = []string{"collaborative"}
	assert.NotEqual(t, a.Hash(), b.Hash())

	a.UserToUser = []UserToUserConfig{{Name: "a"}, {Name: "b"}}
	b.UserToUser = []UserToUserConfig{{Name: "b"}, {Name: "a"}}
	a.Ranker.Recommenders = []string{"user-to-user/a", "user-to-user/b"}
	b.Ranker.Recommenders = []string{"user-to-user/b", "user-to-user/a"}
	assert.Equal(t, a.Hash(), b.Hash())
}

func TestRecommendConfig_GetItemToItemConfig(t *testing.T) {
	config := RecommendConfig{ItemToItem: []ItemToItemConfig{{Name: "a"}, {Name: "b"}}}
	assert.Same(t, &config.ItemToItem[1], config.GetItemToItemConfig("b"))
	assert.Nil(t, config.GetItemToItemConfig("missing"))
}

func TestRecommendConfig_GetUserToUserConfig(t *testing.T) {
	config := RecommendConfig{UserToUser: []UserToUserConfig{{Name: "a"}, {Name: "b"}}}
	assert.Same(t, &config.UserToUser[1], config.GetUserToUserConfig("b"))
	assert.Nil(t, config.GetUserToUserConfig("missing"))
}

type ValidateTestSuite struct {
	suite.Suite
	*Config
}

func (s *ValidateTestSuite) SetupSuite() {
	log.SetTestLogger(s.T())
}

func (s *ValidateTestSuite) SetupTest() {
	log.SetTestLogger(s.T())
	s.Config = GetDefaultConfig()
	s.Database.CacheStore = "redis://localhost:6379/0"
	s.Database.DataStore = "mysql://gorse:gorse_pass@tcp(localhost:3306)/gorse"
}

func (s *ValidateTestSuite) TestDuplicateNonPersonalized() {
	s.Recommend.NonPersonalized = []NonPersonalizedConfig{{
		Name:  "most_starred_weekly",
		Score: "count(feedback, .FeedbackType == 'star')",
	}, {
		Name:  "most_starred_weekly",
		Score: "count(feedback, .FeedbackType == 'star')",
	}}
	s.Error(s.Validate())
}

func (s *ValidateTestSuite) TestItemToItemScore() {
	s.Recommend.ItemToItem = []ItemToItemConfig{{Name: "neighbors", Type: "users"}}
	rec := &s.Recommend.ItemToItem[0]
	s.Recommend.Ranker.Recommenders = []string{rec.FullName()}
	for _, score := range []string{"", "score * len(item.Categories)", "1"} {
		rec.Score = score
		s.NoError(s.Validate(), score)
	}
	before, rankerBefore := rec.Hash(&s.Recommend), s.Recommend.Hash()
	rec.Score = "score / 2"
	s.NotEqual(before, rec.Hash(&s.Recommend))
	s.NotEqual(rankerBefore, s.Recommend.Hash())
	rec.Score = "score +"
	s.Error(s.Validate())
}

func (s *ValidateTestSuite) TestDuplicateItemToItem() {
	s.Recommend.ItemToItem = []ItemToItemConfig{{
		Name: "item_to_item",
		Type: "users",
	}, {
		Name: "item_to_item",
		Type: "users",
	}}
	s.Error(s.Validate())
}

func (s *ValidateTestSuite) TestRecommendersExistence() {
	s.Recommend.Ranker.Recommenders = []string{"not_exist"}
	s.Error(s.Validate())

	s.Recommend.Collaborative.Type = "none"
	s.Recommend.Ranker.Recommenders = []string{"collaborative"}
	s.Error(s.Validate())
}

func (s *ValidateTestSuite) TestReplacementDecay() {
	s.NoError(s.Validate())
	for _, decay := range []*float64{
		&s.Recommend.Replacement.PositiveReplacementDecay,
		&s.Recommend.Replacement.ReadReplacementDecay,
	} {
		defaultDecay := *decay
		for _, invalid := range []float64{0, -1} {
			*decay = invalid
			s.Error(s.Validate(), invalid)
		}
		*decay = defaultDecay
	}
}

func (s *ValidateTestSuite) TestSearchColumns() {
	s.Recommend.Search.Columns = []string{"item.Labels.description"}
	s.NoError(s.Validate())

	s.Recommend.Search.Columns = []string{"item.Labels."}
	s.Error(s.Validate())
}

func TestDecisionAPIRequiredConfig(t *testing.T) {
	config := GetDefaultConfig()
	config.Recommend.Ranker.Type = "decision"
	assert.EqualError(t, config.Validate(), "recommend.ranker.decision_api.url must not be empty")
	config.Recommend.Ranker.DecisionAPI.URL = "http://localhost/decisions"
	assert.EqualError(t, config.Validate(), "recommend.ranker.decision_api.model must not be empty")
	config.Recommend.Ranker.DecisionAPI.Model = "test-model"
	assert.NoError(t, config.Validate())
}

func TestValidate(t *testing.T) {
	suite.Run(t, new(ValidateTestSuite))
}

func (s *ValidateTestSuite) TestQuota() {
	s.NoError(s.Validate())
	s.Quota.MaxLabelsSize = -1
	s.Error(s.Validate())
}

func (s *ValidateTestSuite) TestCacheStore() {
	// Test that redis+cluster:// prefix is accepted for cache_store
	s.Database.CacheStore = "redis+cluster://:password@192.168.1.11:6379?addr=192.168.0.5:6379&addr=192.168.0.7:6379"
	s.NoError(s.Validate())

	// Test that rediss+cluster:// prefix is accepted for cache_store
	s.Database.CacheStore = "rediss+cluster://:password@192.168.1.11:6379?addr=192.168.0.5:6379"
	s.NoError(s.Validate())
}

func (s *ValidateTestSuite) TestVectorStore() {
	s.Database.VectorStore = ""
	s.Error(s.Validate())

	for _, vectorStore := range []string{
		"xvec://vectors",
		"qdrant://localhost:6334",
		"weaviate://localhost:8080",
		"weaviates://localhost:8080",
		"milvus://localhost:19530",
	} {
		s.Database.VectorStore = vectorStore
		s.NoError(s.Validate())
	}

	s.Database.VectorStore = "sqlite://:memory:"
	s.Error(s.Validate())

	s.Database.VectorStore = "mysql://localhost:3306/gorse"
	s.Error(s.Validate())
}
