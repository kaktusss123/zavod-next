package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	sub := e.broker.prepareShellSub()
	snap, err := e.store.ListShellSnapshot(ctx)
	if err != nil {
		sub.Close()
		return nil, err
	}
	if snap.NodeID == "" || snap.NodeEpoch == "" {
		meta, mErr := e.NodeMeta(ctx)
		if mErr != nil {
			sub.Close()
			return nil, mErr
		}
		if snap.NodeID == "" {
			snap.NodeID = meta.NodeID
		}
		if snap.NodeEpoch == "" {
			snap.NodeEpoch = meta.NodeEpoch
		}
	}
	for i := range snap.Items {
		snap.Items[i].TitleGenerating = e.isTitleGenerating(snap.Items[i].ID)
	}
	// Elapsed times must use the same clock as the events, even through a hub.
	snap.ServerTime = new(time.Now().UTC())
	e.broker.activateShellSub(sub, snap)
	return sub, nil
}

func (e *Engine) SubscribeSession(ctx context.Context, sessionID, afterEpoch string, afterSeq int64) (domain.SessionSubscription, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	// Register in broker BEFORE reading SQLite so no post-commit events can be missed in the gap.
	sub := e.broker.prepareSessionSub(sessionID, nil)

	meta, err := e.NodeMeta(ctx)
	if err != nil {
		sub.Close()
		return nil, err
	}

	if afterEpoch != "" && afterEpoch != meta.NodeEpoch {
		sub.Close()
		return e.broker.newImmediateResyncSub(sessionID, domain.SessionSyncInit{
			NodeID:       meta.NodeID,
			NodeEpoch:    meta.NodeEpoch,
			ResyncReason: domain.ResyncReasonEpochChanged,
		}), nil
	}

	if afterEpoch == "" || afterSeq <= 0 {
		snap, err := e.store.ReadSessionSnapshot(ctx, sessionID)
		if err != nil {
			sub.Close()
			return nil, err
		}
		if snap.NodeID == "" {
			snap.NodeID = meta.NodeID
		}
		if snap.NodeEpoch == "" {
			snap.NodeEpoch = meta.NodeEpoch
		}
		restartReq := e.isSandboxRestartRequired(sessionID)
		snap.SandboxRestartRequired = restartReq
		snap.Session.SandboxRestartRequired = restartReq
		snap.Session.TitleGenerating = e.isTitleGenerating(sessionID)
		snap.ServerTime = new(time.Now().UTC())

		e.broker.activateSessionSub(sub, snap.Seq, domain.SessionSyncInit{
			NodeID:    snap.NodeID,
			NodeEpoch: snap.NodeEpoch,
			Snapshot:  &snap,
		})
		return sub, nil
	}

	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		sub.Close()
		return nil, err
	}

	events, hasMore, err := e.store.ReadEventsAfter(ctx, sessionID, afterSeq, e.cfg.EventReplayLimit)
	if err != nil {
		sub.Close()
		return nil, err
	}
	if hasMore {
		sub.Close()
		return e.broker.newImmediateResyncSub(sessionID, domain.SessionSyncInit{
			NodeID:       meta.NodeID,
			NodeEpoch:    meta.NodeEpoch,
			ResyncReason: domain.ResyncReasonSeqGap,
		}), nil
	}

	lastSeq := afterSeq
	if len(events) > 0 {
		lastSeq = events[len(events)-1].Seq
	}
	e.broker.activateSessionSub(sub, lastSeq, domain.SessionSyncInit{
		NodeID:    meta.NodeID,
		NodeEpoch: meta.NodeEpoch,
		Events:    events,
	})
	return sub, nil
}
