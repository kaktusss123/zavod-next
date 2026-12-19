package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func scheduleToolName(tool *domain.ToolCallEventPayload) string {
	if tool == nil {
		return ""
	}
	for _, label := range []string{tool.Name, tool.Summary} {
		name := strings.ToLower(label)
		if strings.Contains(name, "zavod_schedule_change") {
			return "zavod_schedule_change"
		}
		if strings.Contains(name, "zavod_schedule") {
			return "zavod_schedules"
		}
	}
	return ""
}

// Keep reasons and results out of tool history, including partial updates.
// Only a real secret marker should make a permission dialog unanswerable.
func scheduleToolHistory(ctx context.Context, q *db.Queries, sessionID string, info parsedEventSecret, name string, raw json.RawMessage) (json.RawMessage, error) {
	if !info.hasKey {
		name = scheduleToolName(info.toolCall)
	} else if name == "" {
		var err error
		name, err = q.ScheduleToolName(ctx, db.ScheduleToolNameParams{
			SessionID: sessionID, StreamID: info.key.streamID, TurnID: info.key.turnID, ToolCallID: info.key.toolCallID,
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("resolve schedule tool update: %w", err)
		}
	}
	if name == "" {
		return raw, nil
	}
	tool := info.toolCall
	return json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: tool.ToolCallID,
		Name: name, Category: tool.Category, Status: tool.Status,
	})
}

func scheduleSignals(ctx context.Context, tx *sql.Tx, q *db.Queries, target string) (map[string]db.ListScheduleSignalsRow, error) {
	rows, err := q.ListScheduleSignals(ctx, target)
	if err != nil {
		return nil, err
	}
	signals := make(map[string]db.ListScheduleSignalsRow, len(rows))
	for _, r := range rows {
		if r.Alert != domain.ScheduleUnavailable && r.Run != "" {
			var run domain.AnalysisRun
			if err := json.Unmarshal([]byte(r.Run), &run); err != nil {
				return nil, err
			}
			if err := projectAnalysis(ctx, tx, q, r.SessionID, &run); err != nil {
				return nil, err
			}
			switch {
			case run.Status == "failed":
				r.Alert = "analysis_failed"
			case run.Status == "uncertain" || run.Status == "interrupted":
				r.Alert = "analysis_uncertain"
			case r.Alert != domain.ScheduleChanged:
				// Keep unrelated notifications ahead of ordinary completions.
			case run.Status == "completed" || run.Status == "blocked":
				r.Alert = "analysis_" + run.Status
			default:
				r.Alert = "analysis_running"
			}
		}
		signals[r.SessionID] = r
	}
	return signals, nil
}

func applyScheduleSignal(summary *domain.SessionSummary, signal db.ListScheduleSignalsRow) {
	if summary.Kind != domain.SessionKindSubagent {
		summary.AnalysisOnly = signal.Analysis != ""
		summary.ScheduleSeq = &signal.Seq
		summary.ScheduleAlert = signal.Alert
	}
}

func (s *Store) SessionSchedules(ctx context.Context, id string) (domain.SessionSchedules, error) {
	return s.SchedulePage(ctx, id, 0)
}

// Background checks need current rules and grants, never past result pages.
func (s *Store) ScheduleState(ctx context.Context, id string) (domain.SessionSchedules, error) {
	var state domain.SessionSchedules
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		var err error
		state, err = readSchedules(ctx, tx, q, id)
		return err
	})
	return state, err
}

func (s *Store) SchedulePage(ctx context.Context, id string, before int64) (domain.SessionSchedules, error) {
	var state domain.SessionSchedules
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		var err error
		state, err = readSchedules(ctx, tx, q, id)
		if err != nil {
			return err
		}
		rows, err := q.ListScheduleResults(ctx, db.ListScheduleResultsParams{SessionID: id, BeforeSeq: before})
		if err != nil {
			return err
		}
		state.Results = make([]domain.ScheduleResult, 0, len(rows))
		for _, raw := range rows {
			var res domain.ScheduleResult
			if err := json.Unmarshal([]byte(raw.Result), &res); err != nil {
				return err
			}
			if err := projectAnalysis(ctx, tx, q, id, res.Analysis); err != nil {
				return err
			}
			res.Seq = raw.Seq
			state.Results = append(state.Results, res)
		}
		return nil
	})
	return state, err
}

func readSchedules(ctx context.Context, tx *sql.Tx, q *db.Queries, id string) (domain.SessionSchedules, error) {
	var state domain.SessionSchedules
	session, err := q.GetSessionByID(ctx, id)
	if err != nil {
		return state, mapSQLiteErr(err, "read schedule owner")
	}
	if session.Kind != string(domain.SessionKindUser) {
		return state, domain.ErrForbidden
	}
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return state, err
	}
	state.NodeID, state.NodeEpoch, state.SessionID = meta.NodeID, meta.NodeEpoch, id
	state.Archived = session.ArchivedAt.Valid
	access, err := q.ScheduleAccess(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return state, err
	}
	state.AnalysisOnly = access.Analysis != ""
	if state.AnalysisOnly && domain.IsAgent(ctx) {
		return state, domain.ErrForbidden
	}
	if state.AnalysisOnly {
		if err = json.Unmarshal([]byte(access.Analysis), &state.AnalysisTarget); err != nil || state.AnalysisTarget == nil {
			return state, domain.ErrForbidden
		}
	}
	state.Seq = access.Seq
	state.Enabled = access.Enabled != 0 && access.NodeID == meta.NodeID && access.NodeEpoch == meta.NodeEpoch
	links, err := listSessionChangeRequestsQuery(ctx, tx, id)
	if err != nil {
		return state, err
	}
	state.ReviewTargets = []string{}
	for _, link := range links {
		if link.Provider != domain.ForgeProviderGitHub || link.Host != "github.com" || link.Source != domain.ChangeRequestSourceManual {
			continue
		}
		target := fmt.Sprintf("https://github.com/%s/pull/%d", link.RepoPath, link.Number)
		if _, _, _, ok := domain.ReviewTarget(target); ok {
			state.ReviewTargets = append(state.ReviewTargets, target)
		}
	}
	state.SupportsWatch = true
	projects, err := q.ListSessionProjects(ctx, id)
	if err != nil {
		return state, err
	}
	for _, row := range projects {
		if row.BindingID == "" || (row.Kind != string(domain.ProjectKindRepo) && row.Kind != string(domain.ProjectKindWorktree)) {
			continue
		}
		p, err := projectFromRow(row)
		if err != nil {
			return state, err
		}
		state.GitTargets = append(state.GitTargets, domain.GitTarget{BindingID: p.BindingID, Name: p.Name, Project: p})
	}
	rules, err := q.ListSchedules(ctx, id)
	if err != nil {
		return state, err
	}
	state.Rules = make([]domain.Schedule, 0, len(rules))
	for _, r := range rules {
		item, err := scheduleFromRow(r.ID, id, r.Spec, r.State, r.Alert, r.DueAt, r.Seq, r.Watch)
		if err != nil {
			return state, err
		}
		state.Rules = append(state.Rules, item)
	}
	return state, nil
}

func scheduleFromRow(id, sid, spec, state, alert string, due, revision int64, watch string) (domain.Schedule, error) {
	r := domain.Schedule{ID: id, SessionID: sid, State: state, Alert: alert, Revision: revision}
	r.PollAt = time.Unix(due, 0).UTC()
	if watch != "" {
		var w storedWatch
		if err := json.Unmarshal([]byte(watch), &w); err != nil {
			return r, err
		}
		r.Analysis = w.Grant
		r.Watch = &w.ScheduleWatch
		r.Watch.Seen = w.Published
		r.NextAt = w.Deadline
	} else if due != 0 {
		at := time.Unix(due, 0).UTC()
		r.NextAt = &at
	}
	err := json.Unmarshal([]byte(spec), &r.Spec)
	return r, err
}

func (s *Store) WakeWatches(ctx context.Context) error {
	return db.New(s.writer).WakeWatches(ctx, "")
}

func (s *Store) NextSchedule(ctx context.Context, lane string, sleeping map[string]int64) (*domain.Schedule, int64, error) {
	args := db.NextScheduleParams{Lane: lane, Sleeping: "{}"}
	if len(sleeping) != 0 {
		b, err := json.Marshal(sleeping)
		if err != nil {
			return nil, 0, err
		}
		args.Sleeping = string(b)
	}
	row, err := db.New(s.readers).NextSchedule(ctx, args)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	r, err := scheduleFromRow(row.ID, row.SessionID, row.Spec, row.State, row.Alert, row.DueAt, row.Seq, row.Watch)
	if err != nil || r.Watch == nil && r.NextAt == nil {
		return nil, 0, errors.New("invalid active schedule")
	}
	return &r, row.AccessSeq, nil
}

// The transition sees the current owner, grant and linked objects under
// the same writer transaction that records the event and command receipt.
func (s *Store) UpdateSchedule(ctx context.Context, id string, intake *domain.IntakeIdentity,
	transition func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) ([]domain.StreamEvent, error) {
	var event domain.StreamEvent
	var input *domain.StreamEvent
	var ruleID string
	var receiptSeq int64
	err := s.withIntakeTxSQL(ctx, intake, domain.IntakeSchedule, func(tx *sql.Tx, q *db.Queries) error {
		state, err := readSchedules(ctx, tx, q, id)
		if err != nil {
			return err
		}
		change, err := transition(state)
		if err != nil {
			return err
		}
		if change.Quiet {
			r := change.Rule
			ruleID, receiptSeq = r.ID, state.Seq
			w, err := marshalWatch(r)
			if err != nil {
				return err
			}
			return q.DeferWatchPoll(ctx, db.DeferWatchPollParams{SessionID: id, ID: r.ID, DueAt: r.PollAt.Unix(), Watch: w})
		}
		// The public journal carries only an invalidation. Reasons and results
		// are retrieved through the owner's scoped schedule reader.
		event, err = s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated,
		}, s.now())
		if err != nil {
			return err
		}
		receiptSeq = event.Seq
		if err := q.RecordScheduleChange(ctx, db.RecordScheduleChangeParams{
			SessionID: id, NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, Enabled: boolToInt64(change.Enabled), Seq: event.Seq,
		}); err != nil {
			return err
		}
		if change.Target != nil {
			raw, err := json.Marshal(change.Target)
			if err != nil {
				return err
			}
			count, err := q.RestrictSession(ctx, db.RestrictSessionParams{SessionID: id, Analysis: string(raw)})
			if err != nil {
				return err
			}
			if count != 1 {
				return domain.ErrConflict
			}
		}
		if !change.Enabled && state.Enabled && state.AnalysisOnly {
			if err := q.RevokeAnalyses(ctx, id); err != nil {
				return err
			}
		}
		if change.Mark != nil {
			ruleID = change.Mark.RuleID
			return markWatchResult(ctx, q, id, change.Mark, event.Seq)
		}
		if change.Rule != nil {
			ruleID = change.Rule.ID
			if err := saveSchedule(ctx, q, id, event.Seq, change.Rule, change.Result); err != nil {
				return err
			}
			input, err = s.beginObservationTx(ctx, q, id, change)
			return err
		}
		if change.Enabled && !state.Enabled {
			return q.WakeWatches(ctx, id)
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: id, ResultID: ruleID, Seq: receiptSeq}
	})
	if err != nil || event.Seq == 0 {
		return nil, err
	}
	if input != nil {
		return []domain.StreamEvent{event, *input}, nil
	}
	return []domain.StreamEvent{event}, nil
}
