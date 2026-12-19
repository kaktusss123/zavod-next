package domain

import "context"

type agentAccess struct{}

// AgentContext is assigned by the server, never decoded from tool arguments.
func AgentContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, agentAccess{}, true)
}
func IsAgent(ctx context.Context) bool { return ctx.Value(agentAccess{}) == true }

// AnalysisTarget identifies the approved process and the existing conversation.
// It never contains provider credentials or the user's launch environment.
type AnalysisTarget struct {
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
	Pending   string `json:"pending,omitempty"`
	Plan      string `json:"plan"`
	Limit     int    `json:"limit"`
	Remaining int    `json:"remaining"`
	Revoked   bool   `json:"revoked"`
}

type AnalysisRun struct {
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	AttemptID string `json:"attemptId,omitempty"`
	TurnID    string `json:"turnId,omitempty"`
	Plan      string `json:"plan,omitempty"`
}

const MessageOriginScheduleAnalysis MessageOrigin = "schedule_analysis"
