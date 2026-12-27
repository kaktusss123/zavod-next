package upload

import (
	"io"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Reader tracks accepted bytes and probes past the limit to distinguish EOF from oversized uploads.
type Reader struct {
	R         io.Reader
	Limit     int64
	BytesRead int64
}

func (b *Reader) Read(p []byte) (int, error) {
	if b.Limit > 0 {
		remaining := b.Limit - b.BytesRead
		if remaining <= 0 {
			p = make([]byte, 1)
		} else if int64(len(p)) > remaining {
			p = p[:remaining+1]
		}
	}
	n, err := b.R.Read(p)
	if b.Limit > 0 && int64(n) > b.Limit-b.BytesRead {
		return 0, domain.ErrPayloadTooLarge
	}
	b.BytesRead += int64(n)
	return n, err
}
