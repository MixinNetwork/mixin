package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/rpc"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/MixinNetwork/mixin/util"
	"github.com/urfave/cli/v3"
)

func printf(c *cli.Command, format string, args ...any) error {
	_, err := fmt.Fprintf(c.Writer, format, args...)
	return err
}

func createAddressCmd(_ context.Context, c *cli.Command) error {
	for {
		seed := make([]byte, 64)
		crypto.ReadRand(seed)
		addr := common.NewAddressFromSeed(seed)
		if view := c.String("view"); len(view) > 0 {
			key, err := parsePrivateKey(view)
			if err != nil {
				return err
			}
			addr.PrivateViewKey = key
			addr.PublicViewKey = addr.PrivateViewKey.Public()
		}
		if spend := c.String("spend"); len(spend) > 0 {
			key, err := parsePrivateKey(spend)
			if err != nil {
				return err
			}
			addr.PrivateSpendKey = key
			addr.PublicSpendKey = addr.PrivateSpendKey.Public()
		}
		if c.Bool("public") {
			addr.PrivateViewKey = addr.PublicSpendKey.DeterministicHashDerive()
			addr.PublicViewKey = addr.PrivateViewKey.Public()
		}
		address := addr.String()
		m := address[3:]
		p := c.String("prefix")
		s := c.String("suffix")
		if strings.HasPrefix(m, p) && strings.HasSuffix(m, s) {
			return printf(c, "address:\t%s\nview key:\t%s\nspend key:\t%s\n",
				address, addr.PrivateViewKey, addr.PrivateSpendKey)
		}
		if c.String("spend") != "" && (c.String("view") != "" || c.Bool("public")) {
			return errors.New("address does not match requested prefix or suffix")
		}
	}
}

func parsePrivateKey(s string) (crypto.Key, error) {
	key, err := crypto.KeyFromString(s)
	if err != nil {
		return crypto.Key{}, err
	}
	if !key.CheckPrivateKey() {
		return crypto.Key{}, errors.New("invalid private key scalar")
	}
	return key, nil
}

func decodeAddressCmd(_ context.Context, c *cli.Command) error {
	addr, err := common.NewAddressFromString(c.String("address"))
	if err != nil {
		return err
	}
	derived := addr.PublicSpendKey.DeterministicHashDerive()
	return printf(c, "public view key:\t%s\npublic spend key:\t%s\n"+
		"spend derive private:\t%s\nspend derive public:\t%s\n",
		addr.PublicViewKey, addr.PublicSpendKey, derived, derived.Public())
}

func decodeSignatureCmd(_ context.Context, c *cli.Command) error {
	var s struct{ S crypto.CosiSignature }
	in := fmt.Sprintf(`{"S":"%s"}`, c.String("signature"))
	err := json.Unmarshal([]byte(in), &s)
	if err != nil {
		return err
	}
	signers := s.S.Keys()
	return printf(c, "signers:\t%v\nthreshold:\t%d\n", signers, len(signers))
}

func decryptGhostCmd(_ context.Context, c *cli.Command) error {
	view, err := parsePrivateKey(c.String("view"))
	if err != nil {
		return err
	}
	key, err := crypto.KeyFromString(c.String("key"))
	if err != nil {
		return err
	}
	mask, err := crypto.KeyFromString(c.String("mask"))
	if err != nil {
		return err
	}
	if !key.CheckPublicKey() || !mask.CheckPublicKey() {
		return errors.New("invalid ghost key or mask")
	}

	spend := crypto.ViewGhostOutputKey(&key, &view, &mask, c.Uint64("index"))
	addr := common.Address{
		PublicViewKey:  view.Public(),
		PublicSpendKey: *spend,
	}
	return printf(c, "%s", addr)
}

func updateHeadReference(_ context.Context, c *cli.Command) error {
	custom, err := config.Initialize(c.String("dir") + "/config.toml")
	if err != nil {
		return err
	}
	store, err := storage.NewBadgerStore(custom, c.String("dir"))
	if err != nil {
		return err
	}
	defer util.CloseOrPanic(store)
	node, err := crypto.HashFromString(c.String("id"))
	if err != nil {
		return err
	}
	round, err := store.ReadRound(node)
	if err != nil {
		return err
	}
	if round == nil {
		return errors.New("node not found")
	}
	if round.References == nil {
		return errors.New("round has no references")
	}
	err = printf(c, "node: %s round: %d self: %s external: %s\n",
		round.NodeId, round.Number, round.References.Self, round.References.External)
	if err != nil {
		return err
	}
	if round.Number != c.Uint64("round") {
		return fmt.Errorf("round number not match %d", round.Number)
	}
	external, err := crypto.HashFromString(c.String("external"))
	if err != nil {
		return err
	}
	round.References.External = external
	return store.UpdateEmptyHeadRound(round.NodeId, round.Number, round.References)
}

func removeGraphEntries(_ context.Context, c *cli.Command) error {
	custom, err := config.Initialize(c.String("dir") + "/config.toml")
	if err != nil {
		return err
	}
	store, err := storage.NewBadgerStore(custom, c.String("dir"))
	if err != nil {
		return err
	}
	defer util.CloseOrPanic(store)
	removed, err := store.RemoveGraphEntries(c.String("prefix"))
	writeErr := printf(c, "removed %d entries with %v\n", removed, err)
	return errors.Join(err, writeErr)
}

func validateGraphEntries(_ context.Context, c *cli.Command) error {
	custom, err := config.Initialize(c.String("dir") + "/config.toml")
	if err != nil {
		return err
	}

	f, err := os.ReadFile(c.String("dir") + "/genesis.json")
	if err != nil {
		return err
	}
	var gns common.Genesis
	err = json.Unmarshal(f, &gns)
	if err != nil {
		return err
	}
	data, err := json.Marshal(gns)
	if err != nil {
		return err
	}
	networkId := crypto.Blake3Hash(data)

	store, err := storage.NewBadgerStore(custom, c.String("dir"))
	if err != nil {
		return err
	}
	defer util.CloseOrPanic(store)

	total, invalid, err := store.ValidateGraphEntries(networkId, c.Uint64("depth"))
	if err != nil {
		return err
	}
	return printf(c, "invalid entries: %d/%d\n", invalid, total)
}

func decodeTransactionCmd(_ context.Context, c *cli.Command) error {
	raw, err := hex.DecodeString(c.String("raw"))
	if err != nil {
		return err
	}
	ver, err := common.UnmarshalVersionedTransaction(raw)
	if err != nil {
		return err
	}
	m := transactionToMap(ver)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return printf(c, "%s\n", data)
}

func buildRawTransactionCmd(ctx context.Context, c *cli.Command) error {
	seed, err := hex.DecodeString(c.String("seed"))
	if err != nil {
		return err
	}
	if len(seed) != 64 {
		seed = make([]byte, 64)
		crypto.ReadRand(seed)
	}

	viewKey, err := parsePrivateKey(c.String("view"))
	if err != nil {
		return err
	}
	spendKey, err := parsePrivateKey(c.String("spend"))
	if err != nil {
		return err
	}
	account := common.Address{
		PrivateViewKey:  viewKey,
		PrivateSpendKey: spendKey,
		PublicViewKey:   viewKey.Public(),
		PublicSpendKey:  spendKey.Public(),
	}

	asset, err := crypto.HashFromString(c.String("asset"))
	if err != nil {
		return err
	}

	extra, err := hex.DecodeString(c.String("extra"))
	if err != nil {
		return err
	}
	if len(extra) > common.ExtraSizeStorageCapacity {
		return fmt.Errorf("invalid extra size %d", len(extra))
	}

	inputs := make([]map[string]any, 0)
	for in := range strings.SplitSeq(c.String("inputs"), ",") {
		parts := strings.Split(in, ":")
		if len(parts) != 2 {
			return fmt.Errorf("invalid input %s", in)
		}
		hash, err := crypto.HashFromString(parts[0])
		if err != nil {
			return err
		}
		index, err := strconv.ParseUint(parts[1], 10, 16)
		if err != nil {
			return err
		}
		if index > common.InputIndexLimit {
			return fmt.Errorf("invalid input index %d", index)
		}
		inputs = append(inputs, map[string]any{
			"hash":  hash,
			"index": index,
		})
	}

	outputs := make([]map[string]any, 0)
	for out := range strings.SplitSeq(c.String("outputs"), ",") {
		parts := strings.Split(out, ":")
		if len(parts) != 2 {
			return fmt.Errorf("invalid output %s", out)
		}
		addr, err := common.NewAddressFromString(parts[0])
		if err != nil {
			return err
		}
		var amount common.Integer
		if err := amount.UnmarshalJSON([]byte(strconv.Quote(parts[1]))); err != nil {
			return err
		}
		if amount.Sign() == 0 {
			return fmt.Errorf("invalid output %s", out)
		}
		outputs = append(outputs, map[string]any{
			"accounts": []*common.Address{&addr},
			"amount":   amount,
		})
	}
	if len(inputs) > common.SliceCountLimit || len(outputs) > common.SliceCountLimit {
		return fmt.Errorf("too many inputs or outputs %d/%d", len(inputs), len(outputs))
	}

	raw := signerInput{ctx: ctx, Node: c.String("node")}
	isb, _ := json.Marshal(map[string]any{"inputs": inputs})
	_ = json.Unmarshal(isb, &raw)

	tx := common.NewTransactionV5(asset)
	for _, in := range inputs {
		tx.AddInput(in["hash"].(crypto.Hash), uint(in["index"].(uint64)))
	}
	for _, out := range outputs {
		tx.AddScriptOutput(out["accounts"].([]*common.Address), common.NewThresholdScript(1), out["amount"].(common.Integer), seed)
	}
	tx.Extra = extra

	signed := tx.AsVersioned()
	for i := range tx.Inputs {
		err = signed.SignInput(raw, i, []*common.Address{&account})
		if err != nil {
			return err
		}
	}
	return printf(c, "%x\n", signed.Marshal())
}

func signTransactionCmd(ctx context.Context, c *cli.Command) error {
	raw := signerInput{ctx: ctx, Node: c.String("node")}
	err := json.Unmarshal([]byte(c.String("raw")), &raw)
	if err != nil {
		return err
	}
	if raw.Version != common.TxVersionHashSignature {
		return fmt.Errorf("invalid version number %d", raw.Version)
	}
	if len(raw.Inputs) > common.SliceCountLimit || len(raw.Outputs) > common.SliceCountLimit || len(raw.References) > common.ReferencesCountLimit {
		return fmt.Errorf("too many inputs, outputs or references %d/%d/%d", len(raw.Inputs), len(raw.Outputs), len(raw.References))
	}

	seed, err := hex.DecodeString(c.String("seed"))
	if err != nil {
		return err
	}
	if len(seed) != 64 {
		seed = make([]byte, 64)
		crypto.ReadRand(seed)
	}

	tx := common.NewTransactionV5(raw.Asset)
	for _, in := range raw.Inputs {
		if in.Index > common.InputIndexLimit {
			return fmt.Errorf("invalid input index %d", in.Index)
		}
		if d := in.Deposit; d != nil {
			if len(d.AssetKey) > common.MaximumEncodingInt || len(d.TransactionHash) > common.MaximumEncodingInt {
				return errors.New("deposit data exceeds encoding limit")
			}
			tx.AddDepositInput(&common.DepositData{
				Chain:       d.Chain,
				AssetKey:    d.AssetKey,
				Transaction: d.TransactionHash,
				Index:       d.OutputIndex,
				Amount:      d.Amount,
			})
		} else {
			tx.AddInput(in.Hash, in.Index)
		}
	}

	for _, out := range raw.Outputs {
		if len(out.Keys) > common.SliceCountLimit || len(out.Accounts) > common.SliceCountLimit || len(out.Script) > common.MaximumEncodingInt {
			return errors.New("output data exceeds encoding limit")
		}
		for _, key := range out.Keys {
			if key == nil {
				return errors.New("null output key")
			}
		}
		for _, account := range out.Accounts {
			if account == nil {
				return errors.New("null output account")
			}
		}
		if w := out.Withdrawal; w != nil && (len(w.Address) > common.MaximumEncodingInt || len(w.Tag) > common.MaximumEncodingInt) {
			return errors.New("withdrawal data exceeds encoding limit")
		}
		if out.Mask.HasValue() {
			tx.Outputs = append(tx.Outputs, &common.Output{
				Type:   out.Type,
				Amount: out.Amount,
				Keys:   out.Keys,
				Script: out.Script,
				Mask:   out.Mask,
			})
		} else {
			hash := crypto.Blake3Hash(seed)
			seed = append(hash[:], hash[:]...)
			tx.AddOutputWithType(out.Type, out.Accounts, out.Script, out.Amount, seed)
		}
		tx.Outputs[len(tx.Outputs)-1].Withdrawal = out.Withdrawal
	}

	extra, err := hex.DecodeString(raw.Extra)
	if err != nil {
		return err
	}
	if len(extra) > common.ExtraSizeStorageCapacity {
		return fmt.Errorf("invalid extra size %d", len(extra))
	}
	tx.Extra = extra
	tx.References = raw.References

	keys := c.StringSlice("key")
	var accounts []*common.Address
	for _, s := range keys {
		key, err := hex.DecodeString(s)
		if err != nil {
			return err
		}
		if len(key) != 64 {
			return fmt.Errorf("invalid key length %d", len(key))
		}
		var account common.Address
		copy(account.PrivateViewKey[:], key[:32])
		copy(account.PrivateSpendKey[:], key[32:])
		if _, err := parsePrivateKey(account.PrivateViewKey.String()); err != nil {
			return err
		}
		if _, err := parsePrivateKey(account.PrivateSpendKey.String()); err != nil {
			return err
		}
		accounts = append(accounts, &account)
	}

	signed := tx.AsVersioned()
	for i := range signed.Inputs {
		err := signed.SignInput(raw, i, accounts)
		if err != nil {
			return err
		}
	}
	return printf(c, "%x\n", signed.Marshal())
}

func sendTransactionCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "sendrawtransaction", []any{
		c.String("raw"),
	})
}

func custodianDepositCmd(_ context.Context, c *cli.Command) error {
	receiver, err := common.NewAddressFromString(c.String("receiver"))
	if err != nil {
		return fmt.Errorf("invalid receiver %s", c.String("receiver"))
	}
	kph := c.String("custodian")
	if len(kph) != 128 {
		return fmt.Errorf("invalid custodian %s", kph)
	}
	view, err := parsePrivateKey(kph[:64])
	if err != nil {
		return fmt.Errorf("invalid custodian %s", kph)
	}
	spend, err := parsePrivateKey(kph[64:])
	if err != nil {
		return fmt.Errorf("invalid custodian %s", kph)
	}
	custodian := &common.Address{
		PrivateViewKey:  view,
		PrivateSpendKey: spend,
		PublicViewKey:   view.Public(),
		PublicSpendKey:  spend.Public(),
	}

	asset, err := crypto.HashFromString(c.String("asset"))
	if err != nil {
		return fmt.Errorf("invalid asset %s", c.String("asset"))
	}
	chain, err := crypto.HashFromString(c.String("chain"))
	if err != nil {
		return fmt.Errorf("invalid chain %s", c.String("chain"))
	}
	var amount common.Integer
	if err := amount.UnmarshalJSON([]byte(strconv.Quote(c.String("amount")))); err != nil {
		return err
	}
	seed := make([]byte, 64)
	crypto.ReadRand(seed)
	script := common.NewThresholdScript(1)
	deposit := &common.DepositData{
		Chain:       chain,
		AssetKey:    c.String("asset_key"),
		Transaction: c.String("transaction"),
		Index:       c.Uint64("index"),
		Amount:      amount,
	}
	tx := common.NewTransactionV5(asset)
	tx.AddDepositInput(deposit)
	tx.AddScriptOutput([]*common.Address{&receiver}, script, amount, seed)
	ver := tx.AsVersioned()
	err = ver.SignInput(nil, 0, []*common.Address{custodian})
	if err != nil {
		return err
	}
	return printf(c, "%x\n", ver.Marshal())
}

func pledgeNodeCmd(ctx context.Context, c *cli.Command) error {
	seed := make([]byte, 64)
	crypto.ReadRand(seed)
	viewKey, err := parsePrivateKey(c.String("view"))
	if err != nil {
		return err
	}
	spendKey, err := parsePrivateKey(c.String("spend"))
	if err != nil {
		return err
	}
	account := common.Address{
		PrivateViewKey:  viewKey,
		PrivateSpendKey: spendKey,
		PublicViewKey:   viewKey.Public(),
		PublicSpendKey:  spendKey.Public(),
	}

	signer, err := common.NewAddressFromString(c.String("signer"))
	if err != nil {
		return err
	}
	payee, err := common.NewAddressFromString(c.String("payee"))
	if err != nil {
		return err
	}

	raw := signerInput{ctx: ctx, Node: c.String("node")}
	input, err := crypto.HashFromString(c.String("input"))
	if err != nil {
		return err
	}
	err = json.Unmarshal(fmt.Appendf(nil, `{"inputs":[{"hash":"%s","index":0}]}`, input.String()), &raw)
	if err != nil {
		return err
	}
	info, err := rpc.GetInfo(ctx, raw.Node)
	if err != nil {
		return err
	}
	if info == nil {
		return errors.New("node info not found")
	}
	snap, err := rpc.GetSnapshot(ctx, raw.Node, info.Consensus.String())
	if err != nil {
		return err
	}
	if snap == nil {
		return errors.New("consensus snapshot not found")
	}

	var amount common.Integer
	if err := amount.UnmarshalJSON([]byte(strconv.Quote(c.String("amount")))); err != nil {
		return err
	}

	tx := common.NewTransactionV5(common.XINAssetId)
	tx.AddInput(input, 0)
	tx.AddOutputWithType(common.OutputTypeNodePledge, nil, common.Script{}, amount, seed)
	tx.Extra = append(signer.PublicSpendKey[:], payee.PublicSpendKey[:]...)
	if len(snap.Transactions) != 1 {
		return fmt.Errorf("unexpected consensus snapshot transactions %d", len(snap.Transactions))
	}
	tx.References = []crypto.Hash{snap.Transactions[0]}

	signed := tx.AsVersioned()
	err = signed.SignInput(raw, 0, []*common.Address{&account})
	if err != nil {
		return err
	}
	return printf(c, "%x\n", signed.Marshal())
}

func decodePledgeNodeCmd(_ context.Context, c *cli.Command) error {
	b, err := hex.DecodeString(c.String("raw"))
	if err != nil {
		return err
	}
	pledge, err := common.UnmarshalVersionedTransaction(b)
	if err != nil {
		return err
	}
	if len(pledge.Extra) != len(crypto.Key{})*2 {
		return fmt.Errorf("invalid extra %s", hex.EncodeToString(pledge.Extra))
	}
	signerPublicSpend, err := crypto.KeyFromString(hex.EncodeToString(pledge.Extra[:32]))
	if err != nil {
		return err
	}
	payeePublicSpend, err := crypto.KeyFromString(hex.EncodeToString(pledge.Extra[32:]))
	if err != nil {
		return err
	}
	signer := common.Address{
		PublicSpendKey: signerPublicSpend,
		PublicViewKey:  signerPublicSpend.DeterministicHashDerive().Public(),
	}
	payee := common.Address{
		PublicSpendKey: payeePublicSpend,
		PublicViewKey:  payeePublicSpend.DeterministicHashDerive().Public(),
	}
	return printf(c, "signer: %s\npayee: %s\n", signer, payee)
}

func encodeCustodianExtraCmd(_ context.Context, c *cli.Command) error {
	signerSpend, err := parsePrivateKey(c.String("signer"))
	if err != nil {
		return err
	}
	payeeSpend, err := parsePrivateKey(c.String("payee"))
	if err != nil {
		return err
	}
	custodianSpend, err := parsePrivateKey(c.String("custodian"))
	if err != nil {
		return err
	}
	networkId, err := crypto.HashFromString(c.String("network"))
	if err != nil {
		return err
	}

	custodian := &common.Address{
		PublicSpendKey: custodianSpend.Public(),
		PublicViewKey:  custodianSpend.Public().DeterministicHashDerive().Public(),
	}
	payee := &common.Address{
		PublicSpendKey: payeeSpend.Public(),
		PublicViewKey:  payeeSpend.Public().DeterministicHashDerive().Public(),
	}
	extra := common.EncodeCustodianNode(custodian, payee, &signerSpend, &payeeSpend, &custodianSpend, networkId)
	return printf(c, "HEX: %x\nBASE64: %s\n", extra, base64.RawURLEncoding.EncodeToString(extra))
}

func getRoundLinkCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getroundlink", []any{
		c.String("from"),
		c.String("to"),
	})
}

func getRoundByNumberCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getroundbynumber", []any{
		c.String("id"),
		c.Uint64("number"),
	})
}

func getRoundByHashCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getroundbyhash", []any{
		c.String("hash"),
	})
}

func listSnapshotsCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listsnapshots", []any{
		c.Uint64("since"),
		c.Uint64("count"),
		c.Bool("sig"),
		c.Bool("tx"),
	})
}

func getSnapshotCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getsnapshot", []any{
		c.String("hash"),
	})
}

func getTransactionCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "gettransaction", []any{
		c.String("hash"),
	})
}

func getCacheTransactionCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getcachetransaction", []any{
		c.String("hash"),
	})
}

func getDepositTransactionCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getdeposittransaction", []any{
		c.String("chain"),
		c.String("hash"),
		c.Uint64("index"),
	})
}

func getWithdrawalClaimCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getwithdrawalclaim", []any{
		c.String("hash"),
	})
}

func getUTXOCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getutxo", []any{
		c.String("hash"),
		c.Uint64("index"),
	})
}

func getKeyCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getkey", []any{
		c.String("key"),
	})
}

func getAssetCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getasset", []any{
		c.String("id"),
	})
}

func listCustodianUpdatesCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listcustodianupdates", []any{})
}

func listMintWorksCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listmintworks", []any{
		c.Uint64("since"),
	})
}

func listMintDistributionsCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listmintdistributions", []any{
		c.Uint64("since"),
		c.Uint64("count"),
		c.Bool("tx"),
	})
}

func listAllNodesCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listallnodes", []any{
		c.Uint64("threshold"),
		c.Bool("state"),
	})
}

func getInfoCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "getinfo", []any{})
}

func listPeersCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listpeers", []any{})
}

func listRelayersCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "listrelayers", []any{c.String("id")})
}

func dumpGraphHeadCmd(ctx context.Context, c *cli.Command) error {
	return callRPC(ctx, c, "dumpgraphhead", []any{})
}

func setupTestNetCmd(_ context.Context, c *cli.Command) error {
	var signers, payees, custodians []common.Address

	randomPubAccount := func() common.Address {
		seed := make([]byte, 64)
		crypto.ReadRand(seed)
		account := common.NewAddressFromSeed(seed)
		account.PrivateViewKey = account.PublicSpendKey.DeterministicHashDerive()
		account.PublicViewKey = account.PrivateViewKey.Public()
		return account
	}
	for range 7 {
		signers = append(signers, randomPubAccount())
		payees = append(payees, randomPubAccount())
		custodians = append(custodians, randomPubAccount())
	}

	inputs := make([]map[string]string, 0)
	for i := range signers {
		inputs = append(inputs, map[string]string{
			"signer":    signers[i].String(),
			"payee":     payees[i].String(),
			"custodian": custodians[i].String(),
			"balance":   "13439",
		})
	}
	custodian := randomPubAccount()
	genesis := map[string]any{
		"epoch":     time.Now().Unix(),
		"nodes":     inputs,
		"custodian": custodian,
	}
	genesisData, err := json.MarshalIndent(genesis, "", "  ")
	if err != nil {
		return err
	}
	var gns common.Genesis
	err = json.Unmarshal(genesisData, &gns)
	if err != nil {
		return err
	}

	peers := make([]string, len(signers))
	for i, s := range signers {
		id := s.Hash().ForNetwork(gns.NetworkId())
		peers[i] = fmt.Sprintf("%s@127.0.0.1:585%d", id, i+1)
	}
	seedsList := `"` + strings.Join(peers, `","`) + `"`
	err = printf(c, "%s\n%v\nnetwork: \t%s\ncustodian:\t%s\n"+
		"view key:\t%s\nspend key:\t%s\n",
		genesisData, peers, gns.NetworkId(), custodian, custodian.PrivateViewKey, custodian.PrivateSpendKey)
	if err != nil {
		return err
	}

	for i, a := range signers {
		dir := fmt.Sprintf("/tmp/mixin-686%d", i+1)
		err := os.MkdirAll(dir, 0755)
		if err != nil {
			return err
		}

		var configData = fmt.Appendf(nil, `
[node]
signer-key = "%s"
kernel-operation-period = 700
memory-cache-size = 64
cache-ttl = 180
[storage]
value-log-gc = true
max-compaction-levels = 7
[p2p]
port = 585%d
relayer = true
seeds = [%s]
[rpc]
port = 686%d
object-server = true
`, a.PrivateSpendKey.String(), i+1, seedsList, i+1)

		err = os.WriteFile(dir+"/config.toml", configData, 0644)
		if err != nil {
			return err
		}
		err = os.WriteFile(dir+"/genesis.json", genesisData, 0644)
		if err != nil {
			return err
		}
	}
	return nil
}

func callRPC(ctx context.Context, c *cli.Command, method string, params []any) error {
	data, err := rpc.CallMixinRPC(ctx, c.String("node"), method, params)
	if err != nil {
		return err
	}
	return printf(c, "%s\n", data)
}

type signerInput struct {
	Version uint8 `json:"version"`
	Inputs  []struct {
		Hash    crypto.Hash `json:"hash"`
		Index   uint        `json:"index"`
		Deposit *struct {
			Chain           crypto.Hash    `json:"chain"`
			AssetKey        string         `json:"asset_key"`
			TransactionHash string         `json:"transaction"`
			OutputIndex     uint64         `json:"index"`
			Amount          common.Integer `json:"amount"`
		} `json:"deposit,omitempty"`
		Keys []*crypto.Key `json:"keys"`
		Mask crypto.Key    `json:"mask"`
	} `json:"inputs"`
	Outputs []struct {
		Type       uint8                  `json:"type"`
		Mask       crypto.Key             `json:"mask"`
		Keys       []*crypto.Key          `json:"keys"`
		Amount     common.Integer         `json:"amount"`
		Script     common.Script          `json:"script"`
		Accounts   []*common.Address      `json:"accounts"`
		Withdrawal *common.WithdrawalData `json:"withdrawal"`
	}
	Asset      crypto.Hash   `json:"asset"`
	Extra      string        `json:"extra"`
	References []crypto.Hash `json:"references"`
	Node       string        `json:"-"`
	ctx        context.Context
}

func (raw signerInput) ReadUTXOKeys(hash crypto.Hash, index uint) (*common.UTXOKeys, error) {
	utxo := &common.UTXOKeys{}

	for _, in := range raw.Inputs {
		if in.Hash == hash && in.Index == index && len(in.Keys) > 0 {
			utxo.Keys = in.Keys
			utxo.Mask = in.Mask
			return utxo, validateSigningKeys(utxo)
		}
	}

	out, err := rpc.GetUTXO(raw.ctx, raw.Node, hash.String(), uint64(index))
	if err != nil {
		return nil, err
	}
	if out == nil || out.Amount.Sign() == 0 {
		return nil, fmt.Errorf("invalid input %s#%d", hash.String(), index)
	}
	utxo.Keys = out.Keys
	utxo.Mask = out.Mask
	return utxo, validateSigningKeys(utxo)
}

func validateSigningKeys(utxo *common.UTXOKeys) error {
	if !utxo.Mask.CheckPublicKey() {
		return errors.New("invalid input mask")
	}
	for _, key := range utxo.Keys {
		if key == nil || !key.CheckPublicKey() {
			return errors.New("invalid input key")
		}
	}
	return nil
}

func transactionToMap(tx *common.VersionedTransaction) map[string]any {
	var inputs []map[string]any
	for _, in := range tx.Inputs {
		if in.Hash.HasValue() {
			inputs = append(inputs, map[string]any{
				"hash":  in.Hash,
				"index": in.Index,
			})
		} else if len(in.Genesis) > 0 {
			inputs = append(inputs, map[string]any{
				"genesis": hex.EncodeToString(in.Genesis),
			})
		} else if d := in.Deposit; d != nil {
			inputs = append(inputs, map[string]any{
				"deposit": map[string]any{
					"chain":       d.Chain,
					"asset_key":   d.AssetKey,
					"transaction": d.Transaction,
					"index":       d.Index,
					"amount":      d.Amount,
				},
			})
		} else if m := in.Mint; m != nil {
			inputs = append(inputs, map[string]any{
				"mint": map[string]any{
					"group":  m.Group,
					"batch":  m.Batch,
					"amount": m.Amount,
				},
			})
		}
	}

	var outputs []map[string]any
	for _, out := range tx.Outputs {
		output := map[string]any{
			"type":   out.Type,
			"amount": out.Amount,
		}
		if len(out.Keys) > 0 {
			output["keys"] = out.Keys
		}
		if len(out.Script) > 0 {
			output["script"] = out.Script
		}
		if out.Mask.HasValue() {
			output["mask"] = out.Mask
		}
		if w := out.Withdrawal; w != nil {
			output["withdrawal"] = map[string]any{
				"address": w.Address,
				"tag":     w.Tag,
			}
		}
		outputs = append(outputs, output)
	}

	tm := map[string]any{
		"version":    tx.Version,
		"asset":      tx.Asset,
		"inputs":     inputs,
		"outputs":    outputs,
		"extra":      hex.EncodeToString(tx.Extra),
		"hash":       tx.PayloadHash(),
		"references": tx.References,
	}
	if as := tx.AggregatedSignature; as != nil {
		tm["aggregated"] = map[string]any{
			"signers":   as.Signers,
			"signature": as.Signature,
		}
	} else if tx.SignaturesMap != nil {
		tm["signatures"] = tx.SignaturesMap
	}
	return tm
}
