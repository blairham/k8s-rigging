// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package secret

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/k8s-rigging/stack"
)

// clockSkew backdates every certificate, so a node whose clock runs a
// little behind still accepts it.
const clockSkew = time.Hour

// authority is the environment's certificate authority.
type authority struct {
	cert    *x509.Certificate
	key     crypto.Signer
	certPEM []byte
	keyPEM  []byte
	// reused is true when the authority already existed, so the certificates
	// it signed before can be kept.
	reused bool
}

func (a *authority) data() map[string][]byte {
	return map[string][]byte{"tls.crt": a.certPEM, "tls.key": a.keyPEM, "ca.crt": a.certPEM}
}

// parseAuthority reads an existing CA Secret, and reports whether it is
// still good: a CA certificate whose key matches, not yet in its last third.
func parseAuthority(s *corev1.Secret, now time.Time) (*authority, bool) {
	cert, err := parseCert(s.Data["tls.crt"])
	if err != nil || !cert.IsCA || renewDue(cert, now) {
		return nil, false
	}
	key, err := parseKey(s.Data["tls.key"])
	if err != nil || !publicKeyMatches(cert, key) {
		return nil, false
	}
	return &authority{cert: cert, key: key, certPEM: s.Data["tls.crt"], keyPEM: s.Data["tls.key"], reused: true}, true
}

func newAuthority(r io.Reader, name string, now time.Time) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := serialNumber(r)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name + " CA"},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(AuthorityValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, err
	}
	return &authority{cert: cert, key: key, certPEM: encodeCert(der), keyPEM: keyPEM}, nil
}

// issue signs a server certificate for a TLS source.
func (a *authority) issue(r io.Reader, src *stack.TLS, now time.Time) (map[string][]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := serialNumber(r)
	if err != nil {
		return nil, err
	}
	cn := src.CommonName
	if cn == "" && len(src.Hosts) > 0 {
		cn = src.Hosts[0]
	}
	notAfter := now.Add(src.Validity)
	if notAfter.After(a.cert.NotAfter) {
		notAfter = a.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     slices.Clone(src.Hosts),
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, key.Public(), a.key)
	if err != nil {
		return nil, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"tls.crt": encodeCert(der), "tls.key": keyPEM, "ca.crt": a.certPEM}, nil
}

// leafValid reports whether an existing TLS Secret can be kept: signed by
// the authority, for exactly these hosts, with its key, and not yet in the
// last third of its lifetime.
func leafValid(s *corev1.Secret, ca *authority, hosts []string, now time.Time) bool {
	cert, err := parseCert(s.Data["tls.crt"])
	if err != nil || renewDue(cert, now) || cert.CheckSignatureFrom(ca.cert) != nil {
		return false
	}
	if !bytes.Equal(s.Data["ca.crt"], ca.certPEM) {
		return false
	}
	if !slices.Equal(slices.Sorted(slices.Values(cert.DNSNames)), slices.Sorted(slices.Values(hosts))) {
		return false
	}
	key, err := parseKey(s.Data["tls.key"])
	return err == nil && publicKeyMatches(cert, key)
}

func renewDue(cert *x509.Certificate, now time.Time) bool {
	life := cert.NotAfter.Sub(cert.NotBefore)
	return now.Before(cert.NotBefore) || now.After(cert.NotAfter.Add(-life/renewDivisor))
}

func publicKeyMatches(cert *x509.Certificate, key crypto.Signer) bool {
	pub, ok := cert.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	return ok && pub.Equal(key.Public())
}

func serialNumber(r io.Reader) (*big.Int, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	b[0] &= 0x7f // positive
	return new(big.Int).SetBytes(b), nil
}

func encodeCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func parseCert(data []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("not a PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

func parseKey(data []byte) (crypto.Signer, error) {
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "PRIVATE KEY" {
		return nil, errors.New("not a PEM private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("the key cannot sign")
	}
	return s, nil
}

// alphabet is what generated values are made of.
const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomString draws n characters from alphabet, rejecting bytes that would
// bias the draw.
func randomString(r io.Reader, n int) ([]byte, error) {
	const limit = 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n)
	for len(out) < n {
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return out, nil
}
