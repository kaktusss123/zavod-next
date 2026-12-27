package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// Compile-time + runtime smoke stub for the transport consumer (internal/transport).
type stubTransportServer struct {
	inputHandler          func(ctx context.Context, req api.SubmitInputRequestObject) (api.SubmitInputResponseObject, error)
	steerHandler          func(ctx context.Context, req api.SteerSessionRequestObject) (api.SteerSessionResponseObject, error)
	updateQueueVerHandler func(ctx context.Context, req api.UpdateQueuedMessageVersionRequestObject) (api.UpdateQueuedMessageVersionResponseObject, error)
	deleteQueueVerHandler func(ctx context.Context, req api.DeleteQueuedMessageVersionRequestObject) (api.DeleteQueuedMessageVersionResponseObject, error)
	resumeGuardedHandler  func(ctx context.Context, req api.ResumeQueueGuardedRequestObject) (api.ResumeQueueGuardedResponseObject, error)
}

var _ api.StrictServerInterface = (*stubTransportServer)(nil)

func (s *stubTransportServer) ListNodes(context.Context, api.ListNodesRequestObject) (api.ListNodesResponseObject, error) {
	return api.ListNodes200JSONResponse{LocalNodeId: "local", Nodes: []api.NodeInfo{}}, nil
}

func (s *stubTransportServer) AcceptCommand(_ context.Context, req api.AcceptCommandRequestObject) (api.AcceptCommandResponseObject, error) {
	operation, err := req.Body.Discriminator()
	if err != nil {
		return nil, err
	}
	return api.AcceptCommand200JSONResponse{IntakeReceiptJSONResponse: api.IntakeReceiptJSONResponse{
		NodeId: req.NodeId, NodeEpoch: req.NodeEpoch, CommandId: req.CommandId, Operation: operation, State: "applied",
	}}, nil
}

func (s *stubTransportServer) GetCommandReceipt(_ context.Context, req api.GetCommandReceiptRequestObject) (api.GetCommandReceiptResponseObject, error) {
	return api.GetCommandReceipt200JSONResponse{IntakeReceiptJSONResponse: api.IntakeReceiptJSONResponse{
		NodeId: req.NodeId, NodeEpoch: req.NodeEpoch, CommandId: req.CommandId, Operation: "create_session", State: "applied", Replayed: true,
	}}, nil
}

func (s *stubTransportServer) AcceptCommandUpload(_ context.Context, req api.AcceptCommandUploadRequestObject) (api.AcceptCommandUploadResponseObject, error) {
	attachmentID := req.AttachmentId
	return api.AcceptCommandUpload200JSONResponse{IntakeReceiptJSONResponse: api.IntakeReceiptJSONResponse{
		NodeId: req.NodeId, NodeEpoch: req.NodeEpoch, CommandId: req.CommandId, Operation: "upload_attachment",
		State: "accepted", SessionId: &req.Id, ResultId: &attachmentID,
	}}, nil
}

func (s *stubTransportServer) ListKnownProjects(context.Context, api.ListKnownProjectsRequestObject) (api.ListKnownProjectsResponseObject, error) {
	return api.ListKnownProjects200JSONResponse{Paths: []string{}}, nil
}

func (s *stubTransportServer) GetProjectCatalog(context.Context, api.GetProjectCatalogRequestObject) (api.GetProjectCatalogResponseObject, error) {
	return api.GetProjectCatalog200JSONResponse{
		Recent:     []api.ProjectCatalogEntry{},
		Discovered: []api.ProjectCatalogEntry{},
		Roots:      []api.DirectoryRoot{},
	}, nil
}

func (s *stubTransportServer) ListNodeDirectories(context.Context, api.ListNodeDirectoriesRequestObject) (api.ListNodeDirectoriesResponseObject, error) {
	return api.ListNodeDirectories200JSONResponse{
		CurrentPath: "/",
		CurrentKind: api.ProjectKindDir,
		Entries:     []api.DirectoryEntry{},
		Truncated:   false,
	}, nil
}

func (s *stubTransportServer) GetProjectBranches(context.Context, api.GetProjectBranchesRequestObject) (api.GetProjectBranchesResponseObject, error) {
	return api.GetProjectBranches200JSONResponse{Kind: api.ProjectKindRepo, Current: "main", Branches: []string{"refs/heads/main"}}, nil
}

func (s *stubTransportServer) CloneProject(context.Context, api.CloneProjectRequestObject) (api.CloneProjectResponseObject, error) {
	return api.CloneProject200JSONResponse{
		Project: api.ProjectCatalogEntry{
			Path:   "/repos/demo",
			Name:   "demo",
			Kind:   api.ProjectKindRepo,
			Exists: true,
		},
	}, nil
}

func (s *stubTransportServer) ListProjectClones(context.Context, api.ListProjectClonesRequestObject) (api.ListProjectClonesResponseObject, error) {
	return api.ListProjectClones200JSONResponse{
		Jobs: []api.ProjectCloneJob{},
	}, nil
}

func (s *stubTransportServer) StartProjectClone(context.Context, api.StartProjectCloneRequestObject) (api.StartProjectCloneResponseObject, error) {
	now := time.Now().UTC()
	return api.StartProjectClone202JSONResponse{
		Job: api.ProjectCloneJob{
			Id:             "clone-1",
			Url:            "https://github.com/org/demo.git",
			Destination:    "/repos/demo",
			FolderName:     "demo",
			State:          api.ProjectCloneStateRunning,
			StartedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
		},
	}, nil
}

func (s *stubTransportServer) CancelProjectClone(_ context.Context, req api.CancelProjectCloneRequestObject) (api.CancelProjectCloneResponseObject, error) {
	now := time.Now().UTC()
	return api.CancelProjectClone200JSONResponse{
		Job: api.ProjectCloneJob{
			Id:             req.JobId,
			Url:            "https://github.com/org/demo.git",
			Destination:    "/repos/demo",
			FolderName:     "demo",
			State:          api.ProjectCloneStateCancelled,
			StartedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
			FinishedAt:     &now,
		},
	}, nil
}

func (s *stubTransportServer) SearchNodeSessions(_ context.Context, req api.SearchNodeSessionsRequestObject) (api.SearchNodeSessionsResponseObject, error) {
	return api.SearchNodeSessions200JSONResponse{
		Query: req.Params.Q,
		Hits:  []api.SessionSearchHit{},
	}, nil
}

func (s *stubTransportServer) GetAgySharedPermissions(context.Context, api.GetAgySharedPermissionsRequestObject) (api.GetAgySharedPermissionsResponseObject, error) {
	return api.GetAgySharedPermissions200JSONResponse{Allow: []string{}, Ask: []string{}, Deny: []string{}, Version: "v1"}, nil
}

func (s *stubTransportServer) UpdateAgySharedPermissions(_ context.Context, req api.UpdateAgySharedPermissionsRequestObject) (api.UpdateAgySharedPermissionsResponseObject, error) {
	return api.UpdateAgySharedPermissions200JSONResponse{Allow: req.Body.Allow, Ask: req.Body.Ask, Deny: req.Body.Deny, Version: "v2"}, nil
}

func (s *stubTransportServer) GetNodeSettings(context.Context, api.GetNodeSettingsRequestObject) (api.GetNodeSettingsResponseObject, error) {
	return api.GetNodeSettings200JSONResponse{
		Version:  0,
		Settings: api.NodeSettings{},
	}, nil
}

func (s *stubTransportServer) UpdateNodeSettings(_ context.Context, req api.UpdateNodeSettingsRequestObject) (api.UpdateNodeSettingsResponseObject, error) {
	return api.UpdateNodeSettings200JSONResponse{
		Version:  req.Body.ExpectedVersion + 1,
		Settings: req.Body.Settings,
	}, nil
}

func (s *stubTransportServer) GetNodeUpdate(context.Context, api.GetNodeUpdateRequestObject) (api.GetNodeUpdateResponseObject, error) {
	return api.GetNodeUpdate200JSONResponse{
		Channel: api.UpdateChannelEdge,
		State:   api.UpdateStateIdle,
		Current: api.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", Os: "linux", Arch: "amd64"},
	}, nil
}

func (s *stubTransportServer) CheckNodeUpdate(context.Context, api.CheckNodeUpdateRequestObject) (api.CheckNodeUpdateResponseObject, error) {
	return api.CheckNodeUpdate200JSONResponse{
		Channel: api.UpdateChannelEdge,
		State:   api.UpdateStateIdle,
		Current: api.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", Os: "linux", Arch: "amd64"},
	}, nil
}

func (s *stubTransportServer) SetNodeUpdateChannel(context.Context, api.SetNodeUpdateChannelRequestObject) (api.SetNodeUpdateChannelResponseObject, error) {
	return api.SetNodeUpdateChannel200JSONResponse{
		Channel: api.UpdateChannelStable,
		State:   api.UpdateStateIdle,
		Current: api.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", Os: "linux", Arch: "amd64"},
	}, nil
}

func (s *stubTransportServer) ApplyNodeUpdate(context.Context, api.ApplyNodeUpdateRequestObject) (api.ApplyNodeUpdateResponseObject, error) {
	return api.ApplyNodeUpdate200JSONResponse{
		Channel: api.UpdateChannelEdge,
		State:   api.UpdateStateDownloading,
		Current: api.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", Os: "linux", Arch: "amd64"},
	}, nil
}

func (s *stubTransportServer) GetHarnessLaunchConfig(context.Context, api.GetHarnessLaunchConfigRequestObject) (api.GetHarnessLaunchConfigResponseObject, error) {
	return api.GetHarnessLaunchConfig200JSONResponse{Harnesses: []api.HarnessLaunchEntry{}}, nil
}

func (s *stubTransportServer) UpdateHarnessLaunchConfig(context.Context, api.UpdateHarnessLaunchConfigRequestObject) (api.UpdateHarnessLaunchConfigResponseObject, error) {
	return api.UpdateHarnessLaunchConfig200JSONResponse{Harnesses: []api.HarnessLaunchEntry{}}, nil
}

func (s *stubTransportServer) GetAtlassianStatus(context.Context, api.GetAtlassianStatusRequestObject) (api.GetAtlassianStatusResponseObject, error) {
	return api.GetAtlassianStatus200JSONResponse{Connections: []api.AtlassianConnection{}}, nil
}

func (s *stubTransportServer) LookupJiraIssues(context.Context, api.LookupJiraIssuesRequestObject) (api.LookupJiraIssuesResponseObject, error) {
	return api.LookupJiraIssues200JSONResponse{Issues: []api.JiraIssue{}}, nil
}

func (s *stubTransportServer) ConnectAtlassian(context.Context, api.ConnectAtlassianRequestObject) (api.ConnectAtlassianResponseObject, error) {
	return api.ConnectAtlassian200JSONResponse{Connections: []api.AtlassianConnection{}}, nil
}

func (s *stubTransportServer) DisconnectAtlassian(context.Context, api.DisconnectAtlassianRequestObject) (api.DisconnectAtlassianResponseObject, error) {
	return api.DisconnectAtlassian200JSONResponse{Connections: []api.AtlassianConnection{}}, nil
}

func (s *stubTransportServer) GetForgeStatus(context.Context, api.GetForgeStatusRequestObject) (api.GetForgeStatusResponseObject, error) {
	return api.GetForgeStatus200JSONResponse{Providers: []api.ForgeProviderStatus{}, CheckedAt: time.Now().UTC()}, nil
}

func (s *stubTransportServer) GetNodeQuotas(context.Context, api.GetNodeQuotasRequestObject) (api.GetNodeQuotasResponseObject, error) {
	return api.GetNodeQuotas200JSONResponse{Harnesses: []api.HarnessQuota{}, FetchedAt: time.Now().UTC()}, nil
}

func (s *stubTransportServer) UpdateForgeConfig(context.Context, api.UpdateForgeConfigRequestObject) (api.UpdateForgeConfigResponseObject, error) {
	return api.UpdateForgeConfig200JSONResponse{Providers: []api.ForgeProviderStatus{}, CheckedAt: time.Now().UTC()}, nil
}

func (s *stubTransportServer) LoginForgeHost(context.Context, api.LoginForgeHostRequestObject) (api.LoginForgeHostResponseObject, error) {
	return api.LoginForgeHost200JSONResponse{Providers: []api.ForgeProviderStatus{}, CheckedAt: time.Now().UTC()}, nil
}

func (s *stubTransportServer) LogoutForgeHost(context.Context, api.LogoutForgeHostRequestObject) (api.LogoutForgeHostResponseObject, error) {
	return api.LogoutForgeHost200JSONResponse{Providers: []api.ForgeProviderStatus{}, CheckedAt: time.Now().UTC()}, nil
}

func (s *stubTransportServer) RefreshSessionChangeRequests(context.Context, api.RefreshSessionChangeRequestsRequestObject) (api.RefreshSessionChangeRequestsResponseObject, error) {
	return api.RefreshSessionChangeRequests200JSONResponse{ChangeRequests: []api.ChangeRequest{}}, nil
}

func (s *stubTransportServer) SetSessionChangeRequestLink(context.Context, api.SetSessionChangeRequestLinkRequestObject) (api.SetSessionChangeRequestLinkResponseObject, error) {
	return api.SetSessionChangeRequestLink200JSONResponse{ChangeRequests: []api.ChangeRequest{}}, nil
}

func (s *stubTransportServer) ListHarnessCommands(context.Context, api.ListHarnessCommandsRequestObject) (api.ListHarnessCommandsResponseObject, error) {
	return api.ListHarnessCommands200JSONResponse{Harness: "pi", Commands: []api.HarnessCommandItem{}}, nil
}

func (s *stubTransportServer) SearchProjectFiles(context.Context, api.SearchProjectFilesRequestObject) (api.SearchProjectFilesResponseObject, error) {
	return api.SearchProjectFiles200JSONResponse{Files: []api.ProjectFileMatch{}, Truncated: false}, nil
}

func (s *stubTransportServer) SearchSessionFiles(context.Context, api.SearchSessionFilesRequestObject) (api.SearchSessionFilesResponseObject, error) {
	return api.SearchSessionFiles200JSONResponse{Files: []api.ProjectFileMatch{}, Truncated: false}, nil
}

func (s *stubTransportServer) ResolveSessionFile(_ context.Context, req api.ResolveSessionFileRequestObject) (api.ResolveSessionFileResponseObject, error) {
	return api.ResolveSessionFile200JSONResponse{
		Path:       req.Params.Path,
		Candidates: []api.ResolvedFileCandidate{},
	}, nil
}

func (s *stubTransportServer) GetCreationReceipt(context.Context, api.GetCreationReceiptRequestObject) (api.GetCreationReceiptResponseObject, error) {
	return api.GetCreationReceipt200JSONResponse{SessionId: "s-1"}, nil
}

func (s *stubTransportServer) ListSessions(context.Context, api.ListSessionsRequestObject) (api.ListSessionsResponseObject, error) {
	return api.ListSessions200JSONResponse{Sessions: []api.SessionSummary{}}, nil
}

func (s *stubTransportServer) GetSessionSchedules(_ context.Context, req api.GetSessionSchedulesRequestObject) (api.GetSessionSchedulesResponseObject, error) {
	return api.GetSessionSchedules200JSONResponse{
		NodeId: req.NodeId, NodeEpoch: "epoch-1", SessionId: req.Id,
	}, nil
}

func (s *stubTransportServer) GetSessionDetail(_ context.Context, req api.GetSessionDetailRequestObject) (api.GetSessionDetailResponseObject, error) {
	return api.GetSessionDetail200JSONResponse{
		NodeId:         req.NodeId,
		NodeEpoch:      "epoch-1",
		Session:        api.Session{Id: req.Id},
		Projects:       []api.ProjectRef{},
		PendingDialogs: []api.Dialog{},
	}, nil
}

func (s *stubTransportServer) ReadSessionMessages(_ context.Context, req api.ReadSessionMessagesRequestObject) (api.ReadSessionMessagesResponseObject, error) {
	return api.ReadSessionMessages200JSONResponse{
		SessionId: req.Id,
		NodeEpoch: "epoch-1",
		Messages:  []api.SessionDialogueEntry{},
	}, nil
}

func (s *stubTransportServer) GetSessionToolCallDetails(_ context.Context, req api.GetSessionToolCallDetailsRequestObject) (api.GetSessionToolCallDetailsResponseObject, error) {
	return api.GetSessionToolCallDetails200JSONResponse{
		ToolCallId: req.Params.ToolCallId,
	}, nil
}

func (s *stubTransportServer) CreateSession(context.Context, api.CreateSessionRequestObject) (api.CreateSessionResponseObject, error) {
	return api.CreateSession201JSONResponse{CommandId: "cmd-1", Created: true}, nil
}

func (s *stubTransportServer) DeleteSession(context.Context, api.DeleteSessionRequestObject) (api.DeleteSessionResponseObject, error) {
	return api.DeleteSession200JSONResponse{SessionId: "s-1", Deleted: true}, nil
}

func (s *stubTransportServer) PatchSession(context.Context, api.PatchSessionRequestObject) (api.PatchSessionResponseObject, error) {
	return api.PatchSession200JSONResponse{}, nil
}

func (s *stubTransportServer) RegenerateSessionTitle(_ context.Context, req api.RegenerateSessionTitleRequestObject) (api.RegenerateSessionTitleResponseObject, error) {
	return api.RegenerateSessionTitle200JSONResponse{Id: req.Id, Title: "Regenerated title"}, nil
}

func (s *stubTransportServer) RespondDialog(context.Context, api.RespondDialogRequestObject) (api.RespondDialogResponseObject, error) {
	return api.RespondDialog200JSONResponse{}, nil
}

func (s *stubTransportServer) GetLocalDiff(context.Context, api.GetLocalDiffRequestObject) (api.GetLocalDiffResponseObject, error) {
	return api.GetLocalDiff200JSONResponse{Files: []api.DiffFile{}}, nil
}

func (s *stubTransportServer) ReadSessionFile(context.Context, api.ReadSessionFileRequestObject) (api.ReadSessionFileResponseObject, error) {
	return api.ReadSessionFile200JSONResponse{}, nil
}

func (s *stubTransportServer) ListSecretFiles(context.Context, api.ListSecretFilesRequestObject) (api.ListSecretFilesResponseObject, error) {
	return api.ListSecretFiles200JSONResponse{Items: []api.SecretFile{}}, nil
}

func (s *stubTransportServer) SubmitInput(ctx context.Context, req api.SubmitInputRequestObject) (api.SubmitInputResponseObject, error) {
	if s.inputHandler != nil {
		return s.inputHandler(ctx, req)
	}
	return api.SubmitInput200JSONResponse{
		CommandId: req.Params.IdempotencyKey,
		Mode:      req.Body.Mode,
		Accepted:  true,
		Replayed:  false,
	}, nil
}

func (s *stubTransportServer) SteerSession(ctx context.Context, req api.SteerSessionRequestObject) (api.SteerSessionResponseObject, error) {
	if s.steerHandler != nil {
		return s.steerHandler(ctx, req)
	}
	return api.SteerSession200JSONResponse{
		CommandId: req.Params.IdempotencyKey,
		Mode:      api.InputModeSteer,
		Accepted:  true,
		Replayed:  false,
	}, nil
}

func (s *stubTransportServer) GetInputReceipt(context.Context, api.GetInputReceiptRequestObject) (api.GetInputReceiptResponseObject, error) {
	return api.GetInputReceipt200JSONResponse{
		SessionId:         "s-1",
		DeliveryAttemptId: "att-1",
		DeliveryState:     api.DeliveryStateDelivered,
	}, nil
}

func (s *stubTransportServer) DetachProject(context.Context, api.DetachProjectRequestObject) (api.DetachProjectResponseObject, error) {
	return api.DetachProject200JSONResponse{}, nil
}

func (s *stubTransportServer) AttachProject(context.Context, api.AttachProjectRequestObject) (api.AttachProjectResponseObject, error) {
	return api.AttachProject200JSONResponse{}, nil
}

func (s *stubTransportServer) ResumeQueue(context.Context, api.ResumeQueueRequestObject) (api.ResumeQueueResponseObject, error) {
	return api.ResumeQueue200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) ResumeQueueGuarded(ctx context.Context, req api.ResumeQueueGuardedRequestObject) (api.ResumeQueueGuardedResponseObject, error) {
	if s.resumeGuardedHandler != nil {
		return s.resumeGuardedHandler(ctx, req)
	}
	return api.ResumeQueueGuarded200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) DeleteQueuedMessage(context.Context, api.DeleteQueuedMessageRequestObject) (api.DeleteQueuedMessageResponseObject, error) {
	return api.DeleteQueuedMessage200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) UpdateQueuedMessage(context.Context, api.UpdateQueuedMessageRequestObject) (api.UpdateQueuedMessageResponseObject, error) {
	return api.UpdateQueuedMessage200JSONResponse{}, nil
}

func (s *stubTransportServer) DeleteQueuedMessageVersion(ctx context.Context, req api.DeleteQueuedMessageVersionRequestObject) (api.DeleteQueuedMessageVersionResponseObject, error) {
	if s.deleteQueueVerHandler != nil {
		return s.deleteQueueVerHandler(ctx, req)
	}
	return api.DeleteQueuedMessageVersion200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) UpdateQueuedMessageVersion(ctx context.Context, req api.UpdateQueuedMessageVersionRequestObject) (api.UpdateQueuedMessageVersionResponseObject, error) {
	if s.updateQueueVerHandler != nil {
		return s.updateQueueVerHandler(ctx, req)
	}
	return api.UpdateQueuedMessageVersion200JSONResponse{}, nil
}

func (s *stubTransportServer) StopSession(context.Context, api.StopSessionRequestObject) (api.StopSessionResponseObject, error) {
	return api.StopSession200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) RestartSession(context.Context, api.RestartSessionRequestObject) (api.RestartSessionResponseObject, error) {
	return api.RestartSession200JSONResponse{Ok: true}, nil
}

func (s *stubTransportServer) HandoffSession(context.Context, api.HandoffSessionRequestObject) (api.HandoffSessionResponseObject, error) {
	return api.HandoffSession200JSONResponse{
		Strategy:       api.HandoffStrategyFull,
		TranscriptPath: "handoffs/h1-transcript.md",
	}, nil
}

func (s *stubTransportServer) ForkSession(context.Context, api.ForkSessionRequestObject) (api.ForkSessionResponseObject, error) {
	return api.ForkSession201JSONResponse{
		Strategy: api.ForkStrategyNative,
	}, nil
}

func (s *stubTransportServer) UploadSessionFile(context.Context, api.UploadSessionFileRequestObject) (api.UploadSessionFileResponseObject, error) {
	return api.UploadSessionFile201JSONResponse{}, nil
}

func (s *stubTransportServer) GetSessionUpload(context.Context, api.GetSessionUploadRequestObject) (api.GetSessionUploadResponseObject, error) {
	return api.GetSessionUpload200JSONResponse{}, nil
}

func (s *stubTransportServer) PutSessionUpload(context.Context, api.PutSessionUploadRequestObject) (api.PutSessionUploadResponseObject, error) {
	return api.PutSessionUpload200JSONResponse{}, nil
}

func (s *stubTransportServer) InspectWorkspace(context.Context, api.InspectWorkspaceRequestObject) (api.InspectWorkspaceResponseObject, error) {
	return api.InspectWorkspace200JSONResponse{Projects: []api.WorkspaceProjectStatus{}}, nil
}

func TestAddressedCommandRoutes(t *testing.T) {
	const key = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	const attachment = "0195a3b0-7c1e-7001-9abc-def012345678"
	address := "/api/nodes/work/commands/epoch-1/" + key
	handler := api.HandlerFromMux(api.NewStrictHandler(&stubTransportServer{}, nil), chi.NewRouter())

	var file bytes.Buffer
	form := multipart.NewWriter(&file)
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, contentType, operation, state string
		body                                        []byte
		replayed                                    bool
	}{
		{http.MethodPost, address, "application/json", "create_session", "applied", []byte(`{"operation":"create_session","body":{"harness":"codex"}}`), false},
		{http.MethodGet, address, "", "create_session", "applied", nil, true},
		{http.MethodPut, address + "/uploads/session-1/" + attachment, form.FormDataContentType(), "upload_attachment", "accepted", file.Bytes(), false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		var receipt api.CommandIntakeReceipt
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &receipt) != nil {
			t.Fatalf("%s %s returned %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if receipt.NodeId != "work" || receipt.NodeEpoch != "epoch-1" || receipt.CommandId.String() != key ||
			receipt.Operation != tc.operation || string(receipt.State) != tc.state || receipt.Replayed != tc.replayed {
			t.Fatalf("%s %s returned %+v", tc.method, tc.path, receipt)
		}
		if tc.method == http.MethodPut && (receipt.SessionId == nil || *receipt.SessionId != "session-1" ||
			receipt.ResultId == nil || *receipt.ResultId != attachment) {
			t.Fatalf("upload target was not carried into the receipt: %+v", receipt)
		}
	}
}

func TestTransportStrictServerErrorSemantics(t *testing.T) {
	srv := &stubTransportServer{
		inputHandler: func(_ context.Context, req api.SubmitInputRequestObject) (api.SubmitInputResponseObject, error) {
			switch req.NodeId {
			case "offline-mac":
				return api.SubmitInput503JSONResponse{
					Code:    api.ErrorCodeNodeOffline,
					Message: "node offline before forwarding",
				}, nil
			case "dropped-mac":
				return api.SubmitInput502JSONResponse{
					Code:    api.ErrorCodePeerOutcomeUncertain,
					Message: "tunnel dropped after forwarding",
				}, nil
			case "conflict-mac":
				return api.SubmitInput409JSONResponse{
					Code:    api.ErrorCodeConflict,
					Message: "idempotency key reused with different body_hash",
				}, nil
			default:
				return api.SubmitInput200JSONResponse{
					CommandId: req.Params.IdempotencyKey,
					Mode:      req.Body.Mode,
					Accepted:  true,
				}, nil
			}
		},
	}

	router := chi.NewRouter()
	handler := api.HandlerFromMux(api.NewStrictHandler(srv, nil), router)

	cases := []struct {
		name       string
		nodeID     string
		wantStatus int
		wantCode   api.ErrorCode
	}{
		{name: "ok", nodeID: "local", wantStatus: http.StatusOK},
		{name: "503 node_offline", nodeID: "offline-mac", wantStatus: http.StatusServiceUnavailable, wantCode: api.ErrorCodeNodeOffline},
		{name: "502 peer_outcome_uncertain", nodeID: "dropped-mac", wantStatus: http.StatusBadGateway, wantCode: api.ErrorCodePeerOutcomeUncertain},
		{name: "409 conflict", nodeID: "conflict-mac", wantStatus: http.StatusConflict, wantCode: api.ErrorCodeConflict},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"mode":"send","text":"ping"}`)
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+tc.nodeID+"/sessions/s-1/input", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "cmd-uuid-1")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status mismatch: got %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				var errResp api.ErrorResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("decode error response: %v", err)
				}
				if errResp.Code != tc.wantCode {
					t.Fatalf("error code mismatch: got %q, want %q", errResp.Code, tc.wantCode)
				}
			}
		})
	}
}

func TestQueuedMessageVersionRoutes(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	srv := &stubTransportServer{
		updateQueueVerHandler: func(_ context.Context, req api.UpdateQueuedMessageVersionRequestObject) (api.UpdateQueuedMessageVersionResponseObject, error) {
			switch {
			case req.Version < 1:
				return api.UpdateQueuedMessageVersion400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "invalid version"}, nil
			case req.Version == 1:
				return api.UpdateQueuedMessageVersion409JSONResponse{Code: api.ErrorCodeConflict, Message: "stale version"}, nil
			default:
				return api.UpdateQueuedMessageVersion200JSONResponse{
					Id: req.MsgId, SessionId: req.Id, Position: 1, IntakeCommandId: "cmd-1",
					Version: req.Version + 1, Text: req.Body.Text, State: api.QueuedMessageStateQueued,
					CreatedAt: now, UpdatedAt: now,
				}, nil
			}
		},
		deleteQueueVerHandler: func(_ context.Context, req api.DeleteQueuedMessageVersionRequestObject) (api.DeleteQueuedMessageVersionResponseObject, error) {
			switch {
			case req.MsgId == "missing":
				return api.DeleteQueuedMessageVersion404JSONResponse{Code: api.ErrorCodeNotFound, Message: "not found"}, nil
			case req.Version == 1:
				return api.DeleteQueuedMessageVersion409JSONResponse{Code: api.ErrorCodeConflict, Message: "stale version"}, nil
			default:
				return api.DeleteQueuedMessageVersion200JSONResponse{Ok: true}, nil
			}
		},
	}

	handler := api.HandlerFromMux(api.NewStrictHandler(srv, nil), chi.NewRouter())

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
		wantCode   api.ErrorCode
		checkOK    func(t *testing.T, body []byte)
	}{
		{
			name: "patch ok", method: http.MethodPatch,
			path: "/api/nodes/local/sessions/s-1/queue/m-1/versions/2", body: `{"text":"edited"}`,
			wantStatus: http.StatusOK,
			checkOK: func(t *testing.T, body []byte) {
				var msg api.QueuedMessage
				if err := json.Unmarshal(body, &msg); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if msg.Id != "m-1" || msg.SessionId != "s-1" || msg.Version != 3 || msg.Text != "edited" {
					t.Fatalf("unexpected updated queued message: %+v", msg)
				}
			},
		},
		{
			name: "patch conflict", method: http.MethodPatch,
			path: "/api/nodes/local/sessions/s-1/queue/m-1/versions/1", body: `{"text":"stale"}`,
			wantStatus: http.StatusConflict, wantCode: api.ErrorCodeConflict,
		},
		{
			name: "patch bad version", method: http.MethodPatch,
			path: "/api/nodes/local/sessions/s-1/queue/m-1/versions/0", body: `{"text":"bad"}`,
			wantStatus: http.StatusBadRequest, wantCode: api.ErrorCodeBadRequest,
		},
		{
			name: "delete ok", method: http.MethodDelete,
			path: "/api/nodes/local/sessions/s-1/queue/m-1/versions/3", wantStatus: http.StatusOK,
			checkOK: func(t *testing.T, body []byte) {
				var ack api.AckResponse
				if err := json.Unmarshal(body, &ack); err != nil {
					t.Fatalf("decode ack: %v", err)
				}
				if !ack.Ok {
					t.Fatal("ack.Ok = false, want true")
				}
			},
		},
		{
			name: "delete conflict", method: http.MethodDelete,
			path:       "/api/nodes/local/sessions/s-1/queue/m-1/versions/1",
			wantStatus: http.StatusConflict, wantCode: api.ErrorCodeConflict,
		},
		{
			name: "delete not found", method: http.MethodDelete,
			path:       "/api/nodes/local/sessions/s-1/queue/missing/versions/2",
			wantStatus: http.StatusNotFound, wantCode: api.ErrorCodeNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bodyReader *bytes.Reader
			if tc.body != "" {
				bodyReader = bytes.NewReader([]byte(tc.body))
			} else {
				bodyReader = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(tc.method, tc.path, bodyReader)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				var errResp api.ErrorResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("decode error response: %v", err)
				}
				if errResp.Code != tc.wantCode {
					t.Fatalf("error code = %q, want %q", errResp.Code, tc.wantCode)
				}
			}
			if tc.checkOK != nil {
				tc.checkOK(t, rec.Body.Bytes())
			}
		})
	}
}

func TestSteerSessionRouteContract(t *testing.T) {
	srv := &stubTransportServer{
		steerHandler: func(_ context.Context, req api.SteerSessionRequestObject) (api.SteerSessionResponseObject, error) {
			switch req.NodeId {
			case "offline":
				return api.SteerSession503JSONResponse{Code: api.ErrorCodeNodeOffline, Message: "offline"}, nil
			case "uncertain":
				return api.SteerSession502JSONResponse{Code: api.ErrorCodePeerOutcomeUncertain, Message: "uncertain"}, nil
			case "conflict":
				return api.SteerSession409JSONResponse{Code: api.ErrorCodeConflict, Message: "turn mismatch"}, nil
			case "forbidden":
				return api.SteerSession403JSONResponse{Code: api.ErrorCodeForbidden, Message: "forbidden"}, nil
			case "missing":
				return api.SteerSession404JSONResponse{Code: api.ErrorCodeNotFound, Message: "not found"}, nil
			default:
				if req.Body == nil || req.Body.ExpectedTurnId == "" {
					return api.SteerSession400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "expectedTurnId required"}, nil
				}
				attID := "att-steer-1"
				state := api.DeliveryStateDelivered
				return api.SteerSession200JSONResponse{
					CommandId:         req.Params.IdempotencyKey,
					Mode:              api.InputModeSteer,
					Accepted:          true,
					Replayed:          false,
					DeliveryAttemptId: &attID,
					DeliveryState:     &state,
				}, nil
			}
		},
	}

	handler := api.HandlerFromMux(api.NewStrictHandler(srv, nil), chi.NewRouter())

	cases := []struct {
		name       string
		nodeID     string
		body       string
		wantStatus int
		wantCode   api.ErrorCode
	}{
		{"direct text ok", "local", `{"expectedTurnId":"turn-1","text":"adjust"}`, http.StatusOK, ""},
		{"queuedMessage ok", "local", `{"expectedTurnId":"turn-1","queuedMessage":{"id":"m-1","version":2}}`, http.StatusOK, ""},
		{"missing expectedTurnId", "local", `{"text":"adjust"}`, http.StatusBadRequest, api.ErrorCodeBadRequest},
		{"conflict", "conflict", `{"expectedTurnId":"turn-stale","text":"adjust"}`, http.StatusConflict, api.ErrorCodeConflict},
		{"forbidden", "forbidden", `{"expectedTurnId":"turn-1","text":"adjust"}`, http.StatusForbidden, api.ErrorCodeForbidden},
		{"not found", "missing", `{"expectedTurnId":"turn-1","queuedMessage":{"id":"m-1","version":1}}`, http.StatusNotFound, api.ErrorCodeNotFound},
		{"peer uncertain", "uncertain", `{"expectedTurnId":"turn-1","text":"adjust"}`, http.StatusBadGateway, api.ErrorCodePeerOutcomeUncertain},
		{"node offline", "offline", `{"expectedTurnId":"turn-1","text":"adjust"}`, http.StatusServiceUnavailable, api.ErrorCodeNodeOffline},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+tc.nodeID+"/sessions/s-1/steer", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "cmd-steer-1")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				var errResp api.ErrorResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("decode error: %v", err)
				}
				if errResp.Code != tc.wantCode {
					t.Fatalf("code = %q, want %q", errResp.Code, tc.wantCode)
				}
				return
			}
			var resp api.SubmitInputResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.CommandId != "cmd-steer-1" || resp.Mode != api.InputModeSteer || !resp.Accepted {
				t.Fatalf("unexpected steer response: %+v", resp)
			}
		})
	}
}

func TestResumeQueueGuardedRouteContract(t *testing.T) {
	srv := &stubTransportServer{
		resumeGuardedHandler: func(_ context.Context, req api.ResumeQueueGuardedRequestObject) (api.ResumeQueueGuardedResponseObject, error) {
			switch req.NodeId {
			case "offline":
				return api.ResumeQueueGuarded503JSONResponse{Code: api.ErrorCodeNodeOffline, Message: "offline"}, nil
			case "uncertain":
				return api.ResumeQueueGuarded502JSONResponse{Code: api.ErrorCodePeerOutcomeUncertain, Message: "uncertain"}, nil
			case "missing":
				return api.ResumeQueueGuarded404JSONResponse{Code: api.ErrorCodeNotFound, Message: "not found"}, nil
			case "stale":
				return api.ResumeQueueGuarded409JSONResponse{Code: api.ErrorCodeConflict, Message: "stale cursor"}, nil
			case "restart":
				return api.ResumeQueueGuarded409JSONResponse{
					Code:    api.ErrorCodeConflict,
					Message: "restart required",
					Details: map[string]any{"reason": "restart_required"},
				}, nil
			default:
				if req.Body == nil || req.Body.NodeEpoch == "" || req.Body.Seq < 1 {
					return api.ResumeQueueGuarded400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "nodeEpoch and seq are required"}, nil
				}
				return api.ResumeQueueGuarded200JSONResponse{Ok: true}, nil
			}
		},
	}

	handler := api.HandlerFromMux(api.NewStrictHandler(srv, nil), chi.NewRouter())

	cases := []struct {
		name       string
		nodeID     string
		body       string
		wantStatus int
		wantCode   api.ErrorCode
		wantReason string
	}{
		{"ok", "local", `{"nodeEpoch":"ep-1","seq":5}`, http.StatusOK, "", ""},
		{"missing fields", "local", `{}`, http.StatusBadRequest, api.ErrorCodeBadRequest, ""},
		{"not found", "missing", `{"nodeEpoch":"ep-1","seq":5}`, http.StatusNotFound, api.ErrorCodeNotFound, ""},
		{"stale conflict", "stale", `{"nodeEpoch":"ep-1","seq":4}`, http.StatusConflict, api.ErrorCodeConflict, ""},
		{"restart_required conflict", "restart", `{"nodeEpoch":"ep-1","seq":5}`, http.StatusConflict, api.ErrorCodeConflict, "restart_required"},
		{"peer uncertain", "uncertain", `{"nodeEpoch":"ep-1","seq":5}`, http.StatusBadGateway, api.ErrorCodePeerOutcomeUncertain, ""},
		{"node offline", "offline", `{"nodeEpoch":"ep-1","seq":5}`, http.StatusServiceUnavailable, api.ErrorCodeNodeOffline, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+tc.nodeID+"/sessions/s-1/queue/resume-guarded", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				var errResp api.ErrorResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("decode error: %v", err)
				}
				if errResp.Code != tc.wantCode {
					t.Fatalf("code = %q, want %q", errResp.Code, tc.wantCode)
				}
				if tc.wantReason != "" && errResp.Details["reason"] != tc.wantReason {
					t.Fatalf("details.reason = %v, want %q", errResp.Details["reason"], tc.wantReason)
				}
				return
			}
			var ack api.AckResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil || !ack.Ok {
				t.Fatalf("unexpected ack response: %+v (%v)", ack, err)
			}
		})
	}
}

func TestStreamEventDiscriminatedUnionRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	makePayload := func(t *testing.T, fn func(*api.StreamEventPayload) error) api.StreamEventPayload {
		t.Helper()
		var p api.StreamEventPayload
		if err := fn(&p); err != nil {
			t.Fatalf("build payload: %v", err)
		}
		return p
	}

	variants := []struct {
		kind    string
		payload api.StreamEventPayload
	}{
		{
			kind: "message",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromMessageEventPayload(api.MessageEventPayload{
					Role: api.MessageEventPayloadRoleUser,
					Text: "hello",
				})
			}),
		},
		{
			kind: "thinking",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromThinkingEventPayload(api.ThinkingEventPayload{Text: "plan"})
			}),
		},
		{
			kind: "tool_call",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromToolCallEventPayload(api.ToolCallEventPayload{
					ToolCallId: "tc-1",
					Name:       "bash",
					Status:     api.ToolCallStatusCompleted,
				})
			}),
		},
		{
			kind: "turn",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromTurnEventPayload(api.TurnEventPayload{Status: api.TurnStatusCompleted})
			}),
		},
		{
			kind: "stream",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromStreamLifecycleEventPayload(api.StreamLifecycleEventPayload{
					Stream: api.Stream{
						Id: "sub-1", SessionId: "s-1", Role: api.StreamRoleSubagent,
						Title: "helper", Harness: "codex", Status: api.StreamStatusRunning, StartedAt: now,
					},
				})
			}),
		},
		{
			kind: "dialog",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromDialogEventPayload(api.DialogEventPayload{
					Dialog: api.Dialog{
						RequestId: "dlg-1", SessionId: "s-1", StreamId: "root",
						Kind: "confirm", SchemaJson: map[string]any{}, PayloadJson: map[string]any{},
						State: api.DialogStatePending, CreatedAt: now,
					},
				})
			}),
		},
		{
			kind: "queue",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromQueueEventPayload(api.QueueEventPayload{
					Action: api.QueueActionPaused, QueuePaused: true,
				})
			}),
		},
		{
			kind: "session",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromSessionEventPayload(api.SessionEventPayload{
					Action: api.SessionMutationActionUpdated,
				})
			}),
		},
		{
			kind: "plan",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromPlanEventPayload(api.PlanEventPayload{Entries: []api.PlanEntry{}})
			}),
		},
		{
			kind: "compaction",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromCompactionEventPayload(api.CompactionEventPayload{})
			}),
		},
		{
			kind: "context",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromContextEventPayload(api.ContextEventPayload{ContextUsed: 15, ContextLimit: 100})
			}),
		},
		{
			kind: "handoff",
			payload: makePayload(t, func(p *api.StreamEventPayload) error {
				return p.FromHandoffEventPayload(api.HandoffEventPayload{FromHarness: "codex", ToHarness: "pi", Strategy: "full"})
			}),
		},
	}

	for i, tc := range variants {
		ev := api.StreamEvent{
			Seq:       int64(i + 1),
			SessionId: "s-1",
			StreamId:  "root",
			CreatedAt: now,
			Payload:   tc.payload,
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.kind, err)
		}
		var decoded api.StreamEvent
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.kind, err)
		}
		gotKind, err := decoded.Payload.Discriminator()
		if err != nil {
			t.Fatalf("discriminator %s: %v", tc.kind, err)
		}
		if gotKind != tc.kind {
			t.Fatalf("discriminator mismatch: got %q, want %q", gotKind, tc.kind)
		}
		if _, err := decoded.Payload.ValueByDiscriminator(); err != nil {
			t.Fatalf("ValueByDiscriminator %s: %v", tc.kind, err)
		}
	}
}

func TestWSFramesDiscriminatedUnionRoundTrip(t *testing.T) {
	var c1, c2, c3 api.WSClientFrame
	if err := c1.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Cursors: map[string]api.NodeCursor{"local": {NodeEpoch: "ep-1", Seq: 10}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := c2.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		SubId: "sub-1", NodeId: "work-mac", SessionId: "s-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := c3.FromUnsubscribeSessionFrame(api.UnsubscribeSessionFrame{SubId: "sub-1"}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []struct {
		typ   string
		frame api.WSClientFrame
	}{
		{"subscribe.shell", c1},
		{"subscribe.session", c2},
		{"unsubscribe.session", c3},
	} {
		raw, err := json.Marshal(want.frame)
		if err != nil {
			t.Fatalf("marshal %s: %v", want.typ, err)
		}
		var out api.WSClientFrame
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("unmarshal %s: %v", want.typ, err)
		}
		got, err := out.Discriminator()
		if err != nil || got != want.typ {
			t.Fatalf("client frame discriminator: got %q (err=%v), want %q", got, err, want.typ)
		}
	}

	var s1, s2, s3, s4, s5, s6, s7, s8 api.WSServerFrame
	if err := s1.FromShellSnapshotFrame(api.ShellSnapshotFrame{
		NodeId: "local", NodeEpoch: "ep-1", Seq: 1, Items: []api.SessionSummary{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s2.FromShellDeltaFrame(api.ShellDeltaFrame{
		NodeId: "local", NodeEpoch: "ep-1", Seq: 2, Upserts: []api.SessionSummary{}, RemovedIds: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s3.FromNodeStatusFrame(api.NodeStatusFrame{
		NodeId: "work-mac", State: api.NodeStateOnline,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s4.FromSessionSnapshotFrame(api.SessionSnapshotFrame{
		SubId: "sub-1", NodeId: "local", SessionId: "s-1", NodeEpoch: "ep-1", Seq: 3,
		State: api.SessionSnapshotState{
			Streams: []api.Stream{}, Events: []api.StreamEvent{}, Queue: []api.QueuedMessage{},
			Dialogs: []api.Dialog{}, Projects: []api.ProjectRef{},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s5.FromSessionEventsFrame(api.SessionEventsFrame{
		SubId: "sub-1", NodeId: "local", SessionId: "s-1", NodeEpoch: "ep-1", Events: []api.StreamEvent{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s6.FromSessionResyncRequiredFrame(api.SessionResyncRequiredFrame{
		SubId: "sub-1", NodeId: "work-mac", SessionId: "s-1", Reason: api.ResyncReasonNodeReconnected,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s7.FromNodeUpdateFrame(api.NodeUpdateFrame{
		NodeId: "work-mac",
		Status: api.NodeUpdateStatus{
			Channel: api.UpdateChannelEdge,
			State:   api.UpdateStateAvailable,
			Current: api.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", Os: "darwin", Arch: "arm64"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s8.FromSessionTitleStateFrame(api.SessionTitleStateFrame{
		NodeId:     "work-mac",
		SessionId:  "s-1",
		Generating: true,
	}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []struct {
		typ   string
		frame api.WSServerFrame
	}{
		{"shell.snapshot", s1},
		{"shell.delta", s2},
		{"node.status", s3},
		{"node.update", s7},
		{"session.title_state", s8},
		{"session.snapshot", s4},
		{"session.events", s5},
		{"session.resync_required", s6},
	} {
		raw, err := json.Marshal(want.frame)
		if err != nil {
			t.Fatalf("marshal %s: %v", want.typ, err)
		}
		var out api.WSServerFrame
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("unmarshal %s: %v", want.typ, err)
		}
		got, err := out.Discriminator()
		if err != nil || got != want.typ {
			t.Fatalf("server frame discriminator: got %q (err=%v), want %q", got, err, want.typ)
		}
	}
}
