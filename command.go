package main

import (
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
	"github.com/urfave/cli/v2"
)

func createAddressCmd(c *cli.Context) error {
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
		m := addr.String()[3:]
		p := c.String("prefix")
		s := c.String("suffix")
		if strings.HasPrefix(m, p) && strings.HasSuffix(m, s) {
			fmt.Printf("address:\t%s\n", addr.String())
			fmt.Printf("view key:\t%s\n", addr.PrivateViewKey.String())
			fmt.Printf("spend key:\t%s\n", addr.PrivateSpendKey.String())
			return nil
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

func decodeAddressCmd(c *cli.Context) error {
	addr, err := common.NewAddressFromString(c.String("address"))
	if err != nil {
		return err
	}
	fmt.Printf("public view key:\t%s\n", addr.PublicViewKey.String())
	fmt.Printf("public spend key:\t%s\n", addr.PublicSpendKey.String())
	fmt.Printf("spend derive private:\t%s\n", addr.PublicSpendKey.DeterministicHashDerive())
	fmt.Printf("spend derive public:\t%s\n", addr.PublicSpendKey.DeterministicHashDerive().Public())
	return nil
}

func decodeSignatureCmd(c *cli.Context) error {
	var s struct{ S crypto.CosiSignature }
	in := fmt.Sprintf(`{"S":"%s"}`, c.String("signature"))
	err := json.Unmarshal([]byte(in), &s)
	if err != nil {
		return err
	}
	fmt.Printf("signers:\t%v\n", s.S.Keys())
	fmt.Printf("threshold:\t%d\n", len(s.S.Keys()))
	return nil
}

func decryptGhostCmd(c *cli.Context) error {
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
	if public := c.String("public-spend"); public != "" {
		spend, err := crypto.KeyFromString(public)
		if err != nil || !spend.CheckPublicKey() || !mask.CheckPublicKey() {
			return errors.New("invalid public spend key or mask")
		}
		p := crypto.DeriveGhostPublicKey(&view, &mask, &spend, c.Uint64("index"))
		if p.GhostKeyHash() != key {
			return errors.New("ghost commitment does not match")
		}
		addr := common.Address{PublicViewKey: view.Public(), PublicSpendKey: spend}
		fmt.Print(addr.String())
		return nil
	}
	if !key.CheckPublicKey() || !mask.CheckPublicKey() {
		return errors.New("invalid ghost key or mask")
	}

	spend := crypto.ViewGhostOutputKey(&key, &view, &mask, c.Uint64("index"))
	addr := common.Address{
		PublicViewKey:  view.Public(),
		PublicSpendKey: *spend,
	}
	fmt.Print(addr.String())
	return nil
}

func updateHeadReference(c *cli.Context) error {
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
	fmt.Printf("node: %s round: %d self: %s external: %s\n", round.NodeId.String(), round.Number, round.References.Self.String(), round.References.External.String())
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

func removeGraphEntries(c *cli.Context) error {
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
	fmt.Printf("removed %d entries with %v\n", removed, err)
	return err
}

func validateGraphEntries(c *cli.Context) error {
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
	fmt.Printf("invalid entries: %d/%d\n", invalid, total)
	return nil
}

func decodeTransactionCmd(c *cli.Context) error {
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
	fmt.Println(string(data))
	return nil
}

func newCLITransaction(c *cli.Context, asset crypto.Hash) *common.Transaction {
	if c.Bool("v6") {
		return common.NewTransactionV6(asset)
	}
	return common.NewTransactionV5(asset)
}

func buildRawTransactionCmd(c *cli.Context) error {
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

	var raw signerInput
	raw.Node = c.String("node")
	isb, _ := json.Marshal(map[string]any{"inputs": inputs})
	_ = json.Unmarshal(isb, &raw)

	tx := newCLITransaction(c, asset)
	for _, in := range inputs {
		tx.AddInput(in["hash"].(crypto.Hash), uint(in["index"].(uint64)))
	}
	for _, out := range outputs {
		if tx.Version == common.TxVersionHashKey {
			hash := crypto.Blake3Hash(seed)
			seed = append(hash[:], hash[:]...)
		}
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
	fmt.Println(hex.EncodeToString(signed.Marshal()))
	return nil
}

func signTransactionCmd(c *cli.Context) error {
	var raw signerInput
	err := json.Unmarshal([]byte(c.String("raw")), &raw)
	if err != nil {
		return err
	}
	if raw.Version != common.TxVersionHashSignature && raw.Version != common.TxVersionHashKey {
		return fmt.Errorf("invalid version number %d", raw.Version)
	}
	if len(raw.Inputs) > common.SliceCountLimit || len(raw.Outputs) > common.SliceCountLimit || len(raw.References) > common.ReferencesCountLimit {
		return fmt.Errorf("too many inputs, outputs or references %d/%d/%d", len(raw.Inputs), len(raw.Outputs), len(raw.References))
	}
	raw.Node = c.String("node")

	seed, err := hex.DecodeString(c.String("seed"))
	if err != nil {
		return err
	}
	if len(seed) != 64 {
		seed = make([]byte, 64)
		crypto.ReadRand(seed)
	}

	tx := &common.Transaction{Version: raw.Version, Asset: raw.Asset}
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
		if raw.Version == common.TxVersionHashKey {
			if out.Keys != nil || out.Mask.HasValue() != (len(out.KeyHashes) > 0) ||
				(out.Mask.HasValue() && (len(out.Accounts) > 0 || !out.Mask.CheckPublicKey())) ||
				(out.Type == common.OutputTypeScript && len(out.KeyHashes)+len(out.Accounts) == 0) {
				return errors.New("V6 output requires accounts or key_hashes with a mask")
			}
			out.Keys = out.KeyHashes
		} else if out.KeyHashes != nil {
			return errors.New("V5 output cannot use key_hashes")
		}
		if len(out.Keys) > common.SliceCountLimit || len(out.Accounts) > common.SliceCountLimit || len(out.Script) > common.MaximumEncodingInt {
			return errors.New("output data exceeds encoding limit")
		}
		for _, key := range out.Keys {
			if key == nil {
				return errors.New("null output key")
			}
			if raw.Version == common.TxVersionHashKey && !key.HasValue() {
				return errors.New("empty output key hash")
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
	fmt.Println(hex.EncodeToString(signed.Marshal()))
	return nil
}

func sendTransactionCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "sendrawtransaction", []any{
		c.String("raw"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func custodianDepositCmd(c *cli.Context) error {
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
	tx := newCLITransaction(c, asset)
	tx.AddDepositInput(deposit)
	tx.AddScriptOutput([]*common.Address{&receiver}, script, amount, seed)
	ver := tx.AsVersioned()
	err = ver.SignInput(nil, 0, []*common.Address{custodian})
	if err == nil {
		fmt.Printf("%x\n", ver.Marshal())
	}
	return err
}

func pledgeNodeCmd(c *cli.Context) error {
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

	var raw signerInput
	input, err := crypto.HashFromString(c.String("input"))
	if err != nil {
		return err
	}
	err = json.Unmarshal(fmt.Appendf(nil, `{"inputs":[{"hash":"%s","index":0}]}`, input.String()), &raw)
	if err != nil {
		return err
	}
	raw.Node = c.String("node")
	info, err := rpc.GetInfo(raw.Node)
	if err != nil {
		return err
	}
	if info == nil {
		return errors.New("node info not found")
	}
	snap, err := rpc.GetSnapshot(raw.Node, info.Consensus.String())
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

	tx := newCLITransaction(c, common.XINAssetId)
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
	fmt.Println(hex.EncodeToString(signed.Marshal()))
	return nil
}

func decodePledgeNodeCmd(c *cli.Context) error {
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
	fmt.Printf("signer: %s\n", signer)
	fmt.Printf("payee: %s\n", payee)
	return nil
}

func encodeCustodianExtraCmd(c *cli.Context) error {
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
	fmt.Printf("HEX: %x\n", extra)
	fmt.Printf("BASE64: %s\n", base64.RawURLEncoding.EncodeToString(extra))
	return nil
}

func getRoundLinkCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getroundlink", []any{
		c.String("from"),
		c.String("to"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getRoundByNumberCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getroundbynumber", []any{
		c.String("id"),
		c.Uint64("number"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getRoundByHashCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getroundbyhash", []any{
		c.String("hash"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listSnapshotsCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listsnapshots", []any{
		c.Uint64("since"),
		c.Uint64("count"),
		c.Bool("sig"),
		c.Bool("tx"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getSnapshotCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getsnapshot", []any{
		c.String("hash"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getTransactionCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "gettransaction", []any{
		c.String("hash"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getCacheTransactionCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getcachetransaction", []any{
		c.String("hash"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getDepositTransactionCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getdeposittransaction", []any{
		c.String("chain"),
		c.String("hash"),
		c.Uint64("index"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getWithdrawalClaimCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getwithdrawalclaim", []any{
		c.String("hash"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getUTXOCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getutxo", []any{
		c.String("hash"),
		c.Uint64("index"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getKeyCmd(c *cli.Context) error {
	method := "getkey"
	if c.Bool("v6") {
		method = "getkeyhash"
	}
	data, err := callRPC(c.String("node"), method, []any{
		c.String("key"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getAssetCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getasset", []any{
		c.String("id"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listCustodianUpdatesCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listcustodianupdates", []any{}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listMintWorksCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listmintworks", []any{
		c.Uint64("since"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listMintDistributionsCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listmintdistributions", []any{
		c.Uint64("since"),
		c.Uint64("count"),
		c.Bool("tx"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listAllNodesCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listallnodes", []any{
		c.Uint64("threshold"),
		c.Bool("state"),
	}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func getInfoCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "getinfo", []any{}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listPeersCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listpeers", []any{}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func listRelayersCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "listrelayers", []any{c.String("id")}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func dumpGraphHeadCmd(c *cli.Context) error {
	data, err := callRPC(c.String("node"), "dumpgraphhead", []any{}, c.Bool("time"))
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

func setupTestNetCmd(c *cli.Context) error {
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
	fmt.Println(string(genesisData))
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
	fmt.Println(peers)
	fmt.Printf("network: \t%s\n", gns.NetworkId())
	fmt.Printf("custodian:\t%s\n", custodian.String())
	fmt.Printf("view key:\t%s\n", custodian.PrivateViewKey.String())
	fmt.Printf("spend key:\t%s\n", custodian.PrivateSpendKey.String())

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

func callRPC(node, method string, params []any, _ bool) ([]byte, error) {
	return rpc.CallMixinRPC(node, method, params)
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
		Keys      []*crypto.Key `json:"keys"`
		KeyHashes []*crypto.Key `json:"key_hashes"`
		Mask      crypto.Key    `json:"mask"`
	} `json:"inputs"`
	Outputs []struct {
		Type       uint8                  `json:"type"`
		Mask       crypto.Key             `json:"mask"`
		Keys       []*crypto.Key          `json:"keys"`
		KeyHashes  []*crypto.Key          `json:"key_hashes"`
		Amount     common.Integer         `json:"amount"`
		Script     common.Script          `json:"script"`
		Accounts   []*common.Address      `json:"accounts"`
		Withdrawal *common.WithdrawalData `json:"withdrawal"`
	}
	Asset      crypto.Hash   `json:"asset"`
	Extra      string        `json:"extra"`
	References []crypto.Hash `json:"references"`
	Node       string        `json:"-"`
}

func (raw signerInput) ReadUTXOKeys(hash crypto.Hash, index uint) (*common.UTXOKeys, error) {
	utxo := &common.UTXOKeys{}

	for _, in := range raw.Inputs {
		if in.Hash == hash && in.Index == index && (len(in.Keys) > 0 || in.KeyHashes != nil) {
			if in.Keys != nil && in.KeyHashes != nil {
				return nil, errors.New("ambiguous input key format")
			}
			utxo.Keys = in.Keys
			if in.KeyHashes != nil {
				utxo.Keys = in.KeyHashes
				utxo.HashedKeys = true
			}
			utxo.Mask = in.Mask
			return utxo, validateSigningKeys(utxo)
		}
	}

	out, err := rpc.GetUTXO(raw.Node, hash.String(), uint64(index))
	if err != nil {
		return nil, err
	}
	if out == nil || out.Amount.Sign() == 0 {
		return nil, fmt.Errorf("invalid input %s#%d", hash.String(), index)
	}
	utxo = out.SigningKeys()
	return utxo, validateSigningKeys(utxo)
}

func validateSigningKeys(utxo *common.UTXOKeys) error {
	if len(utxo.Keys) == 0 || len(utxo.Keys) > common.SliceCountLimit {
		return errors.New("invalid input key count")
	}
	if !utxo.Mask.CheckPublicKey() {
		return errors.New("invalid input mask")
	}
	for _, key := range utxo.Keys {
		if key == nil || !key.HasValue() || (!utxo.HashedKeys && !key.CheckPublicKey()) {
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
		if tx.Version == common.TxVersionHashKey && len(out.Keys) > 0 {
			output["key_hashes"] = out.Keys
		} else if len(out.Keys) > 0 {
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
	if tx.Version == common.TxVersionHashKey {
		tm["reveals"] = tx.Reveals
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
