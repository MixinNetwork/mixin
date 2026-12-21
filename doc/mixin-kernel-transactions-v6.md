# Transaction V6 · hashed ghost keys

V6 keeps V5 addresses, masks, threshold scripts and Edwards25519 signatures. The sender publishes a 32-byte hash in each output key slot. Spending reveals only the public keys of the selected V6 signers. A 2-of-3 payment can leave the third key hidden.

**This reduces public exposure before spending.** The sender knows the key, and broadcasting a spend discloses it even if the spend never finalizes. Address derivation, signatures and consensus still rely on elliptic curves. V6 does not provide post-quantum authorization. See the [discussion of exposure during spending in BIP 360](https://bips.dev/360/).

## Outputs

Derive the ghost public key `P` and public mask `R` exactly as in [V5](./mixin-kernel-transactions.md). Replace each `P` with the following commitment, using the literal ASCII tag and the canonical 32 key bytes.

```text
C(P) = BLAKE3-256("mixin-ghost-key-v6" || P)
```

Check the mask as before. Reject zero and duplicate commitments. A hash cannot establish whether a valid public key exists, so wallets must verify the intended recipients before signing.

To find a payment, use private view key `a`, **known public spend key** `B` and source output index `j`. Compute `P = B + HashScalar(aR, j)G` and compare `C(P)` to the slots. A view key alone cannot recover an unknown `B` from a hash. Spending uses the same private key derivation as V5.

## Wire format

Use marker `77770006` and the [V5 fields](../common/encoding.go) through the signature maps or aggregate signature. Append one list per input in input order.

```text
list = u16be(count) || count × 32-byte public keys
```

Within an input, list the selected public keys in increasing slot order. A V5 source or deposit has an empty list. Overhead is two bytes per input plus 32 bytes per selected V6 key. For the transaction ID, use BLAKE3-256 over the V6 encoding with zero signature maps and an empty reveal list for each input. Both signature forms authorize that same ID. The signed envelope must fit in 4 MiB.

Look up the source UTXO to determine the slot format. V5 cannot spend committed keys. V6 can combine V5 and V6 inputs. For each selected V6 slot, require a canonical prime-order public key with the matching commitment. Reject missing or extra reveals. Each ordinary input must meet its threshold and have at least one signer. Verify signatures with the resolved keys. Keep full slot numbering for aggregate signatures, including unselected slots.

## Using V6

- Build with `common.NewTransactionV6(asset)` or pass `--v6` to `buildrawtransaction`, `signcustodiandeposit` or `buildnodepledgetransaction`. Use `MatchGhostKey` or `decryptghostkey --public-spend HEX` to check for a payment.
- For `signrawtransaction` set `"version": 6` and supply recipient `accounts` or precomputed `key_hashes` and `mask`. Fetch input details with `getutxo` or supply the source mask with `keys` for V5 and `key_hashes` for V6. `decoderawtransaction` shows the `reveals`.
- The [wire examples](./testdata/tx-v6.json) cover a V5 to V6 transfer and a mixed spend with both signature forms. Run `go test ./common -run TestTransactionV6Vectors` to reproduce them.

## Compatibility

- V5 remains the default. V6 is available on non-mainnet networks. Mainnet activation is unscheduled. Upgrade receivers before sending V6 to their existing addresses.
- Transfers, storage, deposits, withdrawals, pledges and custodian updates can use V6. Kernel-generated mint, node acceptance and removal remain V5. The keyless pledge still follows the existing acceptance rules.
- V6 UTXOs carry a version marker. V5 records stay readable. On first use of V6, the node indexes all existing ghost key reservations by commitment before accepting new reservations. This one-time scan needs extra disk space. Both versions then share the index. Keep the upgraded database on V6-capable software.
