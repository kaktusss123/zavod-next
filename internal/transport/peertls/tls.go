// Package peertls authenticates direct node connections independently of browser HTTPS.
package peertls

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/localkey"
)

var ErrKeyMismatch = fmt.Errorf("%w: peer key does not match the invitation", domain.ErrBadRequest)

// Fingerprint identifies a node across certificate renewals and address changes.
func Fingerprint(cert *x509.Certificate) string {
	digest := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(digest[:])
}

func identity(dir string) (tls.Certificate, error) {
	if dir == "" {
		return tls.Certificate{}, errors.New("direct peers require a data directory")
	}
	seed, err := localkey.LoadOrCreate(filepath.Join(dir, "peer-identity.key"))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load peer identity: %w", err)
	}
	key := ed25519.NewKeyFromSeed(seed)
	now := time.Now()
	template := &x509.Certificate{
		NotBefore:   now.Add(-24 * time.Hour),
		NotAfter:    now.AddDate(10, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

func verifyNode(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) != 1 {
		return errors.New("expected a single node certificate")
	}
	leaf := cs.PeerCertificates[0]
	now := time.Now()
	if leaf.PublicKeyAlgorithm != x509.Ed25519 || now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return errors.New("invalid or expired node certificate")
	}
	return nil
}

// Server requires possession of the client key. The join and connect handlers
// authorize that key using the one-time invitation and the resulting binding.
func Server(dir string) (*tls.Config, string, error) {
	cert, err := identity(dir)
	if err != nil {
		return nil, "", err
	}
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		Certificates:     []tls.Certificate{cert},
		ClientAuth:       tls.RequireAnyClientCert,
		VerifyConnection: verifyNode,
	}, Fingerprint(cert.Leaf), nil
}

func ValidatePin(pin string) error {
	if len(pin) == 2*sha256.Size && strings.ToLower(pin) == pin {
		if _, err := hex.DecodeString(pin); err == nil {
			return nil
		}
	}
	return fmt.Errorf("%w: invalid peer key fingerprint", domain.ErrBadRequest)
}

// Client uses the invitation's public key pin as the sole trust anchor.
func Client(dir, hubURL, pin string) (*http.Client, error) {
	u, err := url.Parse(hubURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: direct peer requires HTTPS", domain.ErrBadRequest)
	}
	if err := ValidatePin(pin); err != nil {
		return nil, err
	}
	cert, err := identity(dir)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// Direct nodes have no public CA or stable DNS name. VerifyConnection checks
		// the pinned key during the handshake, before HTTP can send an invitation.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || Fingerprint(cs.PeerCertificates[0]) != pin {
				return ErrKeyMismatch
			}
			return verifyNode(cs)
		},
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext:       (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSClientConfig:   cfg,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}
