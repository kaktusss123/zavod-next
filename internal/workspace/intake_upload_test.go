package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestPruneUploadStagesKeepsOnlyPendingPreparation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	inspector := workspace.New(dataDir)
	const sessionID = "upload-intake-test"
	sessionDir := mustEnsureSessionDir(t, inspector, sessionID)

	for _, commandID := range []string{testUUIDv7A, testUUIDv7B} {
		err := inspector.PrepareIntakeUpload(ctx, sessionDir, domain.IntakeUploadRequest{
			Address: domain.IntakeAddress{CommandID: commandID}, SessionID: sessionID,
			AttachmentID: testUUIDv7C, Filename: "sample.txt", MIMEType: "text/plain",
		}, []byte("staged attachment"))
		if err != nil {
			t.Fatal(err)
		}
	}

	pending := []domain.PendingIntake{{
		Operation: domain.IntakeUpload, SessionID: sessionID,
		Address: domain.IntakeAddress{CommandID: testUUIDv7B},
	}}
	if err := inspector.PruneIntakeUploadStages(ctx, pending); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(dataDir, "upload-registry", sessionID)
	mustNotExist(t, filepath.Join(registry, "command-"+testUUIDv7A+".stage.json"))
	mustNotExist(t, filepath.Join(sessionDir, "uploads", ".intake-"+testUUIDv7A+".tmp"))
	if err := inspector.ApplyIntakeUpload(ctx, sessionDir, testUUIDv7B, testUUIDv7C); err != nil {
		t.Fatal(err)
	}
	if err := inspector.PruneIntakeUploadStages(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, filepath.Join(registry, "command-"+testUUIDv7B+".stage.json"))
	mustNotExist(t, filepath.Join(sessionDir, "uploads", ".intake-"+testUUIDv7B+".tmp"))
	attachment, err := inspector.GetUpload(ctx, sessionDir, testUUIDv7C)
	if err != nil || attachment.ID != testUUIDv7C || attachment.SizeBytes != int64(len("staged attachment")) {
		t.Fatalf("published attachment after cleanup: %+v, %v", attachment, err)
	}
}

func TestIntakeUploadRejectsSymlinkedUploadsDirInsideDataDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("prepare_rejects_symlinked_uploads_dir", func(t *testing.T) {
		dataDir := t.TempDir()
		inspector := workspace.New(dataDir)
		sessionA := mustEnsureSessionDir(t, inspector, "session-a")
		_ = mustEnsureSessionDir(t, inspector, "session-b")

		uploadsA := filepath.Join(sessionA, "uploads")
		if err := os.RemoveAll(uploadsA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "session-b", "uploads"), uploadsA); err != nil {
			t.Fatal(err)
		}

		err := inspector.PrepareIntakeUpload(ctx, sessionA, domain.IntakeUploadRequest{
			Address:      domain.IntakeAddress{CommandID: testUUIDv7A},
			SessionID:    "session-a",
			AttachmentID: testUUIDv7C,
			Filename:     "escape.txt",
			MIMEType:     "text/plain",
		}, []byte("secret"))
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("PrepareIntakeUpload with symlinked uploads dir: got %v, want ErrForbidden", err)
		}
	})

	t.Run("apply_rejects_symlinked_uploads_dir_and_does_not_write_sibling", func(t *testing.T) {
		dataDir := t.TempDir()
		inspector := workspace.New(dataDir)
		sessionA := mustEnsureSessionDir(t, inspector, "session-a")
		sessionB := mustEnsureSessionDir(t, inspector, "session-b")
		uploadsB := filepath.Join(sessionB, "uploads")

		err := inspector.PrepareIntakeUpload(ctx, sessionA, domain.IntakeUploadRequest{
			Address:      domain.IntakeAddress{CommandID: testUUIDv7A},
			SessionID:    "session-a",
			AttachmentID: testUUIDv7C,
			Filename:     "escape.txt",
			MIMEType:     "text/plain",
		}, []byte("secret"))
		if err != nil {
			t.Fatal(err)
		}

		uploadsA := filepath.Join(sessionA, "uploads")
		if err := os.RemoveAll(uploadsA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "session-b", "uploads"), uploadsA); err != nil {
			t.Fatal(err)
		}

		err = inspector.ApplyIntakeUpload(ctx, sessionA, testUUIDv7A, testUUIDv7C)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ApplyIntakeUpload with symlinked uploads dir: got %v, want ErrForbidden", err)
		}
		mustNotExist(t, filepath.Join(uploadsB, testUUIDv7C+"-escape.txt"))
	})

	t.Run("apply_rejects_foreign_same_name_file_even_with_identical_bytes", func(t *testing.T) {
		dataDir := t.TempDir()
		inspector := workspace.New(dataDir)
		sessionA := mustEnsureSessionDir(t, inspector, "session-a")
		payload := []byte("same bytes")

		if err := inspector.PrepareIntakeUpload(ctx, sessionA, domain.IntakeUploadRequest{
			Address:      domain.IntakeAddress{CommandID: testUUIDv7A},
			SessionID:    "session-a",
			AttachmentID: testUUIDv7C,
			Filename:     "collide.txt",
			MIMEType:     "text/plain",
		}, payload); err != nil {
			t.Fatal(err)
		}

		foreignPath := filepath.Join(sessionA, "uploads", testUUIDv7C+"-collide.txt")
		if err := os.WriteFile(foreignPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		beforeInfo, err := os.Lstat(foreignPath)
		if err != nil {
			t.Fatal(err)
		}

		err = inspector.ApplyIntakeUpload(ctx, sessionA, testUUIDv7A, testUUIDv7C)
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("ApplyIntakeUpload with foreign same-name file: got %v, want ErrConflict", err)
		}
		afterInfo, err := os.Lstat(foreignPath)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(beforeInfo, afterInfo) {
			t.Fatal("foreign file inode was replaced")
		}
	})

	t.Run("apply_retry_is_idempotent_for_own_prepared_inode", func(t *testing.T) {
		dataDir := t.TempDir()
		inspector := workspace.New(dataDir)
		sessionA := mustEnsureSessionDir(t, inspector, "session-a")

		if err := inspector.PrepareIntakeUpload(ctx, sessionA, domain.IntakeUploadRequest{
			Address:      domain.IntakeAddress{CommandID: testUUIDv7A},
			SessionID:    "session-a",
			AttachmentID: testUUIDv7C,
			Filename:     "retry.txt",
			MIMEType:     "text/plain",
		}, []byte("retry bytes")); err != nil {
			t.Fatal(err)
		}

		if err := inspector.ApplyIntakeUpload(ctx, sessionA, testUUIDv7A, testUUIDv7C); err != nil {
			t.Fatalf("first ApplyIntakeUpload: %v", err)
		}
		publicPath := filepath.Join(sessionA, "uploads", testUUIDv7C+"-retry.txt")
		firstInfo, err := os.Lstat(publicPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := inspector.ApplyIntakeUpload(ctx, sessionA, testUUIDv7A, testUUIDv7C); err != nil {
			t.Fatalf("second ApplyIntakeUpload (recovery retry): %v", err)
		}
		secondInfo, err := os.Lstat(publicPath)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(firstInfo, secondInfo) {
			t.Fatal("recovery retry changed published inode")
		}
	})
}
