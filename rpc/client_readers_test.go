package rpc

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/stretchr/testify/require"
)

type readerTestStore struct {
	storage.Store
	tx       *common.VersionedTransaction
	snapshot string
	utxo     *common.UTXOWithLock
}

func (s *readerTestStore) ReadDepositLock(_ *common.DepositData) (crypto.Hash, error) {
	if s.tx == nil {
		return crypto.Hash{}, nil
	}
	return s.tx.PayloadHash(), nil
}

func (s *readerTestStore) ReadTransaction(_ crypto.Hash) (*common.VersionedTransaction, string, error) {
	return s.tx, s.snapshot, nil
}

func (s *readerTestStore) ReadUTXOLock(_ crypto.Hash, _ uint) (*common.UTXOWithLock, error) {
	return s.utxo, nil
}

type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

func useReaderTestServer(t *testing.T, store *readerTestStore) {
	t.Helper()
	server := NewServer(&config.Custom{}, store, nil, 0)
	previous := rpcHTTPClient
	rpcHTTPClient = &http.Client{Transport: handlerTransport{server.Handler}}
	t.Cleanup(func() { rpcHTTPClient = previous })
}

func TestGetSnapshotHash(t *testing.T) {
	snap := &common.SnapshotWithTopologicalOrder{
		Snapshot: &common.Snapshot{
			Version:      common.SnapshotVersionCommonEncoding,
			NodeId:       crypto.Blake3Hash([]byte("node")),
			Transactions: []crypto.Hash{crypto.Blake3Hash([]byte("transaction"))},
			Timestamp:    123,
		},
		TopologicalOrder: 42,
	}
	snap.Hash = snap.PayloadHash()
	other := crypto.Blake3Hash([]byte("another snapshot"))
	payload := snap.VersionedMarshal()
	matching := fmt.Sprintf(`{"hex":"%x","hash":%q,"topology":42}`, payload, snap.Hash)
	mismatched := fmt.Sprintf(`{"hex":"%x","hash":%q}`, payload, other)
	for _, tc := range []struct {
		name     string
		request  string
		response string
		wantErr  bool
	}{
		{"matching", strings.ToUpper(snap.Hash.String()), matching, false},
		{"hex only", snap.Hash.String(), fmt.Sprintf(`{"hex":"%x"}`, payload), false},
		{"wrong payload", other.String(), mismatched, true},
		{"wrong response hash", snap.Hash.String(), mismatched, true},
		{"missing encoded topology", snap.Hash.String(), fmt.Sprintf(`{"hex":"%x"}`, payload[:len(payload)-8]), true},
		{"wrong response topology", snap.Hash.String(), fmt.Sprintf(`{"hex":"%x","topology":0}`, payload), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useRPCResponse(t, func(string) string { return `{"data":` + tc.response + `}` })
			got, err := GetSnapshot("http://rpc/", tc.request)
			if tc.wantErr {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, snap, got)
		})
	}
	t.Run("genesis topology zero", func(t *testing.T) {
		genesis := *snap
		genesis.TopologicalOrder = 0
		useRPCResponse(t, func(string) string {
			return fmt.Sprintf(`{"data":{"hex":"%x","topology":0}}`, genesis.VersionedMarshal())
		})
		got, err := GetSnapshot("http://rpc/", genesis.Hash.String())
		require.NoError(t, err)
		require.Equal(t, &genesis, got)
	})
	t.Run("missing", func(t *testing.T) {
		useRPCResponse(t, func(string) string { return `{"data":null}` })
		got, err := GetSnapshot("http://rpc/", snap.Hash.String())
		require.NoError(t, err)
		require.Nil(t, got)
	})
	t.Run("invalid request hash", func(t *testing.T) {
		got, err := GetSnapshot("", "invalid")
		require.ErrorContains(t, err, "invalid snapshot hash")
		require.Nil(t, got)
	})
}

func TestGetDepositTransactionBeforeAndAfterFinalization(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{7}, 64))
	tx := common.NewTransactionV5(common.BitcoinAssetId)
	tx.AddDepositInput(&common.DepositData{Chain: common.BitcoinAssetId, AssetKey: "btc", Transaction: "deposit", Amount: common.NewInteger(1)})
	tx.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(1), bytes.Repeat([]byte{8}, 64))
	ver := tx.AsVersioned()
	require.NoError(t, ver.SignRaw(account.PrivateSpendKey))
	store := &readerTestStore{tx: ver}
	useReaderTestServer(t, store)

	for _, snapshot := range []string{"", crypto.Blake3Hash([]byte("snapshot")).String()} {
		store.snapshot = snapshot
		got, finalized, err := GetDepositTransaction("http://rpc/", common.BitcoinAssetId.String(), "deposit", 0)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, ver.Marshal(), got.Marshal())
		require.Equal(t, snapshot, finalized)
	}
	store.tx = nil
	got, finalized, err := GetDepositTransaction("http://rpc/", common.BitcoinAssetId.String(), "missing", 0)
	require.NoError(t, err)
	require.Nil(t, got)
	require.Empty(t, finalized)
}

func TestGetUTXOWithOptionalMask(t *testing.T) {
	store := &readerTestStore{}
	useReaderTestServer(t, store)
	hash := crypto.Blake3Hash([]byte("UTXO"))
	mask := crypto.NewKeyFromSeed(bytes.Repeat([]byte{9}, 64)).Public()
	commitment := mask.GhostKeyHash()
	for _, test := range []struct {
		name string
		utxo *common.UTXOWithLock
	}{
		{name: "missing"},
		{name: "node pledge", utxo: &common.UTXOWithLock{Hash: hash, Asset: common.XINAssetId, Type: common.OutputTypeNodePledge, Amount: common.KernelNodePledgeAmount}},
		{name: "V6 script", utxo: &common.UTXOWithLock{Hash: hash, Asset: common.BitcoinAssetId, Type: common.OutputTypeScript, Amount: common.NewInteger(1), Mask: mask, HashedKeys: true, Keys: []*crypto.Key{&commitment}, Script: common.NewThresholdScript(1)}},
		{name: "script", utxo: &common.UTXOWithLock{Hash: hash, Asset: common.BitcoinAssetId, Type: common.OutputTypeScript, Amount: common.NewInteger(1), Mask: mask, Keys: []*crypto.Key{&mask}, Script: common.NewThresholdScript(1)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store.utxo = test.utxo
			got, err := GetUTXO("http://rpc/", hash.String(), 0)
			require.NoError(t, err)
			require.Equal(t, test.utxo, got)
		})
	}
}

func TestV6CommitmentLookup(t *testing.T) {
	db, err := storage.NewBadgerStore(nil, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	a := common.NewAddressFromSeed(bytes.Repeat([]byte{9}, 64))
	tx := common.NewTransactionV6(common.XINAssetId)
	tx.AddRandomScriptOutput([]*common.Address{&a}, common.NewThresholdScript(1), common.NewInteger(1))
	v := tx.AsVersioned()
	useReaderTestServer(t, &readerTestStore{Store: db, tx: v})
	require.NoError(t, db.LockGhostKeyHashes(tx.Outputs[0].Keys, v.PayloadHash()))
	commitment := tx.Outputs[0].Keys[0].String()
	raw, err := CallMixinRPC("http://rpc/", "gettransaction", []any{v.PayloadHash().String()})
	require.NoError(t, err)
	require.Contains(t, string(raw), fmt.Sprintf(`"key_hashes":["%s"]`, commitment))
	require.NotContains(t, string(raw), `"keys"`)
	raw, err = CallMixinRPC("http://rpc/", "getkeyhash", []any{commitment})
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"transaction":"%s"}`, v.PayloadHash()), string(raw))
}
