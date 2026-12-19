package store

import (
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type historyToolKey struct {
	streamID   string
	turnID     string
	toolCallID string
}

type historyMsgKey struct {
	streamID  string
	turnID    string
	messageID string
}

type compactedHistoryEntry struct {
	event        domain.StreamEvent
	dropped      bool
	dirty        bool
	toolPayload  *domain.ToolCallEventPayload
	msgPayload   *domain.MessageEventPayload
	thinkPayload *domain.ThinkingEventPayload
	textBuf      strings.Builder
	hasTextBuf   bool
	estBytes     int
}

// historyEventCompactor folds superseded intermediate events inside a single
// history page while preserving monotonic seq order and frontend projection
// semantics:
//   - tool_call updates for the same (stream, turn, toolCallId) merge in place
//     at the first-seen slot so action-group ordering stays identical;
//   - assistant message deltas merge by (stream, turn, messageId) or across
//     immediately adjacent streaming deltas;
//   - consecutive unfinished thinking deltas merge into one entry;
//   - superseded context snapshots on the same stream between handoff /
//     compaction boundaries are dropped, keeping the latest sample.
type historyEventCompactor struct {
	entries          []compactedHistoryEntry
	toolByKey        map[historyToolKey]int
	msgByKey         map[historyMsgKey]int
	lastStreamSlot   map[string]int
	lastContextByStr map[string]int
	size             int
	liveCount        int
}

func newHistoryEventCompactor() *historyEventCompactor {
	return &historyEventCompactor{
		toolByKey:        make(map[historyToolKey]int),
		msgByKey:         make(map[historyMsgKey]int),
		lastStreamSlot:   make(map[string]int),
		lastContextByStr: make(map[string]int),
	}
}

func (c *historyEventCompactor) full() bool {
	return c.liveCount >= historyPageRows || c.size >= historyPageTarget
}

func (c *historyEventCompactor) canAppendNew(evBytes int) bool {
	if c.liveCount == 0 {
		return true
	}
	return c.liveCount < historyPageRows && c.size+evBytes <= historyPageTarget
}

func (c *historyEventCompactor) canGrowExisting(deltaBytes int) bool {
	if c.liveCount <= 1 || deltaBytes <= 0 {
		return true
	}
	return c.size+deltaBytes <= historyPageTarget
}

// tryAdd attempts to fold ev into the page. It returns false without modifying
// state when accepting ev would exceed the page's row or byte budget.
func (c *historyEventCompactor) tryAdd(ev domain.StreamEvent) bool {
	evBytes := estimateStreamEventBytes(ev)

	switch ev.Kind {
	case domain.StreamEventKindContext:
		prevIdx, hasPrev := c.lastContextByStr[ev.StreamID]
		if hasPrev {
			delta := evBytes - c.entries[prevIdx].estBytes
			if !c.canGrowExisting(delta) {
				return false
			}
			c.entries[prevIdx].dropped = true
			c.liveCount--
			c.size -= c.entries[prevIdx].estBytes
		} else if !c.canAppendNew(evBytes) {
			return false
		}
		idx := len(c.entries)
		c.entries = append(c.entries, compactedHistoryEntry{
			event:    ev,
			estBytes: evBytes,
		})
		c.lastContextByStr[ev.StreamID] = idx
		c.liveCount++
		c.size += evBytes
		return true

	case domain.StreamEventKindToolCall:
		var p domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil &&
			ev.TurnID != "" && p.ToolCallID != "" {
			key := historyToolKey{
				streamID:   ev.StreamID,
				turnID:     ev.TurnID,
				toolCallID: p.ToolCallID,
			}
			if len(p.ChildOutcomes) > 0 {
				// Prevent any later update for this toolCallId from merging ahead
				// of this ChildOutcomes event and being overwritten on replay.
				delete(c.toolByKey, key)
				break
			}
			if idx, ok := c.toolByKey[key]; ok {
				entry := &c.entries[idx]
				if entry.toolPayload != nil && len(entry.toolPayload.ChildOutcomes) == 0 {
					merged := *entry.toolPayload
					mergeToolCallPayload(&merged, &p)
					newEst := estimateToolCallEntryBytes(entry.event, &merged)
					delta := newEst - entry.estBytes
					if !c.canGrowExisting(delta) {
						return false
					}
					*entry.toolPayload = merged
					entry.estBytes = newEst
					entry.dirty = true
					c.size += delta
					return true
				}
			}
			if !c.canAppendNew(evBytes) {
				return false
			}
			delete(c.lastStreamSlot, ev.StreamID)
			idx := len(c.entries)
			c.entries = append(c.entries, compactedHistoryEntry{
				event:       ev,
				toolPayload: &p,
				estBytes:    evBytes,
			})
			c.toolByKey[key] = idx
			c.liveCount++
			c.size += evBytes
			return true
		}

	case domain.StreamEventKindMessage:
		var p domain.MessageEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil &&
			strings.EqualFold(strings.TrimSpace(p.Role), "assistant") &&
			!p.RestoredFromArchive {
			// Never fold an empty non-delta finalizer into a page-local delta:
			// turning a suffix delta into {delta:false, text:"<suffix>"} would
			// overwrite earlier deltas from prior pages or pre-resume baseEvents.
			msgID := strings.TrimSpace(p.MessageID)
			if !p.Delta && p.Text == "" {
				if msgID != "" && ev.TurnID != "" {
					delete(c.msgByKey, historyMsgKey{
						streamID:  ev.StreamID,
						turnID:    ev.TurnID,
						messageID: msgID,
					})
				}
				break
			}
			if msgID != "" && ev.TurnID != "" {
				key := historyMsgKey{
					streamID:  ev.StreamID,
					turnID:    ev.TurnID,
					messageID: msgID,
				}
				if idx, ok := c.msgByKey[key]; ok {
					if !c.mergeMessageInto(&c.entries[idx], &p) {
						return false
					}
					if c.lastStreamSlot[ev.StreamID] != idx {
						delete(c.lastStreamSlot, ev.StreamID)
					}
					return true
				}
				if !c.canAppendNew(evBytes) {
					return false
				}
				idx := len(c.entries)
				c.entries = append(c.entries, compactedHistoryEntry{
					event:      ev,
					msgPayload: &p,
					estBytes:   evBytes,
				})
				c.msgByKey[key] = idx
				c.lastStreamSlot[ev.StreamID] = idx
				c.liveCount++
				c.size += evBytes
				return true
			}
			if msgID == "" {
				if prevIdx, ok := c.lastStreamSlot[ev.StreamID]; ok {
					prev := &c.entries[prevIdx]
					if prev.msgPayload != nil &&
						prev.event.TurnID == ev.TurnID &&
						prev.msgPayload.Delta &&
						strings.TrimSpace(prev.msgPayload.MessageID) == "" &&
						(p.Phase == "" || prev.msgPayload.Phase == "" || p.Phase == prev.msgPayload.Phase) {
						return c.mergeMessageInto(prev, &p)
					}
				}
				if !c.canAppendNew(evBytes) {
					return false
				}
				idx := len(c.entries)
				c.entries = append(c.entries, compactedHistoryEntry{
					event:      ev,
					msgPayload: &p,
					estBytes:   evBytes,
				})
				c.lastStreamSlot[ev.StreamID] = idx
				c.liveCount++
				c.size += evBytes
				return true
			}
		}

	case domain.StreamEventKindThinking:
		var p domain.ThinkingEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil {
			if prevIdx, ok := c.lastStreamSlot[ev.StreamID]; ok {
				prev := &c.entries[prevIdx]
				if prev.thinkPayload != nil &&
					prev.event.TurnID == ev.TurnID &&
					!prev.thinkPayload.Finished {
					return c.mergeThinkingInto(prev, &p)
				}
			}
			if !c.canAppendNew(evBytes) {
				return false
			}
			idx := len(c.entries)
			c.entries = append(c.entries, compactedHistoryEntry{
				event:        ev,
				thinkPayload: &p,
				estBytes:     evBytes,
			})
			c.lastStreamSlot[ev.StreamID] = idx
			c.liveCount++
			c.size += evBytes
			return true
		}

	case domain.StreamEventKindCompaction:
		if !c.canAppendNew(evBytes) {
			return false
		}
		delete(c.lastContextByStr, ev.StreamID)
		delete(c.lastStreamSlot, ev.StreamID)
		c.entries = append(c.entries, compactedHistoryEntry{
			event:    ev,
			estBytes: evBytes,
		})
		c.liveCount++
		c.size += evBytes
		return true

	case domain.StreamEventKindHandoff:
		if !c.canAppendNew(evBytes) {
			return false
		}
		clear(c.lastContextByStr)
		clear(c.lastStreamSlot)
		c.entries = append(c.entries, compactedHistoryEntry{
			event:    ev,
			estBytes: evBytes,
		})
		c.liveCount++
		c.size += evBytes
		return true
	}

	if !c.canAppendNew(evBytes) {
		return false
	}
	delete(c.lastStreamSlot, ev.StreamID)
	c.entries = append(c.entries, compactedHistoryEntry{
		event:    ev,
		estBytes: evBytes,
	})
	c.liveCount++
	c.size += evBytes
	return true
}

func (c *historyEventCompactor) mergeMessageInto(entry *compactedHistoryEntry, src *domain.MessageEventPayload) bool {
	dst := entry.msgPayload
	curTextLen := len(dst.Text)
	if entry.hasTextBuf {
		curTextLen = entry.textBuf.Len()
	}
	var deltaBytes int
	if src.Delta {
		deltaBytes = len(src.Text)
	} else if src.Text != "" || curTextLen == 0 {
		deltaBytes = len(src.Text) - curTextLen
	}
	if !c.canGrowExisting(deltaBytes) {
		return false
	}

	if src.Delta {
		if !entry.hasTextBuf {
			entry.textBuf.WriteString(dst.Text)
			dst.Text = ""
			entry.hasTextBuf = true
		}
		entry.textBuf.WriteString(src.Text)
		dst.Delta = true
	} else {
		if src.Text != "" || curTextLen == 0 {
			entry.textBuf.Reset()
			entry.hasTextBuf = false
			dst.Text = src.Text
		}
		dst.Delta = false
		if len(src.Attachments) > 0 {
			dst.Attachments = src.Attachments
		}
	}
	if src.Phase != "" {
		dst.Phase = src.Phase
	}
	if src.DeliveryState != "" {
		dst.DeliveryState = src.DeliveryState
	}
	if src.DeliveryAttemptID != "" {
		dst.DeliveryAttemptID = src.DeliveryAttemptID
	}

	entry.estBytes += deltaBytes
	if entry.estBytes < 128 {
		entry.estBytes = 128
	}
	c.size += deltaBytes
	entry.dirty = true
	return true
}

func (c *historyEventCompactor) mergeThinkingInto(entry *compactedHistoryEntry, src *domain.ThinkingEventPayload) bool {
	dst := entry.thinkPayload
	curTextLen := len(dst.Text)
	if entry.hasTextBuf {
		curTextLen = entry.textBuf.Len()
	}
	var deltaBytes int
	if src.Delta {
		deltaBytes = len(src.Text)
	} else if src.Text != "" {
		deltaBytes = len(src.Text) - curTextLen
	}
	if !c.canGrowExisting(deltaBytes) {
		return false
	}

	if src.Delta {
		if !entry.hasTextBuf {
			entry.textBuf.WriteString(dst.Text)
			dst.Text = ""
			entry.hasTextBuf = true
		}
		entry.textBuf.WriteString(src.Text)
	} else if src.Text != "" {
		entry.textBuf.Reset()
		entry.hasTextBuf = false
		dst.Text = src.Text
		dst.Delta = false
	}
	if src.Finished {
		dst.Finished = true
	}

	entry.estBytes += deltaBytes
	if entry.estBytes < 128 {
		entry.estBytes = 128
	}
	c.size += deltaBytes
	entry.dirty = true
	return true
}

func mergeToolCallPayload(dst, src *domain.ToolCallEventPayload) {
	if src.Kind != "" {
		dst.Kind = src.Kind
	}
	if src.Name != "" {
		dst.Name = src.Name
	}
	if src.Category != "" {
		dst.Category = src.Category
	}
	dst.Status = src.Status
	if src.StatusReason != "" {
		dst.StatusReason = src.StatusReason
	}
	if src.StartedAt != nil {
		dst.StartedAt = src.StartedAt
	}
	if src.Cwd != "" {
		dst.Cwd = src.Cwd
	}
	if src.ExitCode != nil {
		dst.ExitCode = src.ExitCode
	}
	if src.LineCount != nil {
		dst.LineCount = src.LineCount
	}
	if src.Summary != "" {
		dst.Summary = src.Summary
	}
	if src.RawArguments != "" {
		dst.RawArguments = src.RawArguments
	}
	if src.Output != "" {
		dst.Output = src.Output
		dst.OutputTruncated = src.OutputTruncated
	} else if src.OutputTruncated {
		dst.OutputTruncated = true
	}
	if src.Error != "" {
		dst.Error = src.Error
	}
	if src.ChildStreamID != "" {
		dst.ChildStreamID = src.ChildStreamID
	}
	if len(src.ChildOutcomes) > 0 {
		dst.ChildOutcomes = src.ChildOutcomes
	}
	if src.SecretFile != nil {
		dst.SecretFile = src.SecretFile
	}
}

func estimateToolCallEntryBytes(ev domain.StreamEvent, p *domain.ToolCallEventPayload) int {
	return len(p.ToolCallID) + len(p.Name) + len(p.Summary) + len(p.RawArguments) +
		len(p.Output) + len(p.Error) + len(p.Cwd) + len(p.StatusReason) +
		len(ev.SessionID) + len(ev.StreamID) + len(ev.TurnID) + 256
}

func (c *historyEventCompactor) build() ([]domain.StreamEvent, error) {
	out := make([]domain.StreamEvent, 0, c.liveCount)
	for i := range c.entries {
		entry := &c.entries[i]
		if entry.dropped {
			continue
		}
		ev := entry.event
		if entry.dirty {
			var (
				raw []byte
				err error
			)
			switch {
			case entry.toolPayload != nil:
				raw, err = json.Marshal(entry.toolPayload)
			case entry.msgPayload != nil:
				if entry.hasTextBuf {
					entry.msgPayload.Text = entry.textBuf.String()
				}
				raw, err = json.Marshal(entry.msgPayload)
			case entry.thinkPayload != nil:
				if entry.hasTextBuf {
					entry.thinkPayload.Text = entry.textBuf.String()
				}
				raw, err = json.Marshal(entry.thinkPayload)
			}
			if err != nil {
				return nil, err
			}
			ev.PayloadJSON = raw
		}
		out = append(out, ev)
	}
	return out, nil
}
