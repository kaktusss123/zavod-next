package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.NativeForker = (*Driver)(nil)

const maxPiForkSessionBytes = 64 << 20

type piSessionHeader struct {
	Type          string `json:"type"`
	Version       int    `json:"version"`
	ID            string `json:"id"`
	Timestamp     string `json:"timestamp"`
	Cwd           string `json:"cwd"`
	ParentSession string `json:"parentSession,omitempty"`
}

type piRawEntry struct {
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	ParentID *string         `json:"parentId"`
	Message  json.RawMessage `json:"message"`
	rawLine  []byte
}

type piParsedMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// ForkNativeSession clones a Pi JSONL session file along its active parentId chain
// up to the requested cut point into the target session's private .zavod/pi-sessions/
// directory without touching or mutating any live Pi process.
func (d *Driver) ForkNativeSession(ctx context.Context, req domain.NativeForkRequest) (domain.NativeForkResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.NativeForkResult{}, err
	}
	if strings.TrimSpace(req.SourceNativeSessionID) == "" ||
		strings.TrimSpace(req.SourceWorkspaceDir) == "" ||
		strings.TrimSpace(req.TargetWorkspaceDir) == "" {
		return domain.NativeForkResult{}, fmt.Errorf("%w: missing source or target workspace for Pi native fork", domain.ErrUnsupportedCapability)
	}

	_, srcDir, err := sessionDirectory(req.SourceWorkspaceDir)
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	if err := validateSessionFile(srcDir, req.SourceNativeSessionID, true); err != nil {
		return domain.NativeForkResult{}, err
	}

	entries, err := readPiSessionEntries(req.SourceNativeSessionID)
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	chain := activePiBranchChain(entries)
	if len(chain) == 0 {
		return domain.NativeForkResult{}, nil
	}

	cutLen, err := resolvePiForkCutLen(chain, req)
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	if cutLen == 0 {
		return domain.NativeForkResult{}, nil
	}

	targetCwd, targetDir, err := sessionDirectory(req.TargetWorkspaceDir)
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	targetCwd = effectivePiCwd(targetCwd, req.Projects)

	newID := uuid.NewString()
	now := time.Now().UTC()
	header := piSessionHeader{
		Type:          "session",
		Version:       3,
		ID:            newID,
		Timestamp:     now.Format(time.RFC3339Nano),
		Cwd:           targetCwd,
		ParentSession: req.SourceNativeSessionID,
	}
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return domain.NativeForkResult{}, fmt.Errorf("marshal Pi forked session header: %w", err)
	}

	var buf bytes.Buffer
	buf.Write(headerBytes)
	buf.WriteByte('\n')
	for _, entry := range chain[:cutLen] {
		buf.Write(entry.rawLine)
		buf.WriteByte('\n')
	}

	fileStamp := strings.ReplaceAll(now.Format("2006-01-02T15-04-05.000Z"), ":", "-")
	targetFile := filepath.Join(targetDir, fmt.Sprintf("%s_%s.jsonl", fileStamp, newID))
	tmpFile := targetFile + ".tmp"
	if err := os.WriteFile(tmpFile, buf.Bytes(), 0o600); err != nil {
		return domain.NativeForkResult{}, fmt.Errorf("write forked Pi session file: %w", err)
	}
	if err := os.Rename(tmpFile, targetFile); err != nil {
		_ = os.Remove(tmpFile)
		return domain.NativeForkResult{}, fmt.Errorf("rename forked Pi session file: %w", err)
	}
	return domain.NativeForkResult{NativeSessionID: targetFile}, nil
}

func readPiSessionEntries(path string) ([]piRawEntry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: Pi session file must be regular", domain.ErrForbidden)
	}
	if info.Size() > maxPiForkSessionBytes {
		return nil, fmt.Errorf("%w: Pi session file exceeds fork size limit", domain.ErrPayloadTooLarge)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var entries []piRawEntry
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var e piRawEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("parse Pi session JSONL entry: %w", err)
		}
		if e.Type == "session" {
			continue
		}
		e.rawLine = append([]byte(nil), line...)
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read Pi session JSONL: %w", err)
	}
	return entries, nil
}

func activePiBranchChain(entries []piRawEntry) []piRawEntry {
	byID := make(map[string]piRawEntry, len(entries))
	lastID := ""
	for _, e := range entries {
		if e.ID != "" {
			byID[e.ID] = e
			lastID = e.ID
		}
	}
	if lastID == "" {
		return nil
	}

	var rev []piRawEntry
	seen := make(map[string]bool, len(entries))
	for cur := lastID; cur != ""; {
		if seen[cur] {
			break
		}
		seen[cur] = true
		e, ok := byID[cur]
		if !ok {
			break
		}
		rev = append(rev, e)
		if e.ParentID == nil {
			break
		}
		cur = *e.ParentID
	}

	chain := make([]piRawEntry, len(rev))
	for i := range rev {
		chain[i] = rev[len(rev)-1-i]
	}
	return chain
}

func resolvePiForkCutLen(chain []piRawEntry, req domain.NativeForkRequest) (int, error) {
	if req.IsTip {
		return len(chain), nil
	}

	if req.PiCutBeforeUserIndex >= 0 {
		userIdx := 0
		for i, entry := range chain {
			if entry.Type != "message" {
				continue
			}
			role, text, _ := inspectPiMessage(entry.Message)
			if role != "user" {
				continue
			}
			if userIdx == req.PiCutBeforeUserIndex {
				if !piAnchorTextCompatible(req.PiCutBeforeUserText, text) {
					return 0, fmt.Errorf("%w: Pi user message anchor mismatch at index %d", domain.ErrUnsupportedCapability, userIdx)
				}
				return i, nil
			}
			userIdx++
		}
		return 0, fmt.Errorf("%w: Pi user message index %d not found in active branch", domain.ErrUnsupportedCapability, req.PiCutBeforeUserIndex)
	}

	if req.PiCutAfterAsstIndex >= 0 {
		asstIdx := 0
		for i, entry := range chain {
			if entry.Type != "message" {
				continue
			}
			role, text, hasToolCall := inspectPiMessage(entry.Message)
			if role != "assistant" || strings.TrimSpace(text) == "" {
				continue
			}
			if asstIdx == req.PiCutAfterAsstIndex {
				if !piAnchorTextCompatible(req.PiCutAfterAsstText, text) {
					return 0, fmt.Errorf("%w: Pi assistant message anchor mismatch at index %d", domain.ErrUnsupportedCapability, asstIdx)
				}
				if hasToolCall {
					return 0, errors.New("assistant entry contains unresolved tool calls; falling back to handoff")
				}
				return i + 1, nil
			}
			asstIdx++
		}
		return 0, fmt.Errorf("%w: Pi assistant message index %d not found in active branch", domain.ErrUnsupportedCapability, req.PiCutAfterAsstIndex)
	}

	return 0, fmt.Errorf("%w: no Pi native fork anchor provided", domain.ErrUnsupportedCapability)
}

func inspectPiMessage(raw json.RawMessage) (role, text string, hasToolCall bool) {
	var msg piParsedMessage
	if json.Unmarshal(raw, &msg) != nil {
		return "", "", false
	}
	role = strings.TrimSpace(msg.Role)
	content := bytes.TrimSpace(msg.Content)
	if len(content) == 0 {
		return role, "", false
	}
	if content[0] == '"' {
		var s string
		if json.Unmarshal(content, &s) == nil {
			return role, s, false
		}
		return role, "", false
	}
	if content[0] == '[' {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(content, &blocks) == nil {
			var sb strings.Builder
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						sb.WriteString(b.Text)
					}
				case "toolCall", "tool_use", "tool-call":
					hasToolCall = true
				}
			}
			return role, sb.String(), hasToolCall
		}
	}
	return role, "", false
}

func piAnchorTextCompatible(expected, actual string) bool {
	exp := strings.TrimSpace(expected)
	if exp == "" {
		// Attachment-only messages have no text anchor to verify index alignment safely;
		// fall back to compiled handoff rather than risking slicing at the wrong entry.
		return false
	}
	act := strings.TrimSpace(actual)
	return act == exp || strings.HasPrefix(act, exp+"\nAttached file:")
}
