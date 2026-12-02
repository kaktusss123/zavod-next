package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SessionHistorySource = (*Engine)(nil)

func (e *Engine) StreamSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, send func(domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	reader, ok := e.store.(domain.SessionHistoryReader)
	if !ok {
		return nil, domain.ErrUnsupportedCapability
	}

	// Register before opening the SQLite snapshot. Events committed after the
	// cut remain in the broker's bounded buffer until the baseline arrives.
	sub := e.broker.prepareSessionSub(sessionID)
	var header domain.SessionHistoryPage
	var index int64
	err := reader.ReadSessionHistory(ctx, sessionID, afterEpoch, afterSeq, func(page domain.SessionHistoryPage) error {
		if index == 0 {
			header = domain.SessionHistoryPage{NodeEpoch: page.NodeEpoch, BaseSeq: page.BaseSeq, Seq: page.Seq}
			page.Session.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
		}
		page.NodeEpoch, page.BaseSeq, page.Seq = header.NodeEpoch, header.BaseSeq, header.Seq
		page.Index = index
		index++
		return send(page)
	})
	if err != nil {
		sub.Close()
		return nil, err
	}

	e.broker.activateSessionSub(sub, header.Seq, domain.SessionSyncInit{NodeEpoch: header.NodeEpoch})
	header.Index = index
	header.Done = true
	if err := send(header); err != nil {
		sub.Close()
		return nil, err
	}
	return sub, nil
}
