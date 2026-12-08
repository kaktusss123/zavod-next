package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PeerCommandFingerprint keeps a database dump from becoming an oracle for
// guesses about secret request bodies. The key is private owner configuration.
func (s *Store) PeerCommandFingerprint(body []byte) (string, error) {
	key, err := readIntakeKey(s.intakeKeyPath)
	if errors.Is(err, os.ErrNotExist) {
		if err := createIntakeKey(s.intakeKeyPath); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		key, err = readIntakeKey(s.intakeKeyPath)
	}
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(body)
	return fmt.Sprintf("%x", mac.Sum(nil)), nil
}

func readIntakeKey(path string) ([]byte, error) {
	file, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !file.Mode().IsRegular() || file.Mode().Perm() != 0o600 || file.Size() != sha256.Size {
		return nil, errors.New("invalid owner intake key")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != sha256.Size {
		return nil, errors.New("invalid owner intake key size")
	}
	return key, nil
}

func createIntakeKey(path string) error {
	var key [sha256.Size]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".intake-key-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(key[:]); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(parent.Sync(), parent.Close())
}
