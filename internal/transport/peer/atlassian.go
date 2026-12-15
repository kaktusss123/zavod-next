package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	methodAtlassian        = "atlassian_settings"
	methodLookupJiraIssues = "jira_issue_lookup"
)

func (h *Hub) LookupJiraIssues(ctx context.Context, nodeID string, req domain.JiraLookup) (domain.JiraLookupResult, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.JiraLookupResult{}, domain.ErrNodeOffline
	}
	var result domain.JiraLookupResult
	if err := h.callStrictRPCOnPeer(ctx, pc, methodLookupJiraIssues, req, nil, &result); err != nil {
		return domain.JiraLookupResult{}, err
	}
	if result.Issues == nil {
		return domain.JiraLookupResult{}, domain.ErrPeerUncertain
	}
	return result, nil
}

func (h *Hub) ManageAtlassian(ctx context.Context, nodeID string, cmd domain.AtlassianCommand) (domain.AtlassianStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AtlassianStatus{}, domain.ErrNodeOffline
	}
	var status domain.AtlassianStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, methodAtlassian, cmd, nil, &status); err != nil {
		return domain.AtlassianStatus{}, err
	}
	if status.Connections == nil {
		return domain.AtlassianStatus{}, domain.ErrPeerUncertain
	}
	return status, nil
}
