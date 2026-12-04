package cache_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neodata-io/neokit/cache"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The regression: a stale value was served however old it was. A tile nobody had
// opened for three hours answered its first reader with the reading from three
// hours ago, as if it were current. Stale-while-revalidate needs a window: one
// more TTL. Past that the reader waits for a fresh value.
func TestGetOrFetch_AValueFarPastItsTTLIsRefetchedBeforeItIsServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New()
		var calls atomic.Int32
		fetch := func(context.Context) (int, error) { return int(calls.Add(1)), nil }

		v, _ := cache.GetOrFetch(c, "k", time.Second, fetch)
		require.Equal(t, 1, v)
		time.Sleep(3 * time.Hour) // nobody reads it

		v, err := cache.GetOrFetch(c, "k", time.Second, fetch)
		require.NoError(t, err)
		assert.Equal(t, 2, v, "the first reader after a long quiet spell got the old value")
	})
}

// The window is one TTL past expiry, to the instant: just inside it the stale
// value is still served at once, at its end the reader waits.
func TestGetOrFetch_TheStaleWindowIsOneMoreTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New()
		var calls atomic.Int32
		fetch := func(context.Context) (int, error) { return int(calls.Add(1)), nil }

		_, _ = cache.GetOrFetch(c, "inside", time.Second, fetch)
		time.Sleep(2*time.Second - time.Millisecond)
		v, _ := cache.GetOrFetch(c, "inside", time.Second, fetch)
		assert.Equal(t, 1, v, "inside the window the stale value is served")
		synctest.Wait() // the refresh behind it

		calls.Store(0)
		_, _ = cache.GetOrFetch(c, "edge", time.Second, fetch)
		time.Sleep(2 * time.Second)
		v, _ = cache.GetOrFetch(c, "edge", time.Second, fetch)
		assert.Equal(t, 2, v, "at the end of the window the reader waits for a fresh value")
	})
}

// Waiting must not turn an outage into a stall for every reader. When the
// refetch fails the last good value is kept alive — reported as such — and the
// readers after it are answered at once while retries run behind them.
func TestFetch_AValueFarPastItsTTLIsKeptAliveWhenTheRefetchFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New()
		const fetchCost = 2 * time.Second
		var down atomic.Bool
		var calls atomic.Int32
		fetch := func(context.Context) (int, error) {
			n := int(calls.Add(1))
			if down.Load() {
				time.Sleep(fetchCost) // a dead upstream answers slowly
				return 0, errors.New("upstream down")
			}
			return n, nil
		}

		_, st, err := cache.Fetch(c, "k", time.Second, fetch)
		require.NoError(t, err)
		fetchedAt := st.FetchedAt

		down.Store(true)
		time.Sleep(3 * time.Hour)
		v, st, err := cache.Fetch(c, "k", time.Second, fetch)
		require.NoError(t, err, "a failed refetch of a loaded key is not the reader's error")
		assert.Equal(t, 1, v, "the last good value is kept alive")
		assert.True(t, st.Failed, "…and Status says it is")
		assert.True(t, st.FetchedAt.Equal(fetchedAt), "FetchedAt still names the good fetch")
		require.Equal(t, int32(2), calls.Load())

		// Well past the back-off and the window: still down, but nobody waits again.
		time.Sleep(time.Minute)
		start := time.Now()
		v, st, err = cache.Fetch(c, "k", time.Second, fetch)
		require.NoError(t, err)
		assert.Equal(t, 1, v)
		assert.True(t, st.Failed)
		assert.Zero(t, time.Since(start), "a reader waited on an upstream already known to be down")

		time.Sleep(fetchCost) // let the retry behind it finish so the bubble can exit
		synctest.Wait()
	})
}

// Everyone who arrives during the refetch shares it: a home screen opening after
// a quiet night costs each upstream one call, not one per tile reader.
func TestGetOrFetch_ReadersOfAValueFarPastItsTTLShareOneRefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New()
		var calls atomic.Int32
		fetch := func(context.Context) (int, error) {
			n := calls.Add(1)
			if n > 1 {
				time.Sleep(300 * time.Millisecond)
			}
			return int(n), nil
		}

		_, _ = cache.GetOrFetch(c, "k", time.Second, fetch)
		time.Sleep(3 * time.Hour)

		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				v, err := cache.GetOrFetch(c, "k", time.Second, fetch)
				assert.NoError(t, err)
				assert.Equal(t, 2, v)
			})
		}
		wg.Wait()
		assert.Equal(t, int32(2), calls.Load(), "the readers must share one refetch")
	})
}

// A value read before a mutation must not come back as the answer after it:
// Invalidate during the refetch discards it, kept-alive fallback included.
func TestGetOrFetch_InvalidateDuringARefetchLeavesNothingKeptAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New()
		var calls atomic.Int32
		fetch := func(context.Context) (int, error) {
			n := calls.Add(1)
			if n == 2 {
				time.Sleep(time.Second)
				return 0, errors.New("upstream down")
			}
			return int(n), nil
		}

		_, _ = cache.GetOrFetch(c, "k", time.Second, fetch)
		time.Sleep(3 * time.Hour)

		done := make(chan error, 1)
		go func() {
			_, err := cache.GetOrFetch(c, "k", time.Second, fetch)
			done <- err
		}()
		synctest.Wait() // the refetch is in flight
		c.Invalidate("k")
		assert.Error(t, <-done, "the value from before the mutation was served as a fallback")

		v, err := cache.GetOrFetch(c, "k", time.Second, fetch)
		require.NoError(t, err)
		assert.Equal(t, 3, v)
	})
}
