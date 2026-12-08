package peer

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (h *Hub) receiveSessionHistory(ctx context.Context, sub *remoteSessionSub, send func(context.Context, domain.SessionHistoryPage) error) error {
	var index int64
	var first domain.SessionHistoryPage
	timer := time.NewTimer(h.rpcTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return domain.ErrPeerUncertain
		case result := <-sub.initCh:
			if result.err != nil {
				return result.err
			}
			if result.init.ResyncReason != "" {
				return nil
			}
			return errors.New("unexpected peer session history initialization")
		case raw := <-sub.historyCh:
			page, err := h.forwardSessionHistoryPage(ctx, raw, index, &first, send)
			if err != nil {
				return err
			}

			if page.Done && !sub.deliverInit(domain.SessionSyncInit{NodeID: sub.nodeID, NodeEpoch: page.NodeEpoch}, nil) {
				return domain.ErrNodeOffline
			}
			ack, err := marshalPayload(index)
			if err != nil {
				return err
			}
			if err := sub.pc.writeEnvelope(ctx, Envelope{Type: FrameSessionHistoryAck, ID: sub.id, Payload: ack}); err != nil {
				return err
			}
			if page.Done {
				sub.clearCancelHistory()
				return nil
			}
			index++
			timer.Reset(h.rpcTimeout)
		}
	}
}

func (h *Hub) forwardSessionHistoryPage(ctx context.Context, raw json.RawMessage, index int64, first *domain.SessionHistoryPage, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionHistoryPage, error) {
	defer h.sessionInitBytes.Add(-int64(len(raw)))
	var page domain.SessionHistoryPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return page, err
	}
	if page.Index != index || page.NodeEpoch == "" || page.BaseSeq < 0 || page.Seq < page.BaseSeq {
		return page, errors.New("invalid peer session history page")
	}
	if index == 0 {
		if page.Session == nil || page.Done {
			return page, errors.New("missing peer session history baseline")
		}
		*first = domain.SessionHistoryPage{Seq: page.Seq, NodeEpoch: page.NodeEpoch, BaseSeq: page.BaseSeq}
	} else if page.Session != nil || page.Seq != first.Seq || page.NodeEpoch != first.NodeEpoch || page.BaseSeq != first.BaseSeq {
		return page, errors.New("unexpected peer session history baseline")
	}
	return page, send(ctx, page)
}
