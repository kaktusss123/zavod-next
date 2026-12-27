package upload

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestReaderLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  io.Reader
		want string
		err  error
	}{
		{"exact", strings.NewReader("abc"), "abc", nil},
		{"over in one read", strings.NewReader("abcd"), "", domain.ErrPayloadTooLarge},
		{"over after reaching limit", iotest.OneByteReader(strings.NewReader("abcd")), "abc", domain.ErrPayloadTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Reader{R: tc.src, Limit: 3}
			got, err := io.ReadAll(r)
			if string(got) != tc.want || r.BytesRead != int64(len(tc.want)) || !errors.Is(err, tc.err) {
				t.Fatalf("got %q, count %d, err %v, want %q, count %d, err %v", got, r.BytesRead, err, tc.want, len(tc.want), tc.err)
			}
		})
	}
}
