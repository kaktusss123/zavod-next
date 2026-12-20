package domain

import "context"

type agentAccess struct{}
type legacyPeer struct{}
type legacySchedulePeer struct{}

// Older hubs cannot distinguish a notification from a turn with tools.
func WithoutScheduleWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacySchedulePeer{}, true)
}

func IsLegacySchedulePeer(ctx context.Context) bool { return ctx.Value(legacySchedulePeer{}) == true }

// WithoutPlaybooks marks requests from hubs that cannot represent the
// origin, isolation or consent of background work.
func WithoutPlaybooks(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyPeer{}, true)
}
func IsLegacyPeer(ctx context.Context) bool { return ctx.Value(legacyPeer{}) == true }

// AgentContext is assigned by the server, never decoded from tool arguments.
func AgentContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, agentAccess{}, true)
}
func IsAgent(ctx context.Context) bool { return ctx.Value(agentAccess{}) == true }

// AnalysisTarget identifies the approved process and the existing conversation.
// It never contains provider credentials or the user's launch environment.
type AnalysisTarget struct {
	Fresh         bool   `json:"fresh,omitempty"`
	ModelID       string `json:"modelId"`
	ThinkingLevel string `json:"thinkingLevel"`
	Endpoint      string `json:"endpoint"`
	Instruction   string `json:"instruction"`
	Identity      string `json:"identity"`
	HistoryID     string `json:"historyId"`
}

type AnalysisDriver interface {
	AnalysisTarget(Session) (AnalysisTarget, error)
}

type AnalysisGrant struct {
	Reserved  int    `json:"reserved,omitempty"`
	Created   int    `json:"created,omitempty"`
	Pending   string `json:"pending,omitempty"`
	Plan      string `json:"plan"`
	Limit     int    `json:"limit"`
	Remaining int    `json:"remaining"`
	Revoked   bool   `json:"revoked"`
}

type AnalysisRun struct {
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	DeliveryState string `json:"deliveryState,omitempty"`
	AttemptID     string `json:"attemptId,omitempty"`
	TurnID        string `json:"turnId,omitempty"`
	Plan          string `json:"plan,omitempty"`
}

const MessageOriginScheduleAnalysis MessageOrigin = "schedule_analysis"
