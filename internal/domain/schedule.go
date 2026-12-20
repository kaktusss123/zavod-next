package domain

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

// ScheduleSpec describes a timer or a watch with an optional first deadline.
type ScheduleSpec struct {
	WorkingInbox    bool   `json:"workingInbox,omitempty"`
	PlaybookID      string `json:"playbookId,omitempty"`
	PlaybookVersion int    `json:"playbookVersion,omitempty"`
	BindingID       string `json:"bindingId,omitempty" jsonschema:"Select gitTargets for Git watches or inboxTargets for daily inbox playbooks."`
	Reason          string `json:"reason" jsonschema:"Short reason for the notification."`
	At              string `json:"at" jsonschema:"Local YYYY-MM-DDTHH:MM:SS for one occurrence or HH:MM:SS for daily. Omit :SS only when no seconds are specified."`
	Zone            string `json:"zone" jsonschema:"Explicit IANA time zone such as Europe/Moscow."`
	Daily           bool   `json:"daily"`
	ReviewURL       string `json:"reviewUrl,omitempty" jsonschema:"Use a PR from reviewTargets. Watch new reviews or check for missing review on a timed rule."`
}

// AnalysisIssue explains why the current rule cannot use its existing grant
// or offer a new one. It is only presented to the operator.
type AnalysisIssue struct {
	Reason          string `json:"reason"`
	TargetSessionID string `json:"targetSessionId,omitempty"`
}

// ScheduleWork belongs to the original conversation. It is never inferred
// from an old notification or an isolated analysis grant.
type ScheduleWork struct {
	Scope   string          `json:"scope"`
	Pending *ScheduleResult `json:"pending,omitempty"`
}

type Schedule struct {
	AfterTurn     string         `json:"-"`
	Work          *ScheduleWork  `json:"-"`
	Continuation  string         `json:"continuation,omitempty"`
	AnalysisIssue *AnalysisIssue `json:"analysisIssue,omitempty"`
	Playback      Playback       `json:"-"`
	LastCheck     *InboxCheck    `json:"lastCheck,omitempty"`
	Instruction   *Playbook      `json:"instruction,omitempty"`
	AnalysisPlan  string         `json:"analysisPlan,omitempty"`
	Analysis      *AnalysisGrant `json:"analysis,omitempty"`
	Watch         *ScheduleWatch `json:"watch,omitempty"`
	PollAt        time.Time      `json:"-"`
	Revision      int64          `json:"revision"`
	ID            string         `json:"id"`
	SessionID     string         `json:"sessionId"`
	Spec          ScheduleSpec   `json:"spec"`
	State         string         `json:"state"`
	NextAt        *time.Time     `json:"nextAt,omitempty"`
	Alert         string         `json:"alert,omitempty"`
}

const (
	ScheduleActive      = "active"
	SchedulePaused      = "paused"
	ScheduleCancelled   = "cancelled"
	ScheduleCompleted   = "completed"
	ScheduleReminder    = "reminder"
	ScheduleMissing     = "missing"
	ScheduleReviewed    = "reviewed"
	ScheduleUnavailable = "unavailable"
	ScheduleChanged     = "changed"
	ScheduleUnchanged   = "unchanged"
)

// The owner manages this position. Clients can change timing, never the cursor.
type ScheduleWatch struct {
	InitialHead string   `json:"initialHead"`
	Head        string   `json:"head"`
	ProjectName string   `json:"projectName,omitempty"`
	Unavailable bool     `json:"unavailable"`
	Seen        []string `json:"-"`
}

type ScheduleVersion struct {
	ID           string     `json:"id"`
	State        string     `json:"state,omitempty"`
	SubmittedAt  *time.Time `json:"submittedAt,omitempty"`
	Acknowledged bool       `json:"acknowledged,omitempty"`
}

type SourceSnapshot struct {
	Head      string
	Published []string
	Versions  []ScheduleVersion
}

type GitTarget struct {
	BindingID string     `json:"bindingId"`
	Name      string     `json:"name"`
	Project   ProjectRef `json:"-"`
}

type ScheduleResult struct {
	Trigger           string            `json:"trigger,omitempty"`
	PreviousResultSeq int64             `json:"previousResultSeq,omitempty"`
	Playbook          *Playbook         `json:"playbook,omitempty"`
	TargetSessionID   string            `json:"targetSessionId,omitempty"`
	BindingID         string            `json:"bindingId,omitempty"`
	Object            *InboxRef         `json:"object,omitempty"`
	UpdatedVersion    string            `json:"updatedVersion,omitempty"`
	FollowUp          *PlaybookFollowUp `json:"followUp,omitempty"`
	Analysis          *AnalysisRun      `json:"analysis,omitempty"`
	StartedAt         *time.Time        `json:"startedAt,omitempty"`
	Seq               int64             `json:"seq,omitempty"`
	ProjectName       string            `json:"projectName,omitempty"`
	Versions          []ScheduleVersion `json:"versions,omitempty"`
	Hidden            bool              `json:"hidden,omitempty"`
	RuleID            string            `json:"ruleId"`
	Reason            string            `json:"reason"`
	ReviewURL         string            `json:"reviewUrl,omitempty"`
	DueAt             time.Time         `json:"dueAt"`
	CheckedAt         time.Time         `json:"checkedAt"`
	Outcome           string            `json:"outcome"`
	Head              string            `json:"head,omitempty"`
}

type SessionSchedules struct {
	SupportsContinuation bool             `json:"supportsContinuation,omitempty"`
	Unconfigured         bool             `json:"-"`
	SupportsPlaybooks    bool             `json:"supportsPlaybooks,omitempty"`
	Playbooks            []Playbook       `json:"playbooks,omitempty"`
	InboxTargets         []GitTarget      `json:"inboxTargets,omitempty"`
	Background           *Background      `json:"background,omitempty"`
	Problem              *ScheduleResult  `json:"problem,omitempty"`
	AnalysisOnly         bool             `json:"analysisOnly,omitempty"`
	AnalysisTarget       *AnalysisTarget  `json:"analysisTarget,omitempty"`
	ReplacementPlan      string           `json:"replacementPlan,omitempty"`
	AnalysisReason       string           `json:"analysisReason,omitempty"`
	SupportsWatch        bool             `json:"supportsWatch,omitempty"`
	GitTargets           []GitTarget      `json:"gitTargets,omitempty"`
	Archived             bool             `json:"archived"`
	NodeID               string           `json:"nodeId"`
	NodeEpoch            string           `json:"nodeEpoch"`
	SessionID            string           `json:"sessionId"`
	Enabled              bool             `json:"enabled"`
	Seq                  int64            `json:"seq"`
	ReviewTargets        []string         `json:"reviewTargets"`
	ReviewCandidates     []string         `json:"reviewCandidates,omitempty"`
	Rules                []Schedule       `json:"rules"`
	Results              []ScheduleResult `json:"results"`
}

type ScheduleChange struct {
	OriginTurn      string        `json:"-"`
	WorkingInbox    bool          `json:"workingInbox,omitempty"`
	Playbook        *Playbook     `json:"playbook,omitempty"`
	PlaybookID      string        `json:"playbookId,omitempty"`
	PlaybookVersion int           `json:"playbookVersion,omitempty"`
	Plan            string        `json:"plan,omitempty"`
	Limit           int           `json:"limit,omitempty"`
	Action          string        `json:"action" jsonschema:"create, watch, check, edit, pause, resume or cancel."`
	ResultSeq       int64         `json:"resultSeq,omitempty" jsonschema:"Operator only."`
	VersionID       string        `json:"versionId,omitempty" jsonschema:"Operator only."`
	ExpectedSeq     int64         `json:"expectedSeq" jsonschema:"Use seq from the latest schedule listing."`
	RuleID          string        `json:"ruleId,omitempty" jsonschema:"Required except for create and watch."`
	Spec            *ScheduleSpec `json:"spec,omitempty" jsonschema:"Required for create, watch and edit only."`
}

// ScheduleUpdate is the complete change to persist with one session event.
type ScheduleUpdate struct {
	Input       *BeginDirectInputReq
	Book        *Playbook
	Runs        []ScheduleRun
	Replacement *AnalysisTarget
	Quiet       bool
	Mark        *ScheduleChange
	Enabled     bool
	Rule        *Schedule
	Result      *ScheduleResult
}

type OwnScheduleService interface {
	OwnSchedules(context.Context, string, *ScheduleChange) (SessionSchedules, error)
}

type ScheduleReader interface {
	SessionSchedules(context.Context, string) (SessionSchedules, error)
	SchedulePage(context.Context, string, int64) (SessionSchedules, error)
}

var githubReviewLink = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,9})$`)

func ReviewTarget(url string) (owner, repo, number string, ok bool) {
	parts := githubReviewLink.FindStringSubmatch(url)
	if parts == nil || parts[2] == "." || parts[2] == ".." || len(url) > 512 {
		return "", "", "", false
	}
	return parts[1], parts[2], parts[3], true
}

func (s ScheduleSpec) ValidateSubject() error {
	if strings.TrimSpace(s.Reason) == "" || utf8.RuneCountInString(s.Reason) > 4000 || strings.ContainsRune(s.Reason, 0) {
		return fmt.Errorf("%w: task not saved, provide the full instruction in 1 to 4000 characters without NUL", ErrBadRequest)
	}
	if _, _, _, ok := ReviewTarget(s.ReviewURL); s.ReviewURL != "" && !ok {
		return fmt.Errorf("%w: expected a GitHub pull request URL", ErrBadRequest)
	}
	return nil
}

// Next uses a civil date instead of adding 24 hours. Skip a missing clock
// time on a daily rule and take the first occurrence on a repeated hour.
func (s ScheduleSpec) Next(now time.Time) (time.Time, error) {
	if err := s.ValidateSubject(); err != nil {
		return time.Time{}, err
	}
	if s.Zone == "" || s.Zone == "Local" || len(s.Zone) > 100 {
		return time.Time{}, fmt.Errorf("%w: expected an IANA time zone", ErrBadRequest)
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: unknown time zone", ErrBadRequest)
	}
	layout := "15:04"
	if !s.Daily {
		layout = "2006-01-02T" + layout
	}
	if len(s.At) == len(layout)+3 {
		layout += ":05"
	}
	civil, err := time.Parse(layout, s.At)
	if err != nil || civil.Format(layout) != s.At {
		return time.Time{}, fmt.Errorf("%w: invalid local date or time", ErrBadRequest)
	}
	if s.Daily {
		y, m, d := now.In(loc).Date()
		civil = time.Date(y, m, d, civil.Hour(), civil.Minute(), civil.Second(), 0, time.UTC)
	}
	for day := 0; day < 4; day++ {
		local := civil.AddDate(0, 0, day)
		var first time.Time
		// Try the offsets on either side of a possible time zone transition.
		for _, delta := range []time.Duration{-24 * time.Hour, 0, 24 * time.Hour} {
			_, offset := local.Add(delta).In(loc).Zone()
			candidate := local.Add(-time.Duration(offset) * time.Second)
			_, actual := candidate.In(loc).Zone()
			if actual != offset {
				continue
			}
			if !s.Daily && !first.IsZero() && !first.Equal(candidate) {
				return time.Time{}, fmt.Errorf("%w: ambiguous local time", ErrBadRequest)
			}
			if first.IsZero() || candidate.Before(first) {
				first = candidate
			}
		}
		if first.After(now) && first.Year() <= 9999 {
			return first, nil
		}
		if !s.Daily {
			break
		}
	}
	return time.Time{}, fmt.Errorf("%w: expected a future, valid local time", ErrBadRequest)
}
