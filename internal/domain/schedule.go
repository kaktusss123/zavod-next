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

// ScheduleSpec describes a notification. An empty ReviewURL means a reminder.
type ScheduleSpec struct {
	Reason    string `json:"reason" jsonschema:"Short reason for the notification."`
	At        string `json:"at" jsonschema:"Local YYYY-MM-DDTHH:MM for one occurrence or HH:MM for daily. Seconds optional."`
	Zone      string `json:"zone" jsonschema:"Explicit IANA time zone such as Europe/Moscow."`
	Daily     bool   `json:"daily"`
	ReviewURL string `json:"reviewUrl,omitempty" jsonschema:"Optional exact GitHub PR URL from reviewTargets. Notify only if the current head lacks review."`
}

type Schedule struct {
	Revision  int64        `json:"revision"`
	ID        string       `json:"id"`
	SessionID string       `json:"sessionId"`
	Spec      ScheduleSpec `json:"spec"`
	State     string       `json:"state"`
	NextAt    *time.Time   `json:"nextAt,omitempty"`
	Alert     string       `json:"alert,omitempty"`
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
)

type ScheduleResult struct {
	RuleID    string    `json:"ruleId"`
	Reason    string    `json:"reason"`
	ReviewURL string    `json:"reviewUrl,omitempty"`
	DueAt     time.Time `json:"dueAt"`
	CheckedAt time.Time `json:"checkedAt"`
	Outcome   string    `json:"outcome"`
	Head      string    `json:"head,omitempty"`
}

type SessionSchedules struct {
	Archived      bool             `json:"archived"`
	NodeID        string           `json:"nodeId"`
	NodeEpoch     string           `json:"nodeEpoch"`
	SessionID     string           `json:"sessionId"`
	Enabled       bool             `json:"enabled"`
	Seq           int64            `json:"seq"`
	ReviewTargets []string         `json:"reviewTargets"`
	Rules         []Schedule       `json:"rules"`
	Results       []ScheduleResult `json:"results"`
}

type ScheduleChange struct {
	Action      string        `json:"action" jsonschema:"create, edit, pause, resume or cancel."`
	ExpectedSeq int64         `json:"expectedSeq" jsonschema:"Use seq from the latest schedule listing."`
	RuleID      string        `json:"ruleId,omitempty" jsonschema:"Required except for create."`
	Spec        *ScheduleSpec `json:"spec,omitempty" jsonschema:"Required only for create and edit."`
}

// ScheduleUpdate is the complete change to persist with one session event.
type ScheduleUpdate struct {
	Enabled bool
	Rule    *Schedule
	Result  *ScheduleResult
}

type OwnScheduleService interface {
	OwnSchedules(context.Context, string, *ScheduleChange) (SessionSchedules, error)
}

type ScheduleReader interface {
	SessionSchedules(context.Context, string) (SessionSchedules, error)
}

var githubReviewLink = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,9})$`)

func ReviewTarget(url string) (owner, repo, number string, ok bool) {
	parts := githubReviewLink.FindStringSubmatch(url)
	if parts == nil || parts[2] == "." || parts[2] == ".." || len(url) > 512 {
		return "", "", "", false
	}
	return parts[1], parts[2], parts[3], true
}

// Next uses a civil date instead of adding 24 hours. Skip a missing clock
// time on a daily rule and take the first occurrence on a repeated hour.
func (s ScheduleSpec) Next(now time.Time) (time.Time, error) {
	if strings.TrimSpace(s.Reason) == "" || utf8.RuneCountInString(s.Reason) > 300 || strings.ContainsRune(s.Reason, 0) {
		return time.Time{}, fmt.Errorf("%w: expected a reason of 1 to 300 characters", ErrBadRequest)
	}
	if _, _, _, ok := ReviewTarget(s.ReviewURL); s.ReviewURL != "" && !ok {
		return time.Time{}, fmt.Errorf("%w: expected a GitHub pull request URL", ErrBadRequest)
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
