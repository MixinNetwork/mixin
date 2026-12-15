package p2p

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"
	"time"

	"github.com/MixinNetwork/mixin/crypto"
	"github.com/quic-go/quic-go"
)

// /etc/sysctl.conf
// net.core.rmem_max=8388608
// net.core.wmem_max=8388608

const (
	// Each peer connection uses exactly one bidirectional stream.
	MaxIncomingStreams = 1
	HandshakeTimeout   = 10 * time.Second
	IdleTimeout        = 60 * time.Second
	WriteDeadline      = 10 * time.Second
	ReadDeadline       = 2 * WriteDeadline
)

type QuicClient struct {
	session *quic.Conn
	stream  *quic.Stream
	close   sync.Once
}

type QuicRelayer struct {
	addr     string
	listener *quic.Listener
}

func NewQuicRelayer(listenAddr string) (*QuicRelayer, error) {
	tls := generateTLSConfig()
	l, err := quic.ListenAddr(listenAddr, tls, &quic.Config{
		MaxIncomingStreams:   MaxIncomingStreams,
		HandshakeIdleTimeout: HandshakeTimeout,
		MaxIdleTimeout:       IdleTimeout,
		KeepAlivePeriod:      0,
	})
	if err != nil {
		return nil, err
	}
	return &QuicRelayer{
		addr:     listenAddr,
		listener: l,
	}, nil
}

func NewQuicConsumer(ctx context.Context, relayer string) (*QuicClient, error) {
	sess, err := quic.DialAddr(ctx, relayer, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"mixin-quic-peer"},
	}, &quic.Config{
		MaxIncomingStreams:   MaxIncomingStreams,
		HandshakeIdleTimeout: HandshakeTimeout,
		MaxIdleTimeout:       IdleTimeout,
		KeepAlivePeriod:      IdleTimeout / 2,
	})
	if err != nil {
		return nil, fmt.Errorf("quic.DialAddr(%s) => %v", relayer, err)
	}
	stm, err := sess.OpenStreamSync(ctx)
	if err != nil {
		_ = sess.CloseWithError(0, "open stream failed")
		return nil, fmt.Errorf("quic.OpenStreamSync(%s, %v) => %v", relayer, sess, err)
	}
	return &QuicClient{
		session: sess,
		stream:  stm,
	}, nil
}

func (t *QuicRelayer) Close() error {
	return t.listener.Close()
}

func (t *QuicRelayer) Accept(ctx context.Context) (Client, error) {
	sess, err := t.acceptConnection(ctx)
	if err != nil {
		return nil, err
	}
	return acceptQuicClient(ctx, sess)
}

func (t *QuicRelayer) acceptConnection(ctx context.Context) (*quic.Conn, error) {
	sess, err := t.listener.Accept(ctx)
	if err != nil {
		return nil, fmt.Errorf("quic.Accept() => %v", err)
	}
	return sess, nil
}

func acceptQuicClient(ctx context.Context, sess *quic.Conn) (*QuicClient, error) {
	streamContext, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()
	stm, err := sess.AcceptStream(streamContext)
	if err != nil {
		_ = sess.CloseWithError(0, "accept stream failed")
		return nil, fmt.Errorf("quic.AcceptStream(%v) => %v", sess, err)
	}
	return &QuicClient{
		session: sess,
		stream:  stm,
	}, nil
}

func (c *QuicClient) RemoteAddr() net.Addr {
	return c.session.RemoteAddr()
}

func (c *QuicClient) Receive() (*TransportMessage, error) {
	return c.receiveWithLimit(TransportMessageMaxSize)
}

func (c *QuicClient) receiveWithLimit(maxSize uint32) (*TransportMessage, error) {
	if maxSize == 0 || maxSize > TransportMessageMaxSize {
		return nil, fmt.Errorf("quic receive invalid size limit %d", maxSize)
	}
	err := c.stream.SetReadDeadline(time.Now().Add(ReadDeadline))
	if err != nil {
		return nil, err
	}
	m := &TransportMessage{}
	header := make([]byte, TransportMessageHeaderSize)
	s, err := io.ReadFull(c.stream, header)
	if err != nil {
		return nil, err
	}
	if s != TransportMessageHeaderSize {
		return nil, fmt.Errorf("quic receive invalid message header size %d", s)
	}
	m.Version = header[0]
	if m.Version != TransportMessageVersion {
		return nil, fmt.Errorf("quic receive invalid message version %d", m.Version)
	}
	m.Size = binary.BigEndian.Uint32(header[2:])
	if m.Size > maxSize {
		return nil, fmt.Errorf("quic receive invalid message size %d", m.Size)
	}

	m.Data = make([]byte, m.Size)
	_, err = io.ReadFull(c.stream, m.Data)
	return m, err
}

func transportHeader(size int) [TransportMessageHeaderSize]byte {
	header := [TransportMessageHeaderSize]byte{TransportMessageVersion}
	binary.BigEndian.PutUint32(header[2:], uint32(size))
	return header
}

// Send a prefix of the queue, packing small frames into one QUIC write.
// Large messages keep their separate header and payload to avoid copying.
func sendFrames(client Client, msgs []*ChanMsg) (int, error) {
	const maxWrite = 64 << 10
	if len(msgs) == 0 {
		return 0, nil
	}
	c, ok := client.(*QuicClient)
	if !ok || len(msgs) == 1 {
		return 1, client.Send(msgs[0].data)
	}
	var count, size int
	for _, msg := range msgs {
		frame := TransportMessageHeaderSize + len(msg.data)
		if len(msg.data) == 0 || size+frame > maxWrite {
			break
		}
		count++
		size += frame
	}
	if count < 2 {
		return 1, c.Send(msgs[0].data)
	}
	buf := make([]byte, 0, size)
	for _, msg := range msgs[:count] {
		header := transportHeader(len(msg.data))
		buf = append(buf, header[:]...)
		buf = append(buf, msg.data...)
	}
	return count, c.write(buf)
}

func (c *QuicClient) Send(data []byte) error {
	if l := len(data); l < 1 || l > TransportMessageMaxSize {
		return fmt.Errorf("quic send invalid message size %d", l)
	}
	header := transportHeader(len(data))
	return c.write(header[:], data)
}

func (c *QuicClient) write(parts ...[]byte) error {
	if err := c.stream.SetWriteDeadline(time.Now().Add(WriteDeadline)); err != nil {
		return err
	}
	for _, part := range parts {
		n, err := c.stream.Write(part)
		if err != nil {
			return err
		}
		if n != len(part) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (c *QuicClient) Close(code string) {
	c.close.Do(func() {
		_ = c.stream.Close()
		_ = c.session.CloseWithError(0, code)
	})
}

func generateTLSConfig() *tls.Config {
	key, err := rsa.GenerateKey(crypto.RandReader(), 2048)
	if err != nil {
		panic(err)
	}
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{},
		SignatureAlgorithm:    x509.SHA256WithRSA,
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour * 24 * 30),
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(crypto.RandReader(), &template, &template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		panic(err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		NextProtos:   []string{"mixin-quic-peer"},
	}
}
