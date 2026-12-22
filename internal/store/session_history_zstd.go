package store

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	// maxDecodedChunkBytes caps decompression output for a single chunk/block
	// so a corrupted blob cannot exhaust process memory.
	maxDecodedChunkBytes = 32 << 20
)

var (
	zstdCodecOnce sync.Once
	zstdEnc       *zstd.Encoder
	zstdDec       *zstd.Decoder
	zstdCodecErr  error
)

func initZstdCodecs() error {
	zstdCodecOnce.Do(func() {
		zstdEnc, zstdCodecErr = zstd.NewWriter(
			nil,
			zstd.WithEncoderLevel(zstd.SpeedDefault),
			zstd.WithEncoderConcurrency(1),
		)
		if zstdCodecErr != nil {
			return
		}
		zstdDec, zstdCodecErr = zstd.NewReader(
			nil,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(maxDecodedChunkBytes),
		)
	})
	return zstdCodecErr
}

func zstdCompress(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return []byte{}, nil
	}
	if err := initZstdCodecs(); err != nil {
		return nil, fmt.Errorf("init zstd encoder: %w", err)
	}
	return zstdEnc.EncodeAll(src, make([]byte, 0, len(src)/3+64)), nil
}

func zstdDecompress(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return nil, nil
	}
	if err := initZstdCodecs(); err != nil {
		return nil, fmt.Errorf("init zstd decoder: %w", err)
	}
	out, err := zstdDec.DecodeAll(src, nil)
	if err != nil {
		return nil, fmt.Errorf("zstd decompress: %w", err)
	}
	if len(out) > maxDecodedChunkBytes {
		return nil, fmt.Errorf("decoded chunk size %d exceeds limit %d", len(out), maxDecodedChunkBytes)
	}
	return out, nil
}

func flateDecompress(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return nil, nil
	}
	r := flate.NewReader(bytes.NewReader(src))
	lr := io.LimitReader(r, maxDecodedChunkBytes+1)
	raw, err := io.ReadAll(lr)
	closeErr := r.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(raw) > maxDecodedChunkBytes {
		return nil, errors.New("decoded flate chunk exceeds size limit")
	}
	return raw, nil
}
