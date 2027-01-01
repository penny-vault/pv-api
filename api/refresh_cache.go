// Copyright 2021-2026
// SPDX-License-Identifier: Apache-2.0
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

package api

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/sync/singleflight"
)

// pvdataLoadTimeout bounds one cache load from pv-data. The load is shared by
// every request waiting on it, so it does not follow any one request's
// context.
const pvdataLoadTimeout = 2 * time.Minute

// cachedValue is a value computed from pv-data and when it may change.
type cachedValue[T any] struct {
	value   T
	expires time.Time
}

// refreshCache holds values computed from pv-data, each until its own expiry.
// Concurrent misses for a key share one load. Errors are not cached.
type refreshCache[T any] struct {
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]cachedValue[T]
	loads   singleflight.Group
}

func newRefreshCache[T any](now func() time.Time) *refreshCache[T] {
	return &refreshCache[T]{now: now, entries: make(map[string]cachedValue[T])}
}

// get returns key's value, calling load when there is none or it has expired.
// load is given the time it runs at and returns the value with its expiry.
func (cache *refreshCache[T]) get(
	ctx context.Context, key string, load func(ctx context.Context, now time.Time) (cachedValue[T], error),
) (cachedValue[T], error) {
	cache.mu.Lock()
	entry, found := cache.entries[key]
	cache.mu.Unlock()
	if found && cache.now().Before(entry.expires) {
		return entry, nil
	}

	loaded, err, _ := cache.loads.Do(key, func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pvdataLoadTimeout)
		defer cancel()
		fresh, err := load(loadCtx, cache.now())
		if err != nil {
			return cachedValue[T]{}, err
		}
		cache.mu.Lock()
		cache.entries[key] = fresh
		cache.mu.Unlock()
		return fresh, nil
	})
	if err != nil {
		return cachedValue[T]{}, err
	}
	return loaded.(cachedValue[T]), nil
}

// setCacheUntil tells the client to keep the response until expires.
func setCacheUntil(c fiber.Ctx, expires, now time.Time) {
	maxAge := max(int(math.Ceil(expires.Sub(now).Seconds())), 0)
	c.Set(fiber.HeaderCacheControl, fmt.Sprintf("private, max-age=%d", maxAge))
}
