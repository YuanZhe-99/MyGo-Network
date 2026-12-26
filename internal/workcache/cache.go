// Package workcache coalesces bounded, cancellable reads without a maintenance loop.
package workcache

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrBusy means all entries belong to active reads.
var ErrBusy = errors.New("read budget exhausted")

// entry owns one result and the lifetime shared by its waiters.
type entry[V any] struct {
	done     chan struct{}
	deadline <-chan struct{}
	cancel   context.CancelFunc
	waiters  int
	expires  time.Time
	value    V
	err      error
}

// Cache stores immutable results. Callers must clone mutable data before exposing it.
type Cache[K comparable, V any] struct {
	mu       sync.Mutex
	items    map[K]*entry[V]
	slots    chan struct{}
	capacity int
}

// New sets hard limits for distinct entries and executing operations.
func New[K comparable, V any](capacity, parallel int) *Cache[K, V] {
	return &Cache[K, V]{items: make(map[K]*entry[V]), slots: make(chan struct{}, parallel), capacity: capacity}
}

// Clear detaches the current generation. Late completions cannot populate the next one.
func (c *Cache[K, V]) Clear() {
	c.mu.Lock()
	for _, e := range c.items {
		if e.cancel != nil {
			e.cancel()
		}
	}
	clear(c.items)
	c.mu.Unlock()
}

// Get shares a deadline across one operation, allowing each caller to leave independently.
func (c *Cache[K, V]) Get(ctx context.Context, key K, timeout, positive, negative time.Duration, load func(context.Context) (V, error)) (V, error) {
	var zero V
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	c.mu.Lock()
	e := c.items[key]
	if e != nil && e.cancel == nil {
		if time.Now().Before(e.expires) {
			c.mu.Unlock()
			return e.value, e.err
		}
		delete(c.items, key)
		e = nil
	}
	if e == nil {
		if len(c.items) >= c.capacity {
			var oldest *entry[V]
			var victim K
			for k, v := range c.items {
				if v.cancel == nil && (oldest == nil || v.expires.Before(oldest.expires)) {
					victim, oldest = k, v
				}
			}
			if oldest == nil {
				c.mu.Unlock()
				return zero, ErrBusy
			}
			delete(c.items, victim)
		}
		job, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		e = &entry[V]{done: make(chan struct{}), cancel: cancel, deadline: job.Done()}
		c.items[key] = e
		go c.run(job, key, e, positive, negative, load)
	}
	e.waiters++
	c.mu.Unlock()
	select {
	case <-e.deadline:
		c.mu.Lock()
		finished := e.cancel == nil
		obsolete := c.items[key] != e
		c.mu.Unlock()
		if finished {
			return e.value, e.err
		}
		if obsolete {
			return zero, context.Canceled
		}
		return zero, context.DeadlineExceeded
	case <-ctx.Done():
		c.mu.Lock()
		e.waiters--
		if e.waiters == 0 && e.cancel != nil {
			if c.items[key] == e {
				delete(c.items, key)
			}
			e.cancel()
		}
		c.mu.Unlock()
		return zero, ctx.Err()
	case <-e.done:
		return e.value, e.err
	}
}

// run holds the slot until the loader actually returns, even after caller cancellation.
func (c *Cache[K, V]) run(ctx context.Context, key K, e *entry[V], positive, negative time.Duration, load func(context.Context) (V, error)) {
	select {
	case c.slots <- struct{}{}:
		if ctx.Err() == nil {
			e.value, e.err = load(ctx)
		}
		<-c.slots
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		var zero V
		e.value, e.err = zero, ctx.Err()
	}
	e.cancel()
	e.cancel = nil
	ttl := positive
	if e.err != nil {
		ttl = negative
	}
	if errors.Is(e.err, context.Canceled) || ttl <= 0 {
		if c.items[key] == e {
			delete(c.items, key)
		}
	} else {
		e.expires = time.Now().Add(ttl)
	}
	close(e.done)
}
