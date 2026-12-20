package ws

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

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
	return entry.historyAck.Wait(ctx, page.Index, max(10*time.Second, 2*c.h.writeTimeout), func() error {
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
