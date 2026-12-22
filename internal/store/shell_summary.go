package store

import (
	"context"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func isActiveSessionStatus(status domain.SessionStatus) bool {
	return status == domain.SessionStatusRunning ||
		status == domain.SessionStatusStopping ||
		status == domain.SessionStatusWaitingInput
}

func archivePolicyFromSummaryRow(r db.ShellSessionSummary) domain.ArchivePolicy {
	return domain.EvaluateArchivePolicy(domain.ArchivePolicyInput{
		Revision:            r.ArchiveRevision,
		Status:              domain.SessionStatus(r.Status),
		QueuePaused:         r.QueuePaused != 0,
		HasUncertain:        r.HasUncertain != 0,
		HasLiveDialog:       r.HasLiveDialog != 0,
		HasDispatching:      r.HasDispatching != 0,
		HasQueuedMessage:    r.HasQueuedMessage != 0,
		HasNonRunnableQueue: r.HasNonRunnableQueue != 0,
		HasRunningSubagent:  r.RunningSubagents > 0,
	})
}

// getArchivePolicyTx loads and evaluates ArchivePolicy inside an active transaction
// so guarded archive writes reuse the exact same rules as shell projections.
func getArchivePolicyTx(ctx context.Context, q *db.Queries, sessionID string) (domain.ArchivePolicy, error) {
	row, err := q.GetShellSession(ctx, sessionID)
	if err != nil {
		return domain.ArchivePolicy{}, mapSQLiteErr(err, "get archive policy")
	}
	return archivePolicyFromSummaryRow(row), nil
}

func shellSummaryFromRow(nodeID string, r db.ShellSessionSummary, now time.Time) (domain.SessionSummary, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.SessionSummary{}, fmt.Errorf("parse summary created_at: %w", err)
	}
	updatedAt, err := parseTime(r.UpdatedAt)
	if err != nil {
		return domain.SessionSummary{}, fmt.Errorf("parse summary updated_at: %w", err)
	}
	var statusChangedAt *time.Time
	if r.StatusChangedAt != "" {
		parsed, err := parseTime(r.StatusChangedAt)
		if err != nil {
			return domain.SessionSummary{}, fmt.Errorf("parse summary status_changed_at: %w", err)
		}
		statusChangedAt = &parsed
	}
	archivedAt, err := nullTimeToPtr(r.ArchivedAt)
	if err != nil {
		return domain.SessionSummary{}, fmt.Errorf("parse summary archived_at: %w", err)
	}
	snoozedUntil, err := nullTimeToPtr(r.SnoozedUntil)
	if err != nil {
		return domain.SessionSummary{}, fmt.Errorf("parse summary snoozed_until: %w", err)
	}
	var snoozeWokenAt *time.Time
	snoozeIndefinite := r.SnoozeIndefinite != 0
	switch {
	case archivedAt != nil:
		snoozedUntil = nil
		snoozeIndefinite = false
	case snoozeIndefinite:
		snoozedUntil = nil
	case r.SnoozeWoken != 0 || (snoozedUntil != nil && !snoozedUntil.After(now.UTC())):
		snoozeWokenAt = snoozedUntil
		snoozedUntil = nil
	}

	status := domain.SessionStatus(r.Status)
	policy := archivePolicyFromSummaryRow(r)

	projectCount := int(r.ProjectCount)
	runningSubagentCount := int(r.RunningSubagents)
	var firstProjectName *string
	if projectCount > 0 && r.FirstProjectName != "" {
		name := r.FirstProjectName
		firstProjectName = &name
	}

	var result *domain.SessionResultPreview
	if !isActiveSessionStatus(status) && runningSubagentCount == 0 && r.ResultTurnID != "" {
		switch domain.SessionResultStatus(r.ResultStatus) {
		case domain.SessionResultStatusCompleted, domain.SessionResultStatusFailed:
			result = &domain.SessionResultPreview{
				TurnID: r.ResultTurnID,
				Status: domain.SessionResultStatus(r.ResultStatus),
				Text:   r.ResultText,
			}
		}
	}

	return domain.SessionSummary{
		ID:                   r.ID,
		NodeID:               nodeID,
		Title:                r.Title,
		Kind:                 domain.SessionKind(r.Kind),
		ParentSessionID:      r.ParentSessionID,
		Harness:              r.Harness,
		Status:               status,
		QueuePaused:          r.QueuePaused != 0,
		HasUncertain:         r.HasUncertain != 0,
		PendingDialogsCount:  int(r.PendingDialogsCount),
		QueuedCount:          int(r.QueuedCount),
		ArchivedAt:           archivedAt,
		SnoozeWakeSupported:  true,
		SnoozeWokenAt:        snoozeWokenAt,
		SnoozedUntil:         snoozedUntil,
		SnoozeIndefinite:     snoozeIndefinite,
		Archive:              &policy,
		ProjectCount:         &projectCount,
		FirstProjectName:     firstProjectName,
		Result:               result,
		RunningSubagentCount: &runningSubagentCount,
		CreatedAt:            createdAt,
		UpdatedAt:            updatedAt,
		StatusChangedAt:      statusChangedAt,
	}, nil
}
