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

package parallel

import (
	"context"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"
)

// Map coalesces concurrent loads for a key. Its zero value is ready to use.
type Map[T any] struct {
	entries sync.Map // string -> *metadataEntry[T]
}

// Each entry owns its flight. Replacing or deleting the entry detaches any
// pending load: it can finish for existing callers but cannot republish itself.
type mapEntry[T any] struct {
	value  atomic.Pointer[T]
	flight singleflight.Group
}

// LoadOrStore returns the cached value for key or loads it using load.
// The first caller supplies the load context; each waiter can cancel its own wait.
func (c *Map[T]) LoadOrStore(ctx context.Context, key string, store func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	raw, ok := c.entries.Load(key)
	if !ok {
		raw, _ = c.entries.LoadOrStore(key, new(mapEntry[T]))
	}
	entry := raw.(*mapEntry[T])
	if v := entry.value.Load(); v != nil {
		return *v, nil
	}
	result := entry.flight.DoChan(key, func() (any, error) {
		// Another flight may have finished between the fast path and DoChan.
		if v := entry.value.Load(); v != nil {
			return v, nil
		}
		v, err := store(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			c.entries.CompareAndDelete(key, entry)
			return nil, err
		}
		entry.value.Store(&v)
		return &v, nil
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case r := <-result:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if r.Err != nil {
			return zero, r.Err
		}
		return *r.Val.(*T), nil
	}
}

func (c *Map[T]) Store(key string, value T) {
	entry := new(mapEntry[T])
	entry.value.Store(&value)
	c.entries.Store(key, entry)
}

func (c *Map[T]) Delete(key string) { c.entries.Delete(key) }
