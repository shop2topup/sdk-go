package shop2topup

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// oldListFor: an old list is still served this long when loading a new one fails.
	oldListFor = time.Hour
	// tryAgainAfter: while an old list is served, how long until the next try to load a new one.
	tryAgainAfter = time.Minute
)

// keptList is one whole catalogue list. Never changed after it is stored.
type keptList struct {
	body  object
	items []item
}

// listCache keeps the whole catalogue lists (SDK_CONTRACT.md §10.21): the API allows 2 calls a
// minute per list, so every filter and search is done on one kept copy. Memory only, one per client.
type listCache struct {
	keep  time.Duration
	mu    sync.Mutex
	lists map[string]*listSlot
}

type listSlot struct {
	// loading has room for one: the goroutine that loads; the others wait for its result.
	loading chan struct{}

	mu       sync.Mutex
	list     *keptList
	at       time.Time
	nextTry  time.Time
	failures int
	err      error
}

func newListCache(keep time.Duration) *listCache {
	return &listCache{keep: keep, lists: map[string]*listSlot{}}
}

func (c *listCache) slot(key string) *listSlot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.lists[key]
	if s == nil {
		s = &listSlot{loading: make(chan struct{}, 1)}
		c.lists[key] = s
	}
	return s
}

// look returns the list to serve now (nil = load it) and the old list to fall back on (nil = none).
func (s *listSlot) look(now time.Time, keep time.Duration) (serve, old *keptList) {
	if s.list == nil {
		return nil, nil
	}
	age := now.Sub(s.at)
	if age < 0 {
		return nil, nil
	}
	if age < keep {
		return s.list, nil
	}
	if age >= oldListFor {
		return nil, nil
	}
	if now.Before(s.nextTry) {
		return s.list, nil
	}
	return nil, s.list
}

// get returns the kept list or loads it. load(once=true) must make one attempt only: an old list
// is at hand, so nobody waits for retries.
func (c *listCache) get(ctx context.Context, key string, now func() time.Time, load func(once bool) (*keptList, error)) (*keptList, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s := c.slot(key)
	s.mu.Lock()
	serve, _ := s.look(now(), c.keep)
	seen := s.failures
	s.mu.Unlock()
	if serve != nil {
		return serve, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err // select picks at random when both are ready
	}
	select {
	case s.loading <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.loading }()

	s.mu.Lock()
	serve, old := s.look(now(), c.keep)
	failed := s.err
	waitedForFailure := s.failures != seen
	s.mu.Unlock()
	if serve != nil {
		return serve, nil
	}
	if waitedForFailure && failed != nil {
		return nil, failed // the load this call waited for failed: same answer, no second request
	}

	list, err := load(old != nil)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.list, s.at, s.nextTry, s.err = list, now(), time.Time{}, nil
		return list, nil
	}
	var e *Error
	if !errors.As(err, &e) {
		return nil, err // the caller's ctx ended: says nothing about the API, the next call loads
	}
	// Busy, down or unreachable: the old list is better than nothing. A refusal of the key or the
	// account is not hidden.
	if old != nil && (e.Status == 429 || uncertainOutcome(e)) {
		s.nextTry = now().Add(tryAgainAfter)
		return old, nil
	}
	s.list = nil
	s.failures++
	s.err = err
	return nil, err
}
