package storage

import (
	"fmt"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/dgraph-io/badger/v4"
)

func (s *BadgerStore) ReadUTXOKeys(hash crypto.Hash, index uint) (*common.UTXOKeys, error) {
	txn := s.snapshotsDB.NewTransaction(false)
	defer txn.Discard()

	utxo, err := s.readUTXOLock(txn, hash, index)
	if err != nil || utxo == nil {
		return nil, err
	}
	return utxo.SigningKeys(), nil
}

func (s *BadgerStore) ReadUTXOLock(hash crypto.Hash, index uint) (*common.UTXOWithLock, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	txn := s.snapshotsDB.NewTransaction(false)
	defer txn.Discard()

	return s.readUTXOLock(txn, hash, index)
}

func (s *BadgerStore) readUTXOLock(txn *badger.Txn, hash crypto.Hash, index uint) (*common.UTXOWithLock, error) {
	key := graphUtxoKey(hash, index)
	item, err := txn.Get(key)
	if err == badger.ErrKeyNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ival, err := item.ValueCopy(nil)
	if err != nil {
		return nil, err
	}

	return common.UnmarshalUTXO(ival)
}

func (s *BadgerStore) LockUTXOs(inputs []*common.Input, tx crypto.Hash, fork bool) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.snapshotsDB.Update(func(txn *badger.Txn) error {
		return lockUTXOs(txn, inputs, tx, fork)
	})
}

func lockUTXOs(txn *badger.Txn, inputs []*common.Input, tx crypto.Hash, fork bool) error {
	for _, in := range inputs {
		err := lockUTXO(txn, in.Hash, in.Index, tx, fork)
		if err != nil {
			return err
		}
	}
	return nil
}

func lockUTXO(txn *badger.Txn, hash crypto.Hash, index uint, tx crypto.Hash, fork bool) error {
	key := graphUtxoKey(hash, index)
	item, err := txn.Get(key)
	if err != nil {
		return err
	}
	ival, err := item.ValueCopy(nil)
	if err != nil {
		return err
	}

	out, err := common.UnmarshalUTXO(ival)
	if err != nil {
		return err
	}

	if out.LockHash.HasValue() && out.LockHash != tx {
		if !fork {
			return fmt.Errorf("utxo locked for transaction %s", out.LockHash)
		}
		err := pruneTransaction(txn, out.LockHash)
		if err != nil {
			return err
		}
	}
	out.LockHash = tx
	return txn.Set(key, out.Marshal())
}

// Use one lock namespace for both formats after the first V6 transaction.
// The caller holds the store mutex. Until the batch is durable all readers
// keep using GHOST, so an interrupted conversion can simply be repeated.
var ghostHashReady = []byte("GHASH-READY")

func (s *BadgerStore) ensureGhostHashes() error {
	txn := s.snapshotsDB.NewTransaction(false)
	defer txn.Discard()
	if _, err := txn.Get(ghostHashReady); err != badger.ErrKeyNotFound {
		return err
	}
	batch := s.snapshotsDB.NewWriteBatch()
	defer batch.Cancel()
	prefix := []byte(graphPrefixGhost)
	it := txn.NewIterator(badger.DefaultIteratorOptions)
	defer it.Close()
	for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
		item := it.Item()
		raw := item.Key()[len(prefix):]
		owner, err := item.ValueCopy(nil)
		if err != nil {
			return err
		}
		if len(raw) != len(crypto.Key{}) || len(owner) != len(crypto.Hash{}) || !crypto.Hash(owner).HasValue() {
			return fmt.Errorf("malformed ghost lock %x", item.Key())
		}
		if err := batch.Set(graphGhostHash(crypto.Key(raw).GhostKeyHash()), owner); err != nil {
			return err
		}
	}
	if err := batch.Flush(); err != nil {
		return err
	}
	return s.snapshotsDB.Update(func(txn *badger.Txn) error {
		return txn.Set(ghostHashReady, []byte{1})
	})
}

func graphGhostHash(hash crypto.Key) []byte {
	return append([]byte("GHASH"), hash[:]...)
}

func ghostLockKey(txn *badger.Txn, key crypto.Key, hashed bool) ([]byte, error) {
	_, err := txn.Get(ghostHashReady)
	if err == badger.ErrKeyNotFound && !hashed {
		return graphGhostKey(key), nil
	}
	if err != nil {
		return nil, err
	}
	if !hashed {
		key = key.GhostKeyHash()
	}
	return graphGhostHash(key), nil
}

func (s *BadgerStore) ReadGhostKeyLock(key crypto.Key) (*crypto.Hash, error) {
	return s.readGhostLock(key, false)
}

func (s *BadgerStore) ReadGhostKeyHashLock(hash crypto.Key) (*crypto.Hash, error) {
	return s.readGhostLock(hash, true)
}

func (s *BadgerStore) readGhostLock(key crypto.Key, hashed bool) (*crypto.Hash, error) {
	txn := s.snapshotsDB.NewTransaction(false)
	defer txn.Discard()

	k, err := ghostLockKey(txn, key, hashed)
	if err == badger.ErrKeyNotFound {
		return nil, fmt.Errorf("ghost key hash index unavailable before first V6 transaction")
	}
	if err != nil {
		return nil, err
	}
	item, err := txn.Get(k)
	if err == badger.ErrKeyNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var by crypto.Hash
	_, err = item.ValueCopy(by[:])
	return &by, err
}

func (s *BadgerStore) LockGhostKeys(keys []*crypto.Key, tx crypto.Hash, fork bool) error {
	return s.lockGhosts(keys, tx, false)
}

func (s *BadgerStore) LockGhostKeyHashes(hashes []*crypto.Key, tx crypto.Hash) error {
	return s.lockGhosts(hashes, tx, true)
}

func (s *BadgerStore) lockGhosts(keys []*crypto.Key, tx crypto.Hash, hashed bool) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if hashed {
		if err := s.ensureGhostHashes(); err != nil {
			return err
		}
	}
	return s.snapshotsDB.Update(func(txn *badger.Txn) error {
		filter := make(map[crypto.Key]bool)
		for _, ghost := range keys {
			if filter[*ghost] {
				return fmt.Errorf("duplicated ghost key %s", ghost.String())
			}
			filter[*ghost] = true
			err := lockGhostSlot(txn, ghost, tx, hashed)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func lockGhostKey(txn *badger.Txn, ghost *crypto.Key, tx crypto.Hash) error {
	return lockGhostSlot(txn, ghost, tx, false)
}

func lockGhostSlot(txn *badger.Txn, ghost *crypto.Key, tx crypto.Hash, hashed bool) error {
	key, err := ghostLockKey(txn, *ghost, hashed)
	if err != nil {
		return err
	}
	item, err := txn.Get(key)
	if err == badger.ErrKeyNotFound {
		return txn.Set(key, tx[:])
	}
	if err != nil {
		return err
	}
	var by crypto.Hash
	val, err := item.ValueCopy(by[:])
	if err != nil {
		return err
	}
	if len(val) != len(by) || !by.HasValue() {
		return fmt.Errorf("ghost key %s malformed lock %x", ghost.String(), val)
	}
	if by != tx {
		return fmt.Errorf("ghost key %s locked for transaction %s", ghost.String(), by.String())
	}
	return nil
}
