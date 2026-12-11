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
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
)

func TestMapLoadOrStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Map[int]
		var calls atomic.Int32
		release := make(chan struct{})
		store := func(context.Context) (int, error) { calls.Add(1); <-release; return 42, nil }
		for range 10 {
			go func() {
				v, err := c.LoadOrStore(t.Context(), "k", store)
				assert.NoError(t, err)
				assert.Equal(t, 42, v)
			}()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := c.LoadOrStore(ctx, "k", store); done <- err }()
		synctest.Wait()
		cancel()
		assert.ErrorIs(t, <-done, context.Canceled)
		close(release)
		synctest.Wait()
		assert.Equal(t, int32(1), calls.Load())
	})
}

func TestMapStoreAndDelete(t *testing.T) {
	var c Map[int]
	calls := 0
	store := func(v int) func(context.Context) (int, error) {
		return func(context.Context) (int, error) {
			calls++
			return v, nil
		}
	}

	c.Store("k", 1)
	v, err := c.LoadOrStore(t.Context(), "k", store(10))
	assert.NoError(t, err)
	assert.Equal(t, 1, v)
	assert.Equal(t, 0, calls)

	c.Store("k", 2)
	v, err = c.LoadOrStore(t.Context(), "k", store(20))
	assert.NoError(t, err)
	assert.Equal(t, 2, v)
	assert.Equal(t, 0, calls)

	c.Delete("k")
	v, err = c.LoadOrStore(t.Context(), "k", store(3))
	assert.NoError(t, err)
	assert.Equal(t, 3, v)
	assert.Equal(t, 1, calls)

	v, err = c.LoadOrStore(t.Context(), "k", store(4))
	assert.NoError(t, err)
	assert.Equal(t, 3, v)
	assert.Equal(t, 1, calls)
}
