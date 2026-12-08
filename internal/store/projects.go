package store

import (
	"context"
	"fmt"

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

	err := s.withIntakeTx(ctx, intake, domain.IntakeAttachProject, func(q *db.Queries) error {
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

		hasLease, err := q.HasRuntimeLease(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("check runtime lease on attach: %w", err)
		}
		if preparingLaunch || hasLease != 0 {
			if err := q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
				SandboxRestartRequired: 1,
				UpdatedAt:              formatTime(now),
				ID:                     sessionID,
			}); err != nil {
				return mapSQLiteErr(err, "mark sandbox_restart_required")
			}
		} else {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: formatTime(now),
				ID:        sessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		sess, err := getSessionTx(ctx, q, sessionID)
		if err != nil {
			return err
		}
		restartReq := sess.SandboxRestartRequired
		attached = p

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:                   domain.StreamEventKindSession,
			Action:                 domain.SessionMutationProjectAttached,
			Project:                &attached,
			ProjectName:            attached.Name,
			SandboxRestartRequired: &restartReq,
		}, now)
		return err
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

	err := s.withIntakeTx(ctx, intake, domain.IntakeDetachProject, func(q *db.Queries) error {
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
		hasLease, err := q.HasRuntimeLease(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("check runtime lease on detach: %w", err)
		}
		if preparingLaunch || hasLease != 0 {
			if err := q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
				SandboxRestartRequired: 1,
				UpdatedAt:              formatTime(now),
				ID:                     sessionID,
			}); err != nil {
				return mapSQLiteErr(err, "mark sandbox_restart_required")
			}
		} else {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: formatTime(now),
				ID:        sessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		sess, err := getSessionTx(ctx, q, sessionID)
		if err != nil {
			return err
		}
		restartReq := sess.SandboxRestartRequired

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:                   domain.StreamEventKindSession,
			Action:                 domain.SessionMutationProjectDetached,
			ProjectName:            projectName,
			SandboxRestartRequired: &restartReq,
		}, now)
		return err
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: identifier, Seq: ev.Seq}
	})
	return ev, err
}

func (s *Store) ListProjects(ctx context.Context, sessionID string) ([]domain.ProjectRef, error) {
	var out []domain.ProjectRef

	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "list projects session lookup")
		}
		rows, err := q.ListSessionProjects(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session projects: %w", err)
		}
		out = make([]domain.ProjectRef, 0, len(rows))
		for _, r := range rows {
			p, err := projectFromRow(r)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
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
