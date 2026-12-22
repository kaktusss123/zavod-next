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

func resultSession(owner string, result domain.ScheduleResult) string {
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
			run := res.Execution
			if run == nil {
				return nil, domain.ErrConflict
			}
			if err := projectExecution(ctx, tx, q, resultSession(r.SessionID, res), run); err != nil {
				return nil, err
			}
			switch {
			case run.Status == "failed":
				r.Alert = "work_failed"
			case run.Status == "uncertain" || run.Status == "interrupted" || run.Status == "deleted" && run.Reason == "uncertain":
				r.Alert = "work_uncertain"
			case r.Alert == "inbox_limit":
				if pendingExecution(run.Status) {
					r.Alert = "work_running"
				}
			case r.Alert != domain.ScheduleChanged:
				// Keep unrelated notifications ahead of ordinary completions.
			case run.Status == "completed" || run.Status == "blocked" || run.Status == "deleted":
				r.Alert = "work_" + run.Status
			default:
				r.Alert = "work_running"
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
		summary.ScheduleSeq = &signal.Seq
		summary.ScheduleAlert = signal.Alert
		if summary.ArchivedAt == nil {
			summary.Schedule = summarizeSchedules(signal.ActiveRules, summary.SnoozeIndefinite)
		}
	}
}

// Only active rules on an enabled owner reach the card. Prefer the rules
// that actually put it to sleep, then events, then the nearest user time.
// The ID breaks ties without reordering a card on each poll or edit.
type cardRule struct {
	ID    string
	Spec  storedScheduleSpec
	Watch *storedWatch
	Timer int64
}

func (r cardRule) time() *time.Time {
	if r.Watch != nil {
		return r.Watch.Deadline
	}
	t := time.Unix(r.Timer, 0).UTC()
	return &t
}

func (r cardRule) before(other cardRule, snoozed bool) bool {
	switch {
	case snoozed && (r.Spec.AfterTurn == "") != (other.Spec.AfterTurn == ""):
		return r.Spec.AfterTurn != ""
	case (r.Watch == nil) != (other.Watch == nil):
		return r.Watch != nil
	}
	a, b := r.time(), other.time()
	if a == nil || b == nil {
		if a != b {
			return a != nil
		}
	} else if !a.Equal(*b) {
		return a.Before(*b)
	}
	return r.ID < other.ID
}

func summarizeSchedules(raw string, snoozed bool) *domain.ScheduleSummary {
	var rules []cardRule
	if raw == "" || raw == "[]" || json.Unmarshal([]byte(raw), &rules) != nil || len(rules) == 0 {
		return nil
	}
	s := &domain.ScheduleSummary{Count: len(rules)}
	first := rules[0]
	for _, r := range rules {
		if r.Spec.Work != nil || r.Spec.PlaybookID != "" {
			s.Automatic++
		}
		if r.before(first, snoozed) {
			first = r
		}
	}
	spec := first.Spec
	s.RuleID = first.ID
	s.Waiting = snoozed && spec.AfterTurn != ""
	s.NextAt = first.time()
	if spec.Daily {
		s.DailyAt, s.Zone = spec.At, spec.Zone
	}
	switch {
	case spec.ReviewURL != "":
		_, _, s.Target, _ = domain.ReviewTarget(spec.ReviewURL)
		s.Kind = "review_check"
		if first.Watch != nil {
			s.Kind = "review"
			if spec.Discussion != "" {
				if s.Target != "" {
					s.Target = "#" + s.Target
				} else if _, n, ok := strings.Cut(spec.ReviewURL, "/-/merge_requests/"); ok {
					s.Target = "!" + n
				}
			}
		}
	case first.Watch != nil:
		s.Kind, s.Target = "git", first.Watch.ProjectName
	case spec.BindingID != "":
		// A manual inbox run can keep a temporary due time between batches.
		s.Kind, s.NextAt = "inbox", nil
	default:
		s.Kind = "timer"
	}
	return s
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
		target := resultSession(sessionID, res)
		if err := projectExecution(ctx, tx, q, target, res.Execution); err != nil {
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
				res.Execution, res.TargetSessionID = nil, ""
			}
			target := resultSession(id, res)
			if err := projectExecution(ctx, tx, q, target, res.Execution); err != nil {
				return err
			}
			if res.Object != nil {
				r, _ := state.Rule(res.RuleID)
				p, ok := r.Playback.Positions[res.Object.ID]
				if ok && p.LastResultSeq == raw.Seq && p.Fingerprint != p.Original && !p.Missing {
					res.UpdatedVersion = p.Version
				}
			}
			res.Seq = raw.Seq
			state.Results = append(state.Results, res)
		}
		if domain.IsAgent(ctx) {
			redactPlaybooks(&state)
			return nil
		}
		if before == 0 && (len(state.Rules) > 0 || len(state.Results) > 0) {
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
		if link.Source == domain.ChangeRequestSourceManual {
			var url string
			switch link.Provider {
			case domain.ForgeProviderGitHub:
				if link.Host == "github.com" {
					url = fmt.Sprintf("https://github.com/%s/pull/%d", link.RepoPath, link.Number)
				}
			case domain.ForgeProviderGitLab:
				url = fmt.Sprintf("https://%s/%s/-/merge_requests/%d", link.Host, link.RepoPath, link.Number)
			}
			if url != "" {
				if state.Discussions == nil {
					state.Discussions = make(map[string]domain.ChangeRequest)
				}
				link.URL = url
				state.Discussions[url] = link
				state.DiscussionTargets = append(state.DiscussionTargets, url)
			}
		}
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
		r.Watch = &w.ScheduleWatch
		r.Watch.Seen = w.Published
		r.NextAt = w.Deadline
	} else if due != 0 {
		at := time.Unix(due, 0).UTC()
		r.NextAt = &at
	}
	var saved storedScheduleSpec
	err := json.Unmarshal([]byte(spec), &saved)
	r.Spec, r.AfterTurn, r.Work, r.FilterScope = saved.ScheduleSpec, saved.AfterTurn, saved.Work, saved.FilterScope
	if r.Work != nil {
		if r.Spec.BindingID != "" || (r.Watch != nil) != (r.Spec.ReviewURL != "") {
			return r, domain.ErrConflict
		}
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

// Disabling schedules or restoring the database revokes the inbox budget.
func revokeGrants(ctx context.Context, tx *sql.Tx, owner string, seq int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE session_schedules SET seq=?,
 state=CASE WHEN state='active' THEN 'paused' ELSE state END, due_at=0,
 playback=json_set(playback,'$.Grant.revoked',json('true'))
 WHERE session_id=? AND playback<>'' AND json_type(playback,'$.Grant')='object'`, seq, owner)
	return err
}

// The transition sees the current owner, grant and linked objects under
// the same writer transaction that records the event and command receipt.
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
			if r.AfterTurn != "" && (r.Revision == 0 || change.Snooze) {
				if _, err := q.ForgetScheduleWait(ctx, db.ForgetScheduleWaitParams{SessionID: id, KeepTurn: r.AfterTurn}); err != nil {
					return err
				}
			}
			stopped := r.State == domain.ScheduleCancelled || r.State == domain.SchedulePaused
			// A successful review check can finish an agent's wait silently.
			if r.AfterTurn != "" && (stopped || change.Result != nil) {
				r.AfterTurn = ""
				wake = true
			}
			wake = wake || !stopped && r.Work != nil && r.Work.Pending != nil
		} else if state.Enabled && !change.Enabled {
			for _, rule := range state.Rules {
				if rule.State == domain.ScheduleActive && rule.AfterTurn != "" {
					wake = true
					break
				}
			}
		}
		if wake {
			if _, err = clearActiveSessionSnoozeTx(ctx, q, id, formatTime(s.now())); err != nil {
				return err
			}
		}
		if change.Rule != nil && change.Rule.IsInbox() {
			ruleID = change.Rule.ID
			batch, err = s.saveScheduleRuns(ctx, tx, q, state, event, change)
			return err
		}
		if change.Rule != nil {
			ruleID = change.Rule.ID
			if change.Input != nil {
				if !state.Enabled || state.Archived || change.Rule.Work == nil || change.Input.SessionID != id ||
					change.Input.Origin != domain.MessageOriginSchedule || change.Result == nil || change.Result.Execution == nil ||
					change.Input.AttemptID != change.Result.Execution.AttemptID || change.Input.TurnID != change.Result.Execution.TurnID {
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
			if change.Result != nil && change.Result.Execution != nil && change.Result.Execution.AttemptID != "" {
				return domain.ErrConflict
			}
			if err := saveSchedule(ctx, q, id, event.Seq, change.Rule, change.Result); err != nil {
				return err
			}
			if change.Snooze && change.Rule.AfterTurn == change.Rule.ID {
				return snoozeAfterRegistration(ctx, tx, id, change.Rule.ID, s.now())
			}
			return nil
		}
		if change.Enabled && state.Enabled {
			return nil
		}
		if err := s.pauseWorkTx(ctx, tx, q, id, event.Seq); err != nil {
			return err
		}
		if err := revokeGrants(ctx, tx, id, event.Seq); err != nil {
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
