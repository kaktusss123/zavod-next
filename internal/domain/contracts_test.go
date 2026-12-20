package domain_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Compile-time smoke check for the store consumer (internal/store).
type stubStore struct{}

var (
	_ domain.Store         = (*stubStore)(nil)
	_ domain.AuthPeerStore = (*stubStore)(nil)
)

func (*stubStore) NodeMeta(context.Context) (domain.NodeMeta, error) { return domain.NodeMeta{}, nil }
func (*stubStore) CountActiveSessions(context.Context) (int, error)  { return 0, nil }

func (*stubStore) CreateSession(context.Context, domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	return domain.CreateSessionResult{}, nil
}
func (*stubStore) LookupCreateReplay(context.Context, string, string) (*domain.CreateSessionResult, error) {
	return nil, nil
}
func (*stubStore) LookupCreateReceipt(context.Context, string) (string, error) { return "", nil }
func (*stubStore) GetSession(context.Context, string) (domain.Session, error) {
	return domain.Session{}, nil
}
func (*stubStore) GetShellSession(context.Context, string, string) (domain.SessionSummary, error) {
	return domain.SessionSummary{}, nil
}
func (*stubStore) ListShellUpserts(context.Context, string, string) ([]domain.SessionSummary, error) {
	return nil, nil
}
func (*stubStore) ListShellSnapshot(context.Context) (domain.ShellSnapshot, error) {
	return domain.ShellSnapshot{}, nil
}
func (*stubStore) PatchSession(context.Context, domain.PatchSessionCmd) (domain.Session, domain.StreamEvent, error) {
	return domain.Session{}, domain.StreamEvent{}, nil
}
func (*stubStore) UpdateSessionRuntime(context.Context, string, domain.SessionStatus, *string) (domain.Session, domain.StreamEvent, error) {
	return domain.Session{}, domain.StreamEvent{}, nil
}
func (*stubStore) DeleteSession(context.Context, string) (domain.DeleteResult, error) {
	return domain.DeleteResult{}, nil
}
func (*stubStore) ReserveLaunch(context.Context, string) (domain.LaunchReservation, error) {
	return domain.LaunchReservation{}, nil
}
func (*stubStore) RecordRuntimeLease(context.Context, domain.LaunchReservation, domain.RuntimeLease) (bool, error) {
	return true, nil
}
func (*stubStore) RevokeLaunch(context.Context, string, []string, bool) ([]domain.StreamEvent, error) {
	return nil, nil
}
func (*stubStore) FinalizeRuntime(context.Context, domain.RuntimeFinalization) ([]domain.StreamEvent, error) {
	return nil, nil
}
func (*stubStore) CompleteRootTurn(context.Context, string, domain.NewStreamEvent, domain.SessionStatus, bool) (domain.Session, []domain.StreamEvent, error) {
	return domain.Session{}, nil, nil
}
func (*stubStore) ClearRuntimeLease(context.Context, string, int64) error { return nil }
func (*stubStore) ListStaleLeases(context.Context) ([]domain.RuntimeLease, error) {
	return nil, nil
}
func (*stubStore) LookupInputReplay(context.Context, domain.SubmitInputCmd, string) (*domain.SubmitInputResult, error) {
	return nil, nil
}
func (*stubStore) LookupInputReceipt(context.Context, string, string) (domain.InputReceipt, error) {
	return domain.InputReceipt{}, nil
}
func (*stubStore) BeginDirectInput(context.Context, domain.BeginDirectInputReq) (domain.DirectInputLease, error) {
	return domain.DirectInputLease{}, nil
}
func (*stubStore) FinishDelivery(context.Context, string, domain.DeliveryState, string) ([]domain.StreamEvent, error) {
	return nil, nil
}
func (*stubStore) MarkInflightUncertain(context.Context) (int64, error) { return 0, nil }
func (*stubStore) EnqueueMessage(context.Context, domain.EnqueueCmd) (domain.QueuedMessage, *domain.CommandReceipt, *domain.StreamEvent, error) {
	return domain.QueuedMessage{}, nil, nil, nil
}
func (*stubStore) GetQueuedMessage(context.Context, string, string) (domain.QueuedMessage, error) {
	return domain.QueuedMessage{}, nil
}
func (*stubStore) UpdateQueuedMessage(context.Context, string, string, string) (domain.QueuedMessage, domain.StreamEvent, error) {
	return domain.QueuedMessage{}, domain.StreamEvent{}, nil
}
func (*stubStore) UpdateQueuedMessageVersion(context.Context, string, string, int64, string) (domain.QueuedMessage, domain.StreamEvent, error) {
	return domain.QueuedMessage{}, domain.StreamEvent{}, nil
}
func (*stubStore) DeleteQueuedMessage(context.Context, string, string) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) DeleteQueuedMessageVersion(context.Context, string, string, int64) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) SetQueuePaused(context.Context, string, bool) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) ResumeQueueGuarded(context.Context, domain.ResumeQueueGuardedCmd) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) ClaimNextQueuedForDispatch(context.Context, string) (*domain.QueuedDispatchLease, error) {
	return nil, nil
}
func (*stubStore) OpenDialog(context.Context, domain.Dialog) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) BeginDialogAnswer(context.Context, domain.BeginDialogAnswerReq) (domain.DialogAnswerLease, error) {
	return domain.DialogAnswerLease{}, nil
}
func (*stubStore) FinishDialogAnswer(context.Context, domain.DialogAnswerLease, domain.DialogState, string) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) CancelDialog(context.Context, string) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) UpsertStream(context.Context, domain.Stream) (*domain.StreamEvent, error) {
	return nil, nil
}
func (*stubStore) AppendEvents(context.Context, string, []domain.NewStreamEvent) ([]domain.StreamEvent, error) {
	return nil, nil
}
func (*stubStore) ReadSessionSnapshot(context.Context, string) (domain.SessionSnapshot, error) {
	return domain.SessionSnapshot{}, nil
}
func (*stubStore) ReadEventsAfter(context.Context, string, int64, int) ([]domain.StreamEvent, bool, error) {
	return nil, false, nil
}
func (*stubStore) AttachProject(context.Context, string, domain.ProjectRef, bool) (domain.ProjectRef, domain.StreamEvent, error) {
	return domain.ProjectRef{}, domain.StreamEvent{}, nil
}
func (*stubStore) DetachProject(context.Context, string, string, bool) (domain.StreamEvent, error) {
	return domain.StreamEvent{}, nil
}
func (*stubStore) ListProjects(context.Context, string) ([]domain.ProjectRef, error) { return nil, nil }
func (*stubStore) ListProjectPaths(context.Context) ([]string, error)                { return nil, nil }

func (*stubStore) CreatePeerInvite(context.Context, string, string, time.Time) (domain.PeerInvite, error) {
	return domain.PeerInvite{}, nil
}
func (*stubStore) VerifyPeerInvite(context.Context, string) error {
	return nil
}
func (*stubStore) ConsumePeerInvite(context.Context, string, domain.Peer) (domain.Peer, error) {
	return domain.Peer{}, nil
}
func (*stubStore) VerifyPeerCredential(context.Context, string) (*domain.Peer, error) {
	return nil, nil
}
func (*stubStore) TouchPeer(context.Context, string, time.Time) error { return nil }
func (*stubStore) ListPeers(context.Context) ([]domain.Peer, error)   { return nil, nil }
func (*stubStore) RevokePeer(context.Context, string) error           { return nil }
func (*stubStore) CreateAuthSession(context.Context, string, string) (domain.AuthSession, error) {
	return domain.AuthSession{}, nil
}
func (*stubStore) CreateAuthLink(context.Context, string, string, time.Duration) (domain.AuthSession, error) {
	return domain.AuthSession{}, nil
}
func (*stubStore) RedeemAuthLink(context.Context, string, string, string) (*domain.AuthSession, error) {
	return nil, nil
}
func (*stubStore) TouchAuthSession(context.Context, string, time.Time) (*domain.AuthSession, error) {
	return nil, nil
}
func (*stubStore) ListAuthSessions(context.Context) ([]domain.AuthSession, error) { return nil, nil }
func (*stubStore) AuthSessionActive(context.Context, string) (bool, error)        { return false, nil }
func (*stubStore) RevokeAuthSession(context.Context, string) error                { return nil }

// Compile-time smoke checks for engine, driver, and workspace ports.
type stubEngine struct{}
type stubDriver struct{}
type stubDriverSession struct{}
type stubWorkspace struct{}

var (
	_ domain.EngineService      = (*stubEngine)(nil)
	_ domain.HarnessDriver      = (*stubDriver)(nil)
	_ domain.DriverSession      = (*stubDriverSession)(nil)
	_ domain.WorkspaceInspector = (*stubWorkspace)(nil)
)

func (*stubEngine) NodeActivity(context.Context) (domain.NodeActivity, error) {
	return domain.NodeActivity{}, nil
}

func (*stubEngine) NodeInfo(context.Context) (domain.NodeInfo, error) { return domain.NodeInfo{}, nil }
func (*stubEngine) ListProjectPaths(context.Context) ([]string, error) {
	return nil, nil
}
func (*stubEngine) CreateSession(context.Context, domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	return domain.CreateSessionResult{}, nil
}
func (*stubEngine) LookupCreateReceipt(context.Context, string) (string, error) { return "", nil }
func (*stubEngine) PatchSession(context.Context, domain.PatchSessionCmd) (domain.Session, error) {
	return domain.Session{}, nil
}
func (*stubEngine) DeleteSession(context.Context, string) error { return nil }
func (*stubEngine) SubmitInput(context.Context, domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	return domain.SubmitInputResult{}, nil
}
func (*stubEngine) SteerSession(context.Context, domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	return domain.SubmitInputResult{}, nil
}
func (*stubEngine) LookupInputReceipt(context.Context, string, string) (domain.InputReceipt, error) {
	return domain.InputReceipt{}, nil
}
func (*stubEngine) UpdateQueuedMessage(context.Context, string, string, string) (domain.QueuedMessage, error) {
	return domain.QueuedMessage{}, nil
}
func (*stubEngine) UpdateQueuedMessageVersion(context.Context, string, string, int64, string) (domain.QueuedMessage, error) {
	return domain.QueuedMessage{}, nil
}
func (*stubEngine) DeleteQueuedMessage(context.Context, string, string) error { return nil }
func (*stubEngine) DeleteQueuedMessageVersion(context.Context, string, string, int64) error {
	return nil
}
func (*stubEngine) ResumeQueue(context.Context, string) error { return nil }
func (*stubEngine) ResumeQueueGuarded(context.Context, domain.ResumeQueueGuardedCmd) error {
	return nil
}
func (*stubEngine) RestartSession(context.Context, string) error { return nil }
func (*stubEngine) StopSession(context.Context, string) error    { return nil }
func (*stubEngine) RespondDialog(context.Context, domain.RespondDialogCmd) (domain.RespondDialogResult, error) {
	return domain.RespondDialogResult{}, nil
}
func (*stubEngine) AttachProject(context.Context, string, string) (domain.ProjectRef, error) {
	return domain.ProjectRef{}, nil
}
func (*stubEngine) DetachProject(context.Context, string, string) error { return nil }
func (*stubEngine) InspectWorkspace(context.Context, string) (domain.WorkspaceView, error) {
	return domain.WorkspaceView{}, nil
}
func (*stubEngine) LocalDiff(context.Context, string, domain.DiffOpts) (domain.WorkspaceDiff, error) {
	return domain.WorkspaceDiff{}, nil
}
func (*stubEngine) ReadFile(context.Context, string, string) (domain.FileContent, error) {
	return domain.FileContent{}, nil
}
func (*stubEngine) SaveUpload(context.Context, string, string, string, io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubEngine) PutUpload(context.Context, string, string, string, string, io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubEngine) GetUpload(context.Context, string, string) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) { return nil, nil }
func (*stubEngine) SubscribeSession(context.Context, string, string, int64) (domain.SessionSubscription, error) {
	return nil, nil
}

func (*stubDriver) Name() string { return "stub" }
func (*stubDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{}, nil
}
func (*stubDriver) Start(context.Context, domain.LaunchSpec, func(domain.RuntimeLease) error, domain.DriverEventSink) (domain.DriverSession, error) {
	return &stubDriverSession{}, nil
}

func (*stubDriverSession) PID() int                { return 0 }
func (*stubDriverSession) PGID() int               { return 0 }
func (*stubDriverSession) NativeSessionID() string { return "" }
func (*stubDriverSession) SendInput(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*stubDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*stubDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*stubDriverSession) StopTurn(context.Context) error { return nil }
func (*stubDriverSession) Close(context.Context) error    { return nil }

func (*stubWorkspace) EnsureSessionDir(string) (string, error) { return "", nil }
func (*stubWorkspace) SyncAgentManifest(string, []domain.ProjectRef, *domain.SessionTask) error {
	return nil
}
func (*stubWorkspace) CanonicalizeProject(string) (domain.ProjectRef, error) {
	return domain.ProjectRef{}, nil
}
func (*stubWorkspace) InspectWorkspace(context.Context, []domain.ProjectRef) (domain.WorkspaceView, error) {
	return domain.WorkspaceView{}, nil
}
func (*stubWorkspace) LocalDiff(context.Context, []domain.ProjectRef, domain.DiffOpts) (domain.WorkspaceDiff, error) {
	return domain.WorkspaceDiff{}, nil
}
func (*stubWorkspace) ReadAuthorizedFile(context.Context, string, []domain.ProjectRef, string) (domain.FileContent, error) {
	return domain.FileContent{}, nil
}
func (*stubWorkspace) SaveUpload(context.Context, string, string, string, io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubWorkspace) PutUpload(context.Context, string, string, string, string, io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubWorkspace) GetUpload(context.Context, string, string) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, nil
}
func (*stubWorkspace) ResolveUpload(context.Context, string, string, func(domain.AttachmentRef) (bool, error)) (domain.AttachmentRef, []byte, error) {
	return domain.AttachmentRef{}, nil, nil
}

func TestSentinelErrorsDistinct(t *testing.T) {
	errs := []error{
		domain.ErrBadRequest,
		domain.ErrUnauthorized,
		domain.ErrForbidden,
		domain.ErrNotFound,
		domain.ErrConflict,
		domain.ErrPayloadTooLarge,
		domain.ErrNodeOffline,
		domain.ErrPeerUncertain,
		domain.ErrLaunchSuperseded,
		domain.ErrQueuePaused,
		domain.ErrUnsupportedCapability,
		domain.ErrCloseFailed,
	}
	for i := range errs {
		for j := i + 1; j < len(errs); j++ {
			if errors.Is(errs[i], errs[j]) {
				t.Fatalf("sentinel errors %d and %d must be distinct", i, j)
			}
		}
	}
}

func TestStreamEventPayloadKindsRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	payloads := []struct {
		wantKind domain.StreamEventKind
		value    any
	}{
		{
			wantKind: domain.StreamEventKindMessage,
			value: domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "hello",
				DeliveryAttemptID: "att-1", DeliveryState: domain.DeliveryStateDispatching,
			},
		},
		{
			wantKind: domain.StreamEventKindThinking,
			value: domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: "reasoning...", Delta: true,
			},
		},
		{
			wantKind: domain.StreamEventKindToolCall,
			value: domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "bash",
				Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			},
		},
		{
			wantKind: domain.StreamEventKindTurn,
			value: domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
				Usage: &domain.TokenUsage{InputTokens: 10, OutputTokens: 20},
			},
		},
		{
			wantKind: domain.StreamEventKindStream,
			value: domain.StreamLifecycleEventPayload{
				Kind: domain.StreamEventKindStream,
				Stream: domain.Stream{
					ID: "sub-1", SessionID: "s-1", Role: domain.StreamRoleSubagent,
					Title: "Research", Harness: "codex", Status: domain.StreamStatusRunning, StartedAt: now,
				},
			},
		},
		{
			wantKind: domain.StreamEventKindDialog,
			value: domain.DialogEventPayload{
				Kind: domain.StreamEventKindDialog,
				Dialog: domain.Dialog{
					RequestID: "req-1", SessionID: "s-1", StreamID: "root",
					Kind: "confirm", SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
					State: domain.DialogStatePending, CreatedAt: now,
				},
			},
		},
		{
			wantKind: domain.StreamEventKindQueue,
			value: domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionPaused, QueuePaused: true,
			},
		},
		{
			wantKind: domain.StreamEventKindSession,
			value: domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationProjectDetached,
				ProjectName: "repo-a",
			},
		},
	}

	if len(payloads) != 8 {
		t.Fatalf("expected 8 StreamEvent payload variants, got %d", len(payloads))
	}

	for _, tc := range payloads {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.wantKind, err)
		}
		var env struct {
			Kind domain.StreamEventKind `json:"kind"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.wantKind, err)
		}
		if env.Kind != tc.wantKind {
			t.Fatalf("kind mismatch: got %q, want %q", env.Kind, tc.wantKind)
		}
	}
}

func (*stubStore) CanReplaceMissingNativeSession(context.Context, string, string) (bool, error) {
	return false, nil
}

func (*stubStore) RecordOpenedNativeSession(context.Context, string, domain.SessionStatus, string) (domain.Session, domain.StreamEvent, error) {
	return domain.Session{}, domain.StreamEvent{}, nil
}

func TestPickFreeProjectName(t *testing.T) {
	set := func(names ...string) map[string]struct{} {
		m := make(map[string]struct{}, len(names))
		for _, n := range names {
			m[n] = struct{}{}
		}
		return m
	}

	cases := []struct {
		name      string
		preferred string
		taken     map[string]struct{}
		reserved  map[string]struct{}
		want      string
	}{
		{name: "free preferred", preferred: "repo", want: "repo"},
		{name: "preferred taken", preferred: "repo", taken: set("repo"), want: "repo-2"},
		{name: "skip taken suffix", preferred: "repo", taken: set("repo", "repo-2"), want: "repo-3"},
		{name: "skip reserved batch suffix", preferred: "repo", taken: set("repo"), reserved: set("repo-2"), want: "repo-3"},
		{name: "reuse freed base name", preferred: "repo", taken: set("repo-2"), want: "repo"},
		{name: "reuse freed middle suffix", preferred: "repo", taken: set("repo", "repo-3"), want: "repo-2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := domain.PickFreeProjectName(tc.preferred, tc.taken, tc.reserved); got != tc.want {
				t.Fatalf("PickFreeProjectName(%q) = %q, want %q", tc.preferred, got, tc.want)
			}
		})
	}
}

func TestSteerSessionCmdValidateAndBodyHash(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	invalid := []struct {
		name string
		cmd  domain.SteerSessionCmd
	}{
		{"missing sessionId", domain.SteerSessionCmd{CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("hi")}},
		{"missing commandId", domain.SteerSessionCmd{SessionID: "s1", ExpectedTurnID: "t1", Text: strPtr("hi")}},
		{"missing expectedTurnId", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", Text: strPtr("hi")}},
		{"whitespace expectedTurnId", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: " t1 ", Text: strPtr("hi")}},
		{"neither text attachments nor queuedMessage", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1"}},
		{"empty attachments without text", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Attachments: []domain.AttachmentRef{}}},
		{"queuedMessage combined with text", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			Text: strPtr(""), QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
		}},
		{"queuedMessage combined with empty attachments", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			Attachments: []domain.AttachmentRef{}, QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
		}},
		{"queuedMessage missing id", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "", Version: 1},
		}},
		{"queuedMessage version zero", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 0},
		}},
		{"queuedMessage negative version", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: -2},
		}},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := tc.cmd.Validate(); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("Validate() = %v, want ErrBadRequest", err)
			}
		})
	}

	valid := []domain.SteerSessionCmd{
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("focus")},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Attachments: []domain.AttachmentRef{{ID: "att-1"}}},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("see"), Attachments: []domain.AttachmentRef{{ID: "att-1"}}},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1}},
	}
	for i, cmd := range valid {
		if err := cmd.Validate(); err != nil {
			t.Fatalf("valid[%d].Validate() = %v", i, err)
		}
	}

	hTextT1, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("focus"),
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	hTextT2, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t2", Text: strPtr("focus"),
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hTextT1 == hTextT2 {
		t.Fatal("body hash must bind expectedTurnId")
	}
	if domain.UsesLegacyInputBodyHash(hTextT1) || domain.IsInputV2BodyHash(hTextT1) {
		t.Fatalf("unexpected hash classification for %q", hTextT1)
	}

	hQueueV1, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	hQueueV2, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 2},
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hQueueV1 == hQueueV2 || hQueueV1 == hTextT1 {
		t.Fatal("queuedMessage hash must bind version and remain distinct from direct text hash")
	}

	hLegacyInput, err := (domain.SubmitInputCmd{
		SessionID: "s1", CommandID: "c1", Mode: domain.InputModeSteer, Text: "focus",
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hLegacyInput == hTextT1 {
		t.Fatal("steer endpoint body hash must remain distinct from /input body hash")
	}
}

func TestConflictReasonParsingAndError(t *testing.T) {
	valid := []struct {
		raw  string
		want domain.ConflictReason
	}{
		{"session_busy", domain.ConflictReasonSessionBusy},
		{"idempotency_key_conflict", domain.ConflictReasonIdempotencyKeyConflict},
		{"restart_required", domain.ConflictReasonRestartRequired},
		{"worktree_branch_busy", domain.ConflictReasonWorktreeBranchBusy},
		{"schedule_limit", domain.ConflictReasonScheduleLimit},
		{"playbook_limit", domain.ConflictReasonPlaybookLimit},
	}
	for _, tc := range valid {
		got, ok := domain.ParseConflictReason(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("ParseConflictReason(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}

	for _, raw := range []string{"", "unknown_reason", "steer_left_pending_restart_required", " restart_required "} {
		if got, ok := domain.ParseConflictReason(raw); ok || got != "" {
			t.Fatalf("ParseConflictReason(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}

	err := &domain.ConflictError{
		Reason:  domain.ConflictReasonRestartRequired,
		Message: "session process requires restart before accepting new input",
	}
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("ConflictError must match domain.ErrConflict")
	}
	if got := domain.ConflictReasonOf(err); got != domain.ConflictReasonRestartRequired {
		t.Fatalf("ConflictReasonOf = %q, want %q", got, domain.ConflictReasonRestartRequired)
	}
	if got := err.Error(); got != "conflict: session process requires restart before accepting new input" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestIsSafeUploadRelativePath(t *testing.T) {
	valid := []string{
		"uploads/att-1-report.json",
		"uploads/att-1-report.meta.json",
		"uploads/report.meta.json",
		"uploads/nested/report.meta.json",
	}
	for _, rel := range valid {
		if !domain.IsSafeUploadRelativePath(rel) {
			t.Errorf("IsSafeUploadRelativePath(%q) = false, want true", rel)
		}
	}

	invalid := []string{
		"",
		"uploads",
		"uploads/",
		"uploads/dir/",
		"other/report.json",
		"/uploads/report.json",
		"uploads/../secret.txt",
		"uploads/a/../b.txt",
		"uploads/file..meta.json",
		"uploads/./report.json",
		"uploads//report.json",
		`uploads\report.json`,
		"uploads/a\\b.json",
		"uploads/a\x00b.json",
	}
	for _, rel := range invalid {
		if domain.IsSafeUploadRelativePath(rel) {
			t.Errorf("IsSafeUploadRelativePath(%q) = true, want false", rel)
		}
	}
}
