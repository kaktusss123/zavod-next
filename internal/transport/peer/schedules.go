package peer

import (
	"context"
	"errors"
	"slices"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const watchReadVersion = 2
const analysisVersion = 3
const playbookVersion = 4
const isolatedAnalysisVersion = 5

// The v6 preview could resume an existing conversation but presented
// every new inbox conversation as a restricted Pi analysis.
const continuationVersion = 7

func (s *localResponder) hiddenSession(r domain.SessionSummary) bool {
	return s.scheduleVersion < analysisVersion && r.AnalysisOnly || s.scheduleVersion < isolatedAnalysisVersion && r.Background != nil
}
func (s *localResponder) accessContext(ctx context.Context, operator bool) context.Context {
	if s.scheduleVersion < continuationVersion {
		ctx = domain.WithoutScheduleWork(ctx)
	}
	if s.scheduleVersion < isolatedAnalysisVersion {
		ctx = domain.WithoutPlaybooks(ctx)
	}
	if !operator || s.scheduleVersion < analysisVersion {
		return domain.AgentContext(ctx)
	}
	return ctx
}

// A legacy hub labels every unknown signal as a reminder. Its UI already
// understands a missing revision as "unsupported". Never change shared rows.
func (s *localResponder) scheduleSummaries(items []domain.SessionSummary) []domain.SessionSummary {
	if slices.ContainsFunc(items, s.hiddenSession) {
		items = slices.DeleteFunc(slices.Clone(items), s.hiddenSession)
	}
	if s.scheduleVersion >= continuationVersion {
		return items
	}
	var filtered []domain.SessionSummary
	for i, item := range items {
		switch item.ScheduleAlert {
		case "", domain.ScheduleReminder, domain.ScheduleMissing, domain.ScheduleUnavailable:
			continue
		case domain.ScheduleChanged, domain.ScheduleUnchanged:
			if s.scheduleVersion >= watchReadVersion {
				continue
			}
		case "analysis_running", "analysis_failed", "analysis_completed", "analysis_uncertain", "analysis_blocked":
			if s.scheduleVersion >= analysisVersion {
				continue
			}
		case "analysis_limit", "analysis_deleted":
			if s.scheduleVersion >= isolatedAnalysisVersion {
				continue
			}
		}
		if filtered == nil {
			filtered = slices.Clone(items)
		}
		filtered[i].ScheduleSeq = nil
		filtered[i].ScheduleAlert = ""
	}
	if filtered != nil {
		return filtered
	}
	return items
}

type scheduleRequest struct {
	ReadVersion int    `json:"readVersion,omitempty"`
	SessionID   string `json:"sessionId"`
	Before      int64  `json:"before,omitempty"`
}

// Pre-isolation owners permanently restricted the working session on
// approval. Never present those offers in either direction across versions.
func withoutAnalysisOffers(state *domain.SessionSchedules) {
	state.SupportsPlaybooks, state.InboxTargets, state.Problem = false, nil, nil
	state.AnalysisTarget, state.ReplacementPlan = nil, ""
	state.Rules = slices.Clone(state.Rules)
	for i := range state.Rules {
		state.Rules[i].AnalysisPlan = ""
		state.Rules[i].AnalysisIssue = nil
	}
}

func readPeerSchedules(ctx context.Context, svc domain.ScheduleReader, req scheduleRequest) (domain.SessionSchedules, error) {
	if (req.ReadVersion < watchReadVersion || req.ReadVersion > continuationVersion) && (req.ReadVersion != 0 || req.Before != 0) {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	var state domain.SessionSchedules
	var err error
	if req.Before != 0 {
		state, err = svc.SchedulePage(ctx, req.SessionID, req.Before)
	} else {
		state, err = svc.SessionSchedules(ctx, req.SessionID)
	}
	if err != nil {
		return domain.SessionSchedules{}, err
	}
	if req.ReadVersion < analysisVersion && state.AnalysisOnly {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	if req.ReadVersion < continuationVersion {
		// A legacy hub would present work with the user's tools as a simple alert.
		if slices.ContainsFunc(state.Rules, func(r domain.Schedule) bool {
			return r.Continuation != "" || r.Spec.WorkingInbox || r.Analysis != nil && r.Analysis.Limit > 10
		}) ||
			slices.ContainsFunc(state.Results, func(r domain.ScheduleResult) bool { return r.Trigger == "continuation" }) {
			return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
		}
		state.SupportsContinuation = false
	}
	if req.ReadVersion < isolatedAnalysisVersion {
		if state.Background != nil || len(state.Playbooks) > 0 || slices.ContainsFunc(state.Rules, func(r domain.Schedule) bool { return r.Spec.PlaybookID != "" }) || slices.ContainsFunc(state.Results, func(r domain.ScheduleResult) bool {
			return r.Playbook != nil || r.TargetSessionID != "" && r.TargetSessionID != state.SessionID
		}) {
			return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
		}
		withoutAnalysisOffers(&state)
	}
	if req.ReadVersion >= watchReadVersion {
		return state, nil
	}
	// Older hubs silently discard watch fields and display a one-shot timer.
	// Inspect the actual page, including results whose rule has aged out.
	for _, r := range state.Rules {
		if r.Watch != nil || r.Spec.BindingID != "" {
			return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
		}
	}
	for _, r := range state.Results {
		if r.StartedAt != nil || r.ProjectName != "" || len(r.Versions) != 0 || r.Hidden {
			return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
		}
		switch r.Outcome {
		case domain.ScheduleReminder, domain.ScheduleReviewed, domain.ScheduleMissing, domain.ScheduleUnavailable:
		default:
			return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
		}
	}
	state.SupportsWatch, state.GitTargets = false, nil
	return state, nil
}

func (h *Hub) SessionSchedules(ctx context.Context, nodeID, id string, before int64) (domain.SessionSchedules, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionSchedules{}, domain.ErrNodeOffline
	}
	var state domain.SessionSchedules
	req := scheduleRequest{SessionID: id, Before: before, ReadVersion: watchReadVersion}
	switch {
	case pc.scheduleVersion >= continuationVersion:
		req.ReadVersion = continuationVersion
	case pc.scheduleVersion >= isolatedAnalysisVersion:
		req.ReadVersion = isolatedAnalysisVersion
	case pc.scheduleVersion >= analysisVersion:
		req.ReadVersion = analysisVersion
	}
	err := h.callStrictRPCOnPeer(ctx, pc, MethodSessionSchedules, req, nil, &state)
	// Pre-watch owners reject unknown request fields. Retry only the compatible
	// read, never a command or a paginated query.
	if before == 0 && errors.Is(err, domain.ErrBadRequest) {
		err = h.callStrictRPCOnPeer(ctx, pc, MethodSessionSchedules, sessionIDReq{SessionID: id}, nil, &state)
		state.SupportsWatch, state.GitTargets = false, nil
	}
	if err != nil {
		return domain.SessionSchedules{}, err
	}
	if state.NodeID != nodeID || state.SessionID != id || state.NodeEpoch != pc.nodeInfoSnapshot().NodeEpoch {
		return domain.SessionSchedules{}, domain.ErrConflict
	}
	if pc.scheduleVersion < isolatedAnalysisVersion {
		withoutAnalysisOffers(&state)
	}
	return state, nil
}
