package common

import (
	"fmt"
	"slices"

	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
)

func (ver *VersionedTransaction) Validate(store DataStore, snapTime uint64, fork bool) error {
	tx := &ver.SignedTransaction
	txType := tx.TransactionType()

	switch ver.Version {
	case TxVersionHashSignature:
		if len(tx.Reveals) != 0 {
			return fmt.Errorf("unexpected V5 reveals")
		}
	case TxVersionHashKey:
		switch txType {
		case TransactionTypeScript, TransactionTypeDeposit, TransactionTypeWithdrawalSubmit,
			TransactionTypeWithdrawalClaim, TransactionTypeNodePledge, TransactionTypeCustodianUpdateNodes:
		default:
			return fmt.Errorf("invalid V6 transaction type %d", txType)
		}
		if len(tx.Reveals) != 0 && len(tx.Reveals) != len(tx.Inputs) {
			return fmt.Errorf("invalid reveal list count %d", len(tx.Reveals))
		}
		for _, keys := range tx.Reveals {
			if len(keys) > SliceCountLimit || (txType == TransactionTypeDeposit && len(keys) != 0) {
				return fmt.Errorf("invalid reveal count %d", len(keys))
			}
		}
	default:
		return fmt.Errorf("invalid tx version %d", ver.Version)
	}

	if txType == TransactionTypeUnknown {
		return fmt.Errorf("invalid tx type %d", txType)
	}
	if len(tx.Inputs) < 1 || len(tx.Outputs) < 1 {
		return fmt.Errorf("invalid tx inputs or outputs %d %d",
			len(tx.Inputs), len(tx.Outputs))
	}
	if len(tx.Inputs) > SliceCountLimit || len(tx.Outputs) > SliceCountLimit ||
		len(tx.References) > SliceCountLimit {
		return fmt.Errorf("invalid tx inputs or outputs %d %d %d",
			len(tx.Inputs), len(tx.Outputs), len(tx.References))
	}
	for _, in := range tx.Inputs {
		if in.Index > InputIndexLimit {
			return fmt.Errorf("invalid input index %d", in.Index)
		}
	}
	if len(tx.Extra) > tx.GetExtraLimit() {
		return fmt.Errorf("invalid extra size %d", len(tx.Extra))
	}
	ver.validatedSize = len(ver.PayloadMarshal())
	if ver.validatedSize > config.TransactionMaximumSize {
		return fmt.Errorf("invalid transaction size %d", len(ver.PayloadMarshal()))
	}

	if tx.AggregatedSignature != nil {
		if tx.SignaturesMap != nil {
			return fmt.Errorf("invalid signatures map %d", len(tx.SignaturesMap))
		}
	} else {
		if len(tx.Inputs) != len(tx.SignaturesMap) && txType != TransactionTypeNodeRemove {
			return fmt.Errorf("invalid tx signature number %d %d %d",
				len(tx.Inputs), len(tx.SignaturesMap), txType)
		}
	}

	err := validateReferences(store, tx)
	if err != nil {
		return err
	}
	inputsFilter, inputAmount, err := tx.validateInputs(store, ver.PayloadHash(), txType, fork)
	if err != nil {
		return err
	}
	if inputAmount.Sign() <= 0 {
		return fmt.Errorf("invalid input amount %s", inputAmount)
	}

	outputAmount, ghostKeys, err := tx.validateOutputs()
	if err != nil {
		return err
	}
	if inputAmount.Cmp(outputAmount) != 0 {
		return fmt.Errorf("invalid input output amount %s %s", inputAmount, outputAmount)
	}

	switch txType {
	case TransactionTypeScript:
		err = validateScriptTransaction(inputsFilter)
	case TransactionTypeMint:
		err = ver.validateMint(store)
	case TransactionTypeDeposit:
		err = tx.validateDeposit(store, ver.PayloadHash(), ver.SignaturesMap, snapTime)
	case TransactionTypeWithdrawalSubmit:
		err = tx.validateWithdrawalSubmit(inputsFilter)
	case TransactionTypeWithdrawalClaim:
		err = tx.validateWithdrawalClaim(store, inputsFilter, snapTime, fork)
	case TransactionTypeNodePledge:
		err = tx.validateNodePledge(store, inputsFilter, snapTime)
	case TransactionTypeNodeAccept:
		err = tx.validateNodeAccept(store, ver.PayloadHash(), ver.SignaturesMap, snapTime)
	case TransactionTypeNodeRemove:
		err = tx.validateNodeRemove(store)
	case TransactionTypeCustodianUpdateNodes:
		err = tx.validateCustodianUpdateNodes(store, snapTime)
	case TransactionTypeCustodianSlashNodes:
		err = tx.validateCustodianSlashNodes(store)
	default:
		return fmt.Errorf("invalid transaction type %d", txType)
	}
	if err != nil {
		return err
	}
	// Persist ghost locks only after all validation checks have passed.
	if tx.Version == TxVersionHashKey {
		if ver.validatedSize = len(ver.marshal()); ver.validatedSize > config.TransactionMaximumSize {
			return fmt.Errorf("invalid signed transaction size %d", ver.validatedSize)
		}
		return store.LockGhostKeyHashes(ghostKeys, ver.PayloadHash())
	}
	return store.LockGhostKeys(ghostKeys, ver.PayloadHash(), fork)
}

func (tx *SignedTransaction) GetExtraLimit() int {
	if tx.Version < TxVersionHashSignature {
		panic(tx.Version)
	}
	if tx.Asset != XINAssetId {
		return ExtraSizeGeneralLimit
	}
	out := tx.findStorageOutput()
	if out == nil {
		return ExtraSizeGeneralLimit
	}
	switch out.Type {
	case OutputTypeScript:
	case OutputTypeCustodianUpdateNodes:
		return ExtraSizeStorageCapacity
	default:
		return ExtraSizeGeneralLimit
	}
	step := NewIntegerFromString(ExtraStoragePriceStep)
	if out.Amount.Cmp(step) < 0 {
		return ExtraSizeGeneralLimit
	}
	if out.Amount.Cmp(GetAssetCapacity(tx.Asset)) > 0 {
		return ExtraSizeGeneralLimit
	}
	cells := out.Amount.Count(step)
	limit := cells * ExtraSizeStorageStep
	if limit > ExtraSizeStorageCapacity {
		return ExtraSizeStorageCapacity
	}
	return int(limit)
}

func (tx *SignedTransaction) findStorageOutput() *Output {
	var so *Output
	for _, out := range tx.Outputs {
		if len(out.Keys) != 1 {
			continue
		}
		if out.Script.String() != "fffe40" {
			continue
		}
		if so == nil {
			so = out
		}
		if out.Amount.Cmp(so.Amount) > 0 {
			so = out
		}
	}
	return so
}

func validateScriptTransaction(inputs map[string]*UTXO) error {
	for _, in := range inputs {
		if in.Type != OutputTypeScript && in.Type != OutputTypeNodeRemove {
			return fmt.Errorf("invalid utxo type %d", in.Type)
		}
	}
	return nil
}

func validateReferences(store TransactionReader, tx *SignedTransaction) error {
	if len(tx.References) > ReferencesCountLimit {
		return fmt.Errorf("too many references %d", len(tx.References))
	}

	for _, r := range tx.References {
		rtx, snap, err := store.ReadTransaction(r)
		if err != nil {
			return err
		}
		if rtx == nil || snap == "" {
			return fmt.Errorf("reference not found %s", r)
		}
	}

	return nil
}

func (tx *SignedTransaction) validateInputs(store UTXOLockReader, hash crypto.Hash, txType uint8, fork bool) (map[string]*UTXO, Integer, error) {
	inputAmount := NewInteger(0)
	inputsFilter := make(map[string]*UTXO)
	allKeys := make([]*crypto.Key, 0)
	keySigs := make(map[*crypto.Key]*crypto.Signature)

	for i, in := range tx.Inputs {
		if len(in.Genesis) > 0 {
			return inputsFilter, inputAmount, fmt.Errorf("invalid genesis %v", in)
		}
		if in.Mint != nil {
			return inputsFilter, in.Mint.Amount, nil
		}
		if in.Deposit != nil {
			return inputsFilter, in.Deposit.Amount, nil
		}

		fk := fmt.Sprintf("%s:%d", in.Hash.String(), in.Index)
		if inputsFilter[fk] != nil {
			return inputsFilter, inputAmount, fmt.Errorf("invalid input %s", fk)
		}

		utxo, err := store.ReadUTXOLock(in.Hash, in.Index)
		if err != nil {
			return inputsFilter, inputAmount, err
		}
		if utxo == nil {
			err := fmt.Errorf("input not found %s:%d", in.Hash.String(), in.Index)
			return inputsFilter, inputAmount, err
		}
		if utxo.Asset != tx.Asset {
			err := fmt.Errorf("invalid input asset %s %s", utxo.Asset.String(), tx.Asset.String())
			return inputsFilter, inputAmount, err
		}
		if utxo.LockHash.HasValue() && utxo.LockHash != hash {
			if !fork {
				err := fmt.Errorf("input locked for transaction %s", utxo.LockHash)
				return inputsFilter, inputAmount, err
			}
		}

		source := utxo.UTXO
		if err := tx.resolveGhostKeys(&source, i, len(allKeys)); err != nil {
			return inputsFilter, inputAmount, err
		}
		before := len(keySigs)
		err = validateUTXO(i, &source, tx.SignaturesMap, tx.AggregatedSignature, txType, keySigs, len(allKeys))
		if err != nil {
			return inputsFilter, inputAmount, err
		}
		if tx.Version == TxVersionHashKey && len(keySigs) == before {
			return inputsFilter, inputAmount, fmt.Errorf("missing signer for input %d", i)
		}
		inputsFilter[fk] = &utxo.UTXO
		inputAmount = inputAmount.Add(utxo.Amount)
		allKeys = append(allKeys, source.Keys...)
	}

	if len(keySigs) == 0 && (txType == TransactionTypeNodeAccept || txType == TransactionTypeNodeRemove) {
		return inputsFilter, inputAmount, nil
	}
	if len(keySigs) < len(tx.Inputs) {
		err := fmt.Errorf("batch verification not ready %d %d", len(tx.Inputs), len(keySigs))
		return inputsFilter, inputAmount, err
	}
	if as := tx.AggregatedSignature; as != nil {
		err := crypto.AggregateVerify(&as.Signature, allKeys, as.Signers, hash)
		if err != nil {
			err := fmt.Errorf("aggregate verification failure %s", err)
			return inputsFilter, inputAmount, err
		}
	} else {
		var keys []*crypto.Key
		var sigs []*crypto.Signature
		for k, s := range keySigs {
			keys = append(keys, k)
			sigs = append(sigs, s)
		}
		if !crypto.BatchVerify(hash, keys, sigs) {
			err := fmt.Errorf("batch verification failure %d %d", len(keys), len(sigs))
			return inputsFilter, inputAmount, err
		}
	}
	return inputsFilter, inputAmount, nil
}

// Resolve only selected slots on a copy of the UTXO. Aggregate signatures
// bind the original global indexes, so unselected slots must keep their place.
func (tx *SignedTransaction) resolveGhostKeys(source *UTXO, index, offset int) error {
	var reveals []crypto.Key
	if len(tx.Reveals) > 0 {
		reveals = tx.Reveals[index]
	}
	if !source.HashedKeys || len(source.Keys) == 0 {
		if len(reveals) != 0 {
			return fmt.Errorf("unexpected reveals for input %d", index)
		}
		return nil
	}
	if tx.Version != TxVersionHashKey || len(reveals) == 0 {
		return fmt.Errorf("missing V6 reveals for input %d", index)
	}
	keys := make([]*crypto.Key, len(source.Keys))
	for slot, commitment := range source.Keys {
		var selected bool
		if as := tx.AggregatedSignature; as != nil {
			_, selected = slices.BinarySearch(as.Signers, offset+slot)
		} else {
			_, selected = tx.SignaturesMap[index][uint16(slot)]
		}
		if !selected {
			continue
		}
		if len(reveals) == 0 || reveals[0].GhostKeyHash() != *commitment || !reveals[0].CheckPublicKey() {
			return fmt.Errorf("invalid reveal for input %d slot %d", index, slot)
		}
		keys[slot] = &reveals[0]
		reveals = reveals[1:]
	}
	if len(reveals) != 0 {
		return fmt.Errorf("extra reveals for input %d", index)
	}
	source.Keys = keys
	return nil
}

func (tx *Transaction) validateOutputs() (Integer, []*crypto.Key, error) {
	outputAmount := NewInteger(0)
	ghostKeysFilter := make(map[crypto.Key]bool)
	ghostKeys := make([]*crypto.Key, 0)
	for _, o := range tx.Outputs {
		if len(o.Keys) > SliceCountLimit {
			return Integer{}, nil, fmt.Errorf("invalid output keys count %d", len(o.Keys))
		}
		if o.Amount.Sign() <= 0 {
			return Integer{}, nil, fmt.Errorf("invalid output amount %s", o.Amount.String())
		}

		for _, k := range o.Keys {
			if ghostKeysFilter[*k] {
				return Integer{}, nil, fmt.Errorf("invalid output key %s", k.String())
			}
			ghostKeysFilter[*k] = true
			if !k.HasValue() || (tx.Version != TxVersionHashKey && !k.CheckPublicKey()) {
				return Integer{}, nil, fmt.Errorf("invalid output key format %s", k.String())
			}
			ghostKeys = append(ghostKeys, k)
		}

		switch o.Type {
		case OutputTypeWithdrawalSubmit,
			OutputTypeWithdrawalClaim,
			OutputTypeNodePledge,
			OutputTypeNodeAccept:
			if len(o.Keys) != 0 {
				return Integer{}, nil, fmt.Errorf("invalid output keys count %d for kernel multisig transaction", len(o.Keys))
			}
			if len(o.Script) != 0 {
				return Integer{}, nil, fmt.Errorf("invalid output script %s for kernel multisig transaction", o.Script)
			}
			if o.Mask.HasValue() {
				return Integer{}, nil, fmt.Errorf("invalid output empty mask %s for kernel multisig transaction", o.Mask)
			}
		default:
			if tx.Version == TxVersionHashKey && len(o.Keys) == 0 {
				return Integer{}, nil, fmt.Errorf("missing output key hashes")
			}
			err := o.Script.VerifyFormat()
			if err != nil {
				return Integer{}, nil, err
			}
			if !o.Mask.HasValue() {
				return Integer{}, nil, fmt.Errorf("invalid script output empty mask %s", o.Mask)
			}
			if !o.Mask.CheckPublicKey() {
				return Integer{}, nil, fmt.Errorf("invalid output mask format %s", o.Mask)
			}
			if o.Withdrawal != nil {
				return Integer{}, nil, fmt.Errorf("invalid script output with withdrawal %s", o.Withdrawal.Address)
			}
		}
		outputAmount = outputAmount.Add(o.Amount)
	}

	return outputAmount, ghostKeys, nil
}

func validateUTXO(index int, utxo *UTXO, sigs []map[uint16]*crypto.Signature, as *AggregatedSignature, txType uint8, keySigs map[*crypto.Key]*crypto.Signature, offset int) error {
	switch utxo.Type {
	case OutputTypeScript, OutputTypeNodeRemove:
		if as != nil {
			err := validateAggregatedSigners(as.Signers)
			if err != nil {
				return err
			}
			signers, limit := 0, offset+len(utxo.Keys)
			for _, m := range as.Signers {
				if m >= limit {
					break
				} else if m < offset {
					continue
				}
				keySigs[utxo.Keys[m-offset]] = nil
				signers += 1
			}
			return utxo.Script.Validate(signers)
		} else {
			if index >= len(sigs) {
				return fmt.Errorf("invalid signature map count %d %d", len(sigs), index)
			}
			for i, sig := range sigs[index] {
				if int(i) >= len(utxo.Keys) {
					return fmt.Errorf("invalid signature map index %d %d", i, len(utxo.Keys))
				}
				keySigs[utxo.Keys[i]] = sig
			}
			return utxo.Script.Validate(len(sigs[index]))
		}
	case OutputTypeNodePledge:
		if txType == TransactionTypeNodeAccept {
			return nil
		}
		return fmt.Errorf("pledge input used for invalid transaction type %d", txType)
	case OutputTypeNodeAccept:
		if txType == TransactionTypeNodeRemove {
			return nil
		}
		return fmt.Errorf("accept input used for invalid transaction type %d", txType)
	default:
		return fmt.Errorf("invalid input type %d", utxo.Type)
	}
}
