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

func (s *Session) currentKillAllGen() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.killAllGen
}

// prepareChild reserves the child stream ID before the parent tool_call is
// emitted and returns a starter so OnStreamUpsert cannot race ahead of the
// parent tool_call row that proves the (stream, turn, toolCallId) -> childStreamId link.
// If the parent tool_call failed to persist (linked == false), the child stream
// still starts with a neutral title so unlinked summary text is never exposed.
func (s *Session) prepareChild(id, parentToolID, title string) (string, func(linked bool)) {
	modelID, thinkingLevel := s.resolveChildModelAndThinking("")
	return s.prepareChildWithGen(id, parentToolID, title, modelID, thinkingLevel, s.currentKillAllGen())
}

func (s *Session) resolveChildModelAndThinking(rawArguments string) (string, string) {
	s.mu.Lock()
	parentModel := strings.TrimSpace(s.activeModelID)
	parentThinking := strings.TrimSpace(s.activeThinkingLevel)
	s.mu.Unlock()
	if parentModel == "" {
		parentModel = strings.TrimSpace(s.spec.ModelID)
	}
	if parentThinking == "" {
		parentThinking = strings.TrimSpace(s.spec.ThinkingLevel)
	}
	if parentThinking == "" && parentModel != "" {
		base, effort := splitModelEffort(parentModel)
		if effort != "" {
			parentModel = base
			parentThinking = effort
		}
	}

	rawModel := strings.TrimSpace(extractJSONStringField(rawArguments, "Model", "model"))
	if rawModel == "" || strings.EqualFold(rawModel, "inherit") {
		return parentModel, parentThinking
	}
	if idx := strings.LastIndex(rawModel, "("); idx > 0 && strings.HasSuffix(rawModel, ")") {
		effort := strings.ToLower(strings.TrimSpace(rawModel[idx+1 : len(rawModel)-1]))
		if slices.Contains(orderedEfforts, effort) {
			return strings.TrimSpace(rawModel[:idx]), effort
		}
	}
	base, effort := splitModelEffort(rawModel)
	if effort != "" {
		return base, effort
	}
	return rawModel, ""
}

func extractJSONStringField(raw string, keys ...string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return ""
	}
	for _, key := range keys {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *Session) prepareChildWithGen(id, parentToolID, title, modelID, thinkingLevel string, spawnGen uint64) (string, func(linked bool)) {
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
	if s.killAllGen > spawnGen {
		if s.killedChildren == nil {
			s.killedChildren = make(map[string]bool)
		}
		s.killedChildren[id] = true
	}
	streamID := "agy-" + id
	s.journals[id] = streamID
	stream := domain.Stream{
		ID: streamID, SessionID: s.spec.SessionID, ParentStreamID: "root", ParentToolCallID: parentToolID,
		Role: domain.StreamRoleSubagent, Title: firstText(title, "Subagent"), Harness: HarnessName,
		ModelID: strings.TrimSpace(modelID), ThinkingLevel: strings.TrimSpace(thinkingLevel),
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
		if s.childCancels == nil {
			s.childCancels = make(map[string]context.CancelFunc)
		}
		childCtx, childCancel := context.WithCancel(s.journalCtx)
		s.childCancels[id] = childCancel
		alreadyKilled := s.killedChildren[id] || s.killAllGen > spawnGen
		if alreadyKilled {
			if s.killedChildren == nil {
				s.killedChildren = make(map[string]bool)
			}
			s.killedChildren[id] = true
		}
		s.journalWG.Add(1)
		s.mu.Unlock()
		if alreadyKilled {
			childCancel()
		}
		go func() {
			defer func() {
				childCancel()
				s.mu.Lock()
				delete(s.childCancels, id)
				s.mu.Unlock()
				s.journalWG.Done()
			}()
			s.readChild(childCtx, id, stream)
		}()
	}
}

const (
	parentDiscoveryMaxAttempts = 5
	parentDiscoveryRetryDelay  = 50 * time.Millisecond
)

type discoveredChild struct {
	id     string
	role   string
	prompt string
	callID string
}

type pendingSubagentCall struct {
	role   string
	prompt string
	callID string
}

func isGenericSubagentTitle(title string) bool {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "", "invoke_subagent", "run invoke_subagent", "subagent", "agent", "task", "spawn_agent":
		return true
	default:
		return false
	}
}

func unquoteNestedString(raw json.RawMessage) string {
	text := strings.TrimSpace(rawValue(raw))
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		var nested string
		if json.Unmarshal([]byte(text), &nested) == nil {
			return strings.TrimSpace(nested)
		}
	}
	return text
}

func extractSubagentArgs(raw json.RawMessage) (role, prompt string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || domain.HasSecretMarkerJSON(trimmed) {
		return "", ""
	}
	if trimmed[0] == '"' {
		var unwrapped string
		if json.Unmarshal(trimmed, &unwrapped) != nil {
			return "", ""
		}
		trimmed = bytes.TrimSpace([]byte(unwrapped))
		if len(trimmed) == 0 || domain.HasSecretMarkerJSON(trimmed) {
			return "", ""
		}
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return "", ""
	}
	for _, key := range []string{"Role", "role", "Title", "title", "TypeName", "typeName", "subagent_type"} {
		if val := unquoteNestedString(fields[key]); val != "" && !isGenericSubagentTitle(val) {
			role = boundedText(val, 256)
			break
		}
	}
	for _, key := range []string{"Prompt", "prompt", "brief", "task", "Task", "Description", "description"} {
		if val := unquoteNestedString(fields[key]); val != "" {
			prompt = boundedText(val, 4096)
			break
		}
	}
	return role, prompt
}

// subagentTitle returns a non-generic role/title for a subagent tool call, or
// "" when only generic placeholders are present so callers can fall back cleanly.
func subagentTitle(payload domain.ToolCallEventPayload) string {
	role, _ := extractSubagentArgs(json.RawMessage(payload.RawArguments))
	if !isGenericSubagentTitle(role) {
		return role
	}
	if !isGenericSubagentTitle(payload.Summary) {
		return strings.TrimSpace(payload.Summary)
	}
	return ""
}

func (s *Session) hasTrackedChild(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.journals[id]
	return ok
}

func (s *Session) toolCallLinked(turn *activeTurn, toolCallID string) bool {
	if turn == nil || toolCallID == "" {
		return true
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	s.mu.Lock()
	stillActive := s.turn == turn && !s.closed
	s.mu.Unlock()
	if !stillActive {
		return true
	}
	t, ok := turn.tools[toolCallID]
	return !ok || t.payload.ChildStreamID != ""
}

func (s *Session) linkAndStartDiscoveredChild(turn *activeTurn, completedToolCallID string, child discoveredChild) bool {
	return s.linkAndStartDiscoveredChildWithGen(turn, completedToolCallID, child, s.currentKillAllGen())
}

func (s *Session) linkAndStartDiscoveredChildWithGen(turn *activeTurn, completedToolCallID string, child discoveredChild, discoverySpawnGen uint64) bool {
	if s.hasTrackedChild(child.id) {
		return false
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()

	s.mu.Lock()
	activeTurnMatch := turn != nil && s.turn == turn
	s.mu.Unlock()

	var (
		matchedID   string
		matchedTool toolSnapshot
	)
	if activeTurnMatch {
		matchedID, matchedTool = matchUnlinkedSubagentTool(turn.tools, completedToolCallID, child)
	}
	if matchedID != "" {
		title := firstText(subagentTitle(matchedTool.payload), child.role, "Subagent")
		modelID, thinkingLevel := s.resolveChildModelAndThinking(matchedTool.payload.RawArguments)
		streamID, startChild := s.prepareChildWithGen(child.id, matchedID, title, modelID, thinkingLevel, matchedTool.spawnGen)
		if startChild == nil {
			return false
		}
		matchedTool.payload.ChildStreamID = streamID
		turn.tools[matchedID] = matchedTool
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		emitErr := s.emit(ctx, "root", turn.id, domain.StreamEventKindToolCall, matchedTool.payload)
		startChild(emitErr == nil)
		return true
	}

	if completedToolCallID != "" && child.callID != "" && child.callID != completedToolCallID {
		return false
	}
	title := firstText(child.role, "Subagent")
	unlinkedGen := s.currentKillAllGen()
	if child.callID != "" && child.callID == completedToolCallID {
		unlinkedGen = discoverySpawnGen
	}
	modelID, thinkingLevel := s.resolveChildModelAndThinking("")
	if _, startChild := s.prepareChildWithGen(child.id, "", title, modelID, thinkingLevel, unlinkedGen); startChild != nil {
		startChild(true)
		return true
	}
	return false
}

func matchUnlinkedSubagentTool(tools map[string]toolSnapshot, preferredID string, child discoveredChild) (string, toolSnapshot) {
	isCandidate := func(t toolSnapshot) bool {
		return !t.secret &&
			t.payload.Category == domain.ToolCallCategorySubagent &&
			t.payload.ChildStreamID == "" &&
			(t.payload.Status == domain.ToolCallStatusRunning || t.payload.Status == domain.ToolCallStatusCompleted)
	}
	if child.callID != "" {
		if t, ok := tools[child.callID]; ok && isCandidate(t) {
			return child.callID, t
		}
		return "", toolSnapshot{}
	}

	var candidates []string
	for id, t := range tools {
		if isCandidate(t) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return "", toolSnapshot{}
	}

	// Score by explicit role/prompt match against rawArguments.
	var exactBoth, exactRole, exactPrompt []string
	for _, id := range candidates {
		role, prompt := extractSubagentArgs(json.RawMessage(tools[id].payload.RawArguments))
		roleMatch := child.role != "" && role != "" && strings.EqualFold(role, child.role)
		promptMatch := child.prompt != "" && prompt != "" && prompt == child.prompt
		switch {
		case roleMatch && promptMatch:
			exactBoth = append(exactBoth, id)
		case roleMatch:
			exactRole = append(exactRole, id)
		case promptMatch:
			exactPrompt = append(exactPrompt, id)
		}
	}
	for _, bucket := range [][]string{exactBoth, exactRole, exactPrompt} {
		if len(bucket) == 1 {
			return bucket[0], tools[bucket[0]]
		}
		if len(bucket) > 1 && slices.Contains(bucket, preferredID) {
			return preferredID, tools[preferredID]
		}
	}
	if child.role == "" && child.prompt == "" && len(candidates) == 1 {
		return candidates[0], tools[candidates[0]]
	}
	return "", toolSnapshot{}
}

func (s *Session) baselineParentChildDiscovery(parentNativeID string) {
	if !validChildID(parentNativeID) || s.journalDir == "" ||
		(s.cfg.EnableJournalObserver != nil && !*s.cfg.EnableJournalObserver) {
		return
	}
	f, err := openChildJournal(s.journalDir, parentNativeID)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return
	}
	s.mu.Lock()
	s.parentDiscoveryOffset = stat.Size()
	s.mu.Unlock()
}

func (s *Session) triggerParentJournalDiscovery(parentNativeID string, turn *activeTurn, completedToolCallID string) {
	if !validChildID(parentNativeID) || s.sink == nil || s.journalDir == "" ||
		(s.cfg.EnableJournalObserver != nil && !*s.cfg.EnableJournalObserver) {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	spawnGen := s.killAllGen
	startOffset := s.parentDiscoveryOffset
	s.journalWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.journalWG.Done()
		for attempt := 0; attempt < parentDiscoveryMaxAttempts; attempt++ {
			children := discoverParentJournalChildSpecsFrom(s.journalDir, parentNativeID, startOffset)
			for _, child := range children {
				s.linkAndStartDiscoveredChildWithGen(turn, completedToolCallID, child, spawnGen)
			}
			if s.toolCallLinked(turn, completedToolCallID) {
				return
			}
			if attempt+1 < parentDiscoveryMaxAttempts {
				select {
				case <-s.journalCtx.Done():
					return
				case <-time.After(parentDiscoveryRetryDelay):
				}
			}
		}
	}()
}

// discoverParentJournalChildren scans the owning parent session's pinned
// transcript.jsonl for confirmed subagent-creation envelopes immediately
// following a model invoke_subagent/spawn_agent tool call. Arbitrary text and
// embedded filesystem paths (such as logAbsoluteUri) are never trusted.
func discoverParentJournalChildren(appDir, parentNativeID string) []string {
	specs := discoverParentJournalChildSpecs(appDir, parentNativeID)
	if len(specs) == 0 {
		return nil
	}
	out := make([]string, len(specs))
	for i, child := range specs {
		out[i] = child.id
	}
	return out
}

func discoverParentJournalChildSpecs(appDir, parentNativeID string) []discoveredChild {
	return discoverParentJournalChildSpecsFrom(appDir, parentNativeID, 0)
}

func discoverParentJournalChildSpecsFrom(appDir, parentNativeID string, startOffset int64) []discoveredChild {
	f, err := openChildJournal(appDir, parentNativeID)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	limit := int64(maxJournalBytes)
	if startOffset > 0 {
		stat, err := f.Stat()
		if err != nil {
			return nil
		}
		switch {
		case stat.Size() < startOffset:
			// Journal was truncated or recreated since launch baseline; scan from start.
		case stat.Size() == startOffset:
			return nil
		default:
			if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
				return nil
			}
			limit = maxJournalBytes - startOffset
		}
	}

	reader := bufio.NewReaderSize(io.LimitReader(f, limit), 64<<10)
	var (
		out          []discoveredChild
		seen         = make(map[string]struct{})
		pendingCalls []pendingSubagentCall
	)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > maxJournalRecord {
			break
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			if domain.HasSecretMarkerJSON(trimmed) {
				pendingCalls = pendingCalls[:0]
			} else {
				var row journalRecord
				if json.Unmarshal(trimmed, &row) == nil {
					entryType := strings.ToUpper(row.Type)
					source := strings.ToUpper(row.Source)
					switch {
					case entryType == "PLANNER_RESPONSE" || source == "MODEL" && len(row.ToolCalls) > 0:
						pendingCalls = pendingCalls[:0]
						for _, tc := range row.ToolCalls {
							if toolCategory(tc.Name, "") == domain.ToolCallCategorySubagent {
								args := tc.Args
								if len(args) == 0 {
									args = tc.Arguments
								}
								if len(args) == 0 {
									args = tc.Input
								}
								role, prompt := extractSubagentArgs(args)
								pendingCalls = append(pendingCalls, pendingSubagentCall{
									role:   role,
									prompt: prompt,
									callID: firstText(tc.ID, tc.CallID, tc.ToolCallID),
								})
							}
						}
					case len(pendingCalls) > 0 && (entryType == "GENERIC" || entryType == "TOOL_RESULT"):
						if id := extractCreatedSubagentID(row.Content); id != "" && id != parentNativeID {
							resCallID := firstText(row.CallID, row.ToolCallID, row.ACPCallID)
							idx := 0
							if resCallID != "" {
								for i, call := range pendingCalls {
									if call.callID == resCallID {
										idx = i
										break
									}
								}
							}
							call := pendingCalls[idx]
							pendingCalls = slices.Delete(pendingCalls, idx, idx+1)
							if _, dup := seen[id]; !dup {
								seen[id] = struct{}{}
								out = append(out, discoveredChild{
									id:     id,
									role:   call.role,
									prompt: call.prompt,
									callID: firstText(resCallID, call.callID),
								})
							}
						}
					default:
						if entryType == "USER_INPUT" || entryType == "USER_MESSAGE" {
							pendingCalls = pendingCalls[:0]
						}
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

// parentJournalTracker incrementally scans the parent session's pinned
// transcript.jsonl for delivery boundaries and completed context checkpoints.
// All methods must be called under Session.eventMu.
type parentJournalTracker struct {
	nativeID           string
	offset             int64
	active             bool
	checkpointBaseline bool
}

func (t *parentJournalTracker) baseline(appDir, nativeID string) {
	// A recovered journal can include unread checkpoints from an earlier turn.
	// Only trust checkpoints if we observed this turn's starting offset.
	t.checkpointBaseline = false
	if !validChildID(nativeID) || appDir == "" {
		return
	}
	if t.nativeID != nativeID {
		t.nativeID = nativeID
		t.offset = 0
		t.active = false
	}
	f, err := openChildJournal(appDir, nativeID)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return
	}
	t.active = true
	t.offset = stat.Size()
	t.checkpointBaseline = true
}

func (t *parentJournalTracker) advance(appDir, nativeID string) (userInputs, checkpoints int, active bool) {
	if !validChildID(nativeID) || appDir == "" {
		return 0, 0, false
	}
	if t.nativeID != nativeID {
		t.nativeID = nativeID
		t.offset = 0
		t.active = false
		t.checkpointBaseline = false
	}
	f, err := openChildJournal(appDir, nativeID)
	if err != nil {
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			t.active = false
			return 0, 0, false
		}
		return 0, 0, t.active
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return 0, 0, t.active
	}
	if stat.Size() > maxJournalBytes {
		t.active = false
		return 0, 0, false
	}
	t.active = true
	if stat.Size() < t.offset {
		t.offset = stat.Size()
		return 0, 0, true
	}
	if stat.Size() <= t.offset {
		return 0, 0, true
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return 0, 0, true
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, maxJournalBytes-t.offset), 64<<10)
	var (
		lineBuf   []byte
		lineBytes int64
		oversized bool
	)
	for {
		chunk, readErr := reader.ReadSlice('\n')
		lineBytes += int64(len(chunk))
		if !oversized {
			if len(lineBuf)+len(chunk) > maxJournalRecord {
				oversized = true
				lineBuf = lineBuf[:0]
			} else {
				lineBuf = append(lineBuf, chunk...)
			}
		}
		switch {
		case readErr == nil:
			// Complete newline-terminated line: always advance offset even if oversized.
			t.offset += lineBytes
			if !oversized {
				trimmed := bytes.TrimSpace(lineBuf)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					var header struct {
						Type   string `json:"type"`
						Source string `json:"source"`
						Status string `json:"status"`
					}
					if json.Unmarshal(trimmed, &header) == nil {
						switch strings.ToUpper(header.Type) {
						case "USER_INPUT", "USER_MESSAGE":
							if header.Source == "" || strings.EqualFold(header.Source, "USER_EXPLICIT") {
								userInputs++
							}
						case "CHECKPOINT":
							if t.checkpointBaseline && header.Source == "SYSTEM" && header.Status == "DONE" {
								checkpoints++
							}
						}
					}
				}
			}
			lineBuf = lineBuf[:0]
			lineBytes = 0
			oversized = false
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		default:
			// EOF or read error before newline: keep offset before the incomplete line.
			return userInputs, checkpoints, true
		}
	}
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

func (s *Session) killObservedChildren(ids []string) {
	if len(ids) == 0 {
		return
	}
	var cancels []context.CancelFunc
	s.mu.Lock()
	if s.killedChildren == nil {
		s.killedChildren = make(map[string]bool)
	}
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if !validChildID(id) {
			continue
		}
		s.killedChildren[id] = true
		if cancel, ok := s.childCancels[id]; ok {
			cancels = append(cancels, cancel)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Session) killAllObservedChildren() {
	var cancels []context.CancelFunc
	s.mu.Lock()
	s.killAllGen++
	if s.killedChildren == nil {
		s.killedChildren = make(map[string]bool)
	}
	for id := range s.journals {
		s.killedChildren[id] = true
		if cancel, ok := s.childCancels[id]; ok {
			cancels = append(cancels, cancel)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Session) isChildKilled(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.killedChildren[id]
}

func (s *Session) readChild(ctx context.Context, id string, stream domain.Stream) {
	// Use s.journalCtx (not the per-child killable ctx) for stream creation and
	// turn start so an early kill still persists and settles the child stream
	// referenced by the parent tool call.
	if err := s.sink.OnStreamUpsert(s.journalCtx, stream); err != nil {
		return
	}
	child := childJournal{session: s, streamID: stream.ID}
	child.beginTurn(s.journalCtx)
	err := followChildJournal(ctx, s.journalCtx, s.journalDir, id, child.apply)
	if s.isChildKilled(id) && s.journalCtx.Err() == nil {
		settleCtx, cancel := context.WithTimeout(s.journalCtx, 2*time.Second)
		defer cancel()
		child.endTurn(settleCtx, domain.TurnStatusInterrupted, "subagent_killed")
		return
	}
	if err != nil && ctx.Err() == nil {
		slog.Debug("agy child journal observation ended", "conversationId", id, "err", err)
		child.endTurn(s.journalCtx, domain.TurnStatusInterrupted, "agy_journal_unavailable")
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
			if f, openErr := openChildJournal(appDir, id); openErr == nil {
				return f, nil
			}
			return nil, err
		case <-tick:
		}
	}
}

func followChildJournal(ctx, emitCtx context.Context, appDir, id string, consume func(context.Context, []byte) error) error {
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
	for emitCtx.Err() == nil {
		line, readErr := reader.ReadSlice('\n')
		total += int64(len(line))
		if len(partial)+len(line) > maxJournalRecord {
			return domain.ErrPayloadTooLarge
		}
		partial = append(partial, line...)
		switch {
		case readErr == nil:
			if err := consume(emitCtx, bytes.TrimSpace(partial)); err != nil {
				return err
			}
			partial = partial[:0]
			partialSince = time.Time{}
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if len(partial) > 0 {
				if partialSince.IsZero() {
					partialSince = time.Now()
				} else if time.Since(partialSince) >= journalPartialWait {
					return fmt.Errorf("journal ends with an incomplete record")
				}
			}
			select {
			case <-ctx.Done():
				// Loop once more to drain any complete trailing lines written
				// during the poll interval before settling as killed.
				continue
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
	return emitCtx.Err()
}

type childJournal struct {
	session          *Session
	streamID         string
	turnID           string
	turnSeq          int
	nextID           int
	hasModelActivity bool
	tools            []childTool
	bgTasks          map[string]childBgTask
}

type childTool struct {
	snapshot toolSnapshot
	step     *int
}

type childBgTask struct {
	snapshot       toolSnapshot
	redactedOutput bool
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
		if c.handleBackgroundTaskMessage(ctx, row.Content, secret) {
			return nil
		}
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
			c.bgTasks = nil
			c.endTurn(ctx, domain.TurnStatusInterrupted, "cancelled")
		case "ERROR", "FAILED":
			c.tools = nil
			c.bgTasks = nil
			c.endTurn(ctx, domain.TurnStatusFailed, "agy_child_failed")
		case "RUNNING", "IN_PROGRESS", "PENDING":
		default:
			donePlanner := text != "" || strings.EqualFold(row.Status, "DONE") || strings.EqualFold(row.Status, "COMPLETED")
			if donePlanner && len(row.ToolCalls) == 0 && len(c.bgTasks) == 0 && !slices.ContainsFunc(c.tools, func(t childTool) bool { return !t.snapshot.secret }) {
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

func parseJSONObjectFields(rawArgs string) map[string]json.RawMessage {
	trimmed := strings.TrimSpace(rawArgs)
	if !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &fields) != nil {
		return nil
	}
	return fields
}

func extractBackgroundTaskID(text string) string {
	const marker = "Tool is running as a background task with task id:"
	_, after, found := strings.Cut(text, marker)
	if !found {
		return ""
	}
	line, _, _ := strings.Cut(after, "\n")
	id := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if id == "" || strings.ContainsAny(id, " \t") {
		return ""
	}
	return id
}

func isDaemonToolCall(rawArgs string) bool {
	fields := parseJSONObjectFields(rawArgs)
	for _, key := range []string{"IsDaemon", "isDaemon", "is_daemon"} {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			return b
		}
		if strings.EqualFold(unquoteNestedString(raw), "true") {
			return true
		}
	}
	return false
}

func extractManageTaskKillID(toolName, rawArgs string) string {
	if !strings.EqualFold(strings.TrimSpace(toolName), "manage_task") {
		return ""
	}
	fields := parseJSONObjectFields(rawArgs)
	var action string
	for _, key := range []string{"Action", "action"} {
		if v := unquoteNestedString(fields[key]); v != "" {
			action = v
			break
		}
	}
	if !strings.EqualFold(action, "kill") {
		return ""
	}
	for _, key := range []string{"TaskId", "taskId", "task_id"} {
		if id := unquoteNestedString(fields[key]); id != "" {
			return id
		}
	}
	return ""
}

func parseSystemMessageEnvelope(content string) (sender, body string, ok bool) {
	trimmed := strings.TrimSpace(content)
	var rest string
	const (
		lfPrefix   = "<SYSTEM_MESSAGE>\n"
		crlfPrefix = "<SYSTEM_MESSAGE>\r\n"
		lfTag      = "\n<SYSTEM_MESSAGE>\n"
		crlfTag    = "\n<SYSTEM_MESSAGE>\r\n"
	)
	switch {
	case strings.HasPrefix(trimmed, lfPrefix):
		rest = trimmed[len(lfPrefix):]
	case strings.HasPrefix(trimmed, crlfPrefix):
		rest = trimmed[len(crlfPrefix):]
	case strings.Contains(trimmed, lfTag):
		_, rest, _ = strings.Cut(trimmed, lfTag)
	case strings.Contains(trimmed, crlfTag):
		_, rest, _ = strings.Cut(trimmed, crlfTag)
	default:
		return "", "", false
	}
	header, body, ok := strings.Cut(rest, " content=")
	if !ok || !strings.HasPrefix(header, "[Message] ") || strings.ContainsRune(header, '\n') {
		return "", "", false
	}
	for _, field := range strings.Fields(header) {
		if v, found := strings.CutPrefix(field, "sender="); found && v != "" {
			sender = v
			break
		}
	}
	if sender == "" {
		return "", "", false
	}
	body = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "</SYSTEM_MESSAGE>"))
	return sender, body, true
}

func classifyBackgroundTaskMessage(body string) (status string, stillRunning bool) {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	lower := strings.ToLower(strings.TrimSpace(firstLine))
	if strings.Contains(lower, "still running") {
		return "", true
	}
	switch {
	case strings.Contains(lower, "cancelled"), strings.Contains(lower, "canceled"), strings.Contains(lower, "killed"):
		return "cancelled", false
	case strings.Contains(lower, "failed"), strings.Contains(lower, "error"):
		return "failed", false
	default:
		return "completed", false
	}
}

func (c *childJournal) emitToolUpdate(ctx context.Context, tool *toolSnapshot, status string, rawOutput, rawContent json.RawMessage, secret, redacted bool) {
	if secret || redacted {
		var secretRef *domain.SecretFileRef
		if secret {
			if data, ok := extractMarkedSecretOutput(rawOutput, rawContent); ok {
				secretRef = c.session.captureMarkedToolSecret(ctx, c.streamID, c.turnID, tool.payload.ToolCallID, safeSecretToolLabel(tool.payload.Name), data)
			}
		}
		c.session.emitSecretToolCall(ctx, c.streamID, c.turnID, tool.payload.ToolCallID, "", mapToolCallStatus(status, tool.payload.Status), secretRef)
		return
	}
	tool.applyObserved(toolUpdate{ID: tool.payload.ToolCallID, Status: status, RawOutput: rawOutput}, nil)
	c.hasModelActivity = true
	_ = c.session.emit(ctx, c.streamID, c.turnID, domain.StreamEventKindToolCall, tool.payload)
}

func (c *childJournal) handleBackgroundTaskMessage(ctx context.Context, rawContent json.RawMessage, secret bool) bool {
	if len(c.bgTasks) == 0 {
		return false
	}
	sender, body, ok := parseSystemMessageEnvelope(rawValue(rawContent))
	if !ok {
		return false
	}
	if _, tracked := c.bgTasks[sender]; !tracked {
		return false
	}
	status, stillRunning := classifyBackgroundTaskMessage(body)
	if stillRunning {
		return true
	}
	c.settleBackgroundTask(ctx, sender, status, body, rawContent, secret)
	return true
}

func (c *childJournal) settleBackgroundTask(ctx context.Context, taskID, status, body string, rawContent json.RawMessage, secret bool) {
	bg, ok := c.bgTasks[taskID]
	if !ok {
		return
	}
	delete(c.bgTasks, taskID)
	if bg.snapshot.secret {
		return
	}
	c.beginTurn(ctx)
	var rawOut json.RawMessage
	if !secret && !bg.redactedOutput && body != "" {
		rawOut, _ = json.Marshal(body)
	}
	c.emitToolUpdate(ctx, &bg.snapshot, status, rawOut, rawContent, secret, bg.redactedOutput)
}

func (c *childJournal) handleRunningToolResult(ctx context.Context, index int, row journalRecord, output json.RawMessage, secret bool) {
	tool := c.tools[index].snapshot
	taskID := extractBackgroundTaskID(rawValue(output))
	if taskID == "" {
		// Interim progress update for a foreground tool: keep it pending in c.tools.
		if tool.secret {
			return
		}
		c.emitToolUpdate(ctx, &tool, "in_progress", output, row.Content, secret, false)
		c.tools[index].snapshot = tool
		return
	}

	// Tool moved to a background task: pop from foreground c.tools so subsequent
	// foreground tool results still match in FIFO order.
	c.tools = slices.Delete(c.tools, index, index+1)
	daemon := isDaemonToolCall(tool.payload.RawArguments)
	if !daemon {
		if c.bgTasks == nil {
			c.bgTasks = make(map[string]childBgTask)
		}
		c.bgTasks[taskID] = childBgTask{snapshot: tool, redactedOutput: !tool.secret && secret}
	}
	if tool.secret {
		return
	}
	emitStatus := "in_progress"
	if daemon {
		emitStatus = "completed"
	}
	c.emitToolUpdate(ctx, &tool, emitStatus, output, row.Content, secret, false)
	if !daemon {
		bg := c.bgTasks[taskID]
		bg.snapshot = tool
		c.bgTasks[taskID] = bg
	}
}

func (c *childJournal) toolResult(ctx context.Context, row journalRecord, secret bool) {
	index := c.resultTool(row, secret)
	if index == -1 {
		return
	}
	output := row.Output
	if len(output) == 0 {
		output = row.Content
	}
	rawStatus := strings.ToUpper(strings.TrimSpace(row.Status))
	if rawStatus == "RUNNING" || rawStatus == "IN_PROGRESS" || rawStatus == "PENDING" {
		c.handleRunningToolResult(ctx, index, row, output, secret)
		return
	}
	tool := c.tools[index].snapshot
	c.tools = slices.Delete(c.tools, index, index+1)
	if tool.secret {
		return
	}
	status := "completed"
	switch rawStatus {
	case "CANCELLED", "CANCELED":
		status = "cancelled"
	case "ERROR", "FAILED":
		status = "failed"
	}
	c.emitToolUpdate(ctx, &tool, status, output, row.Content, secret, false)
	if status == "completed" {
		if killID := extractManageTaskKillID(tool.payload.Name, tool.payload.RawArguments); killID != "" {
			c.settleBackgroundTask(ctx, killID, "cancelled", "", nil, false)
		}
	}
}

func (c *childJournal) rotateTurnOnUserBoundary(ctx context.Context) {
	if c.turnID != "" && c.hasModelActivity && len(c.bgTasks) == 0 {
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
