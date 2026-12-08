package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SessionHistorySource = (*Engine)(nil)

func (e *Engine) StreamSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	reader, ok := e.store.(domain.SessionHistoryReader)
	if !ok {
		return nil, domain.ErrUnsupportedCapability
	}

	// Register before opening the SQLite snapshot. Events committed after the
	// cut remain in the broker's bounded buffer until the baseline arrives.
	historyCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	sub := e.broker.prepareSessionSub(sessionID, cancel)
	var header domain.SessionHistoryPage
	var index int64
	err := reader.ReadSessionHistory(historyCtx, sessionID, afterEpoch, afterSeq, func(page domain.SessionHistoryPage) error {
		if index == 0 {
			header = domain.SessionHistoryPage{NodeEpoch: page.NodeEpoch, BaseSeq: page.BaseSeq, Seq: page.Seq}
			page.Session.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
		}
		page.NodeEpoch, page.BaseSeq, page.Seq = header.NodeEpoch, header.BaseSeq, header.Seq
		page.Index = index
		index++
		return send(historyCtx, page)
	})
	if err == nil {
		header.Index = index
		header.Done = true
		err = send(historyCtx, header)
	}
	if cause := context.Cause(historyCtx); cause != nil {
		err = cause
	}
	if subErr := sub.Err(); subErr != nil {
		sub.Close()
		return nil, subErr
	}
	if errors.Is(err, errHistoryResync) {
		reason := sub.resyncReason()
		if reason == "" {
			reason = domain.ResyncReasonSeqGap
		}
		sub.Close()
		init := domain.SessionSyncInit{
			NodeEpoch:    header.NodeEpoch,
			ResyncReason: reason,
		}
		if meta, mErr := e.nodeMeta(ctx); mErr == nil {
			init.NodeID = meta.NodeID
			if init.NodeEpoch == "" {
				init.NodeEpoch = meta.NodeEpoch
			}
		}
		return e.broker.newImmediateResyncSub(sessionID, init), nil
	}
	if err != nil {
		sub.Close()
		return nil, err
	}
	e.broker.activateSessionSub(sub, header.Seq, domain.SessionSyncInit{NodeEpoch: header.NodeEpoch})
	return sub, nil
}
