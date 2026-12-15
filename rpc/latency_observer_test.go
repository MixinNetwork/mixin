package rpc

import (
	"errors"
	"testing"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/stretchr/testify/require"
)

type snapshotWriteStub struct {
	storage.Store
	err error
}

func (s *snapshotWriteStub) WriteSnapshot(*common.SnapshotWithTopologicalOrder, []crypto.Hash) error {
	return s.err
}

func TestSnapshotPersistenceObservation(t *testing.T) {
	obs := newTxLatencyObserver()
	defer obs.close()
	ver := common.NewTransactionV5(common.XINAssetId).AsVersioned()
	hash := ver.PayloadHash()
	vers := []*common.VersionedTransaction{ver}
	obs.track(vers)
	obs.markSend(hash, time.Now().Add(-time.Second))
	obs.markSend(hash, time.Now())
	snap := &common.SnapshotWithTopologicalOrder{Snapshot: &common.Snapshot{Transactions: []crypto.Hash{hash}}}
	db := &snapshotWriteStub{}
	store := &observedSnapshotStore{Store: db, observer: obs, index: (int(hash[0]) + 1) % NODES}
	db.err = errors.New("write failed")
	require.ErrorIs(t, store.WriteSnapshot(snap, nil), db.err)
	_, ok := obs.firstPersisted.Load(hash)
	require.False(t, ok)
	db.err = nil
	require.NoError(t, store.WriteSnapshot(snap, nil))
	first, ok := obs.firstPersisted.Load(hash)
	require.True(t, ok)
	_, ok = obs.persisted.Load(hash)
	require.False(t, ok)

	store.index = int(hash[0]) % NODES
	db.err = errors.New("write failed")
	require.ErrorIs(t, store.WriteSnapshot(snap, nil), db.err)
	_, ok = obs.persisted.Load(hash)
	require.False(t, ok)
	db.err = nil
	require.NoError(t, store.WriteSnapshot(snap, nil))
	d, ok := obs.persisted.Load(hash)
	require.True(t, ok)
	require.GreaterOrEqual(t, d.(time.Duration), time.Second)
	require.GreaterOrEqual(t, d.(time.Duration), first.(time.Duration))
	got, _ := obs.firstPersisted.Load(hash)
	require.Equal(t, first, got)
	obs.finish(vers)
	_, ok = obs.firstPersisted.Load(hash)
	require.False(t, ok)
	_, ok = obs.persisted.Load(hash)
	require.False(t, ok)
}

func TestTxLatencyObserverBatchLifecycle(t *testing.T) {
	require := require.New(t)
	observer := newTxLatencyObserver()
	defer observer.close()

	ver := common.NewTransactionV5(common.XINAssetId).AsVersioned()
	hash := ver.PayloadHash()
	first := time.Unix(1, 0)

	observer.markSend(hash, first)
	_, ok := observer.sendTimes.Load(hash)
	require.False(ok, "untracked traffic must not create measurement state")

	observer.track([]*common.VersionedTransaction{ver})
	observer.markSend(hash, first)
	observer.markSend(hash, first.Add(time.Second))
	sent, ok := observer.sendTimes.Load(hash)
	require.True(ok)
	require.Equal(first, sent)

	require.True(observer.claim(hash))
	require.False(observer.claim(hash), "a retry must not start a second poller")

	observer.latencies.Store(hash, 5*time.Millisecond)
	require.Equal(1, observer.waitFor([]crypto.Hash{hash}, time.Second))

	observer.recordMaxSweep(2 * time.Millisecond)
	observer.recordMaxSweep(time.Millisecond)
	observer.recordMaxSweep(3 * time.Millisecond)
	require.Equal(3*time.Millisecond, time.Duration(observer.maxSweep.Load()))

	observer.finish([]*common.VersionedTransaction{ver})
	_, ok = observer.sendTimes.Load(hash)
	require.False(ok)
	_, ok = observer.latencies.Load(hash)
	require.False(ok)
	_, ok = observer.tracked.Load(hash)
	require.False(ok)
	_, ok = observer.observing.Load(hash)
	require.False(ok)
}
