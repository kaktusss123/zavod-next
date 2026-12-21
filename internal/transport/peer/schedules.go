package peer

import (
	"context"
	"slices"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Peers must agree on the meaning of a rule before either side can offer
// or accept schedule commands. Other chat operations remain available.
// Version 9 distinguishes two concurrent inbox tasks from two per check.
const scheduleVersion = 9

type scheduleRequest struct {
	SessionID string `json:"sessionId"`
	Before    int64  `json:"before,omitempty"`
}

func (h *Hub) SessionSchedules(ctx context.Context, nodeID, id string, before int64) (domain.SessionSchedules, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionSchedules{}, domain.ErrNodeOffline
	}
	if pc.scheduleVersion != scheduleVersion {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	var state domain.SessionSchedules
	req := scheduleRequest{SessionID: id, Before: before}
	err := h.callStrictRPCOnPeer(ctx, pc, MethodSessionSchedules, req, nil, &state)
	if err != nil {
		return domain.SessionSchedules{}, err
	}
	if state.NodeID != nodeID || state.SessionID != id || state.NodeEpoch != pc.nodeInfoSnapshot().NodeEpoch {
		return domain.SessionSchedules{}, domain.ErrConflict
	}
	return state, nil
}

// Keep mixed-version chat lists usable without advertising unavailable actions.
func (s *localResponder) scheduleSummaries(items []domain.SessionSummary) []domain.SessionSummary {
	if s.scheduleVersion == scheduleVersion {
		return items
	}
	out := slices.Clone(items)
	for i := range out {
		out[i].ScheduleSeq = nil
		out[i].Schedule = nil
		out[i].ScheduleAlert = ""
		out[i].Background = nil
	}
	return out
}
