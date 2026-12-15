package p2p

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
)

func TestRelayBatchScheduling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		me := &Peer{}
		p := NewPeer(nil, crypto.Hash{1}, "test", true)
		relay := &ChanMsg{data: []byte{PeerMessageTypeRelay}}
		direct := &ChanMsg{data: []byte{PeerMessageTypeBatchSnapshotResponse}}
		start := time.Now()
		p.normalRing <- direct
		require.Equal(t, []*ChanMsg{direct}, me.pollSendBatch(p, 50*time.Millisecond))
		p.normalRing <- relay
		require.Equal(t, []*ChanMsg{relay}, me.pollSendBatch(p, time.Millisecond))
		require.Empty(t, me.pollSendBatch(p, 50*time.Millisecond))
		require.Zero(t, time.Since(start))

		p.normalRing <- relay
		time.AfterFunc(time.Millisecond, func() {
			p.highRing <- direct
			for range 16 {
				p.normalRing <- relay
			}
		})
		msgs := me.pollSendBatch(p, 50*time.Millisecond)
		require.Equal(t, 2*time.Millisecond, time.Since(start))
		require.Len(t, msgs, 17)
		require.Same(t, direct, msgs[0])
		require.Same(t, relay, msgs[1])
		require.Len(t, p.normalRing, 1)

		// An already full batch leaves immediately, even on a slow link.
		for range 15 {
			p.normalRing <- relay
		}
		start = time.Now()
		require.Len(t, me.pollSendBatch(p, 50*time.Millisecond), 16)
		require.Zero(t, time.Since(start))
	})
}

func TestQuicSendFrames(t *testing.T) {
	server, err := NewQuicRelayer("127.0.0.1:0")
	require.NoError(t, err)
	defer func() { require.NoError(t, server.Close()) }()
	client, err := NewQuicConsumer(t.Context(), server.listener.Addr().String())
	require.NoError(t, err)
	defer client.Close("done")
	msgs := []*ChanMsg{
		{data: []byte("first")},
		{data: []byte("second")},
		{data: bytes.Repeat([]byte{42}, 64<<10)},
	}
	n, err := sendFrames(client, msgs)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	peer, err := server.Accept(t.Context())
	require.NoError(t, err)
	defer peer.Close("done")
	n, err = sendFrames(client, msgs[n:])
	require.NoError(t, err)
	require.Equal(t, 1, n)
	for _, want := range msgs {
		got, err := peer.Receive()
		require.NoError(t, err)
		require.Equal(t, want.data, got.Data)
	}
	_, err = sendFrames(client, []*ChanMsg{{}, msgs[0]})
	require.ErrorContains(t, err, "invalid message size")
}
