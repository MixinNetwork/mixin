package kernel

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/stretchr/testify/require"
)

func TestCacheQueueScheduling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := &Node{
			done: make(chan struct{}), queueWake: make(chan struct{}, 1), queueRetry: make(chan struct{}, 1),
		}
		wait := func(want time.Duration) {
			t.Helper()
			start := time.Now()
			require.False(t, node.waitCacheQueue())
			require.Equal(t, want, time.Since(start))
		}
		wait(300 * time.Millisecond)
		node.wakeCacheQueue()
		wait(2 * time.Millisecond)

		// A burst can extend the window only once.
		node.wakeCacheQueue()
		time.AfterFunc(time.Millisecond, node.wakeCacheQueue)
		time.AfterFunc(3*time.Millisecond, node.wakeCacheQueue)
		wait(9 * time.Millisecond)
		wait(2 * time.Millisecond)

		node.queueRetry <- struct{}{}
		wait(100 * time.Millisecond)
		node.queueRetry <- struct{}{}
		time.AfterFunc(5*time.Millisecond, node.wakeCacheQueue)
		wait(7 * time.Millisecond)

		node.wakeCacheQueue()
		time.AfterFunc(time.Millisecond, func() { close(node.done) })
		require.True(t, node.waitCacheQueue())
	})
}

func TestProposalWindowTracksLocalCompletions(t *testing.T) {
	chain := &Chain{}
	require.Equal(t, config.SnapshotRoundGap*4/5, chain.proposalWindow())
	chain.recordProposalDuration(uint64(5 * time.Millisecond))
	require.Equal(t, config.SnapshotRoundGap-defaultProposalReserve*7/8, chain.proposalWindow())
	for range 20 {
		chain.recordProposalDuration(uint64(5 * time.Millisecond))
	}
	require.Equal(t, config.SnapshotRoundGap-uint64(100*time.Millisecond), chain.proposalWindow())
	chain.recordProposalDuration(uint64(200 * time.Millisecond))
	require.Equal(t, config.SnapshotRoundGap-uint64(200*time.Millisecond), chain.proposalWindow())
	// A successful exchange taking most of the initial reserve still lets
	// this chain propose later in the round. A remote estimate stays put.
	chain.recordProposalDuration(uint64(450 * time.Millisecond))
	require.Equal(t, config.SnapshotRoundGap-uint64(450*time.Millisecond), chain.proposalWindow())
	require.Equal(t, config.SnapshotRoundGap-defaultProposalReserve, (&Chain{}).proposalWindow())
	chain.recordProposalDuration(uint64(time.Second))
	require.Equal(t, config.SnapshotRoundGap*4/5, chain.proposalWindow())
	chain.recordProposalDuration(uint64(time.Millisecond))
	chain.StepForward()
	require.Equal(t, config.SnapshotRoundGap*4/5, chain.proposalWindow())

	// A proposal admitted close to the boundary gets the same time to
	// finish as one admitted at the original cutoff.
	agg := &CosiAggregator{
		Snapshot:    &common.Snapshot{Timestamp: config.SnapshotRoundGap - uint64(150*time.Millisecond)},
		Commitments: map[int]*crypto.CosiCommitment{0: {}},
	}
	chain.CosiAggregators = map[crypto.Hash]*CosiAggregator{{}: agg}
	require.True(t, chain.hasRecentProposal(config.SnapshotRoundGap))
	require.False(t, chain.hasRecentProposal(agg.Snapshot.Timestamp+defaultProposalReserve))
	agg.Responses = map[int]*[32]byte{0: {}}
	require.False(t, chain.hasRecentProposal(config.SnapshotRoundGap))
}

func TestQueueTransactionRejectedDepositDoesNotLockGhostKeys(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	custom := &config.Custom{}
	custom.Node.CacheTTL = 3600
	store, err := storage.NewBadgerStore(custom, dir)
	require.NoError(err)
	t.Cleanup(func() {
		if store != nil {
			require.NoError(store.Close())
		}
	})
	node := &Node{persistStore: store}

	account := common.NewAddressFromSeed(bytes.Repeat([]byte{91}, 64))
	tx := common.NewTransactionV5(common.BitcoinAssetId)
	tx.AddDepositInput(&common.DepositData{
		Chain:       common.BitcoinAssetId,
		AssetKey:    "bitcoin",
		Transaction: "rejected-deposit",
		Amount:      common.NewInteger(1),
	})
	tx.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(1), bytes.Repeat([]byte{92}, 64))
	ver := tx.AsVersioned()
	ver.SignaturesMap = []map[uint16]*crypto.Signature{{}}
	ver, err = common.UnmarshalVersionedTransaction(ver.Marshal())
	require.NoError(err)
	key := *ver.Outputs[0].Keys[0]

	_, err = node.QueueTransaction(ver)
	require.ErrorContains(err, "invalid signatures count")
	lock, err := store.ReadGhostKeyLock(key)
	require.NoError(err)
	require.Nil(lock)

	require.NoError(store.Close())
	store, err = storage.NewBadgerStore(custom, dir)
	require.NoError(err)
	lock, err = store.ReadGhostKeyLock(key)
	require.NoError(err)
	require.Nil(lock)

	// A rejected submission must leave the key available to another transaction.
	owner := crypto.Blake3Hash([]byte("different transaction"))
	require.NoError(store.LockGhostKeys([]*crypto.Key{&key}, owner, false))
	lock, err = store.ReadGhostKeyLock(key)
	require.NoError(err)
	require.NotNil(lock)
	require.Equal(owner, *lock)
}

func TestV6NetworkGate(t *testing.T) {
	store, err := storage.NewBadgerStore(&config.Custom{}, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	mainnet, err := crypto.HashFromString(config.KernelNetworkId)
	require.NoError(t, err)
	n := &Node{networkId: mainnet, persistStore: store}
	tx := common.NewTransactionV6(common.XINAssetId)
	tx.AddInput(crypto.Hash{1}, 0)
	a := common.NewAddressFromSeed(bytes.Repeat([]byte{30}, 64))
	tx.AddRandomScriptOutput([]*common.Address{&a}, common.NewThresholdScript(1), common.NewInteger(1))
	ver := tx.AsVersioned()
	_, err = n.QueueTransaction(ver)
	require.ErrorContains(t, err, "not active")
	require.ErrorContains(t, n.CacheQueueTransactions(crypto.Hash{}, []*common.VersionedTransaction{ver}), "not active")
	require.ErrorContains(t, n.CacheStoreTransactions(crypto.Hash{}, []*common.VersionedTransaction{ver}), "not active")
	require.NoError(t, store.CacheStoreTransaction(ver))
	s := &common.Snapshot{Transactions: []crypto.Hash{ver.PayloadHash()}}
	for _, finalized := range []bool{true, false} {
		_, _, err = n.validateSnapshotTransaction(s, finalized)
		require.ErrorContains(t, err, "not active")
	}
	n.networkId = crypto.Hash{1}
	_, _, err = n.validateSnapshotTransaction(s, false)
	require.ErrorContains(t, err, "signature number")
	n.networkId = mainnet
	n.persistStore = &cosiVoteStore{tx: ver}
	_, _, err = n.validateSnapshotTransaction(s, true)
	require.ErrorContains(t, err, "not active")
}
