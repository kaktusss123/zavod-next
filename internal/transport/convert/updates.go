package convert

import (
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func int64PosPtr(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	out := v
	return &out
}

// NodeUpdateStatusToAPI maps a domain.NodeUpdateStatus to its OpenAPI schema representation.
func NodeUpdateStatusToAPI(s domain.NodeUpdateStatus) api.NodeUpdateStatus {
	var avail *api.UpdateRelease
	if s.Available != nil {
		avail = &api.UpdateRelease{
			Tag:         s.Available.Tag,
			Version:     s.Available.Version,
			Commit:      s.Available.Commit,
			BuiltAt:     strPtr(s.Available.BuiltAt),
			PublishedAt: s.Available.PublishedAt,
			HtmlUrl:     strPtr(s.Available.HTMLURL),
			Prerelease:  boolPtr(s.Available.Prerelease),
			IsDowngrade: boolPtr(s.Available.IsDowngrade),
		}
	}

	var prog *api.UpdateProgress
	if s.Progress != nil {
		prog = &api.UpdateProgress{
			Phase:           s.Progress.Phase,
			BytesDownloaded: int64PosPtr(s.Progress.BytesDownloaded),
			BytesTotal:      int64PosPtr(s.Progress.BytesTotal),
		}
	}

	var resumable *int32
	if s.Activity.ResumableSessions != nil {
		v := int32(*s.Activity.ResumableSessions)
		resumable = &v
	}
	var nonResumableReasons map[string]int32
	if len(s.Activity.NonResumableReasons) > 0 {
		nonResumableReasons = make(map[string]int32, len(s.Activity.NonResumableReasons))
		for k, v := range s.Activity.NonResumableReasons {
			nonResumableReasons[k] = int32(v)
		}
	}

	return api.NodeUpdateStatus{
		Channel:          api.UpdateChannel(s.Channel),
		State:            api.UpdateState(s.State),
		CanSelfUpdate:    s.CanSelfUpdate,
		DisabledReason:   strPtr(s.DisabledReason),
		NoStableReleases: boolPtr(s.NoStableReleases),
		Current: api.UpdateBuildInfo{
			Version: s.Current.Version,
			Commit:  s.Current.Commit,
			BuiltAt: strPtr(s.Current.BuiltAt),
			Os:      s.Current.OS,
			Arch:    s.Current.Arch,
		},
		Available: avail,
		Progress:  prog,
		Activity: api.UpdateActivity{
			RunningSessions:       int32(s.Activity.RunningSessions),
			WaitingInputSessions:  int32(s.Activity.WaitingInputSessions),
			OtherBlockingSessions: int32(s.Activity.OtherBlockingSessions),
			ResumableSessions:     resumable,
			NonResumableReasons:   nonResumableReasons,
		},
		LastCheckedAt: s.LastCheckedAt,
		NextCheckAt:   s.NextCheckAt,
		LastError:     strPtr(s.LastError),
	}
}
