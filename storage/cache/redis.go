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

package cache

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorse-io/gorse/common/util"
	"github.com/gorse-io/gorse/storage"
	"github.com/pkg/errors"
	"github.com/redis/rueidis"
	"github.com/redis/rueidis/rueidisotel"
	"github.com/samber/lo"
	semconv "go.opentelemetry.io/otel/semconv/v1.8.0"
)

func init() {
	Register([]string{storage.RedisPrefix, storage.RedissPrefix, storage.RedisClusterPrefix, storage.RedissClusterPrefix}, func(path, tablePrefix string, opts ...storage.Option) (Database, error) {
		u, err := url.Parse(path)
		if err != nil {
			return nil, err
		}
		cluster := strings.HasSuffix(u.Scheme, "+cluster")
		u.Scheme = strings.TrimSuffix(u.Scheme, "+cluster")
		if u.Path == "/" {
			u.Path = ""
		}
		opt, err := rueidis.ParseURL(u.String())
		if err != nil {
			return nil, err
		}
		opt.ForceSingleClient = !cluster
		// Cache reads must work on compatible servers without CLIENT TRACKING.
		opt.DisableCache = true
		option := storage.NewOptions(opts...)
		if option.RedisClientName != "" {
			opt.ClientName = option.RedisClientName
		}
		client, err := rueidisotel.NewClient(opt, rueidisotel.TraceAttrs(semconv.DBSystemRedis))
		if err != nil {
			return nil, err
		}
		return &Redis{TablePrefix: storage.TablePrefix(tablePrefix), client: client, maxSearchResults: option.MaxSearchResults}, nil
	})
}

// Redis cache storage.
type Redis struct {
	storage.TablePrefix
	client           rueidis.Client
	maxSearchResults int
}

// Close redis connection.
func (r *Redis) Close() error {
	r.client.Close()
	return nil
}

func (r *Redis) Ping() error {
	return r.client.Do(context.Background(), r.client.B().Ping().Build()).Error()
}

// Init creates the search index if it does not exist.
// Route keyless FT commands to the primary for the index name, not an arbitrary seed (possibly a replica).
func (r *Redis) Init() error {
	// list indices
	indices, err := r.client.Do(context.Background(), r.client.B().FtList().Build().SetSlot(r.DocumentTable())).AsStrSlice()
	if err != nil && !rueidis.IsRedisNil(err) {
		return errors.WithStack(err)
	}
	// create index
	if !lo.Contains(indices, r.DocumentTable()) {
		cmd := r.client.B().FtCreate().Index(r.DocumentTable()).
			OnHash().
			Prefix(1).Prefix(r.DocumentTable() + ":").
			Schema().
			FieldName("collection").Tag().
			FieldName("subset").Tag().
			FieldName("id").Tag().
			FieldName("score").Numeric().
			FieldName("is_hidden").Numeric().
			FieldName("categories").Tag().Separator(";").
			FieldName("timestamp").Numeric().
			Build().SetSlot(r.DocumentTable())
		if err := r.client.Do(context.Background(), cmd).Error(); err != nil && !strings.Contains(err.Error(), "Index already exists") {
			return errors.WithStack(err)
		}
	}
	return nil
}

// A cluster's SCAN cursor is local to one node. Skip replicas to avoid duplicate callbacks.
func (r *Redis) forEachPrimary(ctx context.Context, f func(rueidis.Client) error) error {
	if r.client.Mode() != rueidis.ClientModeCluster {
		return f(r.client)
	}
	for _, node := range r.client.Nodes() {
		role, err := node.Do(ctx, node.B().Role().Build()).ToArray()
		if err != nil {
			return err
		}
		name, err := role[0].ToString()
		if err != nil {
			return err
		}
		if name == "master" {
			if err := f(node); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Redis) scanPages(ctx context.Context, pattern string, count int64, work func(rueidis.Client, []string) error) error {
	return r.forEachPrimary(ctx, func(node rueidis.Client) error {
		var cursor uint64
		for {
			page, err := node.Do(ctx, node.B().Scan().Cursor(cursor).Match(pattern).Count(count).Build()).AsScanEntry()
			if err != nil {
				return errors.WithStack(err)
			}
			if err := work(node, page.Elements); err != nil {
				return err
			}
			cursor = page.Cursor
			if cursor == 0 {
				return nil
			}
		}
	})
}

func (r *Redis) Scan(work func(string) error) error {
	return r.scanPages(context.Background(), string(r.TablePrefix)+"*", 100, func(_ rueidis.Client, keys []string) error {
		for _, k := range keys {
			if err := work(k[len(r.TablePrefix):]); err != nil {
				return err
			}
		}
		return nil
	})
}

func multi(ctx context.Context, c rueidis.Client, cmds rueidis.Commands) error {
	for _, res := range c.DoMulti(ctx, cmds...) {
		if err := res.Error(); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func (r *Redis) Purge() error {
	ctx := context.Background()
	return r.scanPages(ctx, string(r.TablePrefix)+"*", 100, func(_ rueidis.Client, keys []string) error { return r.deleteKeys(ctx, keys) })
}

func (r *Redis) deleteKeys(ctx context.Context, keys []string) error {
	cmds := make(rueidis.Commands, 0, len(keys))
	for _, k := range keys {
		cmds = append(cmds, r.client.B().Del().Key(k).Build())
	}
	return multi(ctx, r.client, cmds)
}

func (r *Redis) Set(ctx context.Context, values ...Value) error {
	cmds := make(rueidis.Commands, 0, len(values))
	for _, v := range values {
		cmds = append(cmds, r.client.B().Set().Key(r.Key(v.name)).Value(v.value).Build())
	}
	return multi(ctx, r.client, cmds)
}

// Get returns a value from Redis.
func (r *Redis) Get(ctx context.Context, key string) *ReturnValue {
	val, err := r.client.Do(ctx, r.client.B().Get().Key(r.Key(key)).Build()).ToString()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return &ReturnValue{value: "", exists: false}
		}
		return &ReturnValue{err: err, exists: false}
	}
	return &ReturnValue{value: val, exists: true}
}

// Delete object from Redis.
func (r *Redis) Delete(ctx context.Context, key string) error {
	cmd := r.client.B().Del().Key(r.Key(key)).Build()
	return r.client.Do(ctx, cmd).Error()
}

func (r *Redis) documentKey(collection, subset, value string) string {
	return r.DocumentTable() + ":" + collection + ":" + subset + ":" + value
}

func (r *Redis) AddScores(ctx context.Context, collection, subset string, documents []Score) error {
	cmds := make(rueidis.Commands, 0, len(documents))
	for _, document := range documents {
		key := r.documentKey(collection, subset, document.Id)
		fields := map[string]string{
			"collection": collection,
			"subset":     subset,
			"id":         document.Id,
			"score":      strconv.FormatFloat(document.Score, 'f', -1, 64),
			"categories": encodeCategories(document.Categories),
			"timestamp":  strconv.FormatInt(document.Timestamp.UnixMicro(), 10),
		}
		if document.IsHidden {
			fields["is_hidden"] = "1"
		} else {
			fields["is_hidden"] = "0"
		}
		cmd := r.client.B().Hset().Key(key).FieldValue().FieldValueIter(maps.All(fields)).Build()
		cmds = append(cmds, cmd)
	}
	return multi(ctx, r.client, cmds)
}

func (r *Redis) SearchScores(ctx context.Context, collection, subset string, query []string, begin, end int) ([]Score, error) {
	var builder strings.Builder
	fmt.Fprintf(&builder, "@collection:{ %s } @is_hidden:[0 0]", escape(collection))
	if subset != "" {
		fmt.Fprintf(&builder, " @subset:{ %s }", escape(subset))
	}
	for _, q := range query {
		fmt.Fprintf(&builder, " @categories:{ %s }", escape(encodeCategory(q)))
	}
	limit := end - begin
	if end == -1 {
		limit = 10000
	}
	_, docs, err := r.search(ctx, builder.String(), begin, limit)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	documents := make([]Score, 0, len(docs))
	for _, doc := range docs {
		var document Score
		document.Id = doc.Doc["id"]
		score, err := strconv.ParseFloat(doc.Doc["score"], 64)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		document.Score = score
		isHidden, err := strconv.ParseInt(doc.Doc["is_hidden"], 10, 64)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		document.IsHidden = isHidden != 0
		categories, err := decodeCategories(doc.Doc["categories"])
		if err != nil {
			return nil, errors.WithStack(err)
		}
		document.Categories = categories
		timestamp, err := strconv.ParseInt(doc.Doc["timestamp"], 10, 64)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		document.Timestamp = time.UnixMicro(timestamp).In(time.UTC)
		documents = append(documents, document)
	}
	return documents, nil
}

func (r *Redis) search(ctx context.Context, query string, offset, limit int) (int64, []rueidis.FtSearchDoc, error) {
	cmd := r.client.B().FtSearch().Index(r.DocumentTable()).Query(query).Sortby("score").Desc().Limit().OffsetNum(int64(offset), int64(limit)).Build().SetSlot(r.DocumentTable())
	return r.client.Do(ctx, cmd).AsFtSearch()
}

// Do not recreate a partial hash if the document was deleted after the search.
var updateExistingHash = rueidis.NewLuaScript(`if redis.call('EXISTS', KEYS[1]) == 1 then return redis.call('HSET', KEYS[1], unpack(ARGV)) end return 0`)

func (r *Redis) UpdateScores(ctx context.Context, collections []string, subset *string, id string, patch ScorePatch) error {
	if len(collections) == 0 {
		return nil
	}
	if patch.Score == nil && patch.IsHidden == nil && patch.Categories == nil {
		return nil
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "@collection:{ %s }", escape(strings.Join(collections, " | ")))
	fmt.Fprintf(&builder, " @id:{ %s }", escape(id))
	if subset != nil {
		fmt.Fprintf(&builder, " @subset:{ %s }", escape(*subset))
	}
	limit := r.maxSearchResults
	if limit <= 0 {
		limit = 10000
	}

	// Two-phase update:
	// 1) collect matched document IDs with pagination,
	// 2) mutate documents by key.
	// This avoids pagination drift when patch.Score changes the sort order.
	keys := make([]string, 0)
	keySet := make(map[string]struct{})
	offset := 0
	for {
		// search documents
		_, docs, err := r.search(ctx, builder.String(), offset, limit)
		if err != nil {
			return errors.WithStack(err)
		}
		if len(docs) == 0 {
			break
		}
		newKeys := 0
		for _, doc := range docs {
			if _, exists := keySet[doc.Key]; !exists {
				keySet[doc.Key] = struct{}{}
				keys = append(keys, doc.Key)
				newKeys++
			}
		}
		offset += len(docs)
		// Stop when:
		// 1) the last page is shorter than the limit (common Redis behavior), or
		// 2) no new keys are discovered (defensive for engines with non-standard total/offset semantics).
		if len(docs) < limit || newKeys == 0 {
			break
		}
	}

	values := make([]string, 0)
	if patch.Score != nil {
		values = append(values, "score", strconv.FormatFloat(*patch.Score, 'g', -1, 64))
	}
	if patch.IsHidden != nil {
		values = append(values, "is_hidden", lo.Ternary(*patch.IsHidden, "1", "0"))
	}
	if patch.Categories != nil {
		values = append(values, "categories", encodeCategories(patch.Categories))
	}
	for _, key := range keys {
		if err := updateExistingHash.Exec(ctx, r.client, []string{key}, values).Error(); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func (r *Redis) DeleteScores(ctx context.Context, collections []string, condition ScoreCondition) error {
	if err := condition.Check(); err != nil {
		return errors.WithStack(err)
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "@collection:{ %s }", escape(strings.Join(collections, " | ")))
	if condition.Subset != nil {
		fmt.Fprintf(&builder, " @subset:{ %s }", escape(*condition.Subset))
	}
	if condition.Id != nil {
		fmt.Fprintf(&builder, " @id:{ %s }", escape(*condition.Id))
	}
	if condition.Before != nil {
		fmt.Fprintf(&builder, " @timestamp:[-inf (%d]", condition.Before.UnixMicro())
	}
	for {
		_, docs, err := r.search(ctx, builder.String(), 0, 10000)
		if err != nil {
			return errors.WithStack(err)
		}
		keys := make([]string, 0, len(docs))
		for _, d := range docs {
			keys = append(keys, d.Key)
		}
		if err := r.deleteKeys(ctx, keys); err != nil {
			return err
		}
		if len(docs) < 10000 {
			return nil
		}
	}
}

const scanScoresPageSize = 1000

func (r *Redis) ScanScores(ctx context.Context, callback func(collection, id, subset string, timestamp time.Time) error) error {
	return r.scanPages(ctx, r.DocumentTable()+"*", scanScoresPageSize, func(node rueidis.Client, keys []string) error {
		cmds := make(rueidis.Commands, 0, len(keys))
		for _, key := range keys {
			cmds = append(cmds, node.B().Hgetall().Key(key).Build())
		}
		for _, resp := range node.DoMulti(ctx, cmds...) {
			if err := ctx.Err(); err != nil {
				return err
			}
			row, err := resp.AsStrMap()
			if err != nil {
				return errors.WithStack(err)
			}
			if len(row) == 0 {
				continue
			}
			usec, err := util.ParseInt[int64](row["timestamp"])
			if err != nil {
				return errors.WithStack(err)
			}
			if err := callback(row["collection"], row["id"], row["subset"], time.UnixMicro(usec).UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Redis) AddTimeSeriesPoints(ctx context.Context, points []TimeSeriesPoint) error {
	cmds := make(rueidis.Commands, 0, len(points))
	for _, point := range points {
		key := r.PointsTable() + ":" + point.Name
		ts := strconv.FormatInt(point.Timestamp.UnixMilli(), 10)
		cmd := r.client.B().TsAdd().Key(key).Timestamp(ts).Value(point.Value).
			OnDuplicateLast().Build()
		cmds = append(cmds, cmd)
	}
	return multi(ctx, r.client, cmds)
}

func (r *Redis) GetTimeSeriesPoints(ctx context.Context, name string, begin, end time.Time, duration time.Duration) ([]TimeSeriesPoint, error) {
	key := r.PointsTable() + ":" + name
	beginTS := strconv.FormatInt(begin.UnixMilli(), 10)
	endTS := strconv.FormatInt(end.UnixMilli(), 10)
	cmd := r.client.B().TsRange().Key(key).
		Fromtimestamp(beginTS).
		Totimestamp(endTS).
		AggregationLast().Bucketduration(int64(duration / time.Millisecond)).
		Build()
	result, err := r.client.Do(ctx, cmd).ToArray()
	if e, ok := rueidis.IsRedisErr(err); ok {
		msg := strings.TrimPrefix(e.Error(), "ERR ")
		if strings.HasPrefix(msg, "TSDB: the key does not exist") || strings.HasPrefix(msg, "key does not exist") {
			return []TimeSeriesPoint{}, nil
		}
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}
	points := make([]TimeSeriesPoint, 0, len(result))
	for _, doc := range result {
		var point TimeSeriesPoint
		msg, err := doc.ToArray()
		if err != nil {
			return nil, errors.WithStack(err)
		}
		tstmp, err := msg[0].AsInt64()
		if err != nil {
			return nil, errors.WithStack(err)
		}
		val, err := msg[1].AsFloat64()
		if err != nil {
			return nil, errors.WithStack(err)
		}
		point.Name = name
		point.Value = val
		point.Timestamp = time.UnixMilli(tstmp).UTC()
		points = append(points, point)
	}
	return points, nil
}

func encodeCategory(category string) string {
	return base64.RawStdEncoding.EncodeToString([]byte("_" + category))
}

func decodeCategory(s string) (string, error) {
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		return "", errors.WithStack(err)
	}
	return string(b[1:]), nil
}

func encodeCategories(categories []string) string {
	var builder strings.Builder
	for i, category := range categories {
		if i > 0 {
			builder.WriteByte(';')
		}
		builder.WriteString(encodeCategory(category))
	}
	return builder.String()
}

func decodeCategories(s string) ([]string, error) {
	if s == "" {
		return []string{}, nil
	}
	var categories []string
	for category := range strings.SplitSeq(s, ";") {
		category, err := decodeCategory(category)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		categories = append(categories, category)
	}
	return categories, nil
}

// escape -:.
func escape(s string) string {
	r := strings.NewReplacer(
		"-", "\\-",
		":", "\\:",
		".", "\\.",
		"/", "\\/",
		"+", "\\+",
	)
	return r.Replace(s)
}
