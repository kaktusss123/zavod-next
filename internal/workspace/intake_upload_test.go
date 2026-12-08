package workspace_test

import (
	"context"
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
	mustNotExist(t, filepath.Join(registry, "command-"+testUUIDv7A))
	if err := inspector.ApplyIntakeUpload(ctx, sessionDir, testUUIDv7B, testUUIDv7C); err != nil {
		t.Fatal(err)
	}
	if err := inspector.PruneIntakeUploadStages(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, filepath.Join(registry, "command-"+testUUIDv7B))
	attachment, err := inspector.GetUpload(ctx, sessionDir, testUUIDv7C)
	if err != nil || attachment.ID != testUUIDv7C || attachment.SizeBytes != int64(len("staged attachment")) {
		t.Fatalf("published attachment after cleanup: %+v, %v", attachment, err)
	}
}
