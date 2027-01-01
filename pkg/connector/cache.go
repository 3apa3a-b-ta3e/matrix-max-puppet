// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
)

const (
	// cacheAge is for how long users and chats are used without asking MAX again. Names change, and the
	// links to avatars expire.
	cacheAge = 6 * time.Hour
	// cacheSize is how many users and how many chats a login keeps at most.
	cacheSize = 5000
)

// cache keeps users or chats by their IDs. The zero value is ready.
type cache[T any] struct {
	lock    sync.RWMutex
	entries map[int64]cacheEntry[T]
}

type cacheEntry[T any] struct {
	value *T
	added time.Time
}

func (c *cache[T]) put(id int64, value *T) {
	c.lock.Lock()
	defer c.lock.Unlock()
	if c.entries == nil {
		c.entries = make(map[int64]cacheEntry[T])
	}
	c.entries[id] = cacheEntry[T]{value, time.Now()}
	if len(c.entries) > cacheSize {
		// The oldest fifth goes at once, so that this isn't done with every new entry
		ids := make([]int64, 0, len(c.entries))
		for id := range c.entries {
			ids = append(ids, id)
		}
		slices.SortFunc(ids, func(a, b int64) int { return c.entries[a].added.Compare(c.entries[b].added) })
		for _, id := range ids[:cmp.Or(cacheSize/5, 1)] {
			delete(c.entries, id)
		}
	}
}

// get returns an entry of any age, or nil.
func (c *cache[T]) get(id int64) *T {
	c.lock.RLock()
	defer c.lock.RUnlock()
	return c.entries[id].value
}

// getOrFetch returns an entry that isn't too old, and fetches it otherwise. If that fails, an old one is
// better than none.
func (c *cache[T]) getOrFetch(ctx context.Context, id int64, fetch func(context.Context) (*T, error)) (*T, error) {
	c.lock.RLock()
	entry, ok := c.entries[id]
	c.lock.RUnlock()
	if ok && time.Since(entry.added) < cacheAge {
		return entry.value, nil
	}
	value, err := fetch(ctx)
	if err != nil {
		if ok {
			return entry.value, nil
		}
		return nil, err
	}
	c.put(id, value)
	return value, nil
}

func (c *cache[T]) all() []*T {
	c.lock.RLock()
	defer c.lock.RUnlock()
	values := make([]*T, 0, len(c.entries))
	for _, entry := range c.entries {
		values = append(values, entry.value)
	}
	return values
}

func (c *cache[T]) remove(id int64) {
	c.lock.Lock()
	defer c.lock.Unlock()
	delete(c.entries, id)
}

// transfers limits how many media files are copied at the same time, as each needs memory, disk space and a
// share of the connection. The zero value is ready.
type transfers struct {
	once sync.Once
	free chan struct{}
}

const maxTransfers = 4

// acquire waits until there's room for another one. The caller calls release when it's done.
func (t *transfers) acquire(ctx context.Context) (release func(), err error) {
	t.once.Do(func() { t.free = make(chan struct{}, maxTransfers) })
	select {
	case t.free <- struct{}{}:
		return func() { <-t.free }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
