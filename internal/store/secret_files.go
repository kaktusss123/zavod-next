package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const secretExpiryFormat = "2006-01-02T15:04:05.000000000Z"

func formatSecretTime(t time.Time) string {
	return t.UTC().Format(secretExpiryFormat)
}

func ptrSecretTimeToNull(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: formatSecretTime(*t), Valid: true}
}

func secretFileFromRow(r db.SecretFile) (domain.SecretFileRecord, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.SecretFileRecord{}, fmt.Errorf("parse secret_file created_at: %w", err)
	}
	var expiresAt *time.Time
	if r.ExpiresAt.Valid && r.ExpiresAt.String != "" {
		t, err := parseTime(r.ExpiresAt.String)
		if err != nil {
			return domain.SecretFileRecord{}, fmt.Errorf("parse secret_file expires_at: %w", err)
		}
		expiresAt = &t
	}
	return domain.SecretFileRecord{
		SecretFile: domain.SecretFile{
			ID:               r.ID,
			SessionID:        r.SessionID,
			Name:             r.Name,
			SourceKind:       domain.SecretFileSourceKind(r.SourceKind),
			SourceRef:        r.SourceRef,
			SizeBytes:        r.SizeBytes,
			KeepUntilDeleted: r.KeepUntilDeleted != 0,
			CreatedAt:        createdAt,
			ExpiresAt:        expiresAt,
		},
		StorageName: r.StorageName,
	}, nil
}

// CreateSecretFileCommand persists secret file metadata and optional CommandIntake
// receipt atomically in a single writer transaction.
func (s *Store) CreateSecretFileCommand(
	ctx context.Context,
	cmd domain.CreateSecretFileCmd,
	storageName string,
	sizeBytes int64,
	intake *domain.IntakeIdentity,
) (domain.SecretFileRecord, error) {
	name, err := domain.ValidateSecretFileName(cmd.Name)
	if err != nil {
		return domain.SecretFileRecord{}, err
	}
	secretID := cmd.SecretID
	if secretID == "" {
		secretID = uuid.NewString()
	}
	if err := domain.ValidateSecretFileID(secretID); err != nil {
		return domain.SecretFileRecord{}, err
	}
	sourceKind := cmd.SourceKind
	if sourceKind == "" {
		sourceKind = domain.SecretFileSourceManual
	}

	var rec domain.SecretFileRecord
	err = s.withIntakeTx(ctx, intake, domain.IntakeCreateSecretFile, func(q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, cmd.SessionID); err != nil {
			return mapSQLiteErr(err, "validate secret file session")
		}
		now := s.now()
		var expiresAt *time.Time
		if !cmd.KeepUntilDeleted {
			exp := now.Add(domain.SecretFileDefaultTTL)
			expiresAt = &exp
		}
		if err := q.InsertSecretFile(ctx, db.InsertSecretFileParams{
			ID:               secretID,
			SessionID:        cmd.SessionID,
			Name:             name,
			SourceKind:       string(sourceKind),
			SourceRef:        cmd.SourceRef,
			StorageName:      storageName,
			SizeBytes:        sizeBytes,
			KeepUntilDeleted: boolToInt64(cmd.KeepUntilDeleted),
			CreatedAt:        formatSecretTime(now),
			ExpiresAt:        ptrSecretTimeToNull(expiresAt),
		}); err != nil {
			return mapSQLiteErr(err, "insert secret file")
		}
		rec = domain.SecretFileRecord{
			SecretFile: domain.SecretFile{
				ID:               secretID,
				SessionID:        cmd.SessionID,
				Name:             name,
				SourceKind:       sourceKind,
				SourceRef:        cmd.SourceRef,
				SizeBytes:        sizeBytes,
				KeepUntilDeleted: cmd.KeepUntilDeleted,
				CreatedAt:        now,
				ExpiresAt:        expiresAt,
			},
			StorageName: storageName,
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{
			SessionID: cmd.SessionID,
			ResultID:  rec.ID,
			State:     domain.IntakeApplied,
		}
	})
	return rec, err
}

// GetSecretFile loads one secret file record scoped strictly to sessionID.
func (s *Store) GetSecretFile(ctx context.Context, sessionID, secretID string) (domain.SecretFileRecord, error) {
	row, err := db.New(s.readers).GetSecretFile(ctx, db.GetSecretFileParams{
		ID:        secretID,
		SessionID: sessionID,
	})
	if err != nil {
		return domain.SecretFileRecord{}, mapSQLiteErr(err, "get secret file")
	}
	return secretFileFromRow(row)
}

// GetSecretFileBySource looks up a previously captured secret file by its durable source key.
func (s *Store) GetSecretFileBySource(
	ctx context.Context,
	sessionID string,
	sourceKind domain.SecretFileSourceKind,
	sourceRef string,
) (*domain.SecretFileRecord, error) {
	row, err := db.New(s.readers).GetSecretFileBySource(ctx, db.GetSecretFileBySourceParams{
		SessionID:  sessionID,
		SourceKind: string(sourceKind),
		SourceRef:  sourceRef,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "get secret file by source")
	}
	rec, err := secretFileFromRow(row)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListSecretFiles returns active (non-expired) secret file metadata for sessionID.
func (s *Store) ListSecretFiles(ctx context.Context, sessionID string) ([]domain.SecretFile, error) {
	var out []domain.SecretFile
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "list secret files session lookup")
		}
		rows, err := q.ListSessionSecretFiles(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list secret files: %w", err)
		}
		now := s.now()
		out = make([]domain.SecretFile, 0, len(rows))
		for _, r := range rows {
			rec, err := secretFileFromRow(r)
			if err != nil {
				return err
			}
			if rec.IsExpiredAt(now) {
				continue
			}
			out = append(out, rec.SecretFile)
		}
		return nil
	})
	return out, err
}

// UpdateSecretFileRetentionCommand toggles keep_until_deleted for a live secret file.
// Switching false->false preserves the existing expiry (never extends TTL).
// Switching true->false assigns a fresh 24h TTL from now.
// Expired secrets cannot be resurrected and return ErrNotFound.
func (s *Store) UpdateSecretFileRetentionCommand(
	ctx context.Context,
	sessionID, secretID string,
	keepUntilDeleted bool,
	intake *domain.IntakeIdentity,
) (domain.SecretFile, string, error) {
	var (
		updated       domain.SecretFile
		expiredToDrop string
	)
	err := s.withIntakeTx(ctx, intake, domain.IntakeUpdateSecretFile, func(q *db.Queries) error {
		row, err := q.GetSecretFile(ctx, db.GetSecretFileParams{
			ID:        secretID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "get secret file for retention update")
		}
		rec, err := secretFileFromRow(row)
		if err != nil {
			return err
		}
		now := s.now()
		if rec.IsExpiredAt(now) {
			expiredToDrop = rec.StorageName
			return fmt.Errorf("secret file %q has expired: %w", secretID, domain.ErrNotFound)
		}

		var nextExpires *time.Time
		switch {
		case keepUntilDeleted:
			nextExpires = nil
		case rec.KeepUntilDeleted:
			exp := now.Add(domain.SecretFileDefaultTTL)
			nextExpires = &exp
		default:
			nextExpires = rec.ExpiresAt
		}

		affected, err := q.UpdateSecretFileRetention(ctx, db.UpdateSecretFileRetentionParams{
			KeepUntilDeleted: boolToInt64(keepUntilDeleted),
			ExpiresAt:        ptrSecretTimeToNull(nextExpires),
			ID:               secretID,
			SessionID:        sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "update secret file retention")
		}
		if affected == 0 {
			return fmt.Errorf("update secret file %q: %w", secretID, domain.ErrNotFound)
		}
		rec.KeepUntilDeleted = keepUntilDeleted
		rec.ExpiresAt = nextExpires
		updated = rec.SecretFile
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{
			SessionID: sessionID,
			ResultID:  secretID,
			State:     domain.IntakeApplied,
		}
	})
	return updated, expiredToDrop, err
}

// DeleteSecretFileCommand deletes a session-scoped secret file row and returns its
// storage filename so the caller can immediately unlink the 0600 file on disk.
func (s *Store) DeleteSecretFileCommand(
	ctx context.Context,
	sessionID, secretID string,
	intake *domain.IntakeIdentity,
) (string, error) {
	var storageName string
	err := s.withIntakeTx(ctx, intake, domain.IntakeDeleteSecretFile, func(q *db.Queries) error {
		row, err := q.GetSecretFile(ctx, db.GetSecretFileParams{
			ID:        secretID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "get secret file for delete")
		}
		affected, err := q.DeleteSecretFile(ctx, db.DeleteSecretFileParams{
			ID:        secretID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "delete secret file")
		}
		if affected == 0 {
			return fmt.Errorf("delete secret file %q: %w", secretID, domain.ErrNotFound)
		}
		storageName = row.StorageName
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{
			SessionID: sessionID,
			ResultID:  secretID,
			State:     domain.IntakeApplied,
		}
	})
	return storageName, err
}

// PruneExpiredSecretFiles deletes all expired secret file rows from SQLite and
// returns their storage filenames so the owner can unlink them from disk.
func (s *Store) PruneExpiredSecretFiles(ctx context.Context) ([]string, error) {
	var removed []string
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListExpiredSecretFiles(ctx)
		if err != nil {
			return fmt.Errorf("list timed secret files: %w", err)
		}
		now := s.now()
		for _, r := range rows {
			if !r.ExpiresAt.Valid || r.ExpiresAt.String == "" {
				continue
			}
			exp, err := parseTime(r.ExpiresAt.String)
			if err != nil {
				continue
			}
			if now.Before(exp) {
				continue
			}
			affected, err := q.DeleteSecretFileByID(ctx, r.ID)
			if err != nil {
				return fmt.Errorf("delete expired secret file %q: %w", r.ID, err)
			}
			if affected > 0 {
				removed = append(removed, r.StorageName)
			}
		}
		return nil
	})
	return removed, err
}

// ListAllSecretStorageNames returns the set of storage filenames currently referenced
// by live SQLite secret_files rows, used on startup to clean up orphan files.
func (s *Store) ListAllSecretStorageNames(ctx context.Context) (map[string]struct{}, error) {
	names, err := db.New(s.readers).ListAllSecretStorageNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("list secret storage names: %w", err)
	}
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[n] = struct{}{}
	}
	return set, nil
}

// Now exposes the store's clock so engine TTL checks agree with store timestamps in tests.
func (s *Store) Now() time.Time {
	return s.now()
}

func marshalSecretFileRefs(refs []domain.SecretFileRef) (string, error) {
	if len(refs) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(refs)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func unmarshalSecretFileRefs(raw string) ([]domain.SecretFileRef, error) {
	if raw == "" || raw == "[]" || raw == "null" {
		return nil, nil
	}
	var refs []domain.SecretFileRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return refs, nil
}
