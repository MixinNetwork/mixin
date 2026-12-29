module github.com/MixinNetwork/mixin

go 1.27.5

replace github.com/dgraph-io/badger/v4 => github.com/MixinNetwork/badger/v4 v4.9.6-F1

require (
	filippo.io/edwards25519 v1.2.0
	github.com/dgraph-io/badger/v4 v4.9.6
	github.com/dgraph-io/ristretto/v2 v2.4.2
	github.com/maypok86/otter/v2 v2.4.0
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/quic-go/quic-go v0.67.0
	github.com/shopspring/decimal v1.6.0
	github.com/stretchr/testify v1.12.1
	github.com/urfave/cli/v3 v3.17.1
	github.com/zeebo/blake3 v0.3.0
	golang.org/x/crypto v0.62.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/flatbuffers v26.12.11+incompatible // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
