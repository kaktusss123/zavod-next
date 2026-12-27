package drivertest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type inputSizer interface {
	CheckInputSize(string, bool, domain.LaunchSpec, domain.InputMode) (func(domain.AttachmentRef) error, error)
}

func CheckDefaultInlineImageLimits(t *testing.T, drv inputSizer) {
	t.Helper()
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}

	add, err := drv.CheckInputSize("compare screenshots", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize envelope: %v", err)
	}
	for i := range 3 {
		if err := add(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/shot-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    2 << 20,
		}); err != nil {
			t.Fatalf("2 MiB image #%d rejected under default write limit: %v", i, err)
		}
	}

	addSingle, err := drv.CheckInputSize("one huge image", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize single: %v", err)
	}
	if err := addSingle(domain.AttachmentRef{
		RelativePath: "uploads/huge.png",
		MimeType:     "image/png",
		SizeBytes:    domain.MaxInlineImageBytes + 1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("single image above 10 MiB err = %v, want ErrPayloadTooLarge", err)
	}

	// Exact 48 MiB raw inline images (4 x 10 MiB + 8 MiB) plus user text and a 56 KiB brief fit under the 68 MiB write limit.
	promptWithBrief := strings.Repeat("b", 56<<10) + "\nCompare all five screenshots"
	addExactTurn, err := drv.CheckInputSize(promptWithBrief, true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize exact 48 MiB turn: %v", err)
	}
	for i := range 4 {
		if err := addExactTurn(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/exact-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    domain.MaxInlineImageBytes,
		}); err != nil {
			t.Fatalf("10 MiB image #%d failed: %v", i, err)
		}
	}
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/exact-4.png",
		MimeType:     "image/png",
		SizeBytes:    8 << 20,
	}); err != nil {
		t.Fatalf("exact 48 MiB total with text+brief rejected: %v", err)
	}

	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/overflow-1b.png",
		MimeType:     "image/png",
		SizeBytes:    1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("48 MiB + 1 byte err = %v, want ErrPayloadTooLarge", err)
	}
}
