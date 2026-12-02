package workspace

import (
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestReadPrivateUploadBlobDistinguishesReadErrorsFromSizeMismatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		reader    io.Reader
		cause     error
		forbidden bool
	}{
		{name: "I/O failure", reader: iotest.ErrReader(syscall.EIO), cause: syscall.EIO},
		{name: "I/O failure after expected bytes", reader: io.MultiReader(strings.NewReader("a"), iotest.ErrReader(syscall.EIO)), cause: syscall.EIO},
		{name: "canceled read", reader: iotest.ErrReader(context.Canceled), cause: context.Canceled},
		{name: "truncated blob", reader: strings.NewReader(""), cause: io.EOF, forbidden: true},
		{name: "grown blob", reader: strings.NewReader("ab"), cause: domain.ErrForbidden, forbidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readPrivateUploadBlob(context.Background(), tc.reader, 1)
			if got != nil || !errors.Is(err, tc.cause) || errors.Is(err, domain.ErrForbidden) != tc.forbidden {
				t.Fatalf("read data = %q, err = %v, want no bytes and cause %v (forbidden=%t)", got, err, tc.cause, tc.forbidden)
			}
		})
	}
}
