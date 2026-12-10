// Copyright 2018-2020 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package uasc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uapolicy"
	"github.com/stretchr/testify/require"
)

// ecdsaServerCertificate returns a DER certificate with an ECDSA key, which
// no SecurityPolicy this package implements can use; see uapolicy.ErrNotRSA.
func ecdsaServerCertificate(t *testing.T) []byte {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "ecdsa server"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return cert
}

// TestSessionCryptoRejectsCertificateWithoutRSAKey checks that the session
// crypto helpers report a server certificate without an RSA key as an error
// instead of panicking on an unchecked key conversion.
func TestSessionCryptoRejectsCertificateWithoutRSAKey(t *testing.T) {
	cert := ecdsaServerCertificate(t)

	localKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	s := &SecureChannel{cfg: &Config{
		SecurityMode:      ua.MessageSecurityModeSignAndEncrypt,
		SecurityPolicyURI: ua.SecurityPolicyURIBasic256Sha256,
		LocalKey:          localKey,
		UserKey:           localKey,
	}}

	nonce := make([]byte, 32)
	signature := make([]byte, 256)

	_, _, err = s.NewSessionSignature(cert, nonce)
	require.ErrorIs(t, err, uapolicy.ErrNotRSA)

	err = s.VerifySessionSignature(cert, nonce, signature)
	require.ErrorIs(t, err, uapolicy.ErrNotRSA)

	_, _, err = s.EncryptUserPassword(ua.SecurityPolicyURIBasic256Sha256, "password", cert, nonce)
	require.ErrorIs(t, err, uapolicy.ErrNotRSA)

	_, _, err = s.NewUserTokenSignature(ua.SecurityPolicyURIBasic256Sha256, cert, nonce)
	require.ErrorIs(t, err, uapolicy.ErrNotRSA)
}

// TestVerifySessionSignatureWithCertificateChain checks the session
// signatures a peer may send when the local certificate is a chain, the
// leaf followed by its issuer. OPC 10000-4 §6.1.8: "The legacy Signature
// calculation method may use the entire chain passed in ServerCertificate
// or ClientCertificate parameters. For backward compatibility the
// calculation is first done with the leaf Certificate and then with the
// chain passed in the parameter."
//
// The signatures are made with crypto/rsa directly, RSASSA-PKCS1-v1_5 with
// SHA-256 as Basic256Sha256 defines, and not with this package.
func TestVerifySessionSignatureWithCertificateChain(t *testing.T) {
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "issuer"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	ca, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)

	localKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "local application"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	leaf, err := x509.CreateCertificate(rand.Reader, leafTmpl, caTmpl, &localKey.PublicKey, caKey)
	require.NoError(t, err)
	chain := append(append([]byte{}, leaf...), ca...)

	peerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	peerTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "peer application"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	peerCert, err := x509.CreateCertificate(rand.Reader, peerTmpl, peerTmpl, &peerKey.PublicKey, peerKey)
	require.NoError(t, err)

	nonce := []byte("0123456789abcdef0123456789abcdef")
	sign := func(cert []byte) []byte {
		digest := sha256.Sum256(append(append([]byte{}, cert...), nonce...))
		sig, err := rsa.SignPKCS1v15(rand.Reader, peerKey, crypto.SHA256, digest[:])
		require.NoError(t, err)
		return sig
	}

	s := &SecureChannel{cfg: &Config{
		SecurityPolicyURI: ua.SecurityPolicyURIBasic256Sha256,
		SecurityMode:      ua.MessageSecurityModeSignAndEncrypt,
		Certificate:       chain,
		LocalKey:          localKey,
	}}

	require.NoError(t, s.VerifySessionSignature(peerCert, nonce, sign(leaf)), "signature over the leaf")
	require.NoError(t, s.VerifySessionSignature(peerCert, nonce, sign(chain)), "signature over the chain")
	require.Error(t, s.VerifySessionSignature(peerCert, nonce, sign(ca)), "signature over the issuer alone")

	s.cfg.Certificate = leaf
	require.NoError(t, s.VerifySessionSignature(peerCert, nonce, sign(leaf)), "a single certificate")
	require.Error(t, s.VerifySessionSignature(peerCert, nonce, sign(chain)), "a single certificate, signature over other bytes")
}
