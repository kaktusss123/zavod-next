package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"golang.org/x/sys/unix"
)

const (
	maxJournalBytes     = 16 << 20
	maxJournalRecord    = 1 << 20
	maxObservedChildren = 128
	journalPollInterval = 100 * time.Millisecond
	journalOpenWait     = time.Second
	journalPartialWait  = time.Second
)

func validChildID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i, b := range []byte(id) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || i > 0 && (b == '-' || b == '_') {
			continue
		}
		return false
	}
	return true
}

func conversationID(raw json.RawMessage) string {
	return findConversationID(raw, 0)
}

func findConversationID(raw json.RawMessage, depth int) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || depth > 6 {
		return ""
	}
	switch raw[0] {
	case '"':
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return ""
		}
		// Native ACP often embeds the structured invocation result in its text.
		const marker = "Created the following subagent:"
		before, after, found := strings.Cut(strings.TrimSpace(text), marker)
		if !found || (before != "" && !strings.HasPrefix(before, "Created At: ")) {
			return ""
		}
		var payload json.RawMessage
		if json.NewDecoder(strings.NewReader(after)).Decode(&payload) == nil {
			return findConversationID(payload, depth+1)
		}
	case '{':
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return ""
		}
		for _, key := range []string{"conversationId", "conversation_id"} {
			var id string
			if json.Unmarshal(fields[key], &id) == nil && validChildID(id) {
				return id
			}
		}
		for _, key := range []string{"subagent_info", "output", "text", "stdout", "aggregatedOutput", "value", "content"} {
			if id := findConversationID(fields[key], depth+1); id != "" {
				return id
			}
		}
	case '[':
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			return ""
		}
		for _, item := range list {
			if id := findConversationID(item, depth+1); id != "" {
				return id
			}
		}
	}
	return ""
}

// openChildJournal pins the configured app data directory. Its trusted path
// may include system aliases above it, e.g. /var on macOS. O_NOFOLLOW rejects
// a symlink at the root itself and at every untrusted path component below it.
func openChildJournal(appDir, childID string) (*os.File, error) {
	if !validChildID(childID) {
		return nil, domain.ErrForbidden
	}
	dir, err := filepath.Abs(appDir)
	if err != nil {
		return nil, err
	}
	const dirFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW
	fd, err := unix.Open(dir, dirFlags, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range []string{"brain", childID, ".system_generated", "logs"} {
		next, openErr := unix.Openat(fd, part, dirFlags, 0)
		_ = unix.Close(fd)
		if openErr != nil {
			return nil, openErr
		}
		fd = next
	}
	// Opening a FIFO must not wait for a writer before the regular-file check.
	logFD, err := unix.Openat(fd, "transcript.jsonl", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	_ = unix.Close(fd)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(logFD), "transcript.jsonl")
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("journal is not a regular file")
	}
	if stat.Size() > maxJournalBytes {
		_ = f.Close()
		return nil, domain.ErrPayloadTooLarge
	}
	return f, nil
}

// prepareChild reserves the child stream ID before the parent tool_call is
// emitted and returns a starter so OnStreamUpsert cannot race ahead of the
// parent tool_call row that proves the (stream, turn, toolCallId) -> childStreamId link.
// If the parent tool_call failed to persist (linked == false), the child stream
// still starts with a neutral title so unlinked summary text is never exposed.
func (s *Session) prepareChild(id, parentToolID, title string) (string, func(linked bool)) {
	if !validChildID(id) || s.sink == nil || s.journalDir == "" || (s.cfg.EnableJournalObserver != nil && !*s.cfg.EnableJournalObserver) {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || id == s.nativeID {
		return "", nil
	}
	if stream := s.journals[id]; stream != "" {
		return stream, nil
	}
	if len(s.journals) >= maxObservedChildren {
		return "", nil
	}
	streamID := "agy-" + id
	s.journals[id] = streamID
	stream := domain.Stream{
		ID: streamID, SessionID: s.spec.SessionID, ParentStreamID: "root", ParentToolCallID: parentToolID,
		Role: domain.StreamRoleSubagent, Title: firstText(title, "Subagent"), Harness: HarnessName,
		Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
	}
	return streamID, func(linked bool) {
		if !linked {
			stream.Title = "Subagent"
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.journalWG.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.journalWG.Done()
			s.readChild(s.journalCtx, id, stream)
		}()
	}
}

func (s *Session) triggerParentJournalDiscovery(parentNativeID string) {
	if !validChildID(parentNativeID) || s.sink == nil || s.journalDir == "" ||
		(s.cfg.EnableJournalObserver != nil && !*s.cfg.EnableJournalObserver) {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.journalWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.journalWG.Done()
		ids := discoverParentJournalChildren(s.journalDir, parentNativeID)
		for _, id := range ids {
			// Parent journal records do not carry the ACP toolCallId, so leave
			// ParentToolCallID empty instead of fabricating an unproved link.
			if _, start := s.prepareChild(id, "", "Subagent"); start != nil {
				start(true)
			}
		}
	}()
}

// discoverParentJournalChildren scans the owning parent session's pinned
// transcript.jsonl for confirmed subagent-creation envelopes immediately
// following a model invoke_subagent/spawn_agent tool call. Arbitrary text and
// embedded filesystem paths (such as logAbsoluteUri) are never trusted.
func discoverParentJournalChildren(appDir, parentNativeID string) []string {
	f, err := openChildJournal(appDir, parentNativeID)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	reader := bufio.NewReaderSize(io.LimitReader(f, maxJournalBytes), 64<<10)
	var (
		out             []string
		seen            = make(map[string]struct{})
		pendingSubagent bool
	)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > maxJournalRecord {
			break
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '{' && !domain.HasSecretMarkerJSON(trimmed) {
			var row journalRecord
			if json.Unmarshal(trimmed, &row) == nil {
				entryType := strings.ToUpper(row.Type)
				source := strings.ToUpper(row.Source)
				switch {
				case entryType == "PLANNER_RESPONSE" || source == "MODEL" && len(row.ToolCalls) > 0:
					pendingSubagent = false
					for _, tc := range row.ToolCalls {
						if toolCategory(tc.Name, "") == domain.ToolCallCategorySubagent {
							pendingSubagent = true
							break
						}
					}
				case pendingSubagent && (entryType == "GENERIC" || entryType == "TOOL_RESULT"):
					pendingSubagent = false
					if id := extractCreatedSubagentID(row.Content); id != "" && id != parentNativeID {
						if _, dup := seen[id]; !dup {
							seen[id] = struct{}{}
							out = append(out, id)
						}
					}
				default:
					if entryType == "USER_INPUT" || entryType == "USER_MESSAGE" {
						pendingSubagent = false
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return out
}

func extractCreatedSubagentID(raw json.RawMessage) string {
	text := rawValue(raw)
	if text == "" {
		return ""
	}
	const marker = "Created the following subagent:"
	before, after, found := strings.Cut(strings.TrimSpace(text), marker)
	if !found || (before != "" && !strings.HasPrefix(before, "Created At: ")) {
		return ""
	}
	var payload struct {
		ConversationID      string `json:"conversationId"`
		SnakeConversationID string `json:"conversation_id"`
	}
	if json.NewDecoder(strings.NewReader(after)).Decode(&payload) != nil {
		return ""
	}
	id := firstText(payload.ConversationID, payload.SnakeConversationID)
	if !validChildID(id) {
		return ""
	}
	return id
}

func (s *Session) readChild(ctx context.Context, id string, stream domain.Stream) {
	if err := s.sink.OnStreamUpsert(ctx, stream); err != nil {
		return
	}
	child := childJournal{session: s, streamID: stream.ID}
	child.beginTurn(ctx)
	err := followChildJournal(ctx, s.journalDir, id, child.apply)
	if err != nil && ctx.Err() == nil {
		slog.Debug("agy child journal observation ended", "conversationId", id, "err", err)
		child.endTurn(ctx, domain.TurnStatusInterrupted, "agy_journal_unavailable")
	}
}

func awaitChildJournal(ctx context.Context, appDir, id string, tick <-chan time.Time) (*os.File, error) {
	waitCtx, cancel := context.WithTimeout(ctx, journalOpenWait)
	defer cancel()
	for {
		f, err := openChildJournal(appDir, id)
		if !errors.Is(err, os.ErrNotExist) {
			return f, err
		}
		select {
		case <-waitCtx.Done():
			return nil, err
		case <-tick:
		}
	}
}

func followChildJournal(ctx context.Context, appDir, id string, consume func(context.Context, []byte) error) error {
	ticker := time.NewTicker(journalPollInterval)
	defer ticker.Stop()
	f, err := awaitChildJournal(ctx, appDir, id, ticker.C)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReaderSize(io.LimitReader(f, maxJournalBytes), 64<<10)
	var total int64
	var partial []byte
	var partialSince time.Time
	for ctx.Err() == nil {
		line, readErr := reader.ReadSlice('\n')
		total += int64(len(line))
		if len(partial)+len(line) > maxJournalRecord {
			return domain.ErrPayloadTooLarge
		}
		partial = append(partial, line...)
		switch {
		case readErr == nil:
			if err := consume(ctx, bytes.TrimSpace(partial)); err != nil {
				return err
			}
			partial = partial[:0]
			partialSince = time.Time{}
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			if len(partial) > 0 {
				if partialSince.IsZero() {
					partialSince = time.Now()
				} else if time.Since(partialSince) >= journalPartialWait {
					return fmt.Errorf("journal ends with an incomplete record")
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		default:
			return readErr
		}
		stat, err := f.Stat()
		if err != nil {
			return err
		}
		if stat.Size() > maxJournalBytes || total == maxJournalBytes {
			return domain.ErrPayloadTooLarge
		}
		if stat.Size() < total {
			return fmt.Errorf("journal was truncated")
		}
	}
	return ctx.Err()
}

type childJournal struct {
	session          *Session
	streamID         string
	turnID           string
	turnSeq          int
	nextID           int
	hasModelActivity bool
	tools            []childTool
}

type childTool struct {
	snapshot toolSnapshot
	step     *int
}

type journalRecord struct {
	Type       string          `json:"type"`
	Source     string          `json:"source"`
	Content    json.RawMessage `json:"content"`
	Thinking   string          `json:"thinking"`
	Response   string          `json:"response"`
	Text       string          `json:"text"`
	Output     json.RawMessage `json:"output"`
	Status     string          `json:"status"`
	CallID     string          `json:"call_id"`
	ToolCallID string          `json:"tool_call_id"`
	ACPCallID  string          `json:"toolCallId"`
	StepIndex  *int            `json:"step_index"`
	ToolStep   *int            `json:"tool_step_index"`
	CallStep   *int            `json:"call_step_index"`
	ToolCalls  []struct {
		Name       string          `json:"name"`
		ID         string          `json:"id"`
		CallID     string          `json:"call_id"`
		ToolCallID string          `json:"tool_call_id"`
		StepIndex  *int            `json:"step_index"`
		Args       json.RawMessage `json:"args"`
		Arguments  json.RawMessage `json:"arguments"`
		Input      json.RawMessage `json:"input"`
	} `json:"tool_calls"`
}

func (c *childJournal) apply(ctx context.Context, line []byte) error {
	if len(line) == 0 {
		return nil
	}
	var row journalRecord
	if line[0] != '{' {
		return fmt.Errorf("journal record is not an object")
	}
	if err := json.Unmarshal(line, &row); err != nil {
		return err
	}
	secret := domain.HasSecretMarkerJSON(line)
	entryType := strings.ToUpper(row.Type)
	source := strings.ToUpper(row.Source)
	switch {
	case entryType == "USER_INPUT" || entryType == "USER_MESSAGE" || source == "USER":
		c.rotateTurnOnUserBoundary(ctx)
		if !secret {
			c.message(ctx, "user", rawValue(row.Content))
		}
	case entryType == "SYSTEM_MESSAGE" && source == "SYSTEM":
		if !secret {
			if delivered := journalDeliveredMessage(rawValue(row.Content)); delivered != "" {
				c.rotateTurnOnUserBoundary(ctx)
				c.message(ctx, "user", delivered)
			}
		}
	case entryType == "PLANNER_RESPONSE" || source == "MODEL" && (row.Thinking != "" || row.Response != "" || row.Text != "" || len(row.ToolCalls) != 0):
		c.hasModelActivity = true
		text := firstText(row.Response, row.Text, rawValue(row.Content))
		if secret {
			for _, call := range row.ToolCalls {
				step := call.StepIndex
				if step == nil {
					step = row.StepIndex
				}
				c.tools = append(c.tools, childTool{
					snapshot: toolSnapshot{
						payload: domain.ToolCallEventPayload{ToolCallID: firstText(call.ID, call.CallID, call.ToolCallID)},
						secret:  true,
					},
					step: step,
				})
			}
		} else {
			if row.Thinking != "" {
				c.beginTurn(ctx)
				_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
					Kind: domain.StreamEventKindThinking, Text: row.Thinking, Finished: true,
				})
			}
			c.message(ctx, "assistant", text)
			for _, call := range row.ToolCalls {
				if call.Name == "" {
					continue
				}
				id := firstText(call.ID, call.CallID, call.ToolCallID)
				if id == "" {
					c.nextID++
					id = fmt.Sprintf("tool-%d", c.nextID)
				}
				args := call.Args
				if len(args) == 0 {
					args = call.Arguments
				}
				if len(args) == 0 {
					args = call.Input
				}
				tool := toolSnapshot{}
				tool.applyObserved(toolUpdate{ID: id, Name: call.Name, Status: "in_progress", RawInput: args}, nil)
				step := call.StepIndex
				if step == nil {
					step = row.StepIndex
				}
				c.beginTurn(ctx)
				c.tools = append(c.tools, childTool{snapshot: tool, step: step})
				_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindToolCall, tool.payload)
			}
		}
		switch strings.ToUpper(row.Status) {
		case "CANCELLED", "CANCELED":
			c.tools = nil
			c.endTurn(ctx, domain.TurnStatusInterrupted, "cancelled")
		case "ERROR", "FAILED":
			c.tools = nil
			c.endTurn(ctx, domain.TurnStatusFailed, "agy_child_failed")
		default:
			if text != "" && len(row.ToolCalls) == 0 && !slices.ContainsFunc(c.tools, func(t childTool) bool { return !t.snapshot.secret }) {
				c.tools = nil
				c.endTurn(ctx, domain.TurnStatusCompleted, "")
			}
		}
	case entryType == "TOOL_RESULT" || entryType == "GENERIC" || entryType == "RUN_COMMAND":
		c.toolResult(ctx, row, secret)
	}
	return nil
}

// send_message is delivered to the child as a native system envelope with
// a sender and a content body. Other system notices do not start a child turn.
func journalDeliveredMessage(content string) string {
	content = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(content), "<SYSTEM_MESSAGE>"))
	header, body, ok := strings.Cut(content, " content=")
	if !ok || !strings.HasPrefix(header, "[Message] ") || !strings.Contains(header, " sender=") || strings.ContainsRune(header, '\n') {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "</SYSTEM_MESSAGE>"))
}

func (c *childJournal) resultTool(row journalRecord, exactOnly bool) int {
	id := firstText(row.CallID, row.ToolCallID, row.ACPCallID)
	for _, value := range []string{row.CallID, row.ToolCallID, row.ACPCallID} {
		if value != "" && value != id {
			return -1
		}
	}
	step := row.ToolStep
	if step == nil {
		step = row.CallStep
	} else if row.CallStep != nil && *step != *row.CallStep {
		return -1
	}
	if id != "" || step != nil {
		index := -1
		for i, tool := range c.tools {
			if id != "" && tool.snapshot.payload.ToolCallID != id {
				continue
			}
			if step != nil && (tool.step == nil || *tool.step != *step) {
				continue
			}
			if index != -1 {
				return -1
			}
			index = i
		}
		return index
	}
	if exactOnly || slices.ContainsFunc(c.tools, func(t childTool) bool { return t.snapshot.secret }) {
		return -1
	}
	// A bare step_index can name the result's row instead of its call.
	if row.StepIndex != nil {
		for i, tool := range c.tools {
			if tool.step != nil && *tool.step == *row.StepIndex {
				return i
			}
		}
	}
	if len(c.tools) > 0 {
		return 0
	}
	return -1
}

func (c *childJournal) toolResult(ctx context.Context, row journalRecord, secret bool) {
	index := c.resultTool(row, secret)
	if index == -1 {
		return
	}
	tool := c.tools[index].snapshot
	c.tools = slices.Delete(c.tools, index, index+1)
	if tool.secret {
		return
	}
	status := "completed"
	switch strings.ToUpper(row.Status) {
	case "CANCELLED", "CANCELED":
		status = "cancelled"
	case "ERROR", "FAILED":
		status = "failed"
	}
	if secret {
		var secretRef *domain.SecretFileRef
		if data, ok := extractMarkedSecretOutput(row.Output, row.Content); ok {
			secretRef = c.session.captureMarkedToolSecret(ctx, c.streamID, c.turnID, tool.payload.ToolCallID, safeSecretToolLabel(tool.payload.Name), data)
		}
		c.session.emitSecretToolCall(ctx, c.streamID, c.turnID, tool.payload.ToolCallID, "", mapToolCallStatus(status, tool.payload.Status), secretRef)
		return
	}
	output := row.Output
	if len(output) == 0 {
		output = row.Content
	}
	tool.applyObserved(toolUpdate{ID: tool.payload.ToolCallID, Status: status, RawOutput: output}, nil)
	c.hasModelActivity = true
	_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindToolCall, tool.payload)
}

func (c *childJournal) rotateTurnOnUserBoundary(ctx context.Context) {
	if c.turnID != "" && c.hasModelActivity {
		c.tools = nil
		c.endTurn(ctx, domain.TurnStatusCompleted, "")
	}
}

func (c *childJournal) message(ctx context.Context, role, text string) {
	if text != "" {
		c.beginTurn(ctx)
		_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: role, Text: text,
		})
	}
}

func (c *childJournal) beginTurn(ctx context.Context) {
	if c.turnID == "" {
		c.turnSeq++
		if c.session != nil && c.session.spec.LaunchAttemptID > 0 {
			c.turnID = fmt.Sprintf("%s-launch-%d-turn-%d", c.streamID, c.session.spec.LaunchAttemptID, c.turnSeq)
		} else {
			c.turnID = fmt.Sprintf("%s-turn-%d", c.streamID, c.turnSeq)
		}
		c.hasModelActivity = false
		c.turn(ctx, domain.TurnStatusStarted, "", "")
	}
}

func (c *childJournal) endTurn(ctx context.Context, status domain.TurnStatus, errorCode string) {
	if c.turnID != "" {
		c.turn(ctx, status, errorCode, domain.TurnOutcomeConfidenceObserved)
		c.turnID = ""
		c.hasModelActivity = false
	}
}

func (c *childJournal) turn(ctx context.Context, status domain.TurnStatus, errorCode string, confidence domain.TurnOutcomeConfidence) {
	_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		Status:            status,
		OutcomeConfidence: confidence,
		ErrorCode:         errorCode,
	})
}
