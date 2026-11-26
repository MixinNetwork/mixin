package util

import (
	"fmt"
	"math"
	"sync/atomic"

	"github.com/dgraph-io/ristretto/v2/z"
	"github.com/maypok86/otter/v2"
)

// Keep the previous 64-bit Ristretto per-entry charge in the node's byte budget.
const cacheEntryOverhead = 56

// CacheStore holds peer confirmation timestamps and collective-signature results.
// A nil or closed store disables caching.
type CacheStore struct {
	entries atomic.Pointer[otter.Cache[[2]uint64, []byte]]
}

func NewCacheStore(maxBytes int64) (*CacheStore, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("invalid cache size %d", maxBytes)
	}
	entries, err := otter.New(&otter.Options[[2]uint64, []byte]{
		MaximumWeight: uint64(maxBytes),
		Weigher: func(_ [2]uint64, value []byte) uint32 {
			return cacheEntryOverhead + uint32(len(value))
		},
	})
	if err != nil {
		return nil, err
	}
	store := new(CacheStore)
	store.entries.Store(entries)
	return store, nil
}

// Keep both parts of the original byte-key fingerprint. Verification keys can
// span thousands of bytes, and callers may reuse the key buffer after Set.
func cacheKey(key []byte) [2]uint64 {
	hash, conflict := z.KeyToHash(key)
	return [2]uint64{hash, conflict}
}

func (s *CacheStore) cache() *otter.Cache[[2]uint64, []byte] {
	if s == nil {
		return nil
	}
	return s.entries.Load()
}

func (s *CacheStore) Get(key []byte) ([]byte, bool) {
	if c := s.cache(); c != nil {
		return c.GetIfPresent(cacheKey(key))
	}
	return nil, false
}

func (s *CacheStore) Set(key, value []byte) {
	if c := s.cache(); c != nil {
		k := cacheKey(key)
		if uint64(len(value)) > math.MaxUint32-cacheEntryOverhead {
			c.Invalidate(k)
			return
		}
		c.Set(k, value)
	}
}

func (s *CacheStore) Clear() {
	if c := s.cache(); c != nil {
		c.InvalidateAll()
	}
}

func (s *CacheStore) Close() {
	if s != nil {
		// A weight-only cache has no periodic goroutine to stop.
		s.entries.Store(nil)
	}
}
