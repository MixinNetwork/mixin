package kernel

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/kernel/internal/clock"
	"github.com/MixinNetwork/mixin/p2p"
	"github.com/MixinNetwork/mixin/storage"
	"github.com/stretchr/testify/require"
)

type cosiVoteStore struct {
	storage.Store
	tx        *common.VersionedTransaction
	finalized string
	reads     int
}

func (s *cosiVoteStore) ReadTransaction(crypto.Hash) (*common.VersionedTransaction, string, error) {
	s.reads++
	return s.tx, s.finalized, nil
}

func TestCosiPrecommitmentsWithBusyQueue(t *testing.T) {
	tx := common.NewTransactionV5(common.XINAssetId).AsVersioned()
	store := &cosiVoteStore{tx: tx}
	var nodes []*CNode
	for i := range config.KernelMinimumNodesCount {
		signer := common.NewAddressFromSeed(bytes.Repeat([]byte{byte(100 + i)}, 64))
		nodes = append(nodes, &CNode{IdForNetwork: signer.Hash(), ConsensusIndex: i, State: common.NodeStateAccepted, Signer: signer})
	}
	states := []*NodeStateSequence{{NodesWithoutState: nodes}}
	node := &Node{
		IdForNetwork:               nodes[0].IdForNetwork,
		Signer:                     nodes[0].Signer,
		Epoch:                      clock.NowUnixNano(),
		SyncPoints:                 &syncMap{mutex: new(sync.RWMutex), m: make(map[crypto.Hash]*p2p.SyncPoint)},
		nodeStateSequences:         states,
		acceptedNodeStateSequences: states,
		persistStore:               store,
		txLatency:                  newTxLatencyTracker(),
	}
	node.Peer = p2p.NewPeer(node, node.IdForNetwork, "test", false)
	node.Peer.SetMetricEnabled(true)
	chain := &Chain{
		node:               node,
		ChainId:            node.IdForNetwork,
		CachePool:          make(ActionBuffer, CachePoolSnapshotsLimit),
		CosiCommitments:    make(map[crypto.Hash][]*crypto.CosiCommitment),
		CosiCommunicatedAt: make(map[crypto.Hash]time.Time),
		CosiAggregators:    make(map[crypto.Hash]*CosiAggregator),
		CosiVerifiers:      make(map[crypto.Hash]*CosiVerifier),
		State: &ChainState{
			CacheRound: &CacheRound{
				Number:     1,
				References: &common.RoundLink{},
				Snapshots:  []*common.Snapshot{{Timestamp: node.Epoch}},
			},
			FinalRound: &FinalRound{},
		},
	}
	node.chain = chain
	for _, cn := range nodes[1:] {
		node.SyncPoints.Set(cn.IdForNetwork, &p2p.SyncPoint{})
	}

	// Leave one peer without a precommitment and one slot in the queue.
	for _, cn := range nodes[2:] {
		require.NoError(t, chain.cosiAddCommitments(&CosiAction{
			PeerId:      cn.IdForNetwork,
			Commitments: []*crypto.CosiCommitment{crypto.CosiCommitNonce(crypto.RandReader()).Public()},
		}))
	}
	for range cap(chain.CachePool) - 1 {
		chain.CachePool <- &CosiAction{}
	}
	s := &common.Snapshot{
		Version:      common.SnapshotVersionCommonEncoding,
		NodeId:       chain.ChainId,
		Transactions: []crypto.Hash{tx.PayloadHash()},
	}
	require.NoError(t, chain.cosiHandleAction(&CosiAction{Action: CosiActionSelfEmpty, PeerId: chain.ChainId, Snapshot: s}))

	threshold := node.ConsensusThreshold(s.Timestamp, false)
	agg := chain.CosiAggregators[s.Hash]
	require.NotNil(t, agg)
	require.Len(t, agg.Commitments, threshold)
	require.NotNil(t, s.Signature)
	require.Equal(t, 2, store.reads) // At announcement and again before signing the challenge.
	require.Len(t, chain.CachePool, cap(chain.CachePool)-1)
	sent := node.Peer.Metric()["sent"]
	require.Equal(t, uint32(1), sent.PeerMessageTypeSnapshotAnnouncement)
	require.Equal(t, uint32(threshold-1), sent.PeerMessageTypeFullChallenge)
	unused := 0
	for _, commitments := range chain.CosiCommitments {
		unused += len(commitments)
	}
	require.Equal(t, len(nodes)-1-threshold, unused)
}

func TestCosiResponseBeforeChallenge(t *testing.T) {
	var nodes []*CNode
	var keys []crypto.Key
	var publics []*crypto.Key
	genesis := make(map[crypto.Hash]bool)
	for i := range config.KernelMinimumNodesCount {
		key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{byte(100 + i)}, 64))
		public := key.Public()
		id := crypto.Blake3Hash(public[:])
		keys = append(keys, key)
		publics = append(publics, &public)
		nodes = append(nodes, &CNode{IdForNetwork: id, ConsensusIndex: i, State: common.NodeStateAccepted, Signer: common.Address{PublicSpendKey: public}})
		genesis[id] = true
	}
	snapshot := &common.Snapshot{
		Version: common.SnapshotVersionCommonEncoding, NodeId: nodes[0].IdForNetwork,
		Timestamp: clock.NowUnixNano(), Transactions: []crypto.Hash{crypto.Blake3Hash([]byte("early response"))},
	}
	snapshot.Hash = snapshot.PayloadHash()
	commitments := make(map[int]*crypto.CosiCommitment)
	nonces := make([]*crypto.CosiNonce, 5)
	for i := range nonces {
		nonces[i] = crypto.CosiCommitNonce(crypto.RandReader())
		commitments[i] = nonces[i].Public()
	}
	aggregator := &CosiAggregator{
		Snapshot: snapshot, Commitments: map[int]*crypto.CosiCommitment{0: commitments[0]},
		Responses: make(map[int]*[32]byte),
	}
	chain := &Chain{
		node:               &Node{genesisNodesMap: genesis, nodeStateSequences: []*NodeStateSequence{{NodesWithoutState: nodes}}},
		CosiAggregators:    map[crypto.Hash]*CosiAggregator{snapshot.Hash: aggregator},
		CosiCommunicatedAt: make(map[crypto.Hash]time.Time),
	}
	action := &CosiAction{
		PeerId: nodes[1].IdForNetwork, SnapshotHash: snapshot.Hash, Response: &[32]byte{},
		data: &CosiChainData{PN: nodes[1]},
	}
	require.NotPanics(t, func() { require.NoError(t, chain.cosiHandleResponse(action)) })
	require.Empty(t, aggregator.Responses)

	// A competing finalization must prevent signing a challenge. The
	// transaction state is read only when the last commitment arrives.
	store := &cosiVoteStore{finalized: "finalized elsewhere"}
	chain.node.persistStore = store
	aggregator.WantTxs = make(map[crypto.Hash][]crypto.Hash)
	aggregator.FullChallenges = make(map[crypto.Hash]bool)
	for i := 1; i < len(nonces); i++ {
		require.NoError(t, chain.cosiHandleCommitment(&CosiAction{
			PeerId: nodes[i].IdForNetwork, SnapshotHash: snapshot.Hash, Commitment: commitments[i],
			data: &CosiChainData{PN: nodes[i], CN: nodes[0]},
		}))
	}
	require.Equal(t, 1, store.reads)
	require.Len(t, aggregator.Commitments, len(nonces)-1)
	require.Nil(t, snapshot.Signature)

	// Ignoring a premature response must not prevent the peer's valid response
	// after the commitment threshold has produced a challenge.
	var err error
	snapshot.Signature, err = crypto.CosiAggregateCommitment(commitments, publics, snapshot.Hash)
	require.NoError(t, err)
	aggregator.Commitments = commitments
	aggregator.Responses[0], err = nonces[0].Response(snapshot.Signature, &keys[0], publics, snapshot.Hash)
	require.NoError(t, err)
	action.Response, err = nonces[1].Response(snapshot.Signature, &keys[1], publics, snapshot.Hash)
	require.NoError(t, err)
	require.NoError(t, chain.cosiHandleResponse(action))
	require.Same(t, action.Response, aggregator.Responses[1])
	// Simulate the same conflict occurring after signing. Even a full set
	// of valid responses must not publish a second finalization.
	for i := 2; i < len(nonces); i++ {
		response, err := nonces[i].Response(snapshot.Signature, &keys[i], publics, snapshot.Hash)
		require.NoError(t, err)
		require.NoError(t, chain.cosiHandleResponse(&CosiAction{
			PeerId: nodes[i].IdForNetwork, SnapshotHash: snapshot.Hash, Response: response,
			data: &CosiChainData{PN: nodes[i], CN: nodes[0]},
		}))
	}
	require.Equal(t, 2, store.reads)
	require.Len(t, aggregator.Responses, len(nonces)-1)
}
