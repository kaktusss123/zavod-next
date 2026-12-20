package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var scheduleToolRe = regexp.MustCompile(`^(?:mcp tool\s+)?(?:[a-z0-9](?:[a-z0-9_.:/-]*[a-z0-9])?(?:__|[:/.]))?(zavod_schedule_change|zavod_schedules)$`)

func scheduleToolName(tool *domain.ToolCallEventPayload) string {
	if tool == nil {
		return ""
	}
	if name := matchScheduleToolName(tool.Name); name != "" {
		return name
	}
	switch strings.ToLower(strings.TrimSpace(tool.Name)) {
	case "", "tool", "call_mcp_tool", "mcp", "mcp_tool":
		return matchScheduleToolName(tool.Summary)
	default:
		return ""
	}
}

func matchScheduleToolName(raw string) string {
	m := scheduleToolRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(raw)))
	if len(m) == 2 {
		return m[1]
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

func analysisSession(owner string, result domain.ScheduleResult) string {
	if result.TargetSessionID != "" {
		return result.TargetSessionID
	}
	return owner
}

func scheduleSignals(ctx context.Context, tx *sql.Tx, q *db.Queries, targets db.ListScheduleSignalsParams) (map[string]db.ListScheduleSignalsRow, error) {
	rows, err := q.ListScheduleSignals(ctx, targets)
	if err != nil {
		return nil, err
	}
	signals := make(map[string]db.ListScheduleSignalsRow, len(rows))
	for _, r := range rows {
		if r.Alert != domain.ScheduleUnavailable && r.Run != "" {
			var res domain.ScheduleResult
			if err := json.Unmarshal([]byte(r.Run), &res); err != nil {
				return nil, err
			}
			run := res.Analysis
			if run == nil {
				return nil, domain.ErrConflict
			}
			if err := projectAnalysis(ctx, tx, q, analysisSession(r.SessionID, res), run); err != nil {
				return nil, err
			}
			switch {
			case run.Status == "failed":
				r.Alert = "analysis_failed"
			case run.Status == "uncertain" || run.Status == "interrupted" || run.Status == "deleted" && run.Reason == "uncertain":
				r.Alert = "analysis_uncertain"
			case res.RuleID == "" && run.Status == "blocked" && run.DeliveryState == string(domain.DeliveryStateNotSent):
				r.Alert = "analysis_blocked"
			case r.Alert == "analysis_limit":
				if pendingAnalysis(run.Status) {
					r.Alert = "analysis_running"
				}
			case r.Alert != domain.ScheduleChanged:
				// Keep unrelated notifications ahead of ordinary completions.
			case run.Status == "completed" || run.Status == "blocked" || run.Status == "deleted":
				r.Alert = "analysis_" + run.Status
			default:
				r.Alert = "analysis_running"
			}
			if res.Trigger == "continuation" && strings.HasPrefix(r.Alert, "analysis_") {
				r.Alert = "work_" + strings.TrimPrefix(r.Alert, "analysis_")
			}
		}
		if r.Background != "" && !json.Valid([]byte(r.Background)) {
			return nil, domain.ErrForbidden
		}
		signals[r.SessionID] = r
	}
	return signals, nil
}

func applyScheduleSignal(summary *domain.SessionSummary, signal db.ListScheduleSignalsRow) {
	if summary.Kind != domain.SessionKindSubagent {
		if signal.Background != "" {
			_ = json.Unmarshal([]byte(signal.Background), &summary.Background)
		}
		summary.AnalysisOnly = signal.Analysis != ""
		summary.ScheduleSeq = &signal.Seq
		summary.ScheduleAlert = signal.Alert
	}
}

// A turn may contain follow-up input. Only a single plain user message
// can be used as a whole instruction without guessing which text to keep.
func (s *Store) ScheduleRequest(ctx context.Context, id, turn string) (string, error) {
	rows, err := db.New(s.readers).ScheduleTurnMessages(ctx, db.ScheduleTurnMessagesParams{
		SessionID: id, StreamID: rootStreamID(id), TurnID: turn,
	})
	if err != nil {
		return "", mapSQLiteErr(err, "read schedule request")
	}
	var msg domain.MessageEventPayload
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0]), &msg) != nil ||
		msg.Origin != "" || msg.DeliveryAttemptID == "" || len(msg.Attachments) > 0 || len(msg.SecretFiles) > 0 {
		return "", fmt.Errorf("%w: task not saved, supply the exact instruction in spec.reason for this turn", domain.ErrBadRequest)
	}
	return msg.Text, nil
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

func (s *Store) ScheduleResult(ctx context.Context, sessionID, ruleID string, seq int64) (domain.ScheduleResult, error) {
	var res domain.ScheduleResult
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		raw, err := q.ScheduleWatchResult(ctx, db.ScheduleWatchResultParams{SessionID: sessionID, WatchID: ruleID, Seq: seq})
		if err != nil {
			return mapSQLiteErr(err, "read schedule result")
		}
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			return err
		}
		target := analysisSession(sessionID, res)
		if err := projectAnalysis(ctx, tx, q, target, res.Analysis); err != nil {
			return err
		}
		res.Seq = seq
		return nil
	})
	return res, err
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
		seenLatest := map[string]bool{}
		for _, raw := range rows {
			var res domain.ScheduleResult
			if err := json.Unmarshal([]byte(raw.Result), &res); err != nil {
				return err
			}
			if domain.IsAgent(ctx) {
				if res.Playbook != nil {
					if res.Trigger != "continuation" || res.TargetSessionID != id {
						continue
					}
					res.Playbook.Text = ""
				}
				// The working agent can see the observation, but not the
				// private conversation or delivery identifiers.
				res.Analysis, res.TargetSessionID = nil, ""
			}
			target := analysisSession(id, res)
			if err := projectAnalysis(ctx, tx, q, target, res.Analysis); err != nil {
				return err
			}
			if res.Object != nil {
				key := res.RuleID + "\x00" + res.Object.ID
				for _, r := range state.Rules {
					if r.ID != res.RuleID {
						continue
					}
					if p, ok := r.Playback.Positions[res.Object.ID]; ok && p.Fingerprint != p.Original && !p.Missing {
						if p.LastResultSeq == raw.Seq || (p.LastResultSeq == 0 && before == 0 && !seenLatest[key]) {
							res.UpdatedVersion = p.Version
						}
					}
					break
				}
				seenLatest[key] = true
			}
			res.Seq = raw.Seq
			state.Results = append(state.Results, res)
		}
		if domain.IsAgent(ctx) {
			redactPlaybooks(&state)
			return nil
		}
		if before == 0 && (state.AnalysisOnly || len(state.Rules) > 0 || len(state.Results) > 0) {
			return loadProblem(ctx, tx, q, &state)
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
	state.Unconfigured = errors.Is(err, sql.ErrNoRows)
	state.AnalysisOnly = access.Analysis != ""
	if state.AnalysisOnly && domain.IsAgent(ctx) {
		return state, domain.ErrForbidden
	}
	if state.AnalysisOnly {
		if err = json.Unmarshal([]byte(access.Analysis), &state.AnalysisTarget); err != nil || state.AnalysisTarget == nil {
			return state, domain.ErrForbidden
		}
	}
	if access.Background != "" {
		if err = json.Unmarshal([]byte(access.Background), &state.Background); err != nil {
			return state, err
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
		if link.Provider != domain.ForgeProviderGitHub || link.Host != "github.com" {
			continue
		}
		target := fmt.Sprintf("https://github.com/%s/pull/%d", link.RepoPath, link.Number)
		if _, _, _, ok := domain.ReviewTarget(target); !ok {
			continue
		}
		switch link.Source {
		case domain.ChangeRequestSourceManual:
			state.ReviewTargets = append(state.ReviewTargets, target)
		case domain.ChangeRequestSourceBranch:
			// Branch matches can outlive a checkout. Only an operator can promote one to a target.
			if link.State == domain.ChangeRequestStateOpen || link.State == domain.ChangeRequestStateDraft {
				state.ReviewCandidates = append(state.ReviewCandidates, target)
			}
		}
	}
	state.SupportsWatch = true
	state.SupportsContinuation = !state.AnalysisOnly
	projects, err := q.ListSessionProjects(ctx, id)
	if err != nil {
		return state, err
	}
	for _, row := range projects {
		if row.BindingID == "" {
			continue
		}
		p, err := projectFromRow(row)
		if err != nil {
			return state, err
		}
		state.InboxTargets = append(state.InboxTargets, domain.GitTarget{BindingID: p.BindingID, Name: p.Name, Project: p})
		if p.Kind != domain.ProjectKindRepo && p.Kind != domain.ProjectKindWorktree {
			continue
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
		if item.Spec.PlaybookID != "" {
			if err = loadPlayback(ctx, tx, &item, r.Playback); err != nil {
				return state, err
			}
		}
		state.Rules = append(state.Rules, item)
	}
	err = loadPlaybooks(ctx, tx, &state)
	return state, err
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
		r.Playback.SessionID = w.AnalysisSessionID
		r.NextAt = w.Deadline
	} else if due != 0 {
		at := time.Unix(due, 0).UTC()
		r.NextAt = &at
	}
	var saved storedScheduleSpec
	err := json.Unmarshal([]byte(spec), &saved)
	r.Spec, r.AfterTurn, r.Work = saved.ScheduleSpec, saved.AfterTurn, saved.Work
	if r.Work != nil {
		r.Continuation = "here"
		if r.Work.Pending != nil {
			r.Continuation = "waiting"
		}
	}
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
// Replace only an existing restricted profile. Revoke previous permissions
// before exposing the new identity; keep an already-reapproved linked
// playbook grant only when its full target profile matches exactly.
func (s *Store) replaceAnalysisTx(ctx context.Context, tx *sql.Tx, q *db.Queries, state domain.SessionSchedules, replacement domain.AnalysisTarget, installed string, event domain.StreamEvent) ([]domain.StreamEvent, error) {
	if !state.AnalysisOnly || domain.IsAgent(ctx) || domain.IsLegacyPeer(ctx) {
		return nil, domain.ErrForbidden
	}
	if _, err := tx.ExecContext(ctx, "UPDATE session_schedule_access SET analysis=? WHERE session_id=? AND analysis<>''", installed, state.SessionID); err != nil {
		return nil, err
	}
	if err := revokeGrants(ctx, tx, state.SessionID, "", event.Seq, nil); err != nil {
		return nil, err
	}
	bg := state.Background
	if bg == nil || bg.RuleID == "" {
		return nil, nil
	}
	if _, err := q.GetSessionByID(ctx, bg.OwnerSessionID); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	update, err := s.invalidateSchedulesTx(ctx, q, bg.OwnerSessionID)
	if err != nil {
		return nil, err
	}
	if err := revokeGrants(ctx, tx, bg.OwnerSessionID, bg.RuleID, update.Seq, &replacement); err != nil {
		return nil, err
	}
	return []domain.StreamEvent{event, update}, nil
}

// Removing approval stops paid playbooks. Free source observations continue.
// When keepTarget is set for a linked rule, preserve a playback grant that
// already targets the exact same full installation profile.
func revokeGrants(ctx context.Context, tx *sql.Tx, owner, rule string, seq int64, keepTarget *domain.AnalysisTarget) error {
	if keepTarget != nil && keepTarget.Fresh && keepTarget.Identity != "" && rule != "" {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT playback FROM session_schedules WHERE session_id=? AND id=?`, owner, rule).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if raw != "" {
			var pb domain.Playback
			if json.Unmarshal([]byte(raw), &pb) == nil && pb.Target != nil && *pb.Target == *keepTarget {
				return nil
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_schedules SET seq=?,
 state=CASE WHEN state='active' THEN 'paused' ELSE state END, due_at=0,
 playback=json_set(playback,'$.Grant.revoked',json('true'))
 WHERE session_id=? AND (?='' OR id=?) AND playback<>'' AND json_type(playback,'$.Grant')='object'`,
		seq, owner, rule, rule); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE session_schedules SET seq=?, watch=json_set(watch,'$.Grant.revoked',json('true'))
 WHERE session_id=? AND (?='' OR id=?) AND watch<>'' AND json_type(watch,'$.Grant')='object'`,
		seq, owner, rule, rule)
	return err
}

func (s *Store) UpdateSchedule(ctx context.Context, id string, intake *domain.IntakeIdentity,
	transition func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) ([]domain.StreamEvent, error) {
	var event domain.StreamEvent
	var batch []domain.StreamEvent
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
		if change.Replacement != nil {
			raw, err := json.Marshal(change.Replacement)
			if err != nil {
				return err
			}
			batch, err = s.replaceAnalysisTx(ctx, tx, q, state, *change.Replacement, string(raw), event)
			return err
		}
		if change.Book != nil {
			b := change.Book
			_, err = tx.ExecContext(ctx, "INSERT INTO session_playbooks VALUES(?,?,?,?,?)", id, b.ID, b.Version, b.Name, b.Text)
			return err
		}
		if change.Mark != nil {
			ruleID = change.Mark.RuleID
			target, err := markWatchResult(ctx, tx, q, id, change.Mark, event.Seq)
			if err != nil || target == "" {
				return err
			}
			if _, err = q.GetSessionByID(ctx, target); errors.Is(err, sql.ErrNoRows) {
				return nil
			} else if err != nil {
				return err
			}
			updated, err := s.invalidateSchedulesTx(ctx, q, target)
			if err != nil {
				return err
			}
			batch = []domain.StreamEvent{event, updated}
			return nil
		}
		wake := change.Result != nil && change.Result.Outcome != domain.ScheduleReviewed
		if r := change.Rule; r != nil {
			stopped := r.State == domain.ScheduleCancelled || r.State == domain.SchedulePaused
			// An optional Pi analysis moves the watch result into Runs. It still
			// ends the original wait, as does switching to a potentially silent check.
			if r.AfterTurn != "" && (stopped || len(change.Runs) > 0 || r.Watch == nil && r.Spec.ReviewURL != "") {
				r.AfterTurn = ""
				wake = true
			}
			wake = wake || r.Work != nil && (stopped || r.Work.Pending != nil)
		} else if state.Enabled && !change.Enabled {
			for _, rule := range state.Rules {
				if rule.State == domain.ScheduleActive && rule.AfterTurn != "" {
					wake = true
					break
				}
			}
		}
		if wake {
			if _, err = clearSessionSnoozeTx(ctx, q, id, formatTime(s.now())); err != nil {
				return err
			}
		}
		if len(change.Runs) > 0 || change.Rule != nil && change.Rule.Spec.PlaybookID != "" && change.Rule.Work == nil {
			if change.Rule != nil {
				ruleID = change.Rule.ID
			}
			batch, err = s.saveScheduleRuns(ctx, tx, q, state, event, change)
			return err
		}
		if change.Rule != nil {
			ruleID = change.Rule.ID
			if change.Input != nil {
				if !state.Enabled || state.Archived || change.Rule.Work == nil || change.Input.SessionID != id ||
					change.Input.Origin != domain.MessageOriginScheduleAnalysis || change.Result == nil || change.Result.Analysis == nil ||
					change.Input.AttemptID != change.Result.Analysis.AttemptID || change.Input.TurnID != change.Result.Analysis.TurnID {
					return domain.ErrConflict
				}
				lease, err := s.beginDirectInputTx(ctx, q, *change.Input)
				if err != nil {
					return err
				}
				if lease.Replayed || lease.Event == nil {
					return domain.ErrConflict
				}
				batch = []domain.StreamEvent{event, *lease.Event}
				return saveSchedule(ctx, q, id, event.Seq, change.Rule, change.Result)
			}
			if change.Result != nil && change.Result.Analysis != nil && change.Result.Analysis.AttemptID != "" {
				return domain.ErrConflict
			}
			return saveSchedule(ctx, q, id, event.Seq, change.Rule, change.Result)
		}
		if change.Enabled && state.Enabled {
			return nil
		}
		if err := s.pauseWorkTx(ctx, tx, q, id, event.Seq); err != nil {
			return err
		}
		if err := revokeGrants(ctx, tx, id, "", event.Seq, nil); err != nil {
			return err
		}
		if change.Enabled {
			return q.WakeWatches(ctx, id)
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: id, ResultID: ruleID, Seq: receiptSeq}
	})
	if err != nil || event.Seq == 0 {
		return nil, err
	}
	if len(batch) > 0 {
		return batch, nil
	}
	return []domain.StreamEvent{event}, nil
}
