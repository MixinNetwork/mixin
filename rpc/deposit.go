package rpc

import (
	"context"

	"github.com/MixinNetwork/mixin/common"
)

func GetDepositTransaction(ctx context.Context, rpc, chain, hash string, index uint64) (*common.VersionedTransaction, string, error) {
	raw, err := CallMixinRPC(ctx, rpc, "getdeposittransaction", []any{chain, hash, index})
	if err != nil || raw == nil {
		return nil, "", err
	}
	return decodeTransactionResponse(raw)
}
