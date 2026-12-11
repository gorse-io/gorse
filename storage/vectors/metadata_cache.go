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
	"context"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"
)

// metadataCache coalesces concurrent loads for a key. Its zero value is ready to use.
type metadataCache[T any] struct {
	entries sync.Map // string -> *metadataEntry[T]
}

// Each entry owns its flight. Replacing or deleting the entry detaches any
// pending load: it can finish for existing callers but cannot republish itself.
type metadataEntry[T any] struct {
	value  atomic.Pointer[T]
	flight singleflight.Group
}

// The first caller supplies the load context; each waiter can cancel its own wait.
func (c *metadataCache[T]) get(ctx context.Context, key string, load func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	raw, ok := c.entries.Load(key)
	if !ok {
		raw, _ = c.entries.LoadOrStore(key, new(metadataEntry[T]))
	}
	entry := raw.(*metadataEntry[T])
	if v := entry.value.Load(); v != nil {
		return *v, nil
	}
	result := entry.flight.DoChan(key, func() (any, error) {
		// Another flight may have finished between the fast path and DoChan.
		if v := entry.value.Load(); v != nil {
			return v, nil
		}
		v, err := load(ctx)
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

func (c *metadataCache[T]) store(key string, value T) {
	entry := new(metadataEntry[T])
	entry.value.Store(&value)
	c.entries.Store(key, entry)
}

func (c *metadataCache[T]) delete(key string) { c.entries.Delete(key) }
