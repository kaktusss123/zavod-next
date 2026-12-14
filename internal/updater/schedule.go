package updater

import "time"

const (
	defaultPollInterval      = 15 * time.Second
	defaultInitialCheckDelay = 3 * time.Second
	defaultRestartNotifyWait = 250 * time.Millisecond
	defaultProgressInterval  = 100 * time.Millisecond
	scheduleStep             = 30 * time.Minute
)

// NextScheduledCheck returns the next UTC wall-clock :00:00 or :30:00 boundary strictly after now.
func NextScheduledCheck(now time.Time) time.Time {
	utc := now.UTC()
	return utc.Truncate(scheduleStep).Add(scheduleStep)
}
