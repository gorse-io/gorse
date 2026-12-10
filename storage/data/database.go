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
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/gorse-io/gorse/common/expression"
	"github.com/gorse-io/gorse/common/jsonutil"
	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/storage"
	"github.com/pkg/errors"
)

// ValidateLabels checks if labels are valid. Labels are valid if consists of:
// - []string			slice of strings
// - []float64			slice of numbers
// - map[string]any		map of strings to valid labels or float64
func ValidateLabels(o any) error {
	if o == nil {
		return nil
	}
	switch labels := o.(type) {
	case []any: // must be []string or []float64
		if len(labels) == 0 {
			return nil
		}
		switch labels[0].(type) {
		case string:
			for _, val := range labels {
				if _, ok := val.(string); !ok {
					return errors.Errorf("unsupported labels: %v", jsonutil.MustMarshal(labels))
				}
			}
		case json.Number:
			for _, val := range labels {
				if _, ok := val.(json.Number); !ok {
					return errors.Errorf("unsupported labels: %v", jsonutil.MustMarshal(labels))
				}
			}
		default:
			return errors.Errorf("unsupported labels: %v", jsonutil.MustMarshal(labels))
		}
		return nil
	case map[string]any:
		for _, val := range labels {
			if err := ValidateLabels(val); err != nil {
				return err
			}
		}
		return nil
	case string, json.Number:
		return nil
	default:
		return errors.Errorf("unsupported type in labels: %v", reflect.TypeOf(labels))
	}
}

var (
	ErrInvalidLabelsPatch = errors.New("invalid labels patch")
	ErrLabelsConflict     = errors.New("labels patch conflict")
)

// mergeStoredLabels distinguishes omitted Labels (nil) from an explicit JSON
// null (json.RawMessage("null")). Decode into a fresh tree so neither caller's
// value is mutated and numeric tokens are not converted through float64.
func mergeStoredLabels(current, delta any) (any, error) {
	// Wrap the value in an object so null, scalar and array labels use the
	// same merge path as object labels. The wire payload is the value alone.
	type envelope struct{ Labels any }
	raw, err := json.Marshal(envelope{current})
	if err != nil {
		return nil, err
	}
	if delta != nil {
		patch, err := json.Marshal(envelope{delta})
		if err != nil || !jsontext.Value(patch).IsValid() {
			return nil, fmt.Errorf("%w: malformed label value", ErrInvalidLabelsPatch)
		}
		raw, err = jsonpatch.MergePatch(raw, patch)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
		}
	}
	var result envelope
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, err
	}
	labels := result.Labels
	if err := ValidateLabels(labels); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLabelsPatch, err)
	}
	return labels, nil
}

// Item stores meta data about item.
type Item struct {
	ItemId     string    `gorm:"primaryKey" mapstructure:"item_id"`
	IsHidden   bool      `mapstructure:"is_hidden"`
	Categories []string  `gorm:"serializer:json" mapstructure:"categories"`
	Timestamp  time.Time `gorm:"column:time_stamp" mapstructure:"timestamp"`
	// UpdateAt is the latest database write time, assigned by storage, not callers.
	UpdateAt time.Time `gorm:"column:update_at" mapstructure:"-" json:"-"`
	Labels   any       `gorm:"serializer:json" mapstructure:"labels"`
	Comment  string    `mapstructure:"comment"`
}

// ScoredItem stores item metadata with its search relevance score.
type ScoredItem struct {
	Item  `gorm:"embedded" bson:",inline" mapstructure:",squash"`
	Score float64 `gorm:"column:score" bson:"score" mapstructure:"score"`
}

// ItemPatch is the modification on an item.
type ItemPatch struct {
	// Merge applies RFC 7396 to Labels rather than replacing them.
	Merge      bool `json:"-"`
	IsHidden   *bool
	Categories []string
	Timestamp  *time.Time
	Labels     any
	Comment    *string
}

// User stores meta data about user.
type User struct {
	UserId  string `gorm:"primaryKey" mapstructure:"user_id"`
	Labels  any    `gorm:"serializer:json" mapstructure:"labels"`
	Comment string `mapstructure:"comment"`
	// UpdateAt is the latest database write time, assigned by storage, not callers.
	UpdateAt time.Time `gorm:"column:update_at" mapstructure:"-" json:"-"`
}

// UserPatch is the modification on a user.
type UserPatch struct {
	// Merge applies RFC 7396 to Labels rather than replacing them.
	Merge   bool `json:"-"`
	Labels  any
	Comment *string
}

// FeedbackKey identifies feedback.
type FeedbackKey struct {
	FeedbackType string `gorm:"column:feedback_type" mapstructure:"feedback_type"`
	UserId       string `gorm:"column:user_id" mapstructure:"user_id"`
	ItemId       string `gorm:"column:item_id" mapstructure:"item_id"`
}

// Feedback stores feedback.
type Feedback struct {
	FeedbackKey `gorm:"embedded" mapstructure:",squash"`
	Value       float64   `gorm:"column:value" mapstructure:"value"`
	Timestamp   time.Time `gorm:"column:time_stamp" mapstructure:"timestamp"`
	Updated     time.Time `gorm:"column:updated" mapstructure:"updated"`
	Labels      any       `gorm:"serializer:json" mapstructure:"labels"`
	Comment     string    `gorm:"column:comment" mapstructure:"comment"`
}

// SortFeedbacks sorts feedback from latest to oldest.
func SortFeedbacks(feedback []Feedback) {
	sort.Sort(feedbackSorter(feedback))
}

type feedbackSorter []Feedback

func (sorter feedbackSorter) Len() int {
	return len(sorter)
}

func (sorter feedbackSorter) Less(i, j int) bool {
	return sorter[i].Timestamp.After(sorter[j].Timestamp)
}

func (sorter feedbackSorter) Swap(i, j int) {
	sorter[i], sorter[j] = sorter[j], sorter[i]
}

type ScanOptions struct {
	BeginUserId   *string
	EndUserId     *string
	BeginItemId   *string
	EndItemId     *string
	BeginTime     *time.Time
	EndTime       *time.Time
	FeedbackTypes []expression.FeedbackTypeExpression
	OrderByItemId bool
}

type ScanOption func(options *ScanOptions)

// WithBeginUserId sets the begin user id. The begin user id is included in the result.
func WithBeginUserId(userId string) ScanOption {
	return func(options *ScanOptions) {
		options.BeginUserId = &userId
	}
}

// WithEndUserId sets the end user id. The end user id is included in the result.
func WithEndUserId(userId string) ScanOption {
	return func(options *ScanOptions) {
		options.EndUserId = &userId
	}
}

// WithBeginItemId sets the beginning item id. The beginning item id is included in the result.
func WithBeginItemId(itemId string) ScanOption {
	return func(options *ScanOptions) {
		options.BeginItemId = &itemId
	}
}

// WithEndItemId sets the end item id. The end item id is included in the result.
func WithEndItemId(itemId string) ScanOption {
	return func(options *ScanOptions) {
		options.EndItemId = &itemId
	}
}

// WithBeginTime sets the begin time. The begin time is included in the result.
func WithBeginTime(t time.Time) ScanOption {
	return func(options *ScanOptions) {
		options.BeginTime = &t
	}
}

// WithEndTime sets the end time. The end time is included in the result.
func WithEndTime(t time.Time) ScanOption {
	return func(options *ScanOptions) {
		options.EndTime = &t
	}
}

// WithFeedbackTypes sets the feedback types.
func WithFeedbackTypes(feedbackTypes ...expression.FeedbackTypeExpression) ScanOption {
	return func(options *ScanOptions) {
		options.FeedbackTypes = feedbackTypes
	}
}

// WithOrderByItemId sets the order by item id.
func WithOrderByItemId() ScanOption {
	return func(options *ScanOptions) {
		options.OrderByItemId = true
	}
}

func NewScanOptions(opts ...ScanOption) ScanOptions {
	options := ScanOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	return options
}

// GetOptions is the options for getting items.
type GetOptions struct {
	Categories []string
	SkipHidden bool
	ReturnId   bool
	After      *time.Time
}

type Database interface {
	Init() error
	Reconcile(config.SearchConfig) error
	Ping() error
	Close() error
	Optimize() error
	Purge() error
	BatchInsertItems(ctx context.Context, items []Item) error
	BatchGetItems(ctx context.Context, itemIds []string, opts GetOptions) ([]Item, error)
	DeleteItem(ctx context.Context, itemId string) error
	GetItem(ctx context.Context, itemId string) (Item, error)
	SearchItems(ctx context.Context, query string, n int) ([]ScoredItem, error)
	ModifyItem(ctx context.Context, itemId string, patch ItemPatch) error
	GetItems(ctx context.Context, cursor string, n int, beginTime *time.Time) (string, []Item, error)
	GetLatestItems(ctx context.Context, n int, categories []string, after *time.Time) ([]Item, error)
	GetItemFeedback(ctx context.Context, itemId string, feedbackTypes ...string) ([]Feedback, error)
	BatchInsertUsers(ctx context.Context, users []User) error
	DeleteUser(ctx context.Context, userId string) error
	GetUser(ctx context.Context, userId string) (User, error)
	ModifyUser(ctx context.Context, userId string, patch UserPatch) error
	GetUsers(ctx context.Context, cursor string, n int) (string, []User, error)
	GetUserFeedback(ctx context.Context, userId string, endTime *time.Time, feedbackTypes ...expression.FeedbackTypeExpression) ([]Feedback, error)
	GetUserItemFeedback(ctx context.Context, userId, itemId string, feedbackTypes ...string) ([]Feedback, error)
	DeleteUserItemFeedback(ctx context.Context, userId, itemId string, feedbackTypes ...string) (int, error)
	BatchInsertFeedback(ctx context.Context, feedback []Feedback, insertUser, insertItem, overwrite bool) error
	GetFeedback(ctx context.Context, cursor string, n int, beginTime, endTime *time.Time, feedbackTypes ...string) (string, []Feedback, error)
	GetUserStream(ctx context.Context, batchSize int) (chan []User, chan error)
	GetItemStream(ctx context.Context, batchSize int, timeLimit *time.Time) (chan []Item, chan error)
	GetFeedbackStream(ctx context.Context, batchSize int, options ...ScanOption) (chan []Feedback, chan error)
	CountUsers(ctx context.Context) (int, error)
	CountItems(ctx context.Context) (int, error)
	CountFeedback(ctx context.Context) (int, error)
}

// Creator creates a database instance.
type Creator func(path, tablePrefix string, opts ...storage.Option) (Database, error)

var creators = make(map[string]Creator)

// Register a database creator.
func Register(prefixes []string, creator Creator) {
	for _, p := range prefixes {
		creators[p] = creator
	}
}

// Open a connection to a database.
func Open(path, tablePrefix string, opts ...storage.Option) (Database, error) {
	for prefix, creator := range creators {
		if strings.HasPrefix(path, prefix) {
			return creator(path, tablePrefix, opts...)
		}
	}
	return nil, errors.Errorf("Unknown database: %s", path)
}
