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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
					return status.Errorf(codes.InvalidArgument, "unsupported labels: %v", jsonutil.MustMarshal(labels))
				}
			}
		case float64:
			for _, val := range labels {
				if _, ok := val.(float64); !ok {
					return status.Errorf(codes.InvalidArgument, "unsupported labels: %v", jsonutil.MustMarshal(labels))
				}
			}
		default:
			return status.Errorf(codes.InvalidArgument, "unsupported labels: %v", jsonutil.MustMarshal(labels))
		}
		return nil
	case map[string]any:
		for _, val := range labels {
			if err := ValidateLabels(val); err != nil {
				return err
			}
		}
		return nil
	case string, float64:
		return nil
	default:
		return status.Errorf(codes.InvalidArgument, "unsupported type in labels: %v", reflect.TypeOf(labels))
	}
}

func MergeLabels(current []byte, delta any) (any, error) {
	if len(current) == 0 {
		return delta, nil
	}
	if delta != nil {
		patch, err := json.Marshal(delta)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		current, err = jsonpatch.MergePatch(current, patch)
		if err != nil {
			return nil, errors.WithStack(err)
		}
	}
	var labels any
	if err := json.Unmarshal(current, &labels); err != nil {
		return nil, err
	}
	if err := ValidateLabels(labels); err != nil {
		return nil, errors.WithStack(err)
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
	CreatedAt   time.Time `bson:"created_at" gorm:"column:created_at" mapstructure:"-" json:"-"`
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
	// ModifyItem applies an RFC 7396 merge patch to Labels when mergeLabels is true.
	ModifyItem(ctx context.Context, itemId string, patch ItemPatch, mergeLabels bool) error
	GetItems(ctx context.Context, cursor string, n int, beginTime *time.Time) (string, []Item, error)
	GetLatestItems(ctx context.Context, n int, categories []string, after *time.Time) ([]Item, error)
	GetItemFeedback(ctx context.Context, itemId string, feedbackTypes ...string) ([]Feedback, error)
	BatchInsertUsers(ctx context.Context, users []User) error
	DeleteUser(ctx context.Context, userId string) error
	GetUser(ctx context.Context, userId string) (User, error)
	// ModifyUser applies an RFC 7396 merge patch to Labels when mergeLabels is true.
	ModifyUser(ctx context.Context, userId string, patch UserPatch, mergeLabels bool) error
	GetUsers(ctx context.Context, cursor string, n int) (string, []User, error)
	// GetUserFeedback applies CreatedAt >= createdAfter and Timestamp <= endTime when set.
	GetUserFeedback(ctx context.Context, userId string, createdAfter, endTime *time.Time, feedbackTypes ...expression.FeedbackTypeExpression) ([]Feedback, error)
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
