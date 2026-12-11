package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) CreatePeerInvite(
	ctx context.Context,
	name, tokenHash string,
	expiresAt time.Time,
) (domain.PeerInvite, error) {
	return s.CreatePeerInviteCommand(ctx, name, tokenHash, expiresAt, nil)
}

func (s *Store) CreatePeerInviteCommand(ctx context.Context, name, tokenHash string, expiresAt time.Time, identity *domain.IntakeIdentity) (domain.PeerInvite, error) {
	now := s.now()
	inv := domain.PeerInvite{
		ID:        uuid.NewString(),
		Name:      name,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt.UTC(),
		CreatedAt: now,
	}

	err := s.withIntakeTx(ctx, identity, domain.IntakeInvite, func(q *db.Queries) error {
		return mapSQLiteErr(q.InsertPeerInvite(ctx, db.InsertPeerInviteParams{
			ID:        inv.ID,
			Name:      inv.Name,
			TokenHash: inv.TokenHash,
			ExpiresAt: formatTime(inv.ExpiresAt),
			CreatedAt: formatTime(inv.CreatedAt),
		}), "insert peer invite")
	}, func() domain.IntakeResult {
		return domain.IntakeResult{ResultID: inv.ID}
	})
	return inv, err
}

func validatePeerInviteRow(inv db.PeerInvite, now time.Time) error {
	if inv.ConsumedAt.Valid {
		return fmt.Errorf("peer invite already consumed: %w", domain.ErrUnauthorized)
	}
	expiresAt, err := parseTime(inv.ExpiresAt)
	if err != nil {
		return fmt.Errorf("parse invite expires_at: %w", err)
	}
	if !now.Before(expiresAt) {
		return fmt.Errorf("peer invite expired: %w", domain.ErrUnauthorized)
	}
	return nil
}

func (s *Store) VerifyPeerInvite(ctx context.Context, tokenHash string) error {
	inv, err := db.New(s.readers).GetPeerInviteByTokenHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("peer invite not found: %w", domain.ErrUnauthorized)
		}
		return fmt.Errorf("get peer invite: %w", err)
	}
	return validatePeerInviteRow(inv, s.now())
}

func (s *Store) ConsumePeerInvite(
	ctx context.Context,
	tokenHash string,
	peer domain.Peer,
) (domain.Peer, error) {
	var created domain.Peer

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		inv, err := q.GetPeerInviteByTokenHash(ctx, tokenHash)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("peer invite not found: %w", domain.ErrUnauthorized)
			}
			return fmt.Errorf("get peer invite: %w", err)
		}
		now := s.now()
		if err := validatePeerInviteRow(inv, now); err != nil {
			return err
		}

		affected, err := q.ConsumePeerInviteByID(ctx, db.ConsumePeerInviteByIDParams{
			ConsumedAt: sql.NullString{String: formatTime(now), Valid: true},
			ID:         inv.ID,
		})
		if err != nil {
			return fmt.Errorf("consume peer invite: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("peer invite already consumed: %w", domain.ErrUnauthorized)
		}

		if peer.PeerID == "" {
			peer.PeerID = uuid.NewString()
		}
		if peer.Name == "" {
			peer.Name = inv.Name
		}
		if peer.Role == "" {
			peer.Role = domain.PeerRoleNode
		}

		inserted, err := q.InsertPeer(ctx, db.InsertPeerParams{
			PeerID:         peer.PeerID,
			Name:           peer.Name,
			Role:           string(peer.Role),
			CredentialHash: peer.CredentialHash,
			LastSeenAt:     ptrTimeToNull(peer.LastSeenAt),
			RevokedAt:      ptrTimeToNull(peer.RevokedAt),
		})
		if err != nil {
			return mapSQLiteErr(err, "insert peer")
		}
		if inserted == 0 {
			return fmt.Errorf("%w: active peer %q already exists", domain.ErrConflict, peer.PeerID)
		}

		created = peer
		return nil
	})
	return created, err
}

func (s *Store) VerifyPeerCredential(ctx context.Context, credentialHash string) (*domain.Peer, error) {
	row, err := db.New(s.readers).GetActivePeerByCredentialHash(ctx, credentialHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("verify peer credential: %w", domain.ErrUnauthorized)
		}
		return nil, fmt.Errorf("verify peer credential: %w", err)
	}
	peer, err := peerFromRow(row)
	if err != nil {
		return nil, err
	}
	return &peer, nil
}

func (s *Store) TouchPeer(ctx context.Context, peerID string, at time.Time) error {
	if at.IsZero() {
		at = s.now()
	}
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		affected, err := q.TouchPeerByID(ctx, db.TouchPeerByIDParams{
			LastSeenAt: sql.NullString{String: formatTime(at), Valid: true},
			PeerID:     peerID,
		})
		if err != nil {
			return fmt.Errorf("touch peer: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("touch peer %q: %w", peerID, domain.ErrNotFound)
		}
		return nil
	})
}

func (s *Store) ListPeers(ctx context.Context) ([]domain.Peer, error) {
	rows, err := db.New(s.readers).ListPeers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}
	out := make([]domain.Peer, 0, len(rows))
	for _, r := range rows {
		p, err := peerFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) RevokePeer(ctx context.Context, peerID string) error {
	return s.RevokePeerBindingCommand(ctx, peerID, "", nil)
}

func (s *Store) RevokePeerBindingCommand(ctx context.Context, peerID, bindingID string, identity *domain.IntakeIdentity) error {
	return s.withIntakeTx(ctx, identity, domain.IntakeDisconnect, func(q *db.Queries) error {
		if identity != nil {
			hash, err := q.GetPeerCredentialHashByID(ctx, peerID)
			if err != nil {
				return mapSQLiteErr(err, "find inbound peer binding")
			}
			if domain.PeerBindingID(hash) != bindingID {
				return fmt.Errorf("%w: inbound peer binding changed", domain.ErrConflict)
			}
		}
		affected, err := q.RevokePeerByID(ctx, db.RevokePeerByIDParams{
			RevokedAt: sql.NullString{String: formatTime(s.now()), Valid: true},
			PeerID:    peerID,
		})
		if err != nil {
			return fmt.Errorf("revoke peer: %w", err)
		}
		if affected > 0 {
			return nil
		}
		exists, err := q.PeerExists(ctx, peerID)
		if err != nil {
			return fmt.Errorf("check peer exists: %w", err)
		}
		if exists == 0 {
			return fmt.Errorf("revoke peer %q: %w", peerID, domain.ErrNotFound)
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{ResultID: bindingID}
	})
}

func (s *Store) CreateAuthSession(ctx context.Context, label, tokenHash string) (domain.AuthSession, error) {
	now := s.now()
	sess := domain.AuthSession{
		ID:         uuid.NewString(),
		Label:      label,
		TokenHash:  tokenHash,
		CreatedAt:  now,
		LastUsedAt: now,
	}

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		return mapSQLiteErr(q.InsertAuthSession(ctx, db.InsertAuthSessionParams{
			ID:                  sess.ID,
			Label:               sess.Label,
			TokenHash:           sess.TokenHash,
			CreatedAt:           formatTime(sess.CreatedAt),
			LastUsedAt:          formatTime(sess.LastUsedAt),
			ExchangeExpiresAtNs: sql.NullInt64{},
		}), "insert auth session")
	})
	return sess, err
}

func (s *Store) CreateAuthLink(
	ctx context.Context,
	label, pendingHash string,
	ttl time.Duration,
) (domain.AuthSession, error) {
	if pendingHash == "" || ttl <= 0 {
		return domain.AuthSession{}, fmt.Errorf("%w: pending hash and positive ttl are required", domain.ErrBadRequest)
	}
	var sess domain.AuthSession
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		now := s.now()
		exp := now.Add(ttl).UTC()
		sess = domain.AuthSession{
			ID:                uuid.NewString(),
			Label:             label,
			TokenHash:         pendingHash,
			CreatedAt:         now,
			LastUsedAt:        now,
			ExchangeExpiresAt: &exp,
		}
		return mapSQLiteErr(q.InsertAuthSession(ctx, db.InsertAuthSessionParams{
			ID:                  sess.ID,
			Label:               sess.Label,
			TokenHash:           sess.TokenHash,
			CreatedAt:           formatTime(sess.CreatedAt),
			LastUsedAt:          formatTime(sess.LastUsedAt),
			ExchangeExpiresAtNs: sql.NullInt64{Int64: exp.UnixNano(), Valid: true},
		}), "insert auth link")
	})
	return sess, err
}

func (s *Store) RedeemAuthLink(
	ctx context.Context,
	sessionID, pendingHash, newTokenHash string,
) (*domain.AuthSession, error) {
	if sessionID == "" || pendingHash == "" || newTokenHash == "" {
		return nil, fmt.Errorf("redeem auth link: %w", domain.ErrUnauthorized)
	}

	var out *domain.AuthSession
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		// Sample Store server time inside the acquired writer transaction so a caller
		// waiting on the SQLite writer lock cannot slip past the expiry boundary.
		now := s.now()
		row, err := q.RedeemAuthLink(ctx, db.RedeemAuthLinkParams{
			TokenHash:           newTokenHash,
			LastUsedAt:          formatTime(now),
			ID:                  sessionID,
			TokenHash_2:         pendingHash,
			ExchangeExpiresAtNs: sql.NullInt64{Int64: now.UnixNano(), Valid: true},
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("redeem auth link: %w", domain.ErrUnauthorized)
			}
			return fmt.Errorf("redeem auth link: %w", err)
		}
		sess, err := authSessionFromRow(row)
		if err != nil {
			return err
		}
		out = &sess
		return nil
	})
	return out, err
}

func (s *Store) TouchAuthSession(
	ctx context.Context,
	tokenHash string,
	at time.Time,
) (*domain.AuthSession, error) {
	if at.IsZero() {
		at = s.now()
	}

	var out *domain.AuthSession
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		row, err := q.TouchAuthSessionByTokenHash(ctx, db.TouchAuthSessionByTokenHashParams{
			LastUsedAt: formatTime(at),
			TokenHash:  tokenHash,
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("touch auth session: %w", domain.ErrUnauthorized)
			}
			return fmt.Errorf("touch auth session: %w", err)
		}
		sess, err := authSessionFromRow(row)
		if err != nil {
			return err
		}
		out = &sess
		return nil
	})
	return out, err
}

// ListAuthSessions returns active and pending devices without credential hashes.
func (s *Store) ListAuthSessions(ctx context.Context) ([]domain.AuthSession, error) {
	rows, err := s.readers.QueryContext(ctx, `
        SELECT id, label, created_at, last_used_at, exchange_expires_at_ns
        FROM auth_sessions
        WHERE revoked_at IS NULL AND (exchange_expires_at_ns IS NULL OR exchange_expires_at_ns > ?)
        ORDER BY created_at DESC, id`, s.now().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list auth sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.AuthSession
	for rows.Next() {
		var row db.AuthSession
		if err := rows.Scan(&row.ID, &row.Label, &row.CreatedAt, &row.LastUsedAt, &row.ExchangeExpiresAtNs); err != nil {
			return nil, fmt.Errorf("scan auth session: %w", err)
		}
		session, err := authSessionFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}

// AuthSessionActive checks a previously authenticated session without extending it.
func (s *Store) AuthSessionActive(ctx context.Context, sessionID string) (bool, error) {
	var active bool
	err := s.readers.QueryRowContext(ctx, `
        SELECT EXISTS(SELECT 1 FROM auth_sessions
            WHERE id = ? AND revoked_at IS NULL AND exchange_expires_at_ns IS NULL)`, sessionID).Scan(&active)
	return active, err
}

func (s *Store) RevokeAuthSession(ctx context.Context, sessionID string) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		affected, err := q.RevokeAuthSessionByID(ctx, db.RevokeAuthSessionByIDParams{
			RevokedAt: sql.NullString{String: formatTime(s.now()), Valid: true},
			ID:        sessionID,
		})
		if err != nil {
			return fmt.Errorf("revoke auth session: %w", err)
		}
		if affected > 0 {
			return nil
		}
		exists, err := q.AuthSessionExists(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("check auth session exists: %w", err)
		}
		if exists == 0 {
			return fmt.Errorf("revoke auth session %q: %w", sessionID, domain.ErrNotFound)
		}
		return nil
	})
}

func peerFromRow(r db.Peer) (domain.Peer, error) {
	lastSeen, err := nullTimeToPtr(r.LastSeenAt)
	if err != nil {
		return domain.Peer{}, fmt.Errorf("parse peer last_seen_at: %w", err)
	}
	revokedAt, err := nullTimeToPtr(r.RevokedAt)
	if err != nil {
		return domain.Peer{}, fmt.Errorf("parse peer revoked_at: %w", err)
	}
	return domain.Peer{
		PeerID:         r.PeerID,
		Name:           r.Name,
		Role:           domain.PeerRole(r.Role),
		CredentialHash: r.CredentialHash,
		LastSeenAt:     lastSeen,
		RevokedAt:      revokedAt,
	}, nil
}

func authSessionFromRow(r db.AuthSession) (domain.AuthSession, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.AuthSession{}, fmt.Errorf("parse auth_session created_at: %w", err)
	}
	lastUsedAt, err := parseTime(r.LastUsedAt)
	if err != nil {
		return domain.AuthSession{}, fmt.Errorf("parse auth_session last_used_at: %w", err)
	}
	revokedAt, err := nullTimeToPtr(r.RevokedAt)
	if err != nil {
		return domain.AuthSession{}, fmt.Errorf("parse auth_session revoked_at: %w", err)
	}
	var exchangeExpiresAt *time.Time
	if r.ExchangeExpiresAtNs.Valid {
		t := time.Unix(0, r.ExchangeExpiresAtNs.Int64).UTC()
		exchangeExpiresAt = &t
	}
	return domain.AuthSession{
		ID:                r.ID,
		Label:             r.Label,
		TokenHash:         r.TokenHash,
		CreatedAt:         createdAt,
		LastUsedAt:        lastUsedAt,
		RevokedAt:         revokedAt,
		ExchangeExpiresAt: exchangeExpiresAt,
	}, nil
}

func (s *Store) RevokePeerInviteCommand(ctx context.Context, inviteID string, identity *domain.IntakeIdentity) error {
	return s.withIntakeTx(ctx, identity, domain.IntakeRevokeInvite, func(q *db.Queries) error {
		affected, err := q.RevokePeerInviteByID(ctx, db.RevokePeerInviteByIDParams{
			ID: inviteID, ConsumedAt: sql.NullString{String: formatTime(s.now()), Valid: true},
		})
		if err != nil {
			return fmt.Errorf("revoke peer invite: %w", err)
		}
		if affected != 0 {
			return nil
		}
		exists, err := q.PeerInviteExists(ctx, inviteID)
		if err != nil {
			return fmt.Errorf("check peer invite: %w", err)
		}
		if exists == 0 {
			return domain.ErrNotFound
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{ResultID: inviteID}
	})
}

func (s *Store) BeginPeerIntake(ctx context.Context, identity domain.IntakeIdentity, targetID string) error {
	return s.withIntakeTx(ctx, &identity, identity.Operation, func(*db.Queries) error {
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{ResultID: targetID, State: domain.IntakeAccepted}
	})
}

func (s *Store) PendingPeerIntake(ctx context.Context) ([]domain.PendingIntake, error) {
	rows, err := db.New(s.readers).ListPendingPeerCommands(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending peer commands: %w", err)
	}
	result := make([]domain.PendingIntake, 0, len(rows))
	for _, row := range rows {
		result = append(result, domain.PendingIntake{
			Address:   domain.IntakeAddress{NodeID: row.NodeID, NodeEpoch: row.NodeEpoch, CommandID: row.CommandID},
			Operation: domain.IntakeOperation(row.Operation), ResultID: row.ResultID, WritePossible: row.WritePossible != 0,
		})
	}
	return result, nil
}
