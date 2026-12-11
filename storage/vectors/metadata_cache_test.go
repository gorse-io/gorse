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
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestMetadataCacheConcurrentLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c metadataCache[int]
		var calls atomic.Int32
		release := make(chan struct{})
		load := func(context.Context) (int, error) { calls.Add(1); <-release; return 42, nil }
		for range 10 {
			go func() {
				if v, err := c.get(t.Context(), "k", load); v != 42 || err != nil {
					t.Errorf("get = %v, %v", v, err)
				}
			}()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := c.get(ctx, "k", load); done <- err }()
		synctest.Wait()
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatalf("waiter: %v", err)
		}
		close(release)
		synctest.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("loader called %d times", n)
		}
	})
}

func TestMetadataCacheInvalidation(t *testing.T) {
	for _, op := range []string{"delete", "store"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c metadataCache[int]
				release := make(chan struct{})
				started := make(chan struct{})
				go func() {
					_, _ = c.get(t.Context(), "k", func(context.Context) (int, error) { close(started); <-release; return 1, nil })
				}()
				<-started
				if op == "store" {
					c.store("k", 2)
				} else {
					c.delete("k")
				}
				var calls int
				load := func(context.Context) (int, error) { calls++; return 2, nil }
				for i := range 2 {
					if i == 1 {
						close(release)
						synctest.Wait()
					}
					if v, err := c.get(t.Context(), "k", load); v != 2 || err != nil {
						t.Fatalf("get = %v, %v", v, err)
					}
				}
				want := 0
				if op == "delete" {
					want = 1
				}
				if calls != want {
					t.Fatalf("loader called %d times; want %d", calls, want)
				}
			})
		})
	}
}

func TestMetadataCacheRetry(t *testing.T) {
	var c metadataCache[any]
	sentinel := errors.New("load failed")
	calls := 0
	load := func(context.Context) (any, error) {
		calls++
		if calls == 1 {
			return nil, sentinel
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.get(ctx, "k", load); err != context.Canceled {
		t.Fatalf("canceled get: %v", err)
	}
	if _, err := c.get(t.Context(), "k", load); err != sentinel {
		t.Fatalf("load error: %v", err)
	}
	for range 2 {
		if v, err := c.get(t.Context(), "k", load); v != nil || err != nil {
			t.Fatalf("get = %v, %v", v, err)
		}
	}
	if calls != 2 {
		t.Fatalf("loader called %d times", calls)
	}
}
