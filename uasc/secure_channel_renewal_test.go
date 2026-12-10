// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package uasc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uacp"
	"github.com/gopcua/opcua/uapolicy"
	"github.com/stretchr/testify/require"
)

// renewalChannel returns a server channel with one active token, 7, on
// channel 42. Its security mode is None, so chunks verify as they are and the
// test exercises only the choice of token.
func renewalChannel(now *time.Time) (*SecureChannel, *channelInstance) {
	s := &SecureChannel{
		c:         &uacp.Conn{},
		kind:      server,
		cfg:       &Config{SecurityPolicyURI: ua.SecurityPolicyURIBasic256Sha256, SecurityMode: ua.MessageSecurityModeNone},
		instances: map[uint32][]*channelInstance{},
		time:      func() time.Time { return *now },
	}
	first := newChannelInstance(s)
	first.secureChannelID = 42
	first.securityTokenID = 7
	first.createdAt = *now
	first.revisedLifetime = time.Hour
	s.instances[42] = []*channelInstance{first}
	s.activeInstance = first
	return s, first
}

func renewalChunk(tokenID uint32) *MessageChunk {
	return &MessageChunk{
		MessageHeader: &MessageHeader{
			Header:                  &Header{MessageType: MessageTypeMessage, SecureChannelID: 42},
			SymmetricSecurityHeader: &SymmetricSecurityHeader{TokenID: tokenID},
		},
		Data: []byte{1},
	}
}

// TestServerTokenRenewal verifies the server's choice of token around a
// renewal. A renewed token gets a new TokenId on the same channel. The
// server sends under the old token, and accepts it, until the client first
// sends under the renewed one; after that the old token is unknown.
func TestServerTokenRenewal(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, first := renewalChannel(&now)

	renewed := first.nextTokenInstance()
	require.Equal(t, uint32(42), renewed.secureChannelID)
	require.Equal(t, uint32(8), renewed.securityTokenID)

	renewed.createdAt, renewed.revisedLifetime = now, time.Hour
	s.instances[42] = append(s.instances[42], renewed)

	_, err := s.serverVerifyAndDecrypt(renewalChunk(99), nil)
	require.ErrorIs(t, err, ua.StatusBadSecureChannelTokenUnknown)

	// Chunks the client sent before it switched still verify, and do not
	// move the server off the old token.
	_, err = s.serverVerifyAndDecrypt(renewalChunk(7), nil)
	require.NoError(t, err)
	active, err := s.getActiveChannelInstance()
	require.NoError(t, err)
	require.Same(t, first, active)

	// The first chunk under the renewed token switches outgoing to it.
	_, err = s.serverVerifyAndDecrypt(renewalChunk(8), nil)
	require.NoError(t, err)
	active, err = s.getActiveChannelInstance()
	require.NoError(t, err)
	require.Same(t, renewed, active)
	require.Equal(t, []*channelInstance{renewed}, s.instances[42])

	_, err = s.serverVerifyAndDecrypt(renewalChunk(7), nil)
	require.ErrorIs(t, err, ua.StatusBadSecureChannelTokenUnknown, "the old token is forgotten")
}

// TestServerTokenRenewalOldTokenExpires verifies that the server sends under
// the renewed token once the old one expires, for a client that has not sent
// under the renewed token yet.
func TestServerTokenRenewalOldTokenExpires(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, first := renewalChannel(&now)
	renewed := first.nextTokenInstance()
	renewed.createdAt, renewed.revisedLifetime = now.Add(45*time.Minute), time.Hour
	s.instances[42] = append(s.instances[42], renewed)

	now = now.Add(59 * time.Minute)
	active, err := s.getActiveChannelInstance()
	require.NoError(t, err)
	require.Same(t, first, active)

	now = now.Add(2 * time.Minute)
	active, err = s.getActiveChannelInstance()
	require.NoError(t, err)
	require.Same(t, renewed, active)
	require.Equal(t, []*channelInstance{renewed}, s.instances[42])
}

// TestServerSendsUnderTheTokenActiveAtTheWrite verifies that a response
// which chose the old token, and then waited for another message to finish
// writing, is sent under the renewed token when the client switched in the
// meantime. A response under the old token could otherwise follow one under
// the renewed token on the wire, and OPC 10000-6 §6.7.4 lets the client stop
// accepting the old token at that point.
func TestServerSendsUnderTheTokenActiveAtTheWrite(t *testing.T) {
	serverTCP, clientTCP := newTestTCPConnPair(t)
	defer serverTCP.Close()
	defer clientTCP.Close()

	conn, err := uacp.NewConn(serverTCP, &uacp.Acknowledge{
		ReceiveBufSize: 64 * 1024,
		SendBufSize:    64 * 1024,
		MaxMessageSize: 2 * 1024 * 1024,
		MaxChunkCount:  512,
	})
	require.NoError(t, err)

	s := &SecureChannel{
		c:    conn,
		kind: server,
		cfg: &Config{
			SecurityPolicyURI: ua.SecurityPolicyURINone,
			SecurityMode:      ua.MessageSecurityModeNone,
			RequestTimeout:    time.Second,
		},
		instances: make(map[uint32][]*channelInstance),
	}
	first := newChannelInstance(s)
	first.state = channelActive
	first.secureChannelID = 42
	first.securityTokenID = 7
	first.maxBodySize = 8192
	renewed := first.nextTokenInstance()
	renewed.state = channelActive
	renewed.maxBodySize = 8192
	s.instances[42] = []*channelInstance{first, renewed}
	s.activeInstance = first

	resp := &ua.ReadResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
	}

	// Another message holds the send lock.
	s.sendMu.Lock()
	sent := make(chan error, 1)
	go func() { sent <- s.SendResponseWithContext(context.Background(), 1, resp) }()

	// The response has chosen the old token once it holds that token's
	// lock, and now waits for the send lock.
	require.Eventually(t, func() bool {
		if first.TryLock() {
			first.Unlock()
			return false
		}
		return true
	}, 2*time.Second, time.Millisecond, "the response never chose a token")

	// The client's first chunk under the renewed token arrives.
	s.instancesMu.Lock()
	s.switchToLocked(renewed)
	s.instancesMu.Unlock()

	read := make(chan readChunksResult, 1)
	go func() { read <- readChunksUntilFinal(clientTCP) }()
	s.sendMu.Unlock()
	require.NoError(t, <-sent)

	select {
	case result := <-read:
		require.NoError(t, result.err)
		require.Len(t, result.chunks, 1)
		// The TokenId follows the 12 byte message header.
		tokenID := binary.LittleEndian.Uint32(result.chunks[0][12:16])
		require.Equal(t, renewed.securityTokenID, tokenID, "TokenId on the wire")
	case <-time.After(chunkedResponseTestTimeout):
		t.Fatal("timed out waiting for the response")
	}
}

// renewalPair is a client and a server SecureChannel joined by a TCP
// connection, under Basic256Sha256 SignAndEncrypt. The server answers every
// request with an empty ReadResponse.
type renewalPair struct {
	client *SecureChannel
	server *SecureChannel

	// clientTCP is the client's end of the connection, for a test that
	// writes a chunk of its own making.
	clientTCP *net.TCPConn

	clientCert []byte
	clientKey  *rsa.PrivateKey
	serverCert []byte

	// serverErr receives the error that ended the server's receive loop.
	// A panic in the loop arrives here as an error too.
	serverErr chan error
}

func newRenewalPair(t *testing.T) *renewalPair {
	t.Helper()

	cliCert, cliKey := genThumbprintTestCert(t, "gopcua renewal test client")
	srvCert, srvKey := genThumbprintTestCert(t, "gopcua renewal test server")

	serverTCP, clientTCP := newTestTCPConnPair(t)
	ack := &uacp.Acknowledge{
		ReceiveBufSize: 65535,
		SendBufSize:    65535,
		MaxMessageSize: 2 * 1024 * 1024,
		MaxChunkCount:  512,
	}
	srvConn, err := uacp.NewConn(serverTCP, ack)
	require.NoError(t, err)
	cliConn, err := uacp.NewConn(clientTCP, ack)
	require.NoError(t, err)

	srv, err := NewServerSecureChannel("", srvConn, &Config{
		SecurityPolicyURI: ua.SecurityPolicyURINone,
		SecurityMode:      ua.MessageSecurityModeNone,
		Certificate:       srvCert,
		LocalKey:          srvKey,
	}, make(chan error, 1), 42, 1, 7)
	require.NoError(t, err)

	cli, err := NewSecureChannel("opc.tcp://127.0.0.1", cliConn, &Config{
		SecurityPolicyURI: ua.SecurityPolicyURIBasic256Sha256,
		SecurityMode:      ua.MessageSecurityModeSignAndEncrypt,
		Certificate:       cliCert,
		LocalKey:          cliKey,
		RemoteCertificate: srvCert,
		Thumbprint:        uapolicy.Thumbprint(srvCert),
		// An hour, so that the client renews only when the test asks it to.
		Lifetime:       uint32(time.Hour / time.Millisecond),
		RequestTimeout: 2 * time.Second,
	}, make(chan error, 1))
	require.NoError(t, err)

	p := &renewalPair{
		client:     cli,
		server:     srv,
		clientTCP:  clientTCP,
		clientCert: cliCert,
		clientKey:  cliKey,
		serverCert: srvCert,
		serverErr:  make(chan error, 1),
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				p.serverErr <- fmt.Errorf("the server's receive loop panicked: %v", r)
				serverTCP.Close()
			}
		}()
		for {
			msg := srv.Receive(ctx)
			if msg.Err != nil {
				p.serverErr <- msg.Err
				// Closing the connection ends the client's wait for an
				// answer that will not come.
				serverTCP.Close()
				return
			}
			if msg.Request() == nil {
				continue // an OpenSecureChannel request, answered by Receive
			}
			resp := &ua.ReadResponse{
				ResponseHeader: &ua.ResponseHeader{
					Timestamp:          time.Now(),
					ServiceDiagnostics: &ua.DiagnosticInfo{},
					StringTable:        []string{},
					AdditionalHeader:   ua.NewExtensionObject(nil),
				},
			}
			if err := srv.SendResponseWithContext(ctx, msg.RequestID, resp); err != nil {
				p.serverErr <- err
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		clientTCP.Close()
		serverTCP.Close()
		wg.Wait()
		// Ends the client's renewal and expiration timers.
		close(cli.closing)
	})

	return p
}

// read sends a ReadRequest under the given token of the client, or under the
// client's active token when instance is nil, and waits for the answer.
func (p *renewalPair) read(instance *channelInstance) error {
	if instance == nil {
		var err error
		if instance, err = p.client.getActiveChannelInstance(); err != nil {
			return err
		}
	}
	ctx := context.Background()
	req := &ua.ReadRequest{}
	return p.client.sendRequestWithTimeout(ctx, req, p.client.nextRequestID(), instance, nil, p.client.cfg.RequestTimeout, func(ua.Response) error {
		return nil
	})
}

// serverSendsUnder returns the TokenId of the token the server secures its
// next message with.
func (p *renewalPair) serverSendsUnder(t *testing.T) uint32 {
	t.Helper()
	active, err := p.server.getActiveChannelInstance()
	require.NoError(t, err)
	return active.securityTokenID
}

// TestServerTokenRenewalOverTheWire runs a renewal between a client and a
// server channel with real keys. OPC 10000-6 §6.7.4 lets the client send
// under the old token until it expires, and makes the first message under
// the renewed token the point at which the server switches. A server that
// answers the renewal with the TokenId it already issued, or replaces the
// keys of the token in use, fails a client that picks its keys by TokenId.
func TestServerTokenRenewalOverTheWire(t *testing.T) {
	p := newRenewalPair(t)
	ctx := context.Background()

	require.NoError(t, p.client.Open(ctx))
	first, err := p.client.getActiveChannelInstance()
	require.NoError(t, err)
	require.Equal(t, uint32(7), first.securityTokenID)
	require.NoError(t, p.read(nil))

	require.NoError(t, p.client.Renew(ctx))
	renewed, err := p.client.getActiveChannelInstance()
	require.NoError(t, err)
	require.Equal(t, first.secureChannelID, renewed.secureChannelID, "a renewal keeps the SecureChannelId")
	require.NotEqual(t, first.securityTokenID, renewed.securityTokenID, "a renewal issues a new TokenId")

	// The client may still send under the old token, and the server
	// answers under it.
	require.NoError(t, p.read(first), "a request under the old token after the renewal")
	require.Equal(t, first.securityTokenID, p.serverSendsUnder(t))

	// The first request under the renewed token moves the server to it.
	require.NoError(t, p.read(renewed), "a request under the renewed token")
	require.Equal(t, renewed.securityTokenID, p.serverSendsUnder(t))
	require.NoError(t, p.read(renewed))

	// The old token is unknown from then on.
	require.Error(t, p.read(first), "a request under the old token after the switch")
	select {
	case err := <-p.serverErr:
		require.ErrorIs(t, err, ua.StatusBadSecureChannelTokenUnknown)
	case <-time.After(2 * time.Second):
		t.Fatal("the server did not refuse the old token")
	}
}

// renewalRequest returns the chunk of an OpenSecureChannel renewal request
// for the pair's channel under the given policy, signed and encrypted as the
// pair's client would send it. Under SecurityPolicy None the chunk carries
// no certificate and is neither signed nor encrypted.
func (p *renewalPair) renewalRequest(t *testing.T, policy string, mode ua.MessageSecurityMode) []byte {
	t.Helper()

	first, err := p.client.getActiveChannelInstance()
	require.NoError(t, err)
	p.client.sendMu.Lock()
	sequenceNumber := p.client.nextSequenceNumber()
	p.client.sendMu.Unlock()

	var cert, thumbprint, nonce []byte
	if policy != ua.SecurityPolicyURINone {
		cert, thumbprint = p.clientCert, uapolicy.Thumbprint(p.serverCert)
		nonce = make([]byte, 32)
		_, err := rand.Read(nonce)
		require.NoError(t, err)
	}

	m := &Message{
		MessageHeader: &MessageHeader{
			Header:                   NewHeader(MessageTypeOpenSecureChannel, ChunkTypeFinal, first.secureChannelID),
			AsymmetricSecurityHeader: NewAsymmetricSecurityHeader(policy, cert, thumbprint),
			SequenceHeader:           NewSequenceHeader(sequenceNumber, p.client.nextRequestID()),
		},
		TypeID: ua.NewFourByteExpandedNodeID(0, id.OpenSecureChannelRequest_Encoding_DefaultBinary),
		Service: &ua.OpenSecureChannelRequest{
			RequestHeader: &ua.RequestHeader{
				AuthenticationToken: ua.NewTwoByteNodeID(0),
				Timestamp:           time.Now(),
				AdditionalHeader:    ua.NewExtensionObject(nil),
			},
			RequestType:       ua.SecurityTokenRequestTypeRenew,
			SecurityMode:      mode,
			ClientNonce:       nonce,
			RequestedLifetime: uint32(time.Hour / time.Millisecond),
		},
	}
	chunks, err := m.EncodeChunks(math.MaxUint32)
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	if policy == ua.SecurityPolicyURINone {
		return chunks[0]
	}

	serverKey, err := uapolicy.PublicKey(p.serverCert)
	require.NoError(t, err)
	algo, err := uapolicy.Asymmetric(policy, p.clientKey, serverKey)
	require.NoError(t, err)
	enc := &channelInstance{
		sc:   &SecureChannel{cfg: &Config{SecurityPolicyURI: policy, SecurityMode: ua.MessageSecurityModeSignAndEncrypt}},
		algo: algo,
	}
	chunk, err := enc.signAndEncrypt(m, chunks[0])
	require.NoError(t, err)
	return chunk
}

// TestServerRefusesARenewalUnderAnotherPolicy verifies that a server channel
// opened under Basic256Sha256 refuses an OpenSecureChannel request under
// another SecurityPolicy, and that the server's receive loop returns the
// refusal as an error.
func TestServerRefusesARenewalUnderAnotherPolicy(t *testing.T) {
	requests := []struct {
		name   string
		policy string
		mode   ua.MessageSecurityMode
	}{
		{"None", ua.SecurityPolicyURINone, ua.MessageSecurityModeNone},
		{"Aes128_Sha256_RsaOaep", ua.SecurityPolicyURIAes128Sha256RsaOaep, ua.MessageSecurityModeSignAndEncrypt},
	}
	for _, req := range requests {
		t.Run(req.name, func(t *testing.T) {
			p := newRenewalPair(t)
			require.NoError(t, p.client.Open(context.Background()))
			require.NoError(t, p.read(nil))

			_, err := p.clientTCP.Write(p.renewalRequest(t, req.policy, req.mode))
			require.NoError(t, err)

			select {
			case err := <-p.serverErr:
				require.ErrorIs(t, err, ua.StatusBadSecurityPolicyRejected)
			case <-time.After(2 * time.Second):
				t.Fatal("the server did not refuse the request")
			}
			require.Equal(t, ua.SecurityPolicyURIBasic256Sha256, p.server.cfg.SecurityPolicyURI, "the channel's SecurityPolicy")
		})
	}
}

// TestServerTokenRenewedTwiceBeforeUse verifies a client that renews twice
// before it sends under either renewed token. Its next request, under the
// newest token, is answered, and the server then holds that token only.
func TestServerTokenRenewedTwiceBeforeUse(t *testing.T) {
	p := newRenewalPair(t)
	ctx := context.Background()

	require.NoError(t, p.client.Open(ctx))
	require.NoError(t, p.client.Renew(ctx))
	require.NoError(t, p.client.Renew(ctx))

	newest, err := p.client.getActiveChannelInstance()
	require.NoError(t, err)
	require.NoError(t, p.read(nil))
	require.Equal(t, newest.securityTokenID, p.serverSendsUnder(t))

	p.server.instancesMu.Lock()
	held := len(p.server.instances[newest.secureChannelID])
	p.server.instancesMu.Unlock()
	require.Equal(t, 1, held, "tokens the server holds")
}

// TestInstanceWithoutKeysFailsTheSecurityCheck verifies that an instance
// whose keys were never set answers a secured chunk with an error.
func TestInstanceWithoutKeysFailsTheSecurityCheck(t *testing.T) {
	s := &SecureChannel{cfg: &Config{
		SecurityPolicyURI: ua.SecurityPolicyURIBasic256Sha256,
		SecurityMode:      ua.MessageSecurityModeSignAndEncrypt,
	}}
	c := newChannelInstance(s)

	chunk := &MessageChunk{
		MessageHeader: &MessageHeader{
			Header:                   NewHeader(MessageTypeOpenSecureChannel, ChunkTypeFinal, 42),
			AsymmetricSecurityHeader: NewAsymmetricSecurityHeader(ua.SecurityPolicyURINone, nil, nil),
		},
	}
	_, err := c.verifyAndDecrypt(chunk, make([]byte, 512))
	require.ErrorIs(t, err, ua.StatusBadSecurityChecksFailed)

	m := &Message{MessageHeader: chunk.MessageHeader}
	_, err = c.signAndEncrypt(m, make([]byte, 512))
	require.ErrorIs(t, err, ua.StatusBadSecurityChecksFailed)
}
