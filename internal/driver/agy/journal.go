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

// openChildJournal rejects symlinks in every directory and the log itself.
// A FIFO or device cannot block opening because the file is opened nonblocking.
func openChildJournal(appDir, childID string) (*os.File, error) {
	if !validChildID(childID) {
		return nil, domain.ErrForbidden
	}
	dir, err := filepath.Abs(appDir)
	if err != nil {
		return nil, err
	}
	const dirFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
	parts = append(parts, "brain", childID, ".system_generated", "logs")
	for _, part := range parts {
		if part == "" {
			continue
		}
		next, openErr := unix.Openat(fd, part, dirFlags, 0)
		_ = unix.Close(fd)
		if openErr != nil {
			return nil, openErr
		}
		fd = next
	}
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

func (s *Session) observeChild(id, parentToolID, title string) string {
	if s.sink == nil || s.journalDir == "" || (s.cfg.EnableJournalObserver != nil && !*s.cfg.EnableJournalObserver) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || id == s.nativeID {
		return ""
	}
	if stream := s.journals[id]; stream != "" {
		return stream
	}
	if len(s.journals) >= maxObservedChildren {
		return ""
	}
	streamID := "agy-" + id
	s.journals[id] = streamID
	s.journalWG.Add(1)
	go func() {
		defer s.journalWG.Done()
		s.readChild(s.journalCtx, id, domain.Stream{
			ID: streamID, SessionID: s.spec.SessionID, ParentStreamID: "root", ParentToolCallID: parentToolID,
			Role: domain.StreamRoleSubagent, Title: firstText(title, "Subagent"), Harness: HarnessName,
			Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
		})
	}()
	return streamID
}

func (s *Session) readChild(ctx context.Context, id string, stream domain.Stream) {
	if err := s.sink.OnStreamUpsert(ctx, stream); err != nil {
		return
	}
	child := childJournal{
		session: s, streamID: stream.ID, turnID: stream.ID + "-turn",
		tools: make(map[string]toolSnapshot),
	}
	child.turn(ctx, domain.TurnStatusStarted, "")
	err := followChildJournal(ctx, s.journalDir, id, child.apply)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Debug("agy child journal observation ended", "conversationId", id, "err", err)
		child.turn(ctx, domain.TurnStatusInterrupted, "agy_journal_unavailable")
		return
	}
	child.turn(ctx, domain.TurnStatusCompleted, "")
}

func followChildJournal(ctx context.Context, appDir, id string, consume func(context.Context, []byte) (bool, error)) error {
	f, err := openChildJournal(appDir, id)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReaderSize(io.LimitReader(f, maxJournalBytes), 64<<10)
	ticker := time.NewTicker(journalPollInterval)
	defer ticker.Stop()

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
			done, err := consume(ctx, bytes.TrimSpace(partial))
			if done || err != nil {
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
	session  *Session
	streamID string
	turnID   string
	nextID   int
	tools    map[string]toolSnapshot
	order    []string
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
	ToolCalls  []struct {
		Name       string          `json:"name"`
		ID         string          `json:"id"`
		CallID     string          `json:"call_id"`
		ToolCallID string          `json:"tool_call_id"`
		Args       json.RawMessage `json:"args"`
		Arguments  json.RawMessage `json:"arguments"`
		Input      json.RawMessage `json:"input"`
	} `json:"tool_calls"`
}

func (c *childJournal) apply(ctx context.Context, line []byte) (bool, error) {
	if len(line) == 0 {
		return false, nil
	}
	var row journalRecord
	if line[0] != '{' {
		return false, fmt.Errorf("journal record is not an object")
	}
	if err := json.Unmarshal(line, &row); err != nil {
		return false, err
	}
	entryType := strings.ToUpper(row.Type)
	source := strings.ToUpper(row.Source)
	switch {
	case entryType == "USER_INPUT" || entryType == "USER_MESSAGE" || source == "USER":
		c.message(ctx, "user", rawValue(row.Content))
	case entryType == "PLANNER_RESPONSE" || source == "MODEL" && (row.Thinking != "" || row.Response != "" || row.Text != "" || len(row.ToolCalls) != 0):
		if row.Thinking != "" {
			c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: row.Thinking, Finished: true,
			})
		}
		text := firstText(row.Response, row.Text, rawValue(row.Content))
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
			tool.apply(toolUpdate{ID: id, Name: call.Name, Status: "in_progress", RawInput: args}, nil)
			c.tools[id] = tool
			c.order = append(c.order, id)
			c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindToolCall, tool.payload)
		}
		return text != "" && len(row.ToolCalls) == 0 && len(c.tools) == 0, nil
	case entryType == "TOOL_RESULT" || entryType == "GENERIC" || entryType == "RUN_COMMAND":
		c.toolResult(ctx, row)
	}
	return false, nil
}

func (c *childJournal) toolResult(ctx context.Context, row journalRecord) {
	id := firstText(row.CallID, row.ToolCallID, row.ACPCallID)
	if id == "" {
		for len(c.order) > 0 && id == "" {
			candidate := c.order[0]
			c.order = c.order[1:]
			if _, pending := c.tools[candidate]; pending {
				id = candidate
			}
		}
	}
	tool, ok := c.tools[id]
	if !ok {
		return
	}
	delete(c.tools, id)
	status := "completed"
	switch strings.ToUpper(row.Status) {
	case "ERROR", "FAILED", "CANCELLED":
		status = "failed"
	}
	output := row.Output
	if len(output) == 0 {
		output = row.Content
	}
	tool.apply(toolUpdate{ID: id, Status: status, RawOutput: output}, nil)
	c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindToolCall, tool.payload)
}

func (c *childJournal) message(ctx context.Context, role, text string) {
	if text != "" {
		c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: role, Text: text,
		})
	}
}

func (c *childJournal) turn(ctx context.Context, status domain.TurnStatus, errorCode string) {
	c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: status, ErrorCode: errorCode,
	})
}
