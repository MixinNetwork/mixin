package common

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
)

func TestTransactionV6Vectors(t *testing.T) {
	type vector struct {
		Txid                      crypto.Hash
		Unsigned, Maps, Aggregate string
	}
	var fixture struct{ Legacy, Migration, Spend vector }
	data, err := os.ReadFile("../doc/testdata/tx-v6.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &fixture))
	seed := func(n byte) []byte { return bytes.Repeat([]byte{n}, 64) }
	var a [8]*Address
	for i := 1; i <= 7; i++ {
		acc := NewAddressFromSeed(seed(byte(i)))
		a[i] = &acc
	}
	store := &campaignStore{utxos: make(map[string]*UTXOWithLock)}
	check := func(tx *VersionedTransaction, want vector, signed string) {
		t.Helper()
		require.Equal(t, want.Unsigned, hex.EncodeToString(tx.PayloadMarshal()))
		require.Equal(t, want.Txid, tx.PayloadHash())
		require.Equal(t, signed, hex.EncodeToString(tx.Marshal()))
		decoded, err := UnmarshalVersionedTransaction(tx.Marshal())
		require.NoError(t, err)
		require.NoError(t, decoded.Validate(store, 1, false))
		require.Equal(t, want.Txid, decoded.PayloadHash())
		require.Equal(t, len(tx.Marshal()), decoded.ValidatedSize())
	}
	legacy := NewTransactionV5(XINAssetId)
	legacy.AddScriptOutput([]*Address{a[1]}, NewThresholdScript(1), NewInteger(3), seed(11))
	legacy.AddScriptOutput([]*Address{a[2]}, NewThresholdScript(1), NewInteger(1), seed(12))
	for _, u := range legacy.AsVersioned().UnspentOutputs() {
		u.Hash = fixture.Legacy.Txid
		store.utxos[utxoRef(u.Hash, u.Index)] = u
	}

	m := NewTransactionV6(XINAssetId)
	m.AddInput(fixture.Legacy.Txid, 0)
	m.AddScriptOutput([]*Address{a[3]}, NewThresholdScript(1), NewInteger(1), seed(13))
	m.AddScriptOutput([]*Address{a[4], a[5], a[6]}, NewThresholdScript(2), NewInteger(2), seed(14))
	require.Equal(t, 2, m.MatchGhostKey(1, &a[6].PrivateViewKey, &a[6].PublicSpendKey))
	require.Equal(t, -1, m.MatchGhostKey(1, &a[6].PrivateViewKey, &a[5].PublicSpendKey))
	require.Empty(t, m.ViewGhostKey(&a[6].PrivateViewKey))
	migration := m.AsVersioned()
	require.NoError(t, migration.SignInput(store, 0, []*Address{a[1]}))
	check(migration, fixture.Migration, fixture.Migration.Maps)
	for _, u := range migration.UnspentOutputs() {
		got, err := UnmarshalUTXO(u.Marshal())
		require.NoError(t, err)
		require.Equal(t, u, got)
		store.utxos[utxoRef(u.Hash, u.Index)] = got
	}

	tx := NewTransactionV6(XINAssetId)
	tx.AddInput(migration.PayloadHash(), 1)
	tx.AddInput(fixture.Legacy.Txid, 1)
	tx.AddInput(migration.PayloadHash(), 0)
	tx.AddScriptOutput([]*Address{a[7]}, NewThresholdScript(1), NewInteger(4), seed(15))
	ver := tx.AsVersioned()
	accounts := [][]*Address{{a[6], a[4]}, {a[2]}, {a[3]}}
	for _, i := range []int{2, 0, 1, 0} {
		require.NoError(t, ver.SignInput(store, i, accounts[i]))
	}
	check(ver, fixture.Spend, fixture.Spend.Maps)
	accounts[0] = []*Address{a[4], a[6]}
	require.NoError(t, ver.AggregateSign(store, accounts, seed(16)))
	require.Equal(t, []int{0, 2, 3, 4}, ver.AggregatedSignature.Signers)
	check(ver, fixture.Spend, fixture.Spend.Aggregate)

	for _, raw := range []string{fixture.Spend.Maps, fixture.Spend.Aggregate} {
		b, err := hex.DecodeString(raw)
		require.NoError(t, err)
		for _, bad := range [][]byte{b[:len(b)-1], append(bytes.Clone(b), 0), append(bytes.Clone(b[:len(b)-34]), 1, 1)} {
			_, err := UnmarshalVersionedTransaction(bad)
			require.Error(t, err)
		}
		for _, change := range []func([][]crypto.Key){
			func(r [][]crypto.Key) { r[0][0], r[0][1] = r[0][1], r[0][0] },
			func(r [][]crypto.Key) { r[1] = r[2] },
			func(r [][]crypto.Key) { r[0] = r[0][:1] },
			func(r [][]crypto.Key) { r[2] = nil },
			func(r [][]crypto.Key) { r[2] = append(r[2], r[2][0]) },
			func(r [][]crypto.Key) { r[2][0][0] ^= 1 },
		} {
			bad, err := UnmarshalVersionedTransaction(b)
			require.NoError(t, err)
			change(bad.Reveals)
			require.Equal(t, fixture.Spend.Txid, bad.PayloadHash())
			require.Error(t, bad.Validate(store, 1, false))
		}
	}
}

func TestTransactionV6Commitments(t *testing.T) {
	a := deterministicAddress(1)
	tx := NewTransactionV6(XINAssetId)
	tx.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(1), NewInteger(1))
	out := tx.Outputs[0]
	key := out.Keys[0]
	for _, keys := range [][]*crypto.Key{nil, {{}}, {key, key}} {
		out.Keys = keys
		_, _, err := tx.validateOutputs()
		require.Error(t, err)
	}
	// The source format is explicit even when a digest looks like a point.
	out.Keys = []*crypto.Key{&a.PublicSpendKey}
	_, _, err := tx.validateOutputs()
	require.NoError(t, err)
	require.True(t, tx.AsVersioned().UnspentOutputs()[0].HashedKeys)
}

func TestTransactionV6SpendingRules(t *testing.T) {
	a, b := deterministicAddress(1), deterministicAddress(2)
	fund := NewTransactionV6(XINAssetId)
	fund.AddRandomScriptOutput([]*Address{&a, &b}, NewThresholdScript(2), NewInteger(1))
	u := fund.AsVersioned().UnspentOutputs()[0]
	store := &campaignStore{utxos: map[string]*UTXOWithLock{utxoRef(u.Hash, 0): u}}
	for _, tx := range []*Transaction{NewTransactionV5(XINAssetId), NewTransactionV6(XINAssetId)} {
		tx.AddInput(u.Hash, 0)
		tx.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(1), u.Amount)
		ver := tx.AsVersioned()
		if tx.Version == TxVersionHashSignature {
			require.Error(t, ver.SignUTXO(&u.UTXO, []*Address{&a, &b}))
			ver.SignaturesMap = []map[uint16]*crypto.Signature{{0: {}, 1: {}}}
			require.ErrorContains(t, ver.Validate(store, 1, false), "missing V6")
			continue
		}
		require.NoError(t, ver.SignUTXO(&u.UTXO, []*Address{&a}))
		require.ErrorContains(t, ver.Validate(store, 1, false), "invalid signature keys")
		require.NoError(t, ver.SignUTXO(&u.UTXO, []*Address{&b, &a}))
		require.NoError(t, ver.Validate(store, 1, false))
		// Even a matching hash cannot authorize an invalid curve point.
		ver.Reveals[0][0] = crypto.Key{1}
		*u.Keys[0] = ver.Reveals[0][0].GhostKeyHash()
		require.ErrorContains(t, ver.Validate(store, 1, false), "invalid reveal")
	}
}

func TestTransactionV6SparseAggregate(t *testing.T) {
	keys := make([]*Address, 18)
	for i := range keys {
		a := deterministicAddress(byte(i + 1))
		keys[i] = &a
	}
	fund := NewTransactionV6(XINAssetId)
	fund.AddRandomScriptOutput(keys, NewThresholdScript(1), NewInteger(1))
	u := fund.AsVersioned().UnspentOutputs()[0]
	store := &campaignStore{utxos: map[string]*UTXOWithLock{utxoRef(u.Hash, 0): u}}
	tx := NewTransactionV6(XINAssetId)
	tx.AddInput(u.Hash, 0)
	tx.AddRandomScriptOutput(keys[:1], NewThresholdScript(1), u.Amount)
	v := tx.AsVersioned()
	require.NoError(t, v.AggregateSign(store, [][]*Address{keys[17:]}, bytes.Repeat([]byte{37}, 64)))
	got, err := UnmarshalVersionedTransaction(v.Marshal())
	require.NoError(t, err)
	require.Equal(t, []int{17}, got.AggregatedSignature.Signers)
	require.Len(t, got.Reveals[0], 1)
	require.NoError(t, got.Validate(store, 1, false))
}

func TestTransactionV6RequiresSignerPerInput(t *testing.T) {
	a, b := deterministicAddress(1), deterministicAddress(2)
	raw := NewTransactionV5(XINAssetId)
	raw.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(0), NewInteger(1))
	fund := NewTransactionV6(XINAssetId)
	fund.AddRandomScriptOutput([]*Address{&a, &b}, NewThresholdScript(2), NewInteger(1))
	tx := NewTransactionV6(XINAssetId)
	store := &campaignStore{utxos: make(map[string]*UTXOWithLock)}
	for _, source := range []*Transaction{raw, fund} {
		u := source.AsVersioned().UnspentOutputs()[0]
		store.utxos[utxoRef(u.Hash, 0)] = u
		tx.AddInput(u.Hash, 0)
	}
	tx.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(1), NewInteger(2))
	v := tx.AsVersioned()
	require.NoError(t, v.SignInput(store, 1, []*Address{&a, &b}))
	require.ErrorContains(t, v.Validate(store, 1, false), "missing signer for input 0")
	require.NoError(t, v.SignInput(store, 0, []*Address{&a}))
	require.NoError(t, v.Validate(store, 1, false))
}

func TestTransactionV6DepositAndSize(t *testing.T) {
	a := deterministicAddress(3)
	store := &campaignStore{custodian: &CustodianUpdateRequest{Custodian: &a}}
	tx := NewTransactionV6(XINAssetId)
	tx.AddDepositInput(&DepositData{Chain: XINAsset.Chain, AssetKey: XINAsset.AssetKey, Transaction: "deposit", Amount: NewInteger(1)})
	tx.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(1), NewInteger(1))
	v := tx.AsVersioned()
	require.NoError(t, v.SignRaw(a.PrivateSpendKey))
	require.NoError(t, v.Validate(store, 1, false))
	v.Reveals = [][]crypto.Key{{a.PublicSpendKey}}
	require.Error(t, v.Validate(store, 1, false))
	v.Reveals = nil
	u := v.UnspentOutputs()[0]
	store.utxos = map[string]*UTXOWithLock{utxoRef(u.Hash, 0): u}
	s := NewTransactionV6(XINAssetId)
	s.AddInput(u.Hash, 0)
	s.AddRandomScriptOutput([]*Address{&a}, NewThresholdScript(64), NewInteger(1))
	s.Extra = make([]byte, config.TransactionMaximumSize-len(s.AsVersioned().PayloadMarshal()))
	signed := s.AsVersioned()
	require.NoError(t, signed.SignUTXO(&u.UTXO, []*Address{&a}))
	require.ErrorContains(t, signed.Validate(store, 1, false), "signed transaction size")
}
