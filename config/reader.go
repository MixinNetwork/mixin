package config

import (
	"fmt"
	"math"
	"os"
	"time"

	"github.com/MixinNetwork/mixin/crypto"
	"github.com/pelletier/go-toml/v2"
)

var (
	// The release build sets buildCommit through the linker's -X flag.
	buildCommit  = "BUILD_VERSION"
	BuildVersion = "v0.19.13-" + buildCommit
)

const (
	Debug           = true
	KernelNetworkId = "74c6cdb7d51af57037faa1f5544f8331ced001df5964331911ca51385993b375"

	SnapshotRoundGap           = uint64(3 * time.Second)
	SnapshotReferenceThreshold = 10
	SnapshotSyncRoundThreshold = 100

	CheckpointDuration        = 10 * time.Minute
	CheckpointPunishmentGrade = 7

	TransactionMaximumSize = 1024 * 1024 * 4
	WithdrawalClaimFee     = "0.0001"
	GossipSize             = 3

	KernelMinimumNodesCount = 7
	KernelMaximumNodesCount = 50

	KernelMintTimeBegin = 7
	KernelMintTimeEnd   = 9

	KernelNodeAcceptTimeBegin     = 13
	KernelNodeAcceptTimeEnd       = 19
	KernelNodePledgePeriodMinimum = 12 * time.Hour
	KernelNodeAcceptPeriodMinimum = 12 * time.Hour
	KernelNodeAcceptPeriodMaximum = 7 * 24 * time.Hour
)

type Custom struct {
	Node struct {
		Signer                crypto.Key `toml:"-"`
		SignerStr             string     `toml:"signer-key"`
		KernelOperationPeriod int        `toml:"kernel-operation-period"`
		MemoryCacheSize       int        `toml:"memory-cache-size"`
		CacheTTL              int        `toml:"cache-ttl"`
	} `toml:"node"`
	Storage struct {
		ValueLogGC          bool `toml:"value-log-gc"`
		MaxCompactionLevels int  `toml:"max-compaction-levels"`
	} `toml:"storage"`
	P2P struct {
		Port    int      `toml:"port"`
		Seeds   []string `toml:"seeds"`
		Relayer bool     `toml:"relayer"`
		Metric  bool     `toml:"metric"`
	} `toml:"p2p"`
	RPC struct {
		Port         int  `toml:"port"`
		Runtime      bool `toml:"runtime"`
		ObjectServer bool `toml:"object-server"`
	} `toml:"rpc"`
	Dev struct {
		Port int `toml:"port"`
	} `toml:"dev"`
}

func Initialize(file string) (*Custom, error) {
	f, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var config Custom
	err = toml.Unmarshal(f, &config)
	if err != nil {
		return nil, err
	}
	key, err := crypto.KeyFromString(config.Node.SignerStr)
	if err != nil || !key.CheckPrivateKey() {
		return nil, fmt.Errorf("invalid node signer-key %v", err)
	}
	config.Node.Signer = key
	if config.Node.KernelOperationPeriod == 0 {
		config.Node.KernelOperationPeriod = 700
	}
	if config.Node.MemoryCacheSize == 0 {
		config.Node.MemoryCacheSize = 1024 * 4
	}
	if config.Node.CacheTTL == 0 {
		config.Node.CacheTTL = 3600 * 2
	}
	maxSeconds := int64(math.MaxInt64) / int64(time.Second)
	if config.Node.KernelOperationPeriod < 0 || int64(config.Node.KernelOperationPeriod) > maxSeconds {
		return nil, fmt.Errorf("invalid node kernel-operation-period %d", config.Node.KernelOperationPeriod)
	}
	if config.Node.MemoryCacheSize < 0 || config.Node.MemoryCacheSize > math.MaxInt/(1024*1024) {
		return nil, fmt.Errorf("invalid node memory-cache-size %d", config.Node.MemoryCacheSize)
	}
	// Cached transaction bodies live 60 seconds longer than their queue entries.
	if config.Node.CacheTTL < 0 || int64(config.Node.CacheTTL) > maxSeconds-60 || config.Node.CacheTTL > math.MaxInt-60 {
		return nil, fmt.Errorf("invalid node cache-ttl %d", config.Node.CacheTTL)
	}
	return &config, nil
}
