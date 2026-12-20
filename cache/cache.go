// Package cache provides a tiny in-memory TTL cache with per-key single-flight
// and stale-while-revalidate refreshes.
//
// It exists to collapse repeated dashboard reads — the same view polled by
// several clients at once — into a single upstream call per window, protecting
// rate-limited vendor clouds and making views feel instant.
package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/neodata-io/neokit/safe"
)

// defaultMaxEntries bounds the number of distinct keys a cache retains. Some
// callers key on user input (place-search queries, reverse-geocode coordinates),
// so without a cap a long-running process leaks one entry per unique input.
// Eviction is FIFO by insertion; the TTL still governs freshness of what's kept.
const defaultMaxEntries = 4096

// fetchTimeout is a backstop on any single fetch, not a latency budget: a
// well-built upstream client already bounds itself. It exists so a fetch that
// hangs on a socket nothing will ever answer cannot pin a background goroutine —
// or a request — forever.
const fetchTimeout = 20 * time.Second

// retryBackoff is how long a *failed* revalidation keeps serving the stale value
// before another is attempted. Without it a hard-down upstream would be re-dialled
// by every single request, since the value stays expired: the failure would turn
// the cache from a shield into an amplifier.
const retryBackoff = 5 * time.Second

// Cache stores values by key. Concurrent misses for the same key result in a
// single fetch; the other callers wait and share its result, error included
// (single-flight).
type Cache struct {
	mu         sync.RWMutex // read-locked for a lookup, so hits on distinct keys do not queue
	entries    map[string]*entry
	order      []string // insertion order of live keys, for FIFO eviction
	maxEntries int
}

type entry struct {
	// mu guards the fields below and is held only for the short critical sections
	// that read or publish them — never across a fetch. That is what lets a stale
	// read return immediately while a refresh runs behind it.
	mu      sync.Mutex
	val     any
	expires time.Time
	loaded  bool

	// flight is the *synchronous* fetch in progress, if any. Concurrent callers
	// for a key that has no servable value — none yet, or one past its stale
	// window — wait on it and share its outcome rather than stampeding the
	// upstream. Revalidation of a value still inside its window doesn't use it —
	// that path is gated by `refreshing` instead.
	flight *flight

	// refreshing is true while a background revalidation is in flight, so a burst of
	// reads on a stale key spawns exactly one refresh rather than one per request.
	refreshing bool

	// failed records that the most recent fetch for this key did not succeed and
	// val is the last one that did; fetchedAt is when val was produced. Together
	// they are what Fetch reports as Status, so a consumer can tell a value that
	// is being kept alive through an outage from a fresh one.
	failed    bool
	fetchedAt time.Time

	// coldErr is the failure of the last cold fetch by GetOrFetchWithBackoff,
	// served with coldVal until retryAt. A retry then runs behind the answer,
	// gated by refreshing.
	coldVal any
	coldErr error
	retryAt time.Time

	// gen increments on every Invalidate. A fetch captures it before starting and
	// discards its result if it changed meanwhile: the value was read *before* the
	// mutation that invalidated the key, so publishing it would reinstate exactly
	// the state the caller invalidated to get rid of.
	gen uint64
}

// flight is one cold fetch and, once done is closed, its outcome. Everything but
// done is written by the caller running the fetch before it closes done.
type flight struct {
	done chan struct{}
	gen  uint64 // the entry's gen when the fetch started
	val  any
	st   Status
	err  error
	// ok is false if fn panicked: there is no outcome to share.
	ok bool
}

// New creates an empty cache with the default key cap.
func New() *Cache {
	return &Cache{entries: make(map[string]*entry), maxEntries: defaultMaxEntries}
}

// ErrTypeMismatch reports that a key already holds a value of a different type
// than the caller asked for — two packages colliding in one key namespace.
//
// It is an error rather than a panic because the panic would unwind out of the
// entry's critical section: a failed `e.val.(T)` skips the Unlock, wedging the
// key forever for every later GetOrFetch and Invalidate, with no timeout and no
// diagnostic.
var ErrTypeMismatch = errors.New("cache: key holds a value of a different type")

// Status describes how [Fetch] produced its value.
type Status struct {
	// Failed reports that the most recent fetch for this key failed and the value
	// is the last one that succeeded, kept alive through the outage. A consumer
	// that merely displays can show it as is; one that accumulates — a meter
	// sampler integrating watts into kilowatt-hours — must not treat it as a
	// fresh reading, or it integrates a frozen number for as long as the upstream
	// is down.
	Failed bool
	// FetchedAt is when the value was produced. It is the zero time when the
	// value did not come from the cache at all: a cold fetch that failed hands
	// back whatever fn returned, uncached.
	FetchedAt time.Time
}

// load reads an entry under its own lock and reports what the caller should do:
// whether a usable value was found (hit), its status, and whether this caller is
// the one that should start a background revalidation (spawn).
//
// It exists so the lock is released by a defer on every path — including the
// type-assertion failure — which is what makes ErrTypeMismatch survivable.
// Nothing here can block: the fetch happens in the caller, after this returns.
func load[T any](e *entry, key string, ttl time.Duration) (v T, st Status, hit, spawn bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.loaded {
		return v, st, false, false, nil
	}
	got, ok := as[T](e.val)
	if !ok {
		return v, st, false, false, fmt.Errorf("%w: %q holds %T, not %T", ErrTypeMismatch, key, e.val, v)
	}
	st = Status{Failed: e.failed, FetchedAt: e.fetchedAt}
	if time.Now().Before(e.expires) {
		return got, st, true, false, nil // fresh
	}
	if e.overdue(ttl) {
		var zero T
		return zero, Status{}, false, false, nil // too old to serve: the caller refetches
	}
	// Stale. Claim the refresh under this same lock so a burst of readers
	// produces exactly one revalidation.
	if !e.refreshing {
		e.refreshing = true
		return got, st, true, true, nil
	}
	return got, st, true, false, nil
}

// overdue reports that a loaded value is past its stale window — expired for one
// more TTL or longer — and so must be refetched before it is served: a key nobody
// read for hours would otherwise answer its first reader with the value from
// hours ago. Two kinds of value are never overdue. One kept alive through an
// outage: its retries run behind the readers, or every one of them would wait
// out a dead upstream. And one a refresh is already fetching. e.mu must be held.
func (e *entry) overdue(ttl time.Duration) bool {
	return e.loaded && !e.failed && !e.refreshing && !time.Now().Before(e.expires.Add(ttl))
}

// as is v.(T), except that a nil v is T's zero when T is an interface type: a
// fetch that returned a nil interface stored exactly that.
func as[T any](v any) (T, bool) {
	if got, ok := v.(T); ok {
		return got, true
	}
	var zero T
	return zero, v == nil && any(zero) == nil
}

func (c *Cache) entryFor(key string) *entry {
	c.mu.RLock()
	e := c.entries[key]
	c.mu.RUnlock()
	if e != nil {
		return e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil { // inserted since the read lock
		return e
	}
	e = &entry{}
	c.entries[key] = e
	c.order = append(c.order, key)
	// Evict the oldest keys once over the cap. A goroutine still fetching an
	// evicted key keeps its *entry via the reference it already holds; the entry
	// simply won't be found by later lookups, which just causes a refetch.
	for len(c.order) > c.maxEntries {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	return e
}

// Len reports how many distinct keys the cache is holding, live or stale — for
// callers that need to assert on occupancy rather than on a value, notably any
// endpoint whose key derives from unauthenticated input. It counts keys, not
// live entries: an expired entry still occupies a slot until it is evicted,
// which is what the cap governs.
func (c *Cache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// Invalidate drops a key's value so the next GetOrFetch refetches it
// synchronously — used after a command mutates the underlying state, where the
// caller needs to *see* its own change rather than the value from before it.
//
// This is deliberately the one path that still makes a caller wait. Serving a
// stale value here would show the household the state it just changed away from,
// which reads as the command having failed.
func (c *Cache) Invalidate(key string) {
	// Looked up, not created: a key that was never fetched has nothing to drop,
	// and minting an entry for it would evict one that does.
	c.mu.RLock()
	e := c.entries[key]
	c.mu.RUnlock()
	if e == nil {
		return
	}
	e.mu.Lock()
	e.loaded = false
	e.coldErr = nil // a caller asking for a fresh read means it
	e.gen++         // discard any fetch already in flight; its value predates the mutation
	e.flight = nil  // and let nobody new join it
	e.mu.Unlock()
}

// GetOrFetch returns the cached value for key, refreshing it through fn as needed.
//
// There are four cases, and two of them make the caller wait:
//
//   - Fresh — returned immediately.
//   - Stale — expired for less than one more ttl. The previous value is returned
//     immediately and a single background revalidation is started. Nobody waits
//     on a TTL boundary, so a slow upstream never periodically stalls every
//     viewer at once.
//   - Overdue — expired for one more ttl or longer, so nobody has read the key
//     for a while. fn runs synchronously, as for a cold key: the first reader
//     after a quiet night is not answered with last night's value. If that fetch
//     fails, the last good value is served after all, and stays served while
//     retries run in the background, so an outage costs one wait, not one per read.
//   - Cold (never loaded, or just invalidated) — fn runs synchronously, once, with
//     concurrent callers queueing and sharing the result.
//
// A value is therefore at most two ttls old when served, plus the time a refresh
// already under way takes (at most 20 seconds), unless its upstream is failing —
// which [Fetch] reports.
//
// fn receives a context owned by the cache, NOT the caller's. That is load-bearing
// twice over: a background revalidation outlives the request that triggered it, so
// a request-scoped context would be cancelled before it finished and the cache
// would never repopulate; and because single-flight shares one result among many
// callers, one impatient client disconnecting must not cancel the fetch everyone
// else is waiting on.
//
// Errors are not cached: on the cold path fn's value is returned alongside the
// error, callers already queued behind that fetch share both, and the next
// caller fetches again. [GetOrFetchWithBackoff] remembers the failure instead.
// A failed *revalidation* keeps serving the last good value and retries after a
// short back-off, silently; a caller that must know it is being served through
// an outage uses [Fetch].
func GetOrFetch[T any](c *Cache, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	v, _, err := fetch(c, key, ttl, fn, false)
	return v, err
}

// GetOrFetchWithBackoff is [GetOrFetch] for a source that may be down from its
// first read, when there is no last good value to serve. A failed cold fetch is
// remembered: fn's value and error go to every caller for five seconds, then
// one retry runs behind that answer until one succeeds. The source then costs
// one wait, not one per read. [Cache.Invalidate] forgets the failure.
func GetOrFetchWithBackoff[T any](c *Cache, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	v, _, err := fetch(c, key, ttl, fn, true)
	return v, err
}

// Fetch is [GetOrFetch] for a caller that needs to know how the value was
// produced. The [Status] says whether the latest fetch failed — in which case
// the value is the last good one, kept alive through the outage — and when the
// value was fetched.
//
// It exists because the last-good behaviour that makes a dashboard calm through
// a blip is a hazard for anything that accumulates: a sampler integrating a
// cached power reading into energy must skip a reading the cache is merely
// keeping alive, and nothing in the value itself says so.
func Fetch[T any](c *Cache, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, Status, error) {
	return fetch(c, key, ttl, fn, false)
}

// fetch is Fetch; backoff remembers a failed cold fetch.
func fetch[T any](c *Cache, key string, ttl time.Duration, fn func(context.Context) (T, error), backoff bool) (T, Status, error) {
	e := c.entryFor(key)
	var zero T

	for {
		v, st, hit, spawn, err := load[T](e, key, ttl)
		if err != nil {
			return zero, Status{}, err
		}
		if hit {
			// Stale: hand back what we have and refresh behind it. `refreshing` is the
			// gate — a burst of reads on a stale key spawns one refresh, not one each —
			// and load already claimed it for us, so only one caller reaches this.
			if spawn {
				// In safe's group, so app.Run's drain waits for it before closing
				// what fn uses.
				safe.Go(context.Background(), "cache.revalidate", func() { revalidate(e, ttl, fn) })
			}
			return v, st, nil
		}

		// Cold, and failed lately: answer with that failure, retrying behind it.
		if backoff {
			if v, err, ok := remembered(e, key, ttl, fn); ok {
				return v, Status{}, err
			}
		}
		// Cold or overdue. Run the fetch, or wait on the caller already running it.
		f, led := e.join(ttl)
		if f == nil {
			continue // published since load looked
		}
		if led {
			return lead(e, f, ttl, fn, backoff)
		}
		<-f.done
		if !f.ok {
			continue // that fetch panicked; take a turn at it
		}
		got, ok := as[T](f.val)
		switch {
		case ok:
			return got, f.st, f.err
		case f.err != nil:
			return zero, Status{}, f.err
		default:
			return zero, Status{}, fmt.Errorf("%w: %q holds %T, not %T", ErrTypeMismatch, key, f.val, zero)
		}
	}
}

// remembered returns the failure of the last cold fetch while it is still
// remembered, and starts the one retry once the back-off has passed.
func remembered[T any](e *entry, key string, ttl time.Duration, fn func(context.Context) (T, error)) (v T, err error, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loaded || e.coldErr == nil {
		return v, nil, false
	}
	got, isT := e.coldVal.(T)
	if !isT && e.coldVal != nil {
		return v, fmt.Errorf("%w: %q holds %T, not %T", ErrTypeMismatch, key, e.coldVal, v), true
	}
	if !e.refreshing && !time.Now().Before(e.retryAt) {
		e.refreshing = true
		safe.Go(context.Background(), "cache.revalidate", func() { revalidate(e, ttl, fn) })
	}
	return got, e.coldErr, true
}

// join returns the synchronous fetch in flight, starting one if there is none;
// led reports that the caller started it and must run it. A nil flight means a
// servable value was published in the meantime.
func (e *entry) join(ttl time.Duration) (f *flight, led bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loaded && !e.overdue(ttl) {
		return nil, false
	}
	if e.flight == nil {
		e.flight = &flight{done: make(chan struct{}), gen: e.gen}
		return e.flight, true
	}
	return e.flight, false
}

// lead runs the synchronous fetch for f — of a cold key or an overdue one — and
// publishes its outcome to the entry and to everyone waiting on f.
func lead[T any](e *entry, f *flight, ttl time.Duration, fn func(context.Context) (T, error), backoff bool) (T, Status, error) {
	// Deferred so that a panic in fn still releases the callers waiting on f.
	defer func() {
		e.mu.Lock()
		if e.flight == f { // not already detached by Invalidate
			e.flight = nil
		}
		e.mu.Unlock()
		close(f.done)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	v, err := fn(ctx)
	f.val, f.err, f.ok = v, err, true
	if err != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		// The refetch of an overdue value failed. Keep the last good one alive, as
		// a failed revalidation does, and say so through Status: from here its
		// retries run behind the readers. Not after an Invalidate — that value
		// predates the mutation.
		if last, ok := as[T](e.val); ok && e.loaded && e.gen == f.gen {
			e.failed = true
			e.expires = time.Now().Add(retryBackoff)
			f.val, f.err, f.st = last, nil, Status{Failed: true, FetchedAt: e.fetchedAt}
			return last, f.st, nil
		}
		if backoff && e.gen == f.gen {
			e.coldVal, e.coldErr = v, err
			e.retryAt = time.Now().Add(retryBackoff)
		}
		return v, Status{}, err
	}

	now := time.Now()
	e.mu.Lock()
	if e.gen == f.gen { // not invalidated while we fetched
		e.val = v
		e.expires = now.Add(ttl)
		e.loaded = true
		e.failed = false
		e.fetchedAt = now
		e.coldErr = nil
	}
	e.mu.Unlock()
	f.st = Status{FetchedAt: now}
	return v, f.st, nil
}

// revalidate refreshes an already-loaded key in the background. It never blocks a
// caller: readers are served the stale value while this runs.
func revalidate[T any](e *entry, ttl time.Duration, fn func(context.Context) (T, error)) {
	e.mu.Lock()
	gen := e.gen
	e.mu.Unlock()

	var v T
	var fetchErr error
	ok := false
	// Recovered here, not by safe.Go, so a panic can't leave `refreshing` stuck
	// true (wedging the key on its stale value) or respawn the fetch. A panic
	// leaves ok false, so it is handled exactly like a failed fetch.
	func() {
		defer safe.Recover("cache.revalidate") // not the key: it may carry user input
		ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()
		got, err := fn(ctx)
		v, fetchErr, ok = got, err, err == nil
	}()

	e.mu.Lock()
	e.refreshing = false
	switch {
	case e.gen != gen:
		// Invalidated while we fetched: this value predates the mutation, so drop it
		// and leave the key cold for the next caller to fetch synchronously.
	case ok:
		now := time.Now()
		e.val = v
		e.expires = now.Add(ttl)
		e.loaded = true
		e.failed = false
		e.fetchedAt = now
		e.coldErr = nil
	case !e.loaded:
		// A retry of a cold failure: remember the latest one and wait again.
		if fetchErr != nil {
			e.coldVal, e.coldErr = v, fetchErr
		}
		e.retryAt = time.Now().Add(retryBackoff)
	default:
		// Keep serving the last good value; try again after the backoff rather than
		// on the very next read. Say so through Status, so a consumer that must
		// not accumulate a kept-alive value can tell.
		e.failed = true
		e.expires = time.Now().Add(retryBackoff)
	}
	e.mu.Unlock()
}
