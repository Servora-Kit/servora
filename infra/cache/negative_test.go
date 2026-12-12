package cache

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSupportReusesEmptyUntilNegativeTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const negativeTTL = time.Minute
		var loads, hits, misses int
		support := NewSupport(NewMemoryStore(), Options{CacheEmpty: true, NegativeTTL: negativeTTL, Hooks: Hooks{
			OnHit:  func(context.Context, string) { hits++ },
			OnMiss: func(context.Context, string) { misses++ },
		}})
		lookup := func() {
			got, err := support.GetOrLoad(t.Context(), "empty", time.Hour, func(context.Context) ([]byte, error) {
				loads++
				return nil, nil
			})
			require.NoError(t, err)
			require.Nil(t, got)
		}
		lookup()
		time.Sleep(negativeTTL - time.Nanosecond)
		lookup()
		require.Equal(t, 1, loads)
		time.Sleep(2 * time.Nanosecond)
		lookup()
		require.Equal(t, 2, loads)
		require.Equal(t, 1, hits)
		require.Equal(t, 2, misses)
	})
}

func TestSupportDoesNotCacheEmptyByDefault(t *testing.T) {
	store := NewMemoryStore()
	support := NewSupport(store, Options{NegativeTTL: time.Minute})
	loads := 0
	for range 2 {
		_, err := support.GetOrLoad(t.Context(), "empty", time.Hour, func(context.Context) ([]byte, error) {
			loads++
			return nil, nil
		})
		require.NoError(t, err)
		cached, err := store.Get(t.Context(), "empty")
		require.NoError(t, err)
		require.Nil(t, cached)
	}
	require.Equal(t, 2, loads)
}
