package peer

import (
	"context"
	"strings"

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
	if !validJiraLookup(req.Site, result) {
		return domain.JiraLookupResult{}, domain.ErrPeerUncertain
	}
	return result, nil
}

func validJiraLookup(site string, result domain.JiraLookupResult) bool {
	if result.Issues == nil || len(result.Issues) > 10 {
		return false
	}
	keys := make(map[string]bool, len(result.Issues))
	for _, issue := range result.Issues {
		if domain.JiraProjectKey(issue.Key) == "" || keys[issue.Key] || strings.TrimSpace(issue.Title) == "" ||
			issue.URL != site+"/browse/"+issue.Key || (issue.Description != nil && len(result.Issues) != 1) {
			return false
		}
		keys[issue.Key] = true
	}
	return true
}

func prepareAtlassianPeerCommand(cmd domain.AtlassianCommand) domain.AtlassianCommand {
	if cmd.Login == nil {
		return cmd
	}
	trimmedDefault := strings.TrimSpace(cmd.Login.DefaultProject)
	if cmd.Login.AccessMode != domain.AtlassianAccessReadOnly && trimmedDefault == cmd.Login.DefaultProject {
		return cmd
	}
	// Omit the default read_only mode and whitespace-only defaultProject on the wire so
	// older peer nodes using strict JSON decoding continue to accept compatible updates,
	// while explicit read_write or non-empty defaultProject still fails closed on unsupported peers.
	loginCopy := *cmd.Login
	if loginCopy.AccessMode == domain.AtlassianAccessReadOnly {
		loginCopy.AccessMode = ""
	}
	loginCopy.DefaultProject = trimmedDefault
	cmd.Login = &loginCopy
	return cmd
}

func (h *Hub) ManageAtlassian(ctx context.Context, nodeID string, cmd domain.AtlassianCommand) (domain.AtlassianStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AtlassianStatus{}, domain.ErrNodeOffline
	}
	var status domain.AtlassianStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, methodAtlassian, prepareAtlassianPeerCommand(cmd), nil, &status); err != nil {
		return domain.AtlassianStatus{}, err
	}
	if status.Connections == nil {
		return domain.AtlassianStatus{}, domain.ErrPeerUncertain
	}
	return status, nil
}
