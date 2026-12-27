package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SessionHistorySource = (*Engine)(nil)

func (e *Engine) StreamSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, opts domain.SessionHistoryOpts, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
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
	// Read one page ahead while the transport encodes the current page and
	// waits for its ACK. An unbuffered handoff bounds the lookahead even if
	// the browser stalls. Closing pages joins the reader on every exit path.
	pages := make(chan domain.SessionHistoryPage)
	var readErr error
	go func() {
		defer close(pages)
		readErr = reader.ReadSessionHistory(historyCtx, sessionID, afterEpoch, afterSeq, opts, func(page domain.SessionHistoryPage) error {
			select {
			case pages <- page:
				return historyCtx.Err()
			case <-historyCtx.Done():
				return historyCtx.Err()
			}
		})
	}()

	var header domain.SessionHistoryPage
	var index int64
	for page := range pages {
		if historyCtx.Err() != nil {
			continue
		}
		if index == 0 {
			header = domain.SessionHistoryPage{NodeEpoch: page.NodeEpoch, BaseSeq: page.BaseSeq, Seq: page.Seq}
			page.Session.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
			page.Session.TitleGenerating = e.isTitleGenerating(sessionID)
		}
		page.NodeEpoch, page.BaseSeq, page.Seq = header.NodeEpoch, header.BaseSeq, header.Seq
		page.Index = index
		index++
		page.ServerTime = new(time.Now().UTC())
		if err := send(historyCtx, page); err != nil {
			cancel(err)
		}
	}
	err := readErr
	if err == nil && historyCtx.Err() == nil {
		header.Index = index
		header.Done = true
		header.ServerTime = new(time.Now().UTC())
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
		if meta, mErr := e.NodeMeta(ctx); mErr == nil {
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
