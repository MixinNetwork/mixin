package util

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCacheStore(t *testing.T) {
	_, err := NewCacheStore(0)
	require.Error(t, err)
	cache, err := NewCacheStore(1024)
	require.NoError(t, err)

	key := []byte{1, 0, 2}
	cache.Set(key, []byte{1})
	key[0] = 2
	original := []byte{1, 0, 2}
	value, ok := cache.Get(original)
	require.True(t, ok)
	require.Equal(t, []byte{1}, value)
	_, ok = cache.Get(key)
	require.False(t, ok)

	cache.Set(original, []byte{2, 3})
	value, ok = cache.Get(original)
	require.True(t, ok)
	require.Equal(t, []byte{2, 3}, value)
	cache.Clear()
	_, ok = cache.Get(original)
	require.False(t, ok)

	cache.Set(key, []byte{4})
	_, ok = cache.Get(key)
	require.True(t, ok)
	cache.Close()
	for _, disabled := range []*CacheStore{cache, nil} {
		disabled.Set(key, []byte{5})
		_, ok := disabled.Get(key)
		require.False(t, ok)
		disabled.Clear()
		disabled.Close()
	}
}

func TestCacheStoreByteBudget(t *testing.T) {
	// The default node budget is larger than Otter's individual entry weight.
	large, err := NewCacheStore(4 << 30)
	require.NoError(t, err)
	require.Equal(t, uint64(4<<30), large.cache().GetMaximum())
	large.Close()

	const budget = 1024
	cache, err := NewCacheStore(budget)
	require.NoError(t, err)
	defer cache.Close()
	for i := range 100 {
		cache.Set([]byte{byte(i)}, make([]byte, i+1))
	}
	cache.cache().CleanUp()
	var count, weight int
	for i := range 100 {
		if value, ok := cache.Get([]byte{byte(i)}); ok {
			count++
			weight += cacheEntryOverhead + len(value)
		}
	}
	require.Positive(t, count)
	require.Less(t, count, 100)
	require.LessOrEqual(t, weight, budget)
}
