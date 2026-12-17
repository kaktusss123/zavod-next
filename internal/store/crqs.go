package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

type crqQueryRowScanner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (s *Store) ListSessionChangeRequests(ctx context.Context, sessionID string) ([]domain.ChangeRequest, error) {
	return listSessionChangeRequestsQuery(ctx, s.readers, sessionID)
}

func listSessionChangeRequestsQuery(ctx context.Context, q crqQueryRowScanner, sessionID string) ([]domain.ChangeRequest, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT provider, host, repo_path, number, project_name, branch, title, url, state, ci_state, ci_url, ci_run_id, source, updated_at
		FROM session_crqs
		WHERE session_id = ?
		ORDER BY provider ASC, host ASC, repo_path ASC, number ASC
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list session crqs: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var out []domain.ChangeRequest
	for rows.Next() {
		crq, err := scanChangeRequestRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, crq)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session crqs: %w", err)
	}
	return out, nil
}

func listAllSessionChangeRequestsQuery(ctx context.Context, q crqQueryRowScanner) (map[string][]domain.ChangeRequest, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_id, provider, host, repo_path, number, project_name, branch, title, url, state, ci_state, ci_url, ci_run_id, source, updated_at
		FROM session_crqs
		ORDER BY session_id ASC, provider ASC, host ASC, repo_path ASC, number ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list all session crqs: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	bySession := make(map[string][]domain.ChangeRequest)
	for rows.Next() {
		var (
			sessionID     string
			provider      string
			state         string
			ciState       string
			source        string
			updatedAtText string
			crq           domain.ChangeRequest
		)
		if err := rows.Scan(
			&sessionID,
			&provider,
			&crq.Host,
			&crq.RepoPath,
			&crq.Number,
			&crq.ProjectName,
			&crq.Branch,
			&crq.Title,
			&crq.URL,
			&state,
			&ciState,
			&crq.CIURL,
			&crq.CIRunID,
			&source,
			&updatedAtText,
		); err != nil {
			return nil, fmt.Errorf("scan all session crqs: %w", err)
		}
		updatedAt, err := parseTime(updatedAtText)
		if err != nil {
			return nil, fmt.Errorf("parse crq updated_at: %w", err)
		}
		crq.Provider = domain.ForgeProvider(provider)
		crq.State = domain.ChangeRequestState(state)
		crq.CIState = domain.ChangeRequestCIState(ciState)
		crq.Source = domain.ChangeRequestSource(source)
		crq.UpdatedAt = updatedAt
		bySession[sessionID] = append(bySession[sessionID], crq)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate all session crqs: %w", err)
	}
	return bySession, nil
}

func scanChangeRequestRow(rows *sql.Rows) (domain.ChangeRequest, error) {
	var (
		provider      string
		state         string
		ciState       string
		source        string
		updatedAtText string
		crq           domain.ChangeRequest
	)
	if err := rows.Scan(
		&provider,
		&crq.Host,
		&crq.RepoPath,
		&crq.Number,
		&crq.ProjectName,
		&crq.Branch,
		&crq.Title,
		&crq.URL,
		&state,
		&ciState,
		&crq.CIURL,
		&crq.CIRunID,
		&source,
		&updatedAtText,
	); err != nil {
		return domain.ChangeRequest{}, fmt.Errorf("scan session crq: %w", err)
	}
	updatedAt, err := parseTime(updatedAtText)
	if err != nil {
		return domain.ChangeRequest{}, fmt.Errorf("parse crq updated_at: %w", err)
	}
	crq.Provider = domain.ForgeProvider(provider)
	crq.State = domain.ChangeRequestState(state)
	crq.CIState = domain.ChangeRequestCIState(ciState)
	crq.Source = domain.ChangeRequestSource(source)
	crq.UpdatedAt = updatedAt
	return crq, nil
}

// UpsertSessionChangeRequests merges incoming CRQ observations into SQLite for a live session.
// It returns (seq, true, nil) when at least one visible field changed and node_meta.last_seq was incremented.
func (s *Store) UpsertSessionChangeRequests(
	ctx context.Context,
	sessionID string,
	items []domain.ChangeRequest,
) (int64, bool, error) {
	if sessionID == "" || len(items) == 0 {
		return 0, false, nil
	}
	return s.withSessionCRQsTx(ctx, sessionID, func(tx *sql.Tx) (bool, error) {
		return s.upsertSessionCRQsTx(ctx, tx, sessionID, items)
	})
}

const sessionCRQKeyFilter = "session_id = ? AND provider = ? AND host = ? AND repo_path = ? AND number = ?"

// SetSessionChangeRequestLink records an explicit decision for one session. Even
// if the link is already gone, an unlink must block in-flight automatic updates.
func (s *Store) SetSessionChangeRequestLink(
	ctx context.Context,
	sessionID string,
	item domain.ChangeRequest,
	linked bool,
) (int64, bool, error) {
	item = normalizeStoredCRQ(item, s.now())
	if !validCRQKey(item) {
		return 0, false, fmt.Errorf("%w: invalid change request key", domain.ErrBadRequest)
	}
	return s.withSessionCRQsTx(ctx, sessionID, func(tx *sql.Tx) (bool, error) {
		key := []any{sessionID, item.Provider, item.Host, item.RepoPath, item.Number}
		if linked {
			if _, err := tx.ExecContext(ctx, "DELETE FROM session_crq_exclusions WHERE "+sessionCRQKeyFilter, key...); err != nil {
				return false, mapSQLiteErr(err, "clear session crq exclusion")
			}
			item.Source = domain.ChangeRequestSourceManual
			return s.upsertSessionCRQsTx(ctx, tx, sessionID, []domain.ChangeRequest{item})
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO session_crq_exclusions (session_id, provider, host, repo_path, number)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING
		`, key...); err != nil {
			return false, mapSQLiteErr(err, "exclude session crq")
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM session_crqs WHERE "+sessionCRQKeyFilter, key...)
		if err != nil {
			return false, mapSQLiteErr(err, "unlink session crq")
		}
		n, err := result.RowsAffected()
		return n > 0, err
	})
}

// PruneLegacySessionChangeRequests discards only links that still lack stronger evidence.
// New branch or session activity may link these requests again.
func (s *Store) PruneLegacySessionChangeRequests(
	ctx context.Context,
	sessionID string,
	discard []domain.ChangeRequest,
) (int64, bool, error) {
	if len(discard) == 0 {
		return 0, false, nil
	}
	return s.withSessionCRQsTx(ctx, sessionID, func(tx *sql.Tx) (bool, error) {
		changed := false
		for _, in := range discard {
			item := normalizeStoredCRQ(in, s.now())
			result, err := tx.ExecContext(ctx, "DELETE FROM session_crqs WHERE "+sessionCRQKeyFilter+" AND source = ?",
				sessionID, item.Provider, item.Host, item.RepoPath, item.Number, domain.ChangeRequestSourceEvent)
			if err != nil {
				return false, mapSQLiteErr(err, "prune legacy session crq")
			}
			n, err := result.RowsAffected()
			if err != nil {
				return false, fmt.Errorf("count pruned session crqs: %w", err)
			}
			changed = changed || n > 0
		}
		return changed, nil
	})
}

func (s *Store) withSessionCRQsTx(ctx context.Context, sessionID string, edit func(*sql.Tx) (bool, error)) (int64, bool, error) {
	var seq int64
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "validate crq session")
		}
		changed, err := edit(tx)
		if err != nil || !changed {
			return err
		}
		seq, err = q.IncrementLastSeq(ctx)
		if err != nil {
			return fmt.Errorf("increment last seq for crq update: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	if seq != 0 {
		s.hasCRQs.Store(true)
	}
	return seq, seq != 0, nil
}

func (s *Store) upsertSessionCRQsTx(ctx context.Context, tx *sql.Tx, sessionID string, items []domain.ChangeRequest) (bool, error) {
	existingRows, err := listSessionChangeRequestsQuery(ctx, tx, sessionID)
	if err != nil {
		return false, err
	}
	existingByKey := make(map[string]domain.ChangeRequest, len(existingRows))
	for _, item := range existingRows {
		existingByKey[crqCompositeKey(item)] = item
	}

	changed := false
	now := s.now()
	for _, in := range items {
		norm := normalizeStoredCRQ(in, now)
		if !validCRQKey(norm) {
			continue
		}
		key := crqCompositeKey(norm)
		prev, exists := existingByKey[key]
		if !exists {
			// A late QueryByNumber response cannot establish a link on its own.
			if norm.Source == domain.ChangeRequestSourceEvent && norm.Authoritative {
				continue
			}
			var excluded bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM session_crq_exclusions WHERE "+sessionCRQKeyFilter+")",
				sessionID, norm.Provider, norm.Host, norm.RepoPath, norm.Number).Scan(&excluded); err != nil {
				return false, mapSQLiteErr(err, "check session crq exclusion")
			}
			if excluded {
				continue
			}
		}
		merged := mergeChangeRequest(prev, norm, exists)
		visibleChanged := !exists || !changeRequestEqual(prev, merged)
		timestampAdvanced := exists && merged.UpdatedAt.After(prev.UpdatedAt)
		if !visibleChanged && !timestampAdvanced {
			continue
		}

		if _, err := tx.ExecContext(ctx, `
				INSERT INTO session_crqs (
					session_id, provider, host, repo_path, number,
					project_name, branch, title, url, state, ci_state, ci_url, ci_run_id, source, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(session_id, provider, host, repo_path, number) DO UPDATE SET
					project_name = excluded.project_name,
					branch       = excluded.branch,
					title        = excluded.title,
					url          = excluded.url,
					state        = excluded.state,
					ci_state     = excluded.ci_state,
					ci_url       = excluded.ci_url,
					ci_run_id    = excluded.ci_run_id,
					source       = excluded.source,
					updated_at   = excluded.updated_at
			`,
			sessionID,
			string(merged.Provider),
			merged.Host,
			merged.RepoPath,
			merged.Number,
			merged.ProjectName,
			merged.Branch,
			merged.Title,
			merged.URL,
			string(merged.State),
			string(merged.CIState),
			merged.CIURL,
			merged.CIRunID,
			string(merged.Source),
			formatTime(merged.UpdatedAt),
		); err != nil {
			return false, mapSQLiteErr(err, "upsert session crq")
		}
		existingByKey[key] = merged
		if visibleChanged {
			changed = true
		}
	}

	return changed, nil
}

func crqCompositeKey(c domain.ChangeRequest) string {
	return domain.ChangeRequestKey(c.Provider, c.Host, c.RepoPath, c.Number)
}

func validCRQKey(item domain.ChangeRequest) bool {
	return item.Provider != "" && item.Host != "" && item.RepoPath != "" && item.Number > 0
}

func normalizeStoredCRQ(in domain.ChangeRequest, now time.Time) domain.ChangeRequest {
	out := in
	out.Host = strings.ToLower(strings.TrimSpace(out.Host))
	out.RepoPath = strings.ToLower(strings.Trim(strings.TrimSpace(out.RepoPath), "/"))
	out.ProjectName = strings.TrimSpace(out.ProjectName)
	out.Branch = strings.TrimSpace(out.Branch)
	out.Title = strings.TrimSpace(out.Title)
	out.URL = strings.TrimSpace(out.URL)
	out.CIURL = strings.TrimSpace(out.CIURL)
	out.CIRunID = strings.TrimSpace(out.CIRunID)
	if out.State == "" {
		out.State = domain.ChangeRequestStateUnknown
	}
	if out.CIState == "" {
		out.CIState = domain.ChangeRequestCIStateUnknown
	}
	if out.Source == "" {
		out.Source = domain.ChangeRequestSourceEvent
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now.UTC()
	}
	return out
}

func mergeChangeRequest(prev, incoming domain.ChangeRequest, exists bool) domain.ChangeRequest {
	if !exists {
		return incoming
	}
	if prev.Source.Priority() > incoming.Source.Priority() {
		incoming.Source = prev.Source
	}
	// Never let a strictly older cached observation clobber fresher persisted status/CI fields.
	// An unpolled event stub (both State and CIState unknown) has no observation yet and must
	// still accept a cached authoritative poll result even if cached slightly earlier.
	prevHasObservation := prev.State != domain.ChangeRequestStateUnknown ||
		prev.CIState != domain.ChangeRequestCIStateUnknown
	if prevHasObservation && !prev.UpdatedAt.IsZero() && !incoming.UpdatedAt.IsZero() && incoming.UpdatedAt.Before(prev.UpdatedAt) {
		merged := prev
		if merged.ProjectName == "" {
			merged.ProjectName = incoming.ProjectName
		}
		if merged.Branch == "" {
			merged.Branch = incoming.Branch
		}
		if merged.Title == "" {
			merged.Title = incoming.Title
		}
		if merged.URL == "" {
			merged.URL = incoming.URL
		}
		merged.Source = incoming.Source
		return merged
	}
	merged := incoming
	// Preserve already-known metadata if an unpolled event stub lacks details.
	if merged.ProjectName == "" {
		merged.ProjectName = prev.ProjectName
	}
	if merged.Branch == "" {
		merged.Branch = prev.Branch
	}
	if merged.Title == "" {
		merged.Title = prev.Title
	}
	if merged.URL == "" {
		merged.URL = prev.URL
	}
	// An authoritative API poll is allowed to transition State/CIState back to unknown or none
	// (e.g. checks cleared or no head_pipeline). Unpolled event stubs and partial list items
	// (Authoritative=false) preserve previously known state/CI fields instead of erasing them.
	if !incoming.Authoritative {
		// A stronger link alone cannot advance the last observed status timestamp.
		if prevHasObservation && incoming.State == domain.ChangeRequestStateUnknown && incoming.CIState == domain.ChangeRequestCIStateUnknown {
			merged.UpdatedAt = prev.UpdatedAt
		}
		if incoming.State == domain.ChangeRequestStateUnknown && prev.State != domain.ChangeRequestStateUnknown {
			merged.State = prev.State
		}
		if incoming.CIState == domain.ChangeRequestCIStateUnknown && prev.CIState != domain.ChangeRequestCIStateUnknown {
			merged.CIState = prev.CIState
			merged.CIURL = prev.CIURL
			merged.CIRunID = prev.CIRunID
			// Partial list items without CI details must not advance the CI observation timestamp.
			merged.UpdatedAt = prev.UpdatedAt
		}
	}
	return merged
}

func changeRequestEqual(a, b domain.ChangeRequest) bool {
	return a.Provider == b.Provider &&
		a.Host == b.Host &&
		a.RepoPath == b.RepoPath &&
		a.Number == b.Number &&
		a.ProjectName == b.ProjectName &&
		a.Branch == b.Branch &&
		a.Title == b.Title &&
		a.URL == b.URL &&
		a.State == b.State &&
		a.CIState == b.CIState &&
		a.CIURL == b.CIURL &&
		a.CIRunID == b.CIRunID &&
		a.Source == b.Source
}
