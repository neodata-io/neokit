package cache_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodata-io/neokit/cache"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A nil of an interface type is a value like any other ("nothing there"); it
// used to fail its own type assertion on every later read and never refresh.
func TestGetOrFetch_ANilInterfaceValueIsServedFromTheCache(t *testing.T) {
	c := cache.New()
	var calls atomic.Int32
	fetch := func(context.Context) (any, error) {
		calls.Add(1)
		return nil, nil
	}
	for range 3 {
		v, err := cache.GetOrFetch(c, "k", time.Minute, fetch)
		require.NoError(t, err)
		assert.Nil(t, v)
	}
	assert.Equal(t, int32(1), calls.Load())
}

func TestGetOrFetch_CallersWaitingOnANilInterfaceValueGetIt(t *testing.T) {
	c := cache.New()
	gate := make(chan struct{})
	fetch := func(context.Context) (error, error) {
		<-gate
		return nil, nil
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			v, err := cache.GetOrFetch(c, "k", time.Minute, fetch)
			assert.NoError(t, err)
			assert.Nil(t, v)
		})
	}
	time.Sleep(50 * time.Millisecond) // let the readers queue on the one fetch
	close(gate)
	wg.Wait()
}

// The nil is an interface's zero only: a reader of a concrete type still learns
// the key holds something else.
func TestGetOrFetch_ANilIsStillAMismatchForAConcreteType(t *testing.T) {
	c := cache.New()
	_, err := cache.GetOrFetch(c, "k", time.Minute, func(context.Context) (any, error) { return nil, nil })
	require.NoError(t, err)

	_, err = cache.GetOrFetch(c, "k", time.Minute, func(context.Context) (string, error) { return "x", nil })
	assert.True(t, errors.Is(err, cache.ErrTypeMismatch), "err = %v, want ErrTypeMismatch", err)
}
