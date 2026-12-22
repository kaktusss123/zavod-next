package domain

import (
	"testing"
	"time"
)

func TestScheduleNextOccurrence(t *testing.T) {
	for _, c := range []struct {
		at, now, want string
		daily         bool
	}{
		{"2026-12-19T11:00", "2026-12-18T15:00:00Z", "2026-12-19T16:00:00Z", false},
		{"2026-12-19T11:00", "2026-12-19T16:00:00Z", "", false},
		{"2026-03-08T02:30", "2026-03-07T15:00:00Z", "", false},
		{"2026-11-01T01:30", "2026-10-31T15:00:00Z", "", false},
		{"02:30", "2026-03-07T15:00:00Z", "2026-03-09T06:30:00Z", true},
		{"01:30", "2026-11-01T04:30:00Z", "2026-11-01T05:30:00Z", true},
		{"01:30", "2026-11-01T05:31:00Z", "2026-11-02T06:30:00Z", true},
	} {
		now, _ := time.Parse(time.RFC3339, c.now)
		when, err := (ScheduleSpec{At: c.at, Zone: "America/New_York", Daily: c.daily, Reason: "check"}).Next(now)
		if c.want == "" && err == nil || c.want != "" && (err != nil || when.UTC().Format(time.RFC3339) != c.want) {
			t.Errorf("at %s after %s got %v %v, want %s", c.at, c.now, when, err, c.want)
		}
	}
}
