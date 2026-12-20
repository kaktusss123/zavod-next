package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.SessionReadStore = (*Store)(nil)

// ListSessions returns bounded session summaries matching filter in updated_at DESC order.
func (s *Store) ListSessions(ctx context.Context, filter domain.SessionListFilter) ([]domain.SessionSummary, error) {
	f, err := filter.NormalizeAndValidate()
	if err != nil {
		return nil, err
	}

	var items []domain.SessionSummary
	err = s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta: %w", err)
		}
		protected := make(map[string]bool)
		if domain.IsAgent(ctx) {
			ids, err := q.ProtectedSessions(ctx)
			if err != nil {
				return err
			}
			for _, id := range ids {
				protected[id] = true
			}
		}
		var rows []db.ShellSessionSummary
		if f.IncludeSubagents || f.ParentSessionID != "" {
			rows, err = q.ListAllShellSessions(ctx)
		} else {
			rows, err = q.ListShellSessions(ctx)
		}
		if err != nil {
			return fmt.Errorf("list shell sessions: %w", err)
		}
		crqsBySession, err := listAllSessionChangeRequestsQuery(ctx, tx)
		if err != nil {
			return err
		}
		tasksBySession, err := listAllSessionTasksQuery(ctx, tx)
		if err != nil {
			return err
		}
		projectNamesBySession, projectPathsBySession, err := listAllSessionProjectInfoTx(ctx, tx)
		if err != nil {
			return err
		}

		var ftsMatched map[string]struct{}
		lowerQuery := strings.ToLower(f.Query)
		if f.Query != "" {
			searchRes, err := s.searchSessionsTx(
				ctx, tx, q, meta.NodeID, f.Query,
				domain.MaxSessionListLimit, domain.MaxSessionListLimit,
				f.IncludeArchived,
			)
			if err != nil {
				return err
			}
			ftsMatched = make(map[string]struct{}, len(searchRes.Hits))
			for _, hit := range searchRes.Hits {
				ftsMatched[hit.SessionID] = struct{}{}
			}
		}

		signals, err := scheduleSignals(ctx, tx, q, db.ListScheduleSignalsParams{})
		if err != nil {
			return err
		}
		now := s.now()
		items = make([]domain.SessionSummary, 0, min(len(rows), f.Limit))
		for _, r := range rows {
			if protected[r.ID] || domain.IsLegacyPeer(ctx) && signals[r.ID].Background != "" {
				continue
			}
			if f.ParentSessionID != "" && r.ParentSessionID != f.ParentSessionID {
				continue
			}
			if !f.IncludeArchived && r.ArchivedAt.Valid && strings.TrimSpace(r.ArchivedAt.String) != "" {
				continue
			}
			if f.Status != "" && r.Status != f.Status {
				continue
			}
			task := tasksBySession[r.ID]
			projNames := projectNamesBySession[r.ID]
			projPaths := projectPathsBySession[r.ID]
			if lowerQuery != "" && !matchesSessionQuery(r.ID, r.Title, projNames, projPaths, task, lowerQuery, ftsMatched) {
				continue
			}

			summary, err := shellSummaryFromRow(meta.NodeID, r, now)
			if err != nil {
				return err
			}
			if crqs := crqsBySession[r.ID]; len(crqs) > 0 {
				summary.ChangeRequests = crqs
			}
			if task != nil {
				summary.Task = task
			}
			if len(projNames) > 0 {
				summary.ProjectNames = projNames
			}
			if signal, ok := signals[r.ID]; ok {
				applyScheduleSignal(&summary, signal)
			}
			items = append(items, summary)
			if len(items) >= f.Limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []domain.SessionSummary{}
	}
	return items, nil
}

func listAllSessionProjectInfoTx(ctx context.Context, tx *sql.Tx) (map[string][]string, map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT session_id, name, canonical_path
FROM session_projects
ORDER BY added_at ASC, name ASC`)
	if err != nil {
		return nil, nil, fmt.Errorf("list all session projects: %w", err)
	}
	defer func() { _ = rows.Close() }()

	names := make(map[string][]string)
	paths := make(map[string][]string)
	for rows.Next() {
		var sessionID, name, canonicalPath string
		if err := rows.Scan(&sessionID, &name, &canonicalPath); err != nil {
			return nil, nil, fmt.Errorf("scan session project info: %w", err)
		}
		names[sessionID] = append(names[sessionID], name)
		paths[sessionID] = append(paths[sessionID], canonicalPath)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate session project info: %w", err)
	}
	return names, paths, nil
}

func matchesSessionQuery(
	sessionID, title string,
	projNames, projPaths []string,
	task *domain.SessionTask,
	lowerQuery string,
	ftsMatched map[string]struct{},
) bool {
	if _, ok := ftsMatched[sessionID]; ok {
		return true
	}
	if strings.Contains(strings.ToLower(title), lowerQuery) || strings.Contains(strings.ToLower(sessionID), lowerQuery) {
		return true
	}
	for _, name := range projNames {
		if strings.Contains(strings.ToLower(name), lowerQuery) {
			return true
		}
	}
	for _, p := range projPaths {
		if strings.Contains(strings.ToLower(p), lowerQuery) {
			return true
		}
	}
	if task != nil {
		if strings.Contains(strings.ToLower(task.Key), lowerQuery) ||
			strings.Contains(strings.ToLower(task.Title), lowerQuery) {
			return true
		}
	}
	return false
}

// GetSessionDetail returns metadata, attached projects, secret-redacted pending dialogs,
// queue count, latest confirmed result preview, and archive policy for one non-deleted session.
func (s *Store) GetSessionDetail(ctx context.Context, sessionID string) (domain.SessionDetail, error) {
	if strings.TrimSpace(sessionID) == "" {
		return domain.SessionDetail{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	var detail domain.SessionDetail
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta: %w", err)
		}
		now := s.now()
		sess, err := getSessionAtTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		summaryRow, err := q.GetShellSession(ctx, sessionID)
		if err != nil {
			return mapSQLiteErr(err, "get session detail summary")
		}
		summary, err := shellSummaryFromRow(meta.NodeID, summaryRow, now)
		if err != nil {
			return err
		}

		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}

		projectRows, err := q.ListSessionProjects(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session projects: %w", err)
		}
		projects := make([]domain.ProjectRef, 0, len(projectRows))
		for _, r := range projectRows {
			p, err := projectFromRow(r)
			if err != nil {
				return err
			}
			projects = append(projects, p)
		}

		dialogRows, err := q.ListDialogsBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session dialogs: %w", err)
		}
		pendingDialogs := make([]domain.Dialog, 0)
		for _, r := range dialogRows {
			if r.State != string(domain.DialogStatePending) {
				continue
			}
			dlg, err := dialogFromRow(r, secrets)
			if err != nil {
				return err
			}
			pendingDialogs = append(pendingDialogs, dlg)
		}

		detail = domain.SessionDetail{
			NodeID:         meta.NodeID,
			NodeEpoch:      meta.NodeEpoch,
			Session:        sess,
			Projects:       projects,
			PendingDialogs: pendingDialogs,
			QueuedCount:    summary.QueuedCount,
			Result:         summary.Result,
			Archive:        summary.Archive,
		}
		return nil
	})
	return detail, err
}
