package kernel

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/config"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/kernel/internal/clock"
	"github.com/MixinNetwork/mixin/logger"
	"github.com/MixinNetwork/mixin/p2p"
)

// V6 has no mainnet activation yet. Apply the same gate to queued and
// persisted envelopes, including finalized snapshot replay.
func (node *Node) checkTransactionVersion(version uint8) error {
	if version == common.TxVersionHashSignature || (version == common.TxVersionHashKey && node.networkId.String() != config.KernelNetworkId) {
		return nil
	}
	return fmt.Errorf("transaction version %d not active", version)
}

func (node *Node) QueueTransaction(tx *common.VersionedTransaction) (string, error) {
	if err := node.checkTransactionVersion(tx.Version); err != nil {
		return "", err
	}
	hash := tx.PayloadHash()
	_, finalized, err := node.persistStore.ReadTransaction(hash)
	if err != nil {
		return "", err
	}
	if len(finalized) > 0 {
		return hash.String(), nil
	}
	switch tx.TransactionType() {
	case common.TransactionTypeScript:
	case common.TransactionTypeDeposit:
	case common.TransactionTypeWithdrawalSubmit:
	case common.TransactionTypeWithdrawalClaim:
	case common.TransactionTypeNodePledge:
	case common.TransactionTypeCustodianUpdateNodes:
		if node.networkId.String() == config.KernelNetworkId {
			return "", fmt.Errorf("unable to submit this transaction type")
		}
	default:
		return "", fmt.Errorf("unable to submit this transaction type")
	}

	old, err := node.persistStore.CacheGetTransaction(hash)
	if err != nil {
		return "", err
	}
	if old != nil {
		err := node.persistStore.CacheQueueTransaction(tx)
		if err == nil {
			node.txLatency.mark(hash)
			node.wakeCacheQueue()
		}
		return old.PayloadHash().String(), err
	}

	err = tx.Validate(node.persistStore, clock.NowUnixNano(), false)
	if err != nil {
		return "", err
	}
	err = node.persistStore.CacheQueueTransaction(tx)
	if err != nil {
		return "", err
	}
	node.txLatency.mark(hash)
	node.wakeCacheQueue()
	return tx.PayloadHash().String(), nil
}

func (node *Node) loopCacheQueue() {
	defer close(node.cqc)

	// No post-genesis proposal can precede the first round boundary.
	// Leave early arrivals in the queue instead of routing them in circles.
	first := node.Epoch + config.SnapshotRoundGap + 1
	if now := clock.NowUnixNano(); now < first && node.waitOrDone(time.Duration(first-now)) {
		return
	}

	for !node.waitCacheQueue() {
		for node.popAndProcessCacheQueue() == common.SnapshotTransactionsMaximum {
		}
	}
}

// wakeCacheQueue signals loopCacheQueue that new transaction is available.
// The channel has capacity one, so repeated signals coalesce into a single
// immediate iteration instead of queueing up.
func (node *Node) wakeCacheQueue() {
	select {
	case node.queueWake <- struct{}{}:
	default:
	}
}

// Give a lone submission a short path to consensus. If another arrival
// signals a burst, extend the window once. Continuous arrivals must never
// postpone the first transaction indefinitely.
func (node *Node) waitCacheQueue() bool {
	const (
		idlePoll       = 300 * time.Millisecond
		retryDelay     = 100 * time.Millisecond
		singleWindow   = 2 * time.Millisecond
		burstExtension = 8 * time.Millisecond
	)
	timer := time.NewTimer(idlePoll)
	defer timer.Stop()

	wake, retry := node.queueWake, node.queueRetry
	batching := false
	for {
		select {
		case <-node.done:
			return true
		case <-timer.C:
			return false
		case <-retry:
			// A blocked proposal must not keep waking itself every 2 ms.
			// Fresh arrivals can still start a batch during this backoff.
			retry = nil
			timer.Reset(retryDelay)
		case <-wake:
			retry = nil
			if batching {
				wake = nil
				timer.Reset(burstExtension)
			} else {
				batching = true
				timer.Reset(singleWindow)
			}
		}
	}
}

func (node *Node) popAndProcessCacheQueue() int {
	caches, finals, _ := node.QueueState()
	if caches > 1000 || finals > 500 {
		logger.Printf("LoopCacheQueue QueueState too big %d %d\n", caches, finals)
		return 0
	}

	allNodes := append([]*CNode{}, node.ListWorkingAcceptedNodes(clock.NowUnixNano())...)
	if len(allNodes) <= 0 {
		return 0
	}
	slices.SortStableFunc(allNodes, func(a, b *CNode) int {
		return strings.Compare(a.IdForNetwork.String(), b.IdForNetwork.String())
	})

	txs, err := node.persistStore.CacheRetrieveTransactions(common.SnapshotTransactionsMaximum)
	if err != nil {
		logger.Printf("LoopCacheQueue CacheRetrieveTransactions ERROR %s\n", err)
		return 0
	}
	if len(txs) == 0 {
		return 0
	}

	now := clock.Now()
	leadingNodes := node.filterLeadingNodes(allNodes)

	filter := make(map[crypto.Hash]bool)
	var batchSize int
	var stale, batch []crypto.Hash
	for _, tx := range txs {
		hash := tx.PayloadHash()
		if node.checkTransactionVersion(tx.Version) != nil {
			stale = append(stale, hash)
			continue
		}
		if filter[hash] {
			continue
		}
		filter[hash] = true
		_, finalized, err := node.persistStore.ReadTransaction(hash)
		if err != nil {
			logger.Printf("LoopCacheQueue ReadTransaction ERROR %s %s\n", hash, err)
			continue
		}
		if len(finalized) > 0 {
			stale = append(stale, hash)
			continue
		}
		err = tx.Validate(node.persistStore, uint64(now.UnixNano()), false)
		if err != nil {
			logger.Debugf("LoopCacheQueue Validate ERROR %s %s\n", hash, err)
			// FIXME not mark invalid tx as stale is to ensure final graph sync
			// but we need some way to mitigate cache transaction DoS attack from nodes
			continue
		}
		nbor := node.electSnapshotNode(tx.TransactionType(), uint64(now.UnixNano()))
		if nbor.HasValue() {
			node.sendTransactionsToNode([]crypto.Hash{hash}, nbor)
			continue
		}
		batchSize += tx.ValidatedSize()
		if tx.IsSnapshotBatchable() && batchSize < p2p.TransportMessageMaxSize*2/3 {
			batch = append(batch, hash)
			continue
		}
		nbors := node.findSnapshotNodes(allNodes, leadingNodes, now, hash)
		for _, nbor := range nbors {
			node.sendTransactionsToNode([]crypto.Hash{hash}, nbor)
		}
	}
	if len(batch) > 0 {
		if node.chainCanProposeSnapshot(allNodes, node.chain, uint64(now.UnixNano())) {
			// if a node can propose, then it will not send the transactions to others
			// because announcement and challenge transactions won't enter this node queue
			// so won't cause redundant snapshot for those transactions.
			node.sendTransactionsToNode(batch, node.IdForNetwork)
		} else {
			nbors := node.findSnapshotNodes(allNodes, leadingNodes, now, batch[0])
			for _, nbor := range nbors {
				node.sendTransactionsToNode(batch, nbor)
			}
		}
	}
	err = node.persistStore.CacheRemoveTransactions(stale)
	if err != nil {
		logger.Printf("LoopCacheQueue CacheRemoveTransactions ERROR %s\n", err)
	}
	return len(txs)
}

func (node *Node) sendTransactionsToNode(txs []crypto.Hash, nbor crypto.Hash) {
	if nbor != node.IdForNetwork {
		err := node.SendTransactionsToPeer(nbor, txs, false)
		logger.Debugf("queue.SendTransactionsToPeer(%d, %s) => %v", len(txs), nbor, err)
	} else if !node.canBatchSelfTransactions() {
		for _, hash := range txs {
			s := &common.Snapshot{
				Version: common.SnapshotVersionCommonEncoding,
				NodeId:  node.IdForNetwork,
			}
			s.AddTransaction(hash)
			err := node.chain.AppendSelfEmpty(s)
			logger.Debugf("queue.AppendSelfEmpty(%v) => %v", s, err)
		}
	} else {
		s := &common.Snapshot{
			Version: common.SnapshotVersionCommonEncoding,
			NodeId:  node.IdForNetwork,
		}
		for _, hash := range txs {
			s.AddTransaction(hash)
		}
		err := node.chain.AppendSelfEmpty(s)
		logger.Debugf("queue.AppendSelfEmpty(%v) => %v", s, err)
	}
}

func (node *Node) requeueTransactions(hashes []crypto.Hash) {
	requeued := false
	for _, hash := range hashes {
		tx, finalized, err := node.persistStore.ReadTransaction(hash)
		if err != nil {
			logger.Debugf("queue.requeueTransactions ReadTransaction(%s) => %v", hash, err)
			continue
		}
		if len(finalized) > 0 {
			continue
		}
		if tx == nil {
			tx, err = node.persistStore.CacheGetTransaction(hash)
			if err != nil {
				logger.Debugf("queue.requeueTransactions CacheGetTransaction(%s) => %v", hash, err)
				continue
			}
		}
		if tx == nil {
			continue
		}
		err = node.persistStore.CacheQueueTransaction(tx)
		if err != nil {
			logger.Debugf("queue.requeueTransactions CacheRequeueTransaction(%s) => %v", hash, err)
		} else {
			requeued = true
		}
	}
	if requeued {
		select {
		case node.queueRetry <- struct{}{}:
		default:
		}
	}
}

func (node *Node) canBatchSelfTransactions() bool {
	if node.chain == nil || node.chain.State == nil || node.chain.State.CacheRound == nil {
		return false
	}
	return node.chain.State.CacheRound.Number > 0
}

func (node *Node) canProposeSnapshot(all []*CNode) bool {
	if !node.canBatchSelfTransactions() {
		return false
	}
	for _, cn := range all {
		if cn.IdForNetwork == node.IdForNetwork {
			return node.CheckBroadcastedToPeers() && node.CheckCatchUpWithPeers()
		}
	}
	return false
}

func (node *Node) findSnapshotNodes(all, leading []*CNode, now time.Time, hash crypto.Hash) []crypto.Hash {
	timestamp := uint64(now.UnixNano())
	if len(leading) < len(all)*2/3+1 {
		leading = all
	}
	ready := make([]crypto.Hash, 0, len(leading))
	for _, cn := range leading {
		chain := node.getChain(cn.IdForNetwork)
		local := cn.IdForNetwork == node.IdForNetwork
		if local {
			chain = node.chain
		}
		if node.chainCanProposeSnapshot(all, chain, timestamp) {
			ready = append(ready, cn.IdForNetwork)
		}
	}
	random := all[cacheQueueIndex(hash, now, len(all))]
	if len(ready) == 0 {
		return []crypto.Hash{random.IdForNetwork}
	}
	rid := ready[cacheQueueIndex(hash, now, len(ready))]
	if now.Minute()%5 == 1 && random.IdForNetwork != rid {
		return []crypto.Hash{rid, random.IdForNetwork}
	}
	return []crypto.Hash{rid}
}

func (node *Node) chainCanProposeSnapshot(all []*CNode, chain *Chain, timestamp uint64) bool {
	if chain == nil {
		return false
	}
	local := node.IdForNetwork == chain.ChainId
	if local && !node.canProposeSnapshot(all) {
		return false
	}

	chain.RLock()
	if chain.State == nil || chain.State.CacheRound == nil || chain.State.CacheRound.Number == 0 {
		chain.RUnlock()
		return false
	}
	cache := chain.State.CacheRound
	cacheTimestamp := cache.Timestamp
	snapshots := append([]*common.Snapshot(nil), cache.Snapshots...)
	chain.RUnlock()

	if timestamp <= cacheTimestamp {
		return false
	}
	if len(snapshots) == 0 {
		return true
	}

	start := snapshots[0].Timestamp
	for _, snapshot := range snapshots[1:] {
		if snapshot.Timestamp < start {
			start = snapshot.Timestamp
		}
	}
	if !roundGapPassed(start, timestamp) {
		return timestamp <= start+chain.proposalWindow() && timestamp/OneDay == start/OneDay
	}
	return chain.determineBestRound(timestamp) != nil
}

func cacheQueueIndex(hash crypto.Hash, now time.Time, size int) int {
	bucket := uint64(now.UnixNano()) / uint64(time.Minute)
	seed := binary.BigEndian.Uint64(hash[:8])
	return int((seed + bucket) % uint64(size))
}

func (node *Node) filterLeadingNodes(all []*CNode) []*CNode {
	node.chains.RLock()
	defer node.chains.RUnlock()

	threshold := uint64(time.Minute)
	now := clock.NowUnixNano()

	leading := make([]*CNode, 0)
	for _, cn := range all {
		chain := node.chain.node.chains.m[cn.IdForNetwork]
		if chain.State == nil {
			continue
		}
		f := chain.State.FinalRound
		if f.Start+threshold < now {
			continue
		}
		leading = append(leading, cn)
	}
	return leading
}

func (node *Node) QueueState() (uint64, uint64, map[string][2]uint64) {
	node.chains.RLock()
	defer node.chains.RUnlock()

	var caches, finals uint64
	state := make(map[string][2]uint64)
	accepted := node.NodesListWithoutState(clock.NowUnixNano(), true)
	for _, cn := range accepted {
		chain := node.chains.m[cn.IdForNetwork]
		// Completed snapshots stay indexed until the round rotates. Counting
		// them as backlog can stop new proposals, including the very proposal
		// needed to rotate the round.
		sa := [2]uint64{
			uint64(len(chain.CachePool)),
			uint64(len(chain.finalActionsRing)) + uint64(chain.pendingFinals.Load()),
		}
		caches = caches + sa[0]
		finals = finals + sa[1]
		state[chain.ChainId.String()] = sa
	}
	return caches, finals, state
}
