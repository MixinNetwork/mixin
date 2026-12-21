package storage

import (
	"bytes"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
)

func TestV6GhostLocksAndRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := NewBadgerStore(nil, dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	batchIntegrityPutAsset(t, store)
	_, source := batchIntegrityFunding(17)
	batchIntegrityPutUTXO(t, store, source)
	require.NoError(t, store.LockGhostKeys(source.Keys, source.Hash, false))
	oldHash := source.Keys[0].GhostKeyHash()
	_, err = store.ReadGhostKeyHashLock(oldHash)
	require.ErrorContains(t, err, "unavailable")

	owner := common.NewAddressFromSeed(bytes.Repeat([]byte{17}, 64))
	tx := common.NewTransactionV6(source.Asset)
	tx.AddInput(source.Hash, 0)
	tx.AddScriptOutput([]*common.Address{&owner}, common.NewThresholdScript(1), source.Amount, bytes.Repeat([]byte{19}, 64))
	ver := tx.AsVersioned()
	require.NoError(t, ver.SignInput(store, 0, []*common.Address{&owner}))
	require.NoError(t, ver.Validate(store, 1, false))
	require.NoError(t, store.LockAndPersistTransactions([]*common.VersionedTransaction{ver}, false))
	require.NoError(t, finalizeTestSnapshot(store, snapshotWithTopoForTx(crypto.Hash{1}, 0, 0, 1, ver)))

	require.NoError(t, store.Close())
	reopened, err := NewBadgerStore(nil, dir)
	require.NoError(t, err)
	store = reopened
	by, err := store.ReadGhostKeyHashLock(oldHash)
	require.NoError(t, err)
	require.Equal(t, &source.Hash, by)
	require.Error(t, store.LockGhostKeyHashes([]*crypto.Key{&oldHash}, ver.PayloadHash()))
	require.NoError(t, store.LockGhostKeys(source.Keys, source.Hash, false))

	ref := ver.PayloadHash()
	keys, err := store.ReadUTXOKeys(ref, 0)
	require.NoError(t, err)
	require.True(t, keys.HashedKeys)
	require.Equal(t, tx.Outputs[0].Keys, keys.Keys)
	raw := crypto.DeriveGhostPrivateKey(&keys.Mask, &owner.PrivateViewKey, &owner.PrivateSpendKey, 0).Public()
	by, err = store.ReadGhostKeyLock(raw)
	require.NoError(t, err)
	require.Equal(t, &ref, by)
	require.Error(t, store.LockGhostKeys([]*crypto.Key{&raw}, source.Hash, true))
	require.NoError(t, store.LockGhostKeyHashes(keys.Keys, ref))

	next := common.NewTransactionV6(source.Asset)
	next.AddInput(ref, 0)
	next.AddRandomScriptOutput([]*common.Address{&owner}, common.NewThresholdScript(1), source.Amount)
	signed := next.AsVersioned()
	require.NoError(t, signed.SignInput(store, 0, []*common.Address{&owner}))
	require.Equal(t, [][]crypto.Key{{raw}}, signed.Reveals)
	require.NoError(t, signed.Validate(store, 2, false))
	require.NoError(t, store.LockAndPersistTransactions([]*common.VersionedTransaction{signed}, false))
	batchIntegrityRequireTransaction(t, store, signed)
	u, err := store.ReadUTXOLock(ref, 0)
	require.NoError(t, err)
	require.True(t, u.HashedKeys)
	require.Equal(t, signed.PayloadHash(), u.LockHash)
}

func TestV6MixedBatchRejectsGhostReuse(t *testing.T) {
	store := newTestBadgerStore(t)
	_, u := batchIntegrityFunding(20)
	_, v := batchIntegrityFunding(21)
	batchIntegrityPutUTXO(t, store, u)
	batchIntegrityPutUTXO(t, store, v)
	raw := batchIntegritySpend(u, 22)
	tx := common.NewTransactionV6(v.Asset)
	tx.AddInput(v.Hash, 0)
	a := common.NewAddressFromSeed(bytes.Repeat([]byte{22}, 64))
	tx.AddScriptOutput([]*common.Address{&a}, common.NewThresholdScript(1), v.Amount, bytes.Repeat([]byte{23}, 64))
	hashed := tx.AsVersioned()
	for _, batch := range [][]*common.VersionedTransaction{{raw, hashed}, {hashed, raw}} {
		require.ErrorContains(t, store.LockAndPersistTransactions(batch, true), "duplicated ghost key")
		batchIntegrityRequireTransactionMissing(t, store, raw)
		batchIntegrityRequireTransactionMissing(t, store, hashed)
	}
}
