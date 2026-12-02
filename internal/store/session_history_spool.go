package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Bound temporary disk use for all concurrent history baselines of a store.
// The append-only event journal does not use this budget.
const maxHistorySpoolBytes int64 = 1 << 30

type historyBaselineSpool struct {
	budget *atomic.Int64
	memory bytes.Buffer
	file   *os.File
	size   int64
}

func (s *historyBaselineSpool) Write(p []byte) (int, error) {
	if s.file == nil {
		if len(p) <= historyPageTarget-s.memory.Len() {
			return s.memory.Write(p)
		}
		file, err := os.CreateTemp("", "zavod-session-history-*")
		if err != nil {
			return 0, fmt.Errorf("create session history spool: %w", err)
		}
		// The contents must not survive cancellation or a crash. Unlink the
		// private file immediately; it lives only while its descriptor is open.
		if err := os.Remove(file.Name()); err != nil {
			return 0, errors.Join(fmt.Errorf("unlink session history spool: %w", err), file.Close())
		}
		s.file = file
		_, err = s.writeFile(s.memory.Bytes())
		s.memory = bytes.Buffer{}
		if err != nil {
			return 0, err
		}
	}
	return s.writeFile(p)
}

func (s *historyBaselineSpool) writeFile(p []byte) (int, error) {
	size := int64(len(p))
	for {
		used := s.budget.Load()
		if size > maxHistorySpoolBytes-used {
			return 0, fmt.Errorf("temporary session history storage is full: %w", domain.ErrPayloadTooLarge)
		}
		if s.budget.CompareAndSwap(used, used+size) {
			break
		}
	}
	n, err := s.file.Write(p)
	s.size += int64(n)
	if int64(n) != size {
		s.budget.Add(int64(n) - size)
	}
	if err != nil {
		return n, fmt.Errorf("write session history spool: %w", err)
	}
	return n, nil
}

func (s *historyBaselineSpool) Reader() (io.Reader, error) {
	if s.file == nil {
		return bytes.NewReader(s.memory.Bytes()), nil
	}
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind session history spool: %w", err)
	}
	return s.file, nil
}

func (s *historyBaselineSpool) Close() error {
	s.memory = bytes.Buffer{}
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	s.budget.Add(-s.size)
	s.size = 0
	return err
}
