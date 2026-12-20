package domain

import "time"

type Playbook struct {
	ID      string `json:"id,omitempty"`
	Version int    `json:"version,omitempty"`
	Name    string `json:"name"`
	Text    string `json:"text,omitempty"`
	RunPlan string `json:"runPlan,omitempty"`
}

type InboxRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}
type InboxItem struct {
	InboxRef
	Title string `json:"title"`
	Body  string `json:"body"`
}
type InboxCheck struct {
	CheckedAt   time.Time `json:"checkedAt"`
	Status      string    `json:"status"`
	Reason      string    `json:"reason,omitempty"`
	NewCount    int       `json:"newCount"`
	Duplicates  int       `json:"duplicates"`
	Updated     int       `json:"updated"`
	Unprocessed int       `json:"unprocessed"`
}

type Background struct {
	OwnerSessionID  string `json:"ownerSessionId"`
	RuleID          string `json:"ruleId"`
	ResultSeq       int64  `json:"resultSeq"`
	TurnID          string `json:"turnId"`
	ObjectID        string `json:"objectId"`
	ObjectVersion   string `json:"objectVersion"`
	PlaybookVersion int    `json:"playbookVersion"`
}

// Playback is private to the owner. Positions are bounded by the lifetime
// limit of the rule. Snapshot contents stay out of the control plane.
type Playback struct {
	// Scope pins the working thread. SessionID is the single reusable
	// analysis conversation for a watch or a timed instruction.
	Scope      string `json:",omitempty"`
	SessionID  string `json:",omitempty"`
	Grant      *AnalysisGrant
	Check      *InboxCheck
	Positions  map[string]InboxPosition
	Target     *AnalysisTarget
	Generation string
	Pending    []string `json:"-"`
}
type PlaybookFollowUp struct {
	Mode            string `json:"mode"`
	Version         string `json:"version,omitempty"`
	PlaybookVersion int    `json:"playbookVersion,omitempty"`
	Plan            string `json:"plan,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

type InboxPosition struct {
	Original        string
	Fingerprint     string
	SessionID       string
	Version         string
	LastResultSeq   int64 `json:"lastResultSeq,omitempty"`
	Missing         bool  `json:"missing,omitempty"`
	UpdateDismissed bool  `json:"updateDismissed,omitempty"`
}
type ScheduleRun struct {
	Result ScheduleResult
	Input  *BeginDirectInputReq
	Create *CreateSessionCmd
	Target *AnalysisTarget
}
