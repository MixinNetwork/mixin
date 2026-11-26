package util

import (
	"math/rand/v2"
	"sync/atomic"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
)

const benchCacheBytes = 4 << 20
const benchHotKeys = 2048

type benchCache struct {
	get   func([]byte) ([]byte, bool)
	set   func([]byte, []byte) bool
	drain func()
}

func newBenchCache(b *testing.B, name string) benchCache {
	b.Helper()
	if name == "Otter" {
		cache, err := NewCacheStore(benchCacheBytes)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(cache.Close)
		return benchCache{
			get:   cache.Get,
			set:   func(key, value []byte) bool { cache.Set(key, value); return true },
			drain: cache.cache().CleanUp,
		}
	}
	// Reproduce the original node configuration, including internal entry costs.
	cache, err := ristretto.NewCache(&ristretto.Config[[]byte, any]{
		NumCounters: benchCacheBytes / 1024 * 10, MaxCost: benchCacheBytes, BufferItems: 64,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(cache.Close)
	return benchCache{
		get: func(key []byte) ([]byte, bool) {
			value, ok := cache.Get(key)
			if !ok {
				return nil, false
			}
			return value.([]byte), true
		},
		set:   func(key, value []byte) bool { return cache.Set(key, value, int64(len(value))) },
		drain: cache.Wait,
	}
}

type benchEntry struct{ key, value []byte }

func benchEntries(workload string) []benchEntry {
	count := benchHotKeys
	if workload == "Pressure" {
		count = 65536
	}
	rng := rand.New(rand.NewPCG(42, 17))
	entries := make([]benchEntry, count)
	for i := range entries {
		keyBytes, valueBytes := 67, 8 // peer and snapshot hashes, three-byte tag, timestamp
		if workload == "CoSiHit" || workload == "Pressure" && i%8 == 0 {
			// Snapshot, signature, 32 public keys, threshold, mask. A success has
			// 22 signer IDs. Every fourth signature entry is a negative result.
			keyBytes, valueBytes = 32+64+32*32+16, 22*32
			if rng.IntN(4) == 0 {
				valueBytes = 1
			}
		}
		key := make([]byte, keyBytes)
		for j := range key {
			key[j] = byte(rng.Uint32())
		}
		entries[i] = benchEntry{key, make([]byte, valueBytes)}
	}
	return entries
}

// Use a fixed operation count so hit rates cover the same number of requests.
//
//	go test ./util -run '^$' -bench '^BenchmarkNodeCache$' -benchmem -cpu 1,8 -benchtime=10000000x -count=5
func BenchmarkNodeCache(b *testing.B) {
	for _, workload := range []string{"ConfirmationHit", "Confirmation90Read10Update", "CoSiHit", "Pressure"} {
		entries := benchEntries(workload)
		for _, backend := range []string{"Ristretto", "Otter"} {
			b.Run(workload+"/"+backend, func(b *testing.B) {
				c := newBenchCache(b, backend)
				// Drain small batches so both start with every warm key visible.
				for i, e := range entries[:benchHotKeys] {
					if !c.set(e.key, e.value) {
						b.Fatal("warmup write dropped")
					}
					if (i+1)%64 == 0 {
						c.drain()
					}
				}
				for _, e := range entries[:benchHotKeys] {
					if _, ok := c.get(e.key); !ok {
						b.Fatal("warmup miss")
					}
				}
				var workers, reads, hits, drops atomic.Uint64
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					rng := rand.New(rand.NewPCG(workers.Add(1), 461))
					var localReads, localHits, localDrops uint64
					for pb.Next() {
						idx := rng.IntN(benchHotKeys)
						if workload == "Pressure" && rng.IntN(5) == 0 {
							idx = benchHotKeys + rng.IntN(len(entries)-benchHotKeys)
						}
						e := entries[idx]
						if workload == "Confirmation90Read10Update" && rng.IntN(10) == 0 {
							if !c.set(e.key, e.value) {
								localDrops++
							}
							continue
						}
						localReads++
						if _, ok := c.get(e.key); ok {
							localHits++
						} else if !c.set(e.key, e.value) {
							localDrops++
						}
					}
					reads.Add(localReads)
					hits.Add(localHits)
					drops.Add(localDrops)
				})
				c.drain()
				b.StopTimer()
				if reads.Load() > 0 {
					b.ReportMetric(100*float64(hits.Load())/float64(reads.Load()), "hit%")
				}
				b.ReportMetric(100*float64(drops.Load())/float64(b.N), "dropped/op%")
			})
		}
	}
}
