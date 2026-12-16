package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func isMissingSessionTasksTableErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: session_tasks")
}

func getSessionTaskQuery(ctx context.Context, q db.DBTX, sessionID string) (*domain.SessionTask, error) {
	var (
		task   domain.SessionTask
		source string
	)
	err := q.QueryRowContext(ctx, `
		SELECT task_key, task_title, task_url, task_source
		FROM session_tasks
		WHERE session_id = ?
	`, sessionID).Scan(&task.Key, &task.Title, &task.URL, &source)
	if errors.Is(err, sql.ErrNoRows) || isMissingSessionTasksTableErr(err) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "get session task")
	}
	task.Source = domain.SessionTaskSource(source)
	return &task, nil
}

func attachSessionTaskTx(ctx context.Context, q db.DBTX, sess *domain.Session) error {
	task, err := getSessionTaskQuery(ctx, q, sess.ID)
	if err != nil {
		return err
	}
	sess.Task = task
	return nil
}

func syncSessionTaskTx(ctx context.Context, tx *sql.Tx, sessionID string, task *domain.SessionTask, updatedAt string) error {
	if task == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM session_tasks WHERE session_id = ?`, sessionID)
		if isMissingSessionTasksTableErr(err) {
			return nil
		}
		return mapSQLiteErr(err, "clear session task")
	}
	normalized, err := domain.NormalizeSessionTask(task)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO session_tasks (session_id, task_key, task_title, task_url, task_source, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			task_key = excluded.task_key,
			task_title = excluded.task_title,
			task_url = excluded.task_url,
			task_source = excluded.task_source,
			updated_at = excluded.updated_at
	`, sessionID, normalized.Key, normalized.Title, normalized.URL, string(normalized.Source), updatedAt)
	return mapSQLiteErr(err, "upsert session task")
}

func listAllSessionTasksQuery(ctx context.Context, q db.DBTX) (map[string]*domain.SessionTask, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_id, task_key, task_title, task_url, task_source
		FROM session_tasks
	`)
	if isMissingSessionTasksTableErr(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list all session tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	bySession := make(map[string]*domain.SessionTask)
	for rows.Next() {
		var (
			sessionID string
			source    string
			task      domain.SessionTask
		)
		if err := rows.Scan(&sessionID, &task.Key, &task.Title, &task.URL, &source); err != nil {
			return nil, fmt.Errorf("scan session task: %w", err)
		}
		task.Source = domain.SessionTaskSource(source)
		t := task
		bySession[sessionID] = &t
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session tasks: %w", err)
	}
	return bySession, nil
}
