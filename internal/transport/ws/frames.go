package ws

import (
	"encoding/json"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func resolveServerTime(t *time.Time) *time.Time {
	if t != nil && !t.IsZero() {
		utc := t.UTC()
		return &utc
	}
	now := time.Now().UTC()
	return &now
}

func encodeShellSnapshot(snap domain.ShellSnapshot) ([]byte, error) {
	items := make([]api.SessionSummary, 0, len(snap.Items))
	for _, it := range snap.Items {
		if it.NodeID == "" {
			it.NodeID = snap.NodeID
		}
		items = append(items, convert.SessionSummaryToAPI(it))
	}
	var frame api.WSServerFrame
	if err := frame.FromShellSnapshotFrame(api.ShellSnapshotFrame{
		Type:       api.ShellSnapshotFrameTypeShellSnapshot,
		NodeId:     snap.NodeID,
		NodeEpoch:  snap.NodeEpoch,
		Seq:        snap.Seq,
		ServerTime: resolveServerTime(snap.ServerTime),
		Items:      items,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeShellDelta(delta domain.ShellDelta) ([]byte, error) {
	upserts := make([]api.SessionSummary, 0, len(delta.Upserts))
	for _, it := range delta.Upserts {
		if it.NodeID == "" {
			it.NodeID = delta.NodeID
		}
		upserts = append(upserts, convert.SessionSummaryToAPI(it))
	}
	removed := make([]string, len(delta.RemovedIDs))
	copy(removed, delta.RemovedIDs)

	var frame api.WSServerFrame
	if err := frame.FromShellDeltaFrame(api.ShellDeltaFrame{
		Type:       api.ShellDeltaFrameTypeShellDelta,
		NodeId:     delta.NodeID,
		NodeEpoch:  delta.NodeEpoch,
		Seq:        delta.Seq,
		Upserts:    upserts,
		RemovedIds: removed,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeNodeStatus(nodeID string, state domain.NodeState, nodeEpoch string) ([]byte, error) {
	var epochPtr *string
	if nodeEpoch != "" {
		e := nodeEpoch
		epochPtr = &e
	}
	var frame api.WSServerFrame
	if err := frame.FromNodeStatusFrame(api.NodeStatusFrame{
		Type:      api.NodeStatusFrameTypeNodeStatus,
		NodeId:    nodeID,
		State:     api.NodeState(state),
		NodeEpoch: epochPtr,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeNodeUpdate(nodeID string, status domain.NodeUpdateStatus) ([]byte, error) {
	var frame api.WSServerFrame
	if err := frame.FromNodeUpdateFrame(api.NodeUpdateFrame{
		Type:   api.NodeUpdateFrameTypeNodeUpdate,
		NodeId: nodeID,
		Status: convert.NodeUpdateStatusToAPI(status),
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeNodeProjectClones(nodeID string, jobs []domain.ProjectCloneJob) ([]byte, error) {
	var frame api.WSServerFrame
	if err := frame.FromNodeProjectClonesFrame(api.NodeProjectClonesFrame{
		Type:   api.NodeProjectClonesFrameTypeNodeProjectClones,
		NodeId: nodeID,
		Jobs:   convert.ProjectCloneJobsToAPI(jobs),
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeNodeCapabilities(nodeID string, caps []domain.Capabilities) ([]byte, error) {
	apiCaps := make([]api.Capabilities, 0, len(caps))
	for _, c := range caps {
		apiCaps = append(apiCaps, convert.CapabilitiesToAPI(c))
	}
	var frame api.WSServerFrame
	if err := frame.FromNodeCapabilitiesFrame(api.NodeCapabilitiesFrame{
		Type:         api.NodeCapabilitiesFrameTypeNodeCapabilities,
		NodeId:       nodeID,
		Capabilities: apiCaps,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeSessionTitleState(nodeID string, state domain.SessionTitleState) ([]byte, error) {
	var frame api.WSServerFrame
	if err := frame.FromSessionTitleStateFrame(api.SessionTitleStateFrame{
		Type:       api.SessionTitleStateFrameTypeSessionTitleState,
		NodeId:     nodeID,
		SessionId:  state.SessionID,
		Generating: state.Generating,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeSessionSnapshot(subID, nodeID string, snap domain.SessionSnapshot) ([]byte, error) {
	state, err := convert.SessionSnapshotStateToAPI(snap)
	if err != nil {
		return nil, err
	}
	// The concrete frame already has its discriminator. Routing through the
	// generated union would merge it back into the full history as JSON.
	return json.Marshal(api.SessionSnapshotFrame{
		Type:       api.SessionSnapshotFrameTypeSessionSnapshot,
		SubId:      subID,
		NodeId:     nodeID,
		SessionId:  snap.Session.ID,
		NodeEpoch:  snap.NodeEpoch,
		Seq:        snap.Seq,
		ServerTime: resolveServerTime(snap.ServerTime),
		State:      state,
	})
}

func encodeSessionEvents(subID, nodeID, sessionID, nodeEpoch string, events []domain.StreamEvent) ([]byte, error) {
	apiEvents := make([]api.StreamEvent, 0, len(events))
	for _, ev := range events {
		converted, err := convert.StreamEventToAPI(ev)
		if err != nil {
			return nil, err
		}
		apiEvents = append(apiEvents, converted)
	}
	return json.Marshal(api.SessionEventsFrame{
		Type:      api.SessionEventsFrameTypeSessionEvents,
		SubId:     subID,
		NodeId:    nodeID,
		SessionId: sessionID,
		NodeEpoch: nodeEpoch,
		Events:    apiEvents,
	})
}

func encodeSessionSubscriptionError(subID, nodeID, sessionID string, code api.ErrorCode) ([]byte, error) {
	var frame api.WSServerFrame
	if err := frame.FromSessionSubscriptionErrorFrame(api.SessionSubscriptionErrorFrame{
		Type:      api.SessionSubscriptionErrorFrameTypeSessionSubscriptionError,
		SubId:     subID,
		NodeId:    nodeID,
		SessionId: sessionID,
		Code:      code,
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}

func encodeSessionResync(subID, nodeID, sessionID string, reason domain.ResyncReason) ([]byte, error) {
	var frame api.WSServerFrame
	if err := frame.FromSessionResyncRequiredFrame(api.SessionResyncRequiredFrame{
		Type:      api.SessionResyncRequiredFrameTypeSessionResyncRequired,
		SubId:     subID,
		NodeId:    nodeID,
		SessionId: sessionID,
		Reason:    api.ResyncReason(reason),
	}); err != nil {
		return nil, err
	}
	return json.Marshal(frame)
}
