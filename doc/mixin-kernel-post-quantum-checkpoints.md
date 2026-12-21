# Post-quantum checkpoints for Mixin Kernel

**Proposal for testnet.** Keep [CoSi](../crypto/cosi.go) and version 2 [snapshots](./mixin-kernel-snapshots.md) unchanged. Once an hour, have validators sign a separate checkpoint of finalized history with ML-DSA-44. No mainnet activation is proposed.

A node with a trusted checkpoint can reject a conflicting rewrite of the history it covers. Live snapshot finality and transaction authorization still depend on classical signatures. A checkpoint cannot correct an invalid history that a quorum already endorsed.

## Why keep CoSi?

Ed448 offers more classical security than Ed25519, but both remain vulnerable to a sufficiently large quantum computer. [RFC 8032](https://www.rfc-editor.org/rfc/rfc8032.html#section-1) explains the distinction. Moving our Schnorr protocol to Edwards448 would also require new validator keys, commitment and response encodings, peer messages and snapshot certificates.

Periodic checkpoints leave the existing signing rounds and snapshot sizes intact. Each validator produces an independent [ML-DSA-44 signature](https://csrc.nist.gov/pubs/fips/204/final). Any node can collect the signatures into a certificate.

## What validators sign

Each node chain closes rounds independently. The hour determines when to propose a checkpoint. The following record determines exactly which history it covers.

```text
network_id | checkpoint_number | previous_checkpoint_id
validator_set_hash | next_validator_set_hash
round_count | (node_id, round_number, round_hash) × round_count
```

Use 32-byte IDs and hashes, big-endian 64-bit numbers and a big-endian 16-bit count. Sort round entries by raw node ID and reject duplicates. Each entry commits to a closed round through [ComputeRoundHash](../common/round.go) and to its ancestors through the snapshot references. Local topology counters and open rounds are excluded.

Sign the encoded record using the ML-DSA context `mixin-checkpoint-v1`. The checkpoint ID is the BLAKE3-256 hash of the record alone. Different valid signer subsets produce the same ID.

## Agreement and verification

1. For the testnet trial, rotate the proposer through the ordered validator set by checkpoint number. The proposer lists the latest closed round it can verify for each active chain. Omit chains still in their first round and retain previous entries for idle or retired chains.
2. Each validator checks the network, next sequence number, previous ID and validator sets. It verifies the proposed rounds and their dependencies against locally finalized history. Every prior entry must stay unchanged or advance along the same chain. A validator ahead of the proposal can verify the older round. A validator missing data syncs before signing.
3. Persist the chosen record ID for this network and checkpoint number before releasing a signature. After a restart, sign only that same record. If votes split or the proposer is unavailable, checkpointing can stall. CoSi continues normally.
4. Require `floor(2N/3) + 1` distinct valid signatures from the authorized set of `N` validators. Store a 64-bit signer mask and signatures in ascending validator index order. Reject unknown indexes, missing signatures and extra signatures.

For example, if the checkpoint lists round 120 on chain A and a peer has already finalized round 123, the peer checks its stored hash for round 120. Rounds 121 through 123 still rely on CoSi unless covered through another chain's references.

## Validator keys and recovery

Pin checkpoint zero and its initial validator set in a trusted release. A set must contain [7 to 50 validators](../config/reader.go) with distinct node IDs and public keys. Sort the pairs of node ID and ML-DSA public key by node ID, concatenate them and hash with BLAKE3-256. Use the same ordering for the signer mask.

The previous checkpoint authorizes the current set. The current quorum approves the next set after checking finalized membership changes, authenticated key registrations and proof of possession. A new set takes effect at the following checkpoint. Keep both set hashes equal when membership and keys are unchanged.

During sync, verify each certificate and set transition from the pinned or last trusted checkpoint. Compare the covered round hashes with local history. On conflict, stop applying the conflicting history and report the mismatch. Never roll back a trusted checkpoint to accommodate a peer.

## Cost and rollout

With 50 validators, a quorum needs 34 signatures. Each ML-DSA-44 signature is 2,420 bytes and each public key is 1,312 bytes ([FIPS 204, Table 2](https://nvlpubs.nist.gov/nistpubs/fips/nist.fips.204.pdf#page=26)). Hourly quorum signatures cost 82,280 bytes per checkpoint, about 1.88 MiB per day, excluding records, keys and relay traffic.

Start in observation mode on testnet. Test delayed rounds, membership changes, key rotation, restarts, conflicting proposals and recovery from a stalled checkpoint before enforcing rejection. Measure how far each chain's certified history trails live finality.

If live finality later needs post-quantum protection, a separate snapshot V3 proposal could carry ML-DSA signatures alongside CoSi responses and require both certificates on every snapshot.
