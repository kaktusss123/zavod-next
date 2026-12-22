package ws

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

const historyAckWindow = 4

type remoteHistorySource interface {
	SupportsSessionHistory(nodeID string) bool
	StreamSessionHistory(ctx context.Context, nodeID, sessionID, afterEpoch string, afterSeq int64, opts domain.SessionHistoryOpts, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error)
}

func (c *client) openSessionSub(ctx context.Context, entry *activeSessionSub, afterEpoch string, afterSeq int64, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
	opts := domain.SessionHistoryOpts{DeferToolBodies: entry.deferToolBodies}
	if entry.isLocal && c.h.engine != nil {
		if source, ok := c.h.engine.(domain.SessionHistorySource); entry.historyPages && ok {
			sub, err := source.StreamSessionHistory(ctx, entry.sessionID, afterEpoch, afterSeq, opts, send)
			if !errors.Is(err, domain.ErrUnsupportedCapability) {
				return sub, err
			}
		}
		return c.h.engine.SubscribeSession(ctx, entry.sessionID, afterEpoch, afterSeq)
	}
	if !entry.isLocal && c.h.peers != nil {
		if source, ok := c.h.peers.(remoteHistorySource); entry.historyPages && ok {
			return source.StreamSessionHistory(ctx, entry.targetNodeID, entry.sessionID, afterEpoch, afterSeq, opts, send)
		}
		return c.h.peers.SubscribeSession(ctx, entry.targetNodeID, entry.sessionID, afterEpoch, afterSeq)
	}
	return nil, domain.ErrNodeOffline
}

func (c *client) sendSessionHistory(ctx context.Context, entry *activeSessionSub, page domain.SessionHistoryPage, hint *resyncHint) error {
	raw, err := encodeSessionHistory(entry, page)
	if err != nil {
		return err
	}
	requiredAck := page.Index
	if page.Index > 0 && !page.Done {
		requiredAck = max(int64(0), page.Index-(historyAckWindow-1))
	}
	return entry.historyAck.SendAndWait(ctx, page.Index, requiredAck, max(10*time.Second, 2*c.h.writeTimeout), func() error {
		if !c.enqueueSubscription(ctx, raw, hint) {
			return context.Canceled
		}
		return nil
	})
}

func (c *client) handleSessionHistoryAck(ack api.SessionHistoryAckFrame) {
	c.mu.Lock()
	entry := c.sessionSubs[ack.SubId]
	c.mu.Unlock()
	if entry != nil {
		entry.historyAck.Receive(ack.Index)
	}
}

func encodeSessionHistory(entry *activeSessionSub, page domain.SessionHistoryPage) ([]byte, error) {
	if page.Session == nil && len(page.Streams) == 0 && len(page.Queue) == 0 &&
		len(page.Dialogs) == 0 && len(page.Projects) == 0 && len(page.Events) > 0 {
		return encodeSessionHistoryEventsPage(entry, page, resolveServerTime(nil))
	}
	state, err := convert.SessionSnapshotStateToAPI(domain.SessionSnapshot{
		Streams: page.Streams, Events: page.Events, Queue: page.Queue,
		Dialogs: page.Dialogs, Projects: page.Projects,
	})
	if err != nil {
		return nil, err
	}
	frame := api.SessionHistoryFrame{
		Type: api.SessionHistoryFrameTypeSessionHistory, SubId: entry.subID, NodeId: entry.clientNodeID,
		SessionId: entry.sessionID, NodeEpoch: page.NodeEpoch, BaseSeq: page.BaseSeq, Seq: page.Seq,
		Index: page.Index, Done: page.Done, ServerTime: resolveServerTime(nil), Events: state.Events, Queue: state.Queue,
		Streams: state.Streams, Dialogs: state.Dialogs, Projects: state.Projects,
	}
	if page.Session != nil {
		session := convert.SessionToAPI(*page.Session)
		frame.Session = &session
		for _, event := range page.PreviewEvents {
			preview, err := convert.StreamEventToAPI(event)
			if err != nil {
				return nil, err
			}
			frame.PreviewEvents = append(frame.PreviewEvents, preview)
		}
	}
	return json.Marshal(frame)
}

func encodeSessionHistoryEventsPage(entry *activeSessionSub, page domain.SessionHistoryPage, serverTime *time.Time) ([]byte, error) {
	est := 256
	for _, ev := range page.Events {
		est += 160 + len(ev.PayloadJSON)
	}
	buf := make([]byte, 0, est)
	buf = append(buf, `{"type":"session.history","subId":`...)
	buf = appendJSONString(buf, entry.subID)
	buf = append(buf, `,"nodeId":`...)
	buf = appendJSONString(buf, entry.clientNodeID)
	buf = append(buf, `,"sessionId":`...)
	buf = appendJSONString(buf, entry.sessionID)
	buf = append(buf, `,"nodeEpoch":`...)
	buf = appendJSONString(buf, page.NodeEpoch)
	buf = append(buf, `,"baseSeq":`...)
	buf = strconv.AppendInt(buf, page.BaseSeq, 10)
	buf = append(buf, `,"seq":`...)
	buf = strconv.AppendInt(buf, page.Seq, 10)
	buf = append(buf, `,"index":`...)
	buf = strconv.AppendInt(buf, page.Index, 10)
	if page.Done {
		buf = append(buf, `,"done":true`...)
	} else {
		buf = append(buf, `,"done":false`...)
	}
	if serverTime != nil {
		buf = append(buf, `,"serverTime":"`...)
		buf = serverTime.UTC().AppendFormat(buf, time.RFC3339Nano)
		buf = append(buf, '"')
	}
	buf = append(buf, `,"events":[`...)

	quotedSessionID := appendJSONString(nil, entry.sessionID)
	for i, ev := range page.Events {
		if i > 0 {
			buf = append(buf, ',')
		}
		if ev.NormalizedPayload && len(ev.PayloadJSON) > 0 {
			buf = append(buf, `{"seq":`...)
			buf = strconv.AppendInt(buf, ev.Seq, 10)
			buf = append(buf, `,"sessionId":`...)
			if ev.SessionID == entry.sessionID {
				buf = append(buf, quotedSessionID...)
			} else {
				buf = appendJSONString(buf, ev.SessionID)
			}
			buf = append(buf, `,"streamId":`...)
			buf = appendJSONString(buf, ev.StreamID)
			if ev.TurnID != "" {
				buf = append(buf, `,"turnId":`...)
				buf = appendJSONString(buf, ev.TurnID)
			}
			buf = append(buf, `,"createdAt":"`...)
			buf = ev.CreatedAt.UTC().AppendFormat(buf, time.RFC3339Nano)
			buf = append(buf, `","payload":`...)
			buf = append(buf, ev.PayloadJSON...)
			buf = append(buf, '}')
			continue
		}
		apiEv, err := convert.StreamEventToAPI(ev)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(apiEv)
		if err != nil {
			return nil, err
		}
		buf = append(buf, encoded...)
	}
	buf = append(buf, `]}`...)
	return buf, nil
}

func appendJSONString(dst []byte, s string) []byte {
	// Fast path for plain ASCII identifiers (UUIDs, stream IDs, turn IDs).
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			encoded, err := json.Marshal(s)
			if err != nil {
				return strconv.AppendQuote(dst, s)
			}
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	dst = append(dst, '"')
	return dst
}
