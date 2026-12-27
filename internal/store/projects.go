package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) AttachProject(
	ctx context.Context,
	sessionID string,
	p domain.ProjectRef,
	preparingLaunch bool,
) (domain.ProjectRef, domain.StreamEvent, error) {
	return s.AttachProjectCommand(ctx, sessionID, p, preparingLaunch, nil)
}

func (s *Store) AttachProjectCommand(ctx context.Context, sessionID string, p domain.ProjectRef, preparingLaunch bool, intake *domain.IntakeIdentity) (domain.ProjectRef, domain.StreamEvent, error) {
	var (
		attached domain.ProjectRef
		ev       domain.StreamEvent
	)

	err := s.withIntakeTxSQL(ctx, intake, domain.IntakeAttachProject, func(tx *sql.Tx, q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "attach project session lookup")
		}

		existingRows, err := q.ListSessionProjects(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session projects on attach: %w", err)
		}
		taken := make(map[string]struct{}, len(existingRows))
		for _, row := range existingRows {
			if row.CanonicalPath == p.CanonicalPath {
				return fmt.Errorf("insert session project: %w", domain.ErrConflict)
			}
			taken[row.Name] = struct{}{}
		}
		p.Name = domain.PickFreeProjectName(p.Name, taken, nil)

		now := s.now()
		if p.AddedAt.IsZero() {
			p.AddedAt = now
		} else {
			p.AddedAt = p.AddedAt.UTC()
		}
		if p.Kind == "" {
			p.Kind = domain.ProjectKindDir
		}

		if err := q.InsertSessionProject(ctx, db.InsertSessionProjectParams{
			SessionID:       sessionID,
			Name:            p.Name,
			CanonicalPath:   p.CanonicalPath,
			Kind:            string(p.Kind),
			AgentKitTaskRef: p.AgentKitTaskRef,
			AddedAt:         formatTime(p.AddedAt),
		}); err != nil {
			return mapSQLiteErr(err, "insert session project")
		}

		p.BindingID, err = q.GetProjectBindingID(ctx, db.GetProjectBindingIDParams{SessionID: sessionID, Name: p.Name})
		if err != nil {
			return mapSQLiteErr(err, "read project binding id")
		}

		restartReq, err := touchProjectSessionTx(ctx, tx, q, sessionID, preparingLaunch, now)
		if err != nil {
			return err
		}
		attached = p

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:                   domain.StreamEventKindSession,
			Action:                 domain.SessionMutationProjectAttached,
			Project:                &attached,
			ProjectName:            attached.Name,
			SandboxRestartRequired: &restartReq,
		}, now)
		if err != nil {
			return err
		}
		return q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: sessionID, Seq: ev.Seq})
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: attached.BindingID, Seq: ev.Seq}
	})
	return attached, ev, err
}

func (s *Store) DetachProject(ctx context.Context, sessionID, projectName string, preparingLaunch bool) (domain.StreamEvent, error) {
	return s.DetachProjectCommand(ctx, sessionID, projectName, preparingLaunch, nil)
}

func (s *Store) DetachProjectCommand(ctx context.Context, sessionID, identifier string, preparingLaunch bool, intake *domain.IntakeIdentity) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withIntakeTxSQL(ctx, intake, domain.IntakeDetachProject, func(tx *sql.Tx, q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "detach project session lookup")
		}

		projectName := identifier
		if intake != nil {
			name, err := q.GetProjectNameByBinding(ctx, db.GetProjectNameByBindingParams{SessionID: sessionID, BindingID: identifier})
			if err != nil {
				return mapSQLiteErr(err, "resolve project binding")
			}
			projectName = name
		}
		affected, err := q.DeleteSessionProject(ctx, db.DeleteSessionProjectParams{
			SessionID: sessionID,
			Name:      projectName,
		})
		if err != nil {
			return mapSQLiteErr(err, "delete session project")
		}
		if affected == 0 {
			return fmt.Errorf("detach project %q: %w", projectName, domain.ErrNotFound)
		}

		now := s.now()
		restartReq, err := touchProjectSessionTx(ctx, tx, q, sessionID, preparingLaunch, now)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:                   domain.StreamEventKindSession,
			Action:                 domain.SessionMutationProjectDetached,
			ProjectName:            projectName,
			SandboxRestartRequired: &restartReq,
		}, now)
		if err != nil {
			return err
		}
		return q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: sessionID, Seq: ev.Seq})
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: identifier, Seq: ev.Seq}
	})
	return ev, err
}

func touchProjectSessionTx(ctx context.Context, tx *sql.Tx, q *db.Queries, id string, preparing bool, now time.Time) (bool, error) {
	sess, err := getSessionAtTx(ctx, tx, q, id, now)
	if err != nil {
		return false, err
	}
	hasLease, err := q.HasRuntimeLease(ctx, id)
	if err != nil {
		return false, fmt.Errorf("check runtime lease on project change: %w", err)
	}
	restart := preparing || hasLease != 0 || sess.SandboxRestartRequired
	err = q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
		ID: id, UpdatedAt: formatTime(now), SandboxRestartRequired: boolToInt64(restart),
	})
	if err != nil {
		return false, mapSQLiteErr(err, "update project restart state")
	}
	return restart, nil
}

func insertSessionProjects(ctx context.Context, q *db.Queries, sessionID string, projects []domain.ProjectRef, now time.Time) error {
	for _, p := range projects {
		if p.AddedAt.IsZero() {
			p.AddedAt = now
		}
		if p.Kind == "" {
			p.Kind = domain.ProjectKindDir
		}
		if err := q.InsertSessionProject(ctx, db.InsertSessionProjectParams{
			SessionID:       sessionID,
			Name:            p.Name,
			CanonicalPath:   p.CanonicalPath,
			Kind:            string(p.Kind),
			AgentKitTaskRef: p.AgentKitTaskRef,
			AddedAt:         formatTime(p.AddedAt),
		}); err != nil {
			return err
		}
	}
	return nil
}

func listSessionProjectsTx(ctx context.Context, q *db.Queries, sessionID string) ([]domain.ProjectRef, error) {
	rows, err := q.ListSessionProjects(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list session projects: %w", err)
	}
	out := make([]domain.ProjectRef, 0, len(rows))
	for _, r := range rows {
		p, err := projectFromRow(r)
		if err != nil {
			return out, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) ListProjects(ctx context.Context, sessionID string) ([]domain.ProjectRef, error) {
	var out []domain.ProjectRef

	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "list projects session lookup")
		}
		var err error
		out, err = listSessionProjectsTx(ctx, q, sessionID)
		return err
	})
	return out, err
}

func (s *Store) ListProjectPaths(ctx context.Context) ([]string, error) {
	paths, err := db.New(s.readers).ListProjectPaths(ctx)
	if err != nil {
		return nil, fmt.Errorf("list project paths: %w", err)
	}
	return paths, nil
}

const listRecentProjectsQuery = `
SELECT sp.canonical_path, sp.kind, sp.added_at, s.updated_at
FROM session_projects sp
JOIN sessions s ON s.id = sp.session_id
WHERE s.deleted_at IS NULL
  AND sp.canonical_path <> ''
`

// ListRecentProjects returns distinct non-deleted project paths ordered by most recent
// session or attachment timestamp using parsed UTC instants (avoiding RFC3339Nano string-sort skew).
func (s *Store) ListRecentProjects(ctx context.Context, limit int) ([]domain.RecentProjectRecord, error) {
	rows, err := s.readers.QueryContext(ctx, listRecentProjectsQuery)
	if err != nil {
		return nil, fmt.Errorf("list recent projects: %w", err)
	}
	defer func() { _ = rows.Close() }()

	byPath := make(map[string]domain.RecentProjectRecord)
	for rows.Next() {
		var (
			canonicalPath string
			kind          string
			addedAtRaw    string
			updatedAtRaw  string
		)
		if err := rows.Scan(&canonicalPath, &kind, &addedAtRaw, &updatedAtRaw); err != nil {
			return nil, fmt.Errorf("scan recent project: %w", err)
		}

		addedAt, err := parseTime(addedAtRaw)
		if err != nil {
			return nil, fmt.Errorf("parse recent project added_at: %w", err)
		}
		updatedAt, err := parseTime(updatedAtRaw)
		if err != nil {
			return nil, fmt.Errorf("parse recent project updated_at: %w", err)
		}
		lastUsed := addedAt
		if updatedAt.After(lastUsed) {
			lastUsed = updatedAt
		}

		projectKind := domain.ProjectKind(kind)
		if projectKind == "" {
			projectKind = domain.ProjectKindDir
		}

		prev, exists := byPath[canonicalPath]
		if !exists || lastUsed.After(prev.LastUsedAt) || (lastUsed.Equal(prev.LastUsedAt) && prev.Kind == domain.ProjectKindDir && projectKind != domain.ProjectKindDir) {
			byPath[canonicalPath] = domain.RecentProjectRecord{
				CanonicalPath: canonicalPath,
				Kind:          projectKind,
				LastUsedAt:    lastUsed,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent projects: %w", err)
	}

	out := make([]domain.RecentProjectRecord, 0, len(byPath))
	for _, rec := range byPath {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastUsedAt.Equal(out[j].LastUsedAt) {
			return out[i].LastUsedAt.After(out[j].LastUsedAt)
		}
		return out[i].CanonicalPath < out[j].CanonicalPath
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

var _ domain.RecentProjectStore = (*Store)(nil)

func projectFromRow(r db.ListSessionProjectsRow) (domain.ProjectRef, error) {
	addedAt, err := parseTime(r.AddedAt)
	if err != nil {
		return domain.ProjectRef{}, fmt.Errorf("parse project added_at: %w", err)
	}
	return domain.ProjectRef{
		BindingID:       r.BindingID,
		Name:            r.Name,
		CanonicalPath:   r.CanonicalPath,
		Kind:            domain.ProjectKind(r.Kind),
		AgentKitTaskRef: r.AgentKitTaskRef,
		AddedAt:         addedAt,
	}, nil
}
