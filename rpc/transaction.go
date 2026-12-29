package rpc

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
)

func GetSnapshot(ctx context.Context, rpc, hash string) (*common.SnapshotWithTopologicalOrder, error) {
	expected, err := crypto.HashFromString(hash)
	if err != nil {
		return nil, fmt.Errorf("invalid snapshot hash: %w", err)
	}
	raw, err := CallMixinRPC(ctx, rpc, "getsnapshot", []any{hash})
	if err != nil || raw == nil {
		return nil, err
	}
	var signed struct {
		Hex      string       `json:"hex"`
		Hash     *crypto.Hash `json:"hash"`
		Topology *uint64      `json:"topology"`
	}
	err = json.Unmarshal(raw, &signed)
	if err != nil {
		return nil, fmt.Errorf("decode snapshot response: %w", err)
	}
	payload, err := hex.DecodeString(signed.Hex)
	if err != nil {
		return nil, fmt.Errorf("decode snapshot hex: %w", err)
	}
	snap, err := common.UnmarshalVersionedSnapshot(payload)
	if err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	// The shared decoder also accepts bare snapshots that omit the topology.
	if snap.TopologicalOrder == 0 && !bytes.Equal(payload, snap.VersionedMarshal()) {
		return nil, fmt.Errorf("snapshot encoding is missing its topological order")
	}
	if signed.Topology != nil && *signed.Topology != snap.TopologicalOrder {
		return nil, fmt.Errorf("snapshot response topology %d does not match encoded topology %d", *signed.Topology, snap.TopologicalOrder)
	}
	snap.Hash = snap.PayloadHash()
	if snap.Hash != expected {
		return nil, fmt.Errorf("snapshot payload hash %s does not match requested hash %s", snap.Hash, expected)
	}
	if signed.Hash != nil && *signed.Hash != snap.Hash {
		return nil, fmt.Errorf("snapshot response hash %s does not match payload hash %s", *signed.Hash, snap.Hash)
	}
	return snap, nil
}

func GetTransaction(ctx context.Context, rpc, hash string) (*common.VersionedTransaction, string, error) {
	raw, err := CallMixinRPC(ctx, rpc, "gettransaction", []any{hash})
	if err != nil || raw == nil {
		return nil, "", err
	}
	return decodeTransactionResponse(raw)
}

func decodeTransactionResponse(raw []byte) (*common.VersionedTransaction, string, error) {
	var signed struct {
		Hex      string `json:"hex"`
		Snapshot string `json:"snapshot"`
	}
	err := json.Unmarshal(raw, &signed)
	if err != nil {
		return nil, "", fmt.Errorf("decode transaction response: %w", err)
	}
	payload, err := hex.DecodeString(signed.Hex)
	if err != nil {
		return nil, "", fmt.Errorf("decode transaction hex: %w", err)
	}
	ver, err := common.UnmarshalVersionedTransaction(payload)
	if err != nil {
		return nil, "", fmt.Errorf("decode transaction: %w", err)
	}
	return ver, signed.Snapshot, nil
}

func SendRawTransaction(ctx context.Context, rpc, raw string) (crypto.Hash, error) {
	body, err := CallMixinRPC(ctx, rpc, "sendrawtransaction", []any{raw})
	if err != nil {
		return crypto.Hash{}, err
	}
	var tx struct {
		Hash string `json:"hash"`
	}
	err = json.Unmarshal(body, &tx)
	if err != nil {
		return crypto.Hash{}, fmt.Errorf("decode submission response: %w", err)
	}
	hash, err := crypto.HashFromString(tx.Hash)
	if err != nil {
		return crypto.Hash{}, fmt.Errorf("decode submission hash: %w", err)
	}
	if !hash.HasValue() {
		return crypto.Hash{}, fmt.Errorf("invalid submission hash")
	}
	return hash, nil
}
