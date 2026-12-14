package kernel

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/kernel/internal/clock"
	"github.com/MixinNetwork/mixin/p2p"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/MixinNetwork/mixin/util"
	"github.com/stretchr/testify/require"
)

type missingFinalizationTransactions struct{ storage.Store }

func (*missingFinalizationTransactions) ReadTransaction(crypto.Hash) (*common.VersionedTransaction, string, error) {
	return nil, "", nil
}

func (*missingFinalizationTransactions) CacheGetTransaction(crypto.Hash) (*common.VersionedTransaction, error) {
	return nil, nil
}

func newPrecommitmentChain(t *testing.T) *Chain {
	t.Helper()
	cache, err := util.NewCacheStore(1 << 20)
	require.NoError(t, err)
	t.Cleanup(cache.Close)
	node := &Node{
		IdForNetwork: crypto.Blake3Hash([]byte("verifier")),
		Signer:       common.NewAddressFromSeed(bytes.Repeat([]byte{90}, 64)),
		cacheStore:   cache,
	}
	node.Peer = p2p.NewPeer(node, node.IdForNetwork, "test", false)
	return &Chain{node: node, ChainId: crypto.Blake3Hash([]byte("proposer"))}
}

func TestCosiPrecommitmentRotation(t *testing.T) {
	chain := newPrecommitmentChain(t)
	peer := chain.ChainId
	full := &CosiAction{Action: CosiActionExternalFullChallenge, PeerId: peer}
	require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(full))
	require.Len(t, chain.CosiRandoms, 64)
	for k, nonce := range chain.CosiRandoms {
		if len(chain.CosiRandoms) == 17 {
			require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(full))
			require.Len(t, chain.CosiRandoms, 17)
		}
		if len(chain.CosiRandoms) == 16 {
			break
		}
		h := crypto.Hash{1, byte(len(chain.CosiRandoms))}
		require.Same(t, nonce, chain.cosiRetrieveRandom(h, peer, &k))
	}
	require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(full))
	require.Len(t, chain.CosiRandoms, cosiPrecommitmentBatch)
	require.Len(t, chain.retainedCosiRandoms, cosiPrecommitmentBatch/4)

	// Unused pairs from the first batch must not delay the next refill.
	for k, nonce := range chain.CosiRandoms {
		if len(chain.CosiRandoms) == cosiPrecommitmentBatch/4 {
			break
		}
		h := crypto.Hash{2, byte(len(chain.CosiRandoms))}
		require.Same(t, nonce, chain.cosiRetrieveRandom(h, peer, &k))
	}
	require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(full))
	require.Len(t, chain.CosiRandoms, cosiPrecommitmentBatch)
	require.Len(t, chain.retainedCosiRandoms, cosiPrecommitmentBatch/2)
}

func TestCosiPrecommitmentAnnouncementRefill(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chain := newPrecommitmentChain(t)
		announcement := &CosiAction{Action: CosiActionExternalAnnouncement, PeerId: chain.ChainId}
		require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))

		// The proposer used its entire list, but only 11 challenges arrived.
		for k := range chain.CosiRandoms {
			h := crypto.Hash{byte(len(chain.CosiRandoms))}
			require.NotNil(t, chain.cosiRetrieveRandom(h, chain.ChainId, &k))
			if len(chain.CosiRandoms) == 53 {
				break
			}
		}
		time.Sleep(cosiPrecommitmentCooldown - time.Millisecond)
		require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))
		require.Len(t, chain.CosiRandoms, 53)

		time.Sleep(time.Millisecond)
		full := &CosiAction{Action: CosiActionExternalFullChallenge, PeerId: chain.ChainId}
		require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(full))
		require.Len(t, chain.CosiRandoms, 53)
		require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))
		require.Len(t, chain.CosiRandoms, 64)
		require.Len(t, chain.retainedCosiRandoms, 53)
	})
}

func TestCosiPrecommitmentDelayedChallenge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chain := newPrecommitmentChain(t)
		peer := chain.ChainId
		announcement := &CosiAction{Action: CosiActionExternalAnnouncement, PeerId: peer}
		require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))

		// The proposer has selected a pair, but earlier announcements are
		// still arriving while it waits for the other signers.
		var pair crypto.CosiCommitment
		for k := range chain.CosiRandoms {
			pair = k
			break
		}
		nonce := chain.CosiRandoms[pair]
		require.NotNil(t, nonce)
		for range 2 {
			time.Sleep(cosiPrecommitmentCooldown)
			require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))
		}

		snap := crypto.Hash{1}
		require.Same(t, nonce, chain.cosiRetrieveRandom(snap, peer, &pair))
		require.Same(t, nonce, chain.cosiRetrieveRandom(snap, peer, &pair))
		require.Nil(t, chain.cosiRetrieveRandom(crypto.Hash{2}, peer, &pair))
		require.NotContains(t, chain.retainedCosiRandoms, pair)
		require.Len(t, chain.retainedCosiRandoms, 2*cosiPrecommitmentBatch-1)
		require.Equal(t, len(chain.retainedCosiRandoms), chain.retainedRandomsOrder.Len())
		require.Len(t, chain.CosiRandoms, cosiPrecommitmentBatch)
	})
}

func TestCosiPrecommitmentRetentionLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chain := newPrecommitmentChain(t)
		announcement := &CosiAction{Action: CosiActionExternalAnnouncement, PeerId: chain.ChainId}
		refresh := func() {
			t.Helper()
			require.NoError(t, chain.cosiPrepareRandomsAndSendCommitments(announcement))
			time.Sleep(cosiPrecommitmentCooldown)
		}
		refresh()
		first := chain.CosiRandoms
		for range cosiUnusedNonceLimit / cosiPrecommitmentBatch {
			refresh()
		}
		require.Len(t, chain.retainedCosiRandoms, cosiUnusedNonceLimit)
		for k := range first {
			require.Contains(t, chain.retainedCosiRandoms, k)
		}

		// At capacity, one more full batch displaces only the oldest batch.
		last := chain.CosiRandoms
		refresh()
		require.Len(t, chain.retainedCosiRandoms, cosiUnusedNonceLimit)
		require.Equal(t, cosiUnusedNonceLimit, chain.retainedRandomsOrder.Len())
		for k := range first {
			require.Nil(t, chain.cosiRetrieveRandom(crypto.Hash{1}, chain.ChainId, &k))
		}
		for k := range last {
			require.Contains(t, chain.retainedCosiRandoms, k)
		}
	})
}

func TestCosiPrecommitmentDuplicateList(t *testing.T) {
	node := &Node{IdForNetwork: crypto.Hash{1}, Epoch: clock.NowUnixNano()}
	chain := &Chain{
		node:               node,
		ChainId:            node.IdForNetwork,
		CosiCommitments:    make(map[crypto.Hash][]*crypto.CosiCommitment),
		CosiCommunicatedAt: make(map[crypto.Hash]time.Time),
	}
	peer := crypto.Hash{2}
	first := crypto.CosiCommitNonce(crypto.RandReader()).Public()
	unused := crypto.CosiCommitNonce(crypto.RandReader()).Public()
	fresh := crypto.CosiCommitNonce(crypto.RandReader()).Public()
	old := &CosiAction{PeerId: peer, Commitments: []*crypto.CosiCommitment{first, unused}}
	require.NoError(t, chain.cosiAddCommitments(old))
	require.Equal(t, first, chain.cosiPopCommitment(peer))
	current := &CosiAction{PeerId: peer, Commitments: []*crypto.CosiCommitment{fresh, fresh}}
	require.NoError(t, chain.cosiAddCommitments(current))
	require.Equal(t, []*crypto.CosiCommitment{fresh}, chain.CosiCommitments[peer])

	// Neither a replaced list nor a duplicate of the current list can
	// change the available pairs or refresh the timestamp.
	received := clock.Now().Add(-time.Second)
	chain.CosiCommunicatedAt[peer] = received
	require.NoError(t, chain.cosiAddCommitments(old))
	require.Equal(t, []*crypto.CosiCommitment{fresh}, chain.CosiCommitments[peer])
	require.Equal(t, received, chain.CosiCommunicatedAt[peer])
	require.NoError(t, chain.cosiAddCommitments(current))
	require.Equal(t, received, chain.CosiCommunicatedAt[peer])
	require.Equal(t, fresh, chain.cosiPopCommitment(peer))
	require.NoError(t, chain.cosiAddCommitments(current))
	require.Nil(t, chain.cosiPopCommitment(peer))
}

func TestFinalizationRetainsForwardingPeer(t *testing.T) {
	cache, err := util.NewCacheStore(1 << 20)
	require.NoError(t, err)
	t.Cleanup(cache.Close)
	node := &Node{
		IdForNetwork:    crypto.Blake3Hash([]byte("local node")),
		Signer:          common.NewAddressFromSeed(bytes.Repeat([]byte{90}, 64)),
		cacheStore:      cache,
		persistStore:    &missingFinalizationTransactions{},
		genesisNodesMap: make(map[crypto.Hash]bool),
	}
	var nodes []*CNode
	var keys []crypto.Key
	var publics []*crypto.Key
	for i := range config.KernelMinimumNodesCount {
		key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{byte(30 + i)}, 64))
		public := key.Public()
		id := crypto.Blake3Hash(public[:])
		keys = append(keys, key)
		publics = append(publics, &public)
		nodes = append(nodes, &CNode{IdForNetwork: id, State: common.NodeStateAccepted, Signer: common.Address{PublicSpendKey: public}})
		node.genesisNodesMap[id] = true
	}
	node.nodeStateSequences = []*NodeStateSequence{{NodesWithoutState: nodes}}
	node.Peer = p2p.NewPeer(node, node.IdForNetwork, "test", false)
	owner := nodes[0].IdForNetwork
	sender := nodes[1].IdForNetwork
	chain := &Chain{node: node, ChainId: owner, finalActionsRing: make(ActionBuffer, 1)}
	node.chains = &chainsMap{m: map[crypto.Hash]*Chain{owner: chain}}
	snapshot := &common.Snapshot{
		Version:      common.SnapshotVersionCommonEncoding,
		NodeId:       owner,
		RoundNumber:  1,
		Timestamp:    clock.NowUnixNano(),
		References:   &common.RoundLink{},
		Transactions: []crypto.Hash{crypto.Blake3Hash([]byte("missing payload"))},
	}
	commitments := make(map[int]*crypto.CosiCommitment)
	nonces := make([]*crypto.CosiNonce, len(keys))
	for i := range keys {
		nonces[i] = crypto.CosiCommitNonce(crypto.RandReader())
		commitments[i] = nonces[i].Public()
	}
	message := snapshot.PayloadHash()
	signature, err := crypto.CosiAggregateCommitment(commitments, publics, message)
	require.NoError(t, err)
	responses := make(map[int]*[32]byte)
	for i := range keys {
		responses[i], err = nonces[i].Response(signature, &keys[i], publics, message)
		require.NoError(t, err)
	}
	require.NoError(t, signature.AggregateResponse(publics, responses, message, true))
	snapshot.Signature = signature
	require.NoError(t, node.VerifyAndQueueAppendSnapshotFinalization(sender, snapshot))
	select {
	case action := <-chain.finalActionsRing:
		require.Equal(t, sender, action.PeerId)
		require.Same(t, snapshot, action.Snapshot)
	default:
		t.Fatal("valid finalization was not queued")
	}
}
