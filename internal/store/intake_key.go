package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/localkey"
)

// PeerCommandFingerprint keeps a database dump from becoming an oracle for
// guesses about secret request bodies. The key is private owner configuration.
func (s *Store) PeerCommandFingerprint(body []byte) (string, error) {
	key, err := localkey.LoadOrCreate(s.intakeKeyPath)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(body)
	return fmt.Sprintf("%x", mac.Sum(nil)), nil
}
