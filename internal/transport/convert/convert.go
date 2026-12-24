package convert

import (
	"encoding/json"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func cloneNonEmptyStrPtr(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	v := *p
	return &v
}

func boolPtr(b bool) *bool {
	if !b {
		return nil
	}
	v := b
	return &v
}

func intToInt32Ptr(v *int) *int32 {
	if v == nil {
		return nil
	}
	out := int32(*v)
	return &out
}

func decodeJSONMap(raw json.RawMessage, required bool) map[string]any {
	if len(raw) == 0 {
		if required {
			return map[string]any{}
		}
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		if required {
			return map[string]any{}
		}
		return nil
	}
	if m == nil && required {
		return map[string]any{}
	}
	return m
}

func CapabilitiesToAPI(c domain.Capabilities) api.Capabilities {
	models := make([]api.ModelInfo, 0, len(c.Models))
	for _, m := range c.Models {
		var levels []string
		if len(m.ThinkingLevels) > 0 {
			levels = append([]string(nil), m.ThinkingLevels...)
		}
		var tiers []api.ServiceTierOption
		if len(m.ServiceTiers) > 0 {
			tiers = make([]api.ServiceTierOption, len(m.ServiceTiers))
			for i, t := range m.ServiceTiers {
				tiers[i] = api.ServiceTierOption{
					Id:          t.ID,
					Name:        t.Name,
					Description: strPtr(t.Description),
				}
			}
		}
		models = append(models, api.ModelInfo{
			Id:                 m.ID,
			DisplayName:        m.DisplayName,
			Provider:           strPtr(m.Provider),
			ThinkingLevels:     levels,
			ServiceTiers:       tiers,
			DefaultServiceTier: strPtr(m.DefaultServiceTier),
		})
	}
	permModes := make([]string, len(c.PermissionModes))
	copy(permModes, c.PermissionModes)

	var permModeKinds map[string]api.PermissionModeKind
	for mode, kind := range c.PermissionModeKinds {
		apiKind := api.PermissionModeKind(kind)
		if mode == "" || !apiKind.Valid() || !slices.Contains(c.PermissionModes, mode) {
			continue
		}
		if permModeKinds == nil {
			permModeKinds = make(map[string]api.PermissionModeKind, len(c.PermissionModeKinds))
		}
		permModeKinds[mode] = apiKind
	}

	var availability *api.CapabilitiesAvailability
	if state := api.CapabilitiesAvailability(c.Availability); state.Valid() {
		availability = &state
	}
	return api.Capabilities{
		Availability:          availability,
		Harness:               c.Harness,
		SupportsSteer:         c.SupportsSteer,
		SupportsThinking:      c.SupportsThinking,
		SupportsNativeResume:  c.SupportsNativeResume,
		SupportsSubagents:     c.SupportsSubagents,
		DialogAnswerMode:      api.DialogAckMode(c.DialogAnswerMode),
		Models:                models,
		PermissionModes:       permModes,
		PermissionModeKinds:   permModeKinds,
		DefaultModelId:        strPtr(c.DefaultModelID),
		DefaultThinkingLevel:  strPtr(c.DefaultThinkingLevel),
		DefaultServiceTier:    strPtr(c.DefaultServiceTier),
		DefaultPermissionMode: strPtr(c.DefaultPermissionMode),
	}
}

func NodeInfoToAPI(n domain.NodeInfo) api.NodeInfo {
	caps := make([]api.Capabilities, 0, len(n.Capabilities))
	for _, c := range n.Capabilities {
		caps = append(caps, CapabilitiesToAPI(c))
	}
	return api.NodeInfo{
		NodeId:                       n.NodeID,
		Name:                         n.Name,
		DisplayName:                  strPtr(n.DisplayName),
		Icon:                         strPtr(n.Icon),
		Color:                        strPtr(n.Color),
		Platform:                     strPtr(n.Platform),
		Role:                         api.NodeRole(n.Role),
		State:                        api.NodeState(n.State),
		NodeEpoch:                    strPtr(n.NodeEpoch),
		LastSeenAt:                   n.LastSeenAt,
		SupportsCommandIntake:        boolPtr(n.SupportsCommandIntake),
		SupportsFirstSendRecovery:    boolPtr(n.SupportsFirstSendRecovery),
		SupportsGuardedDelivery:      boolPtr(n.SupportsGuardedDelivery),
		SupportsGuardedResume:        boolPtr(n.SupportsGuardedResume),
		SupportsProjectDiscovery:     boolPtr(n.SupportsProjectDiscovery),
		SupportsProjectCloneJobs:     boolPtr(n.SupportsProjectCloneJobs),
		SupportsServerSnooze:         boolPtr(n.SupportsServerSnooze),
		SupportsServerSearch:         boolPtr(n.SupportsServerSearch),
		SupportsNodeSettings:         boolPtr(n.SupportsNodeSettings),
		SupportsAgySharedPermissions: boolPtr(n.SupportsAgySharedPermissions),
		SupportsUpdates:              boolPtr(n.SupportsUpdates),
		SupportsQuotas:               boolPtr(n.SupportsQuotas),
		SupportsSessionReadApi:       boolPtr(n.SupportsSessionReadAPI),
		SupportsSessionHandoff:       boolPtr(n.SupportsSessionHandoff),
		SupportsSessionFork:          boolPtr(n.SupportsSessionFork),
		SupportsSubagentSessions:     boolPtr(n.SupportsSubagentSessions),
		SupportsLiveTurnSettings:     boolPtr(n.SupportsLiveTurnSettings),
		AutoRenameEnabled:            boolPtr(n.AutoRenameEnabled),
		NewSessionDefaults:           newSessionDefaultsToAPI(n.NewSessionDefaults),
		Workspace:                    workspaceSettingsToAPI(n.Workspace),
		Capabilities:                 caps,
	}
}

func SessionTaskToAPI(t *domain.SessionTask) *api.SessionTask {
	if t == nil || t.Key == "" {
		return nil
	}
	var src *api.SessionTaskSource
	if t.Source != "" {
		v := api.SessionTaskSource(t.Source)
		src = &v
	}
	return &api.SessionTask{
		Key:    t.Key,
		Title:  strPtr(t.Title),
		Url:    strPtr(t.URL),
		Source: src,
	}
}

func SessionTaskFromAPI(t *api.SessionTask) *domain.SessionTask {
	if t == nil {
		return nil
	}
	var src domain.SessionTaskSource
	if t.Source != nil {
		src = domain.SessionTaskSource(*t.Source)
	}
	out := &domain.SessionTask{
		Key:    t.Key,
		Source: src,
	}
	if t.Title != nil {
		out.Title = *t.Title
	}
	if t.Url != nil {
		out.URL = *t.Url
	}
	return out
}

func SessionToAPI(s domain.Session) api.Session {
	var archiveRev *int64
	if s.ArchiveRevision != nil && *s.ArchiveRevision > 0 {
		v := *s.ArchiveRevision
		archiveRev = &v
	}
	var kind *api.SessionKind
	if k := api.SessionKind(s.Kind); k.Valid() {
		kind = &k
	}
	var subagentDepth *int32
	if s.SubagentDepth > 0 || s.Kind == domain.SessionKindSubagent {
		d := int32(s.SubagentDepth)
		subagentDepth = &d
	}
	return api.Session{
		Id:                     s.ID,
		Title:                  s.Title,
		Kind:                   kind,
		ParentNodeId:           strPtr(s.ParentNodeID),
		ParentSessionId:        strPtr(s.ParentSessionID),
		SubagentDepth:          subagentDepth,
		Harness:                s.Harness,
		NativeSessionId:        strPtr(s.NativeSessionID),
		WorkspaceDir:           s.WorkspaceDir,
		ModelId:                strPtr(s.ModelID),
		ThinkingLevel:          strPtr(s.ThinkingLevel),
		ServiceTier:            strPtr(s.ServiceTier),
		PermissionMode:         strPtr(s.PermissionMode),
		Status:                 api.SessionStatus(s.Status),
		QueuePaused:            s.QueuePaused,
		HasUncertain:           s.HasUncertain,
		SandboxRestartRequired: s.SandboxRestartRequired,
		TitleGenerating:        boolPtr(s.TitleGenerating),
		ArchivedAt:             s.ArchivedAt,
		SnoozeWokenAt:          s.SnoozeWokenAt,
		SnoozedUntil:           s.SnoozedUntil,
		SnoozeIndefinite:       boolPtr(s.SnoozeIndefinite),
		ArchiveRevision:        archiveRev,
		Task:                   SessionTaskToAPI(s.Task),
		CreatedAt:              s.CreatedAt,
		UpdatedAt:              s.UpdatedAt,
	}
}

func ArchivePolicyToAPI(p *domain.ArchivePolicy) *api.ArchivePolicy {
	if p == nil {
		return nil
	}
	var blockedBy *api.ArchiveBlockReason
	if p.BlockedBy != "" {
		b := api.ArchiveBlockReason(p.BlockedBy)
		blockedBy = &b
	}
	return &api.ArchivePolicy{
		Revision:             p.Revision,
		RequiresConfirmation: p.RequiresConfirmation,
		BlockedBy:            blockedBy,
	}
}

func SessionResultPreviewToAPI(r *domain.SessionResultPreview) *api.SessionResultPreview {
	if r == nil {
		return nil
	}
	return &api.SessionResultPreview{
		TurnId: r.TurnID,
		Status: api.SessionResultStatus(r.Status),
		Text:   r.Text,
	}
}

func SessionSummaryToAPI(s domain.SessionSummary) api.SessionSummary {
	var kind *api.SessionKind
	if k := api.SessionKind(s.Kind); k.Valid() {
		kind = &k
	}
	var schedule *api.ScheduleSummary
	if r := s.Schedule; r != nil {
		schedule = &api.ScheduleSummary{
			RuleId: strPtr(r.RuleID),
			Count:  r.Count, Automatic: r.Automatic, Waiting: r.Waiting, Kind: r.Kind,
			Target: strPtr(r.Target), DailyAt: strPtr(r.DailyAt), Zone: strPtr(r.Zone), NextAt: r.NextAt,
		}
	}
	return api.SessionSummary{
		Schedule:             schedule,
		ScheduleSeq:          s.ScheduleSeq,
		ScheduleAlert:        strPtr(s.ScheduleAlert),
		Id:                   s.ID,
		NodeId:               s.NodeID,
		Title:                s.Title,
		Kind:                 kind,
		ParentSessionId:      strPtr(s.ParentSessionID),
		Harness:              s.Harness,
		Status:               api.SessionStatus(s.Status),
		QueuePaused:          s.QueuePaused,
		HasUncertain:         s.HasUncertain,
		PendingDialogsCount:  int32(s.PendingDialogsCount),
		QueuedCount:          int32(s.QueuedCount),
		ArchivedAt:           s.ArchivedAt,
		SnoozeWakeSupported:  boolPtr(s.SnoozeWakeSupported),
		SnoozeWokenAt:        s.SnoozeWokenAt,
		SnoozedUntil:         s.SnoozedUntil,
		SnoozeIndefinite:     boolPtr(s.SnoozeIndefinite),
		Archive:              ArchivePolicyToAPI(s.Archive),
		ProjectCount:         intToInt32Ptr(s.ProjectCount),
		FirstProjectName:     cloneNonEmptyStrPtr(s.FirstProjectName),
		ProjectNames:         slices.Clone(s.ProjectNames),
		Result:               SessionResultPreviewToAPI(s.Result),
		RunningSubagentCount: intToInt32Ptr(s.RunningSubagentCount),
		ChangeRequests:       ChangeRequestsToAPIOpt(s.ChangeRequests),
		Task:                 SessionTaskToAPI(s.Task),
		TitleGenerating:      boolPtr(s.TitleGenerating),
		CreatedAt:            s.CreatedAt,
		UpdatedAt:            s.UpdatedAt,
		StatusChangedAt:      s.StatusChangedAt,
	}
}

func streamActiveActivityToAPI(a *domain.StreamActiveActivity) *api.StreamActiveActivity {
	if a == nil || a.Kind == "" || a.ID == "" {
		return nil
	}
	var cat *api.ToolCallCategory
	if a.Category != "" {
		c := api.ToolCallCategory(a.Category)
		if c.Valid() {
			cat = &c
		}
	}
	return &api.StreamActiveActivity{
		Kind:      api.StreamActiveActivityKind(a.Kind),
		Id:        a.ID,
		Name:      strPtr(a.Name),
		Category:  cat,
		Summary:   strPtr(a.Summary),
		StartedAt: a.StartedAt,
	}
}

func StreamToAPI(s domain.Stream) api.Stream {
	return api.Stream{
		Id:               s.ID,
		SessionId:        s.SessionID,
		ParentStreamId:   strPtr(s.ParentStreamID),
		ParentToolCallId: strPtr(s.ParentToolCallID),
		Role:             api.StreamRole(s.Role),
		Title:            s.Title,
		Harness:          s.Harness,
		ModelId:          strPtr(s.ModelID),
		ThinkingLevel:    strPtr(s.ThinkingLevel),
		Status:           api.StreamStatus(s.Status),
		StartedAt:        s.StartedAt,
		FinishedAt:       s.FinishedAt,
		TargetNodeId:     strPtr(s.TargetNodeID),
		TargetSessionId:  strPtr(s.TargetSessionID),
		HasPendingDialog: boolPtr(s.HasPendingDialog),
		ActiveActivity:   streamActiveActivityToAPI(s.ActiveActivity),
	}
}

func AttachmentRefToAPI(a domain.AttachmentRef) api.AttachmentRef {
	return api.AttachmentRef{
		Id:           a.ID,
		Name:         a.Name,
		RelativePath: a.RelativePath,
		MimeType:     a.MimeType,
		SizeBytes:    a.SizeBytes,
		CreatedAt:    a.CreatedAt,
	}
}

func InputReceiptToAPI(r domain.InputReceipt) api.InputReceipt {
	return api.InputReceipt{
		SessionId:         r.SessionID,
		DeliveryAttemptId: r.DeliveryAttemptID,
		DeliveryState:     api.DeliveryState(r.DeliveryState),
	}
}

func AttachmentRefsToAPI(items []domain.AttachmentRef) []api.AttachmentRef {
	if len(items) == 0 {
		return nil
	}
	out := make([]api.AttachmentRef, 0, len(items))
	for _, a := range items {
		out = append(out, AttachmentRefToAPI(a))
	}
	return out
}

func AttachmentRefsFromAPI(items []api.AttachmentRef) []domain.AttachmentRef {
	if len(items) == 0 {
		return nil
	}
	out := make([]domain.AttachmentRef, 0, len(items))
	for _, a := range items {
		out = append(out, domain.AttachmentRef{
			ID:           a.Id,
			Name:         a.Name,
			RelativePath: a.RelativePath,
			MimeType:     a.MimeType,
			SizeBytes:    a.SizeBytes,
			CreatedAt:    a.CreatedAt,
		})
	}
	return out
}

func SecretFileToAPI(s domain.SecretFile) api.SecretFile {
	return api.SecretFile{
		Id:               s.ID,
		SessionId:        s.SessionID,
		Name:             s.Name,
		SourceKind:       api.SecretFileSourceKind(s.SourceKind),
		SourceRef:        strPtr(s.SourceRef),
		SizeBytes:        s.SizeBytes,
		KeepUntilDeleted: s.KeepUntilDeleted,
		CreatedAt:        s.CreatedAt,
		ExpiresAt:        s.ExpiresAt,
	}
}

func SecretFileRefToAPI(r domain.SecretFileRef) api.SecretFileRef {
	var kind *api.SecretFileSourceKind
	if r.SourceKind != "" {
		k := api.SecretFileSourceKind(r.SourceKind)
		kind = &k
	}
	return api.SecretFileRef{
		Id:         r.ID,
		Name:       r.Name,
		SourceKind: kind,
		SourceRef:  strPtr(r.SourceRef),
	}
}

func SecretFileRefsToAPI(items []domain.SecretFileRef) []api.SecretFileRef {
	if len(items) == 0 {
		return nil
	}
	out := make([]api.SecretFileRef, 0, len(items))
	for _, r := range items {
		out = append(out, SecretFileRefToAPI(r))
	}
	return out
}

func QueuedMessageToAPI(m domain.QueuedMessage) api.QueuedMessage {
	var origin *api.MessageOrigin
	if o := api.MessageOrigin(m.Origin); o.Valid() {
		origin = &o
	}
	return api.QueuedMessage{
		Id:              m.ID,
		SessionId:       m.SessionID,
		Position:        m.Position,
		IntakeCommandId: m.IntakeCommandID,
		Version:         m.Version,
		Text:            m.Text,
		Origin:          origin,
		Attachments:     AttachmentRefsToAPI(m.Attachments),
		SecretFiles:     SecretFileRefsToAPI(m.SecretFiles),
		State:           api.QueuedMessageState(m.State),
		CreatedAt:       m.CreatedAt,
		UpdatedAt:       m.UpdatedAt,
	}
}

func DialogToAPI(d domain.Dialog) api.Dialog {
	wire := api.Dialog{
		RequestId:  d.RequestID,
		SessionId:  d.SessionID,
		StreamId:   d.StreamID,
		Kind:       d.Kind,
		State:      api.DialogState(d.State),
		CreatedAt:  d.CreatedAt,
		ResolvedAt: d.ResolvedAt,
	}
	if strings.EqualFold(strings.TrimSpace(d.Kind), "confirm") {
		schema, _, _ := domain.DecodeJSONObjectWithNumbers(d.SchemaJSON)
		payload, _, _ := domain.DecodeJSONObjectWithNumbers(d.PayloadJSON)
		wire.SchemaJson = schema
		wire.PayloadJson = payload
		wire.PayloadExactJson = exactNumericJSON(payload)
		if domain.HasPermissionSchemaExtension(schema) {
			wire.SchemaExactJson = exactNumericJSON(schema)
			if payload != nil {
				wire.PermissionDecisionExactJson = domain.ExtractPermissionDecisionExactJSON(schema, payload)
			}
			answer, _, _ := domain.DecodeJSONObjectWithNumbers(d.AnswerJSON)
			wire.AnswerJson = answer
			wire.AnswerExactJson = exactNumericJSON(answer)
		} else {
			wire.AnswerJson = decodeJSONMap(d.AnswerJSON, false)
		}
		if wire.PayloadJson == nil {
			wire.PayloadJson = map[string]any{}
		}
		return wire
	}
	wire.SchemaJson = decodeJSONMap(d.SchemaJSON, true)
	wire.PayloadJson = decodeJSONMap(d.PayloadJSON, true)
	wire.AnswerJson = decodeJSONMap(d.AnswerJSON, false)
	return wire
}

func exactNumericJSON(value map[string]any) *string {
	if !domain.ContainsJSONNumber(value) {
		return nil
	}
	encoded, err := domain.MarshalCanonicalJSON(value)
	if err != nil {
		return nil
	}
	return &encoded
}

func ProjectRefToAPI(p domain.ProjectRef) api.ProjectRef {
	return api.ProjectRef{
		BindingId:       strPtr(p.BindingID),
		Name:            p.Name,
		CanonicalPath:   p.CanonicalPath,
		Kind:            api.ProjectKind(p.Kind),
		AgentKitTaskRef: strPtr(p.AgentKitTaskRef),
		AddedAt:         p.AddedAt,
	}
}

func WorkspaceViewToAPI(v domain.WorkspaceView) api.WorkspaceView {
	projects := make([]api.WorkspaceProjectStatus, 0, len(v.Projects))
	for _, p := range v.Projects {
		var worktrees []api.WorkspaceWorktreeStatus
		if len(p.Worktrees) > 0 {
			worktrees = make([]api.WorkspaceWorktreeStatus, 0, len(p.Worktrees))
			for _, wt := range p.Worktrees {
				var ahead *int32
				if wt.AheadCount > 0 {
					a := int32(wt.AheadCount)
					ahead = &a
				}
				worktrees = append(worktrees, api.WorkspaceWorktreeStatus{
					Name:            wt.Name,
					Path:            wt.Path,
					Branch:          strPtr(wt.Branch),
					BaseBranch:      strPtr(wt.BaseBranch),
					AheadCount:      ahead,
					HeadSha:         strPtr(wt.HeadSHA),
					Dirty:           wt.Dirty,
					StagedCount:     int32(wt.StagedCount),
					UnstagedCount:   int32(wt.UnstagedCount),
					UntrackedCount:  int32(wt.UntrackedCount),
					AgentKitTaskRef: strPtr(wt.AgentKitTaskRef),
					Error:           strPtr(wt.Error),
				})
			}
		}
		projects = append(projects, api.WorkspaceProjectStatus{
			Project:         ProjectRefToAPI(p.Project),
			Branch:          strPtr(p.Branch),
			HeadSha:         strPtr(p.HeadSHA),
			Dirty:           p.Dirty,
			StagedCount:     int32(p.StagedCount),
			UnstagedCount:   int32(p.UnstagedCount),
			UntrackedCount:  int32(p.UntrackedCount),
			AgentKitTaskRef: strPtr(p.AgentKitTaskRef),
			Error:           strPtr(p.Error),
			Worktrees:       worktrees,
		})
	}
	return api.WorkspaceView{
		SessionDir:             v.SessionDir,
		Projects:               projects,
		SandboxRestartRequired: v.SandboxRestartRequired,
		ChangeRequests:         ChangeRequestsToAPIOpt(v.ChangeRequests),
		ForgeIssues:            WorkspaceForgeIssuesToAPI(v.ForgeIssues),
	}
}

func WorkspaceDiffToAPI(d domain.WorkspaceDiff) api.WorkspaceDiff {
	files := make([]api.DiffFile, 0, len(d.Files))
	for _, f := range d.Files {
		files = append(files, api.DiffFile{
			ProjectName: f.ProjectName,
			Path:        f.Path,
			OldPath:     strPtr(f.OldPath),
			Status:      api.DiffFileStatus(f.Status),
			Staged:      f.Staged,
			Binary:      f.Binary,
			Additions:   int32(f.Additions),
			Deletions:   int32(f.Deletions),
			Patch:       strPtr(f.Patch),
			Truncated:   f.Truncated,
			LeftRef:     strPtr(f.LeftRef),
			RightRef:    strPtr(f.RightRef),
		})
	}
	var mode *api.DiffMode
	if d.Mode != "" {
		m := api.DiffMode(d.Mode)
		mode = &m
	}
	var aheadCount *int32
	if d.AheadCount > 0 {
		a := int32(d.AheadCount)
		aheadCount = &a
	}
	var commits []api.DiffCommit
	if len(d.Commits) > 0 {
		commits = make([]api.DiffCommit, 0, len(d.Commits))
		for _, c := range d.Commits {
			commits = append(commits, api.DiffCommit{
				Sha:        c.SHA,
				ShortSha:   c.ShortSHA,
				Subject:    c.Subject,
				AuthorName: c.AuthorName,
				AuthoredAt: c.AuthoredAt,
			})
		}
	}
	return api.WorkspaceDiff{
		Files:        files,
		Truncated:    d.Truncated,
		NextCursor:   strPtr(d.NextCursor),
		Mode:         mode,
		BaseRef:      strPtr(d.BaseRef),
		MergeBaseSha: strPtr(d.MergeBaseSHA),
		HeadSha:      strPtr(d.HeadSHA),
		LeftRef:      strPtr(d.LeftRef),
		RightRef:     strPtr(d.RightRef),
		AheadCount:   aheadCount,
		Commits:      commits,
	}
}

func FileContentToAPI(f domain.FileContent) api.FileContent {
	var content *string
	if !f.Binary || f.Content != "" {
		c := f.Content
		content = &c
	}
	return api.FileContent{
		Path:      f.Path,
		Ref:       strPtr(f.Ref),
		SizeBytes: f.SizeBytes,
		Binary:    f.Binary,
		Truncated: f.Truncated,
		Content:   content,
	}
}

func ResolveSessionFileResultToAPI(r domain.ResolveSessionFileResult) api.ResolveSessionFileResponse {
	candidates := make([]api.ResolvedFileCandidate, 0, len(r.Candidates))
	for _, c := range r.Candidates {
		candidates = append(candidates, api.ResolvedFileCandidate{
			RootKind:      api.ResolvedFileRootKind(c.RootKind),
			ProjectName:   strPtr(c.ProjectName),
			BindingId:     strPtr(c.BindingID),
			CanonicalPath: c.CanonicalPath,
			FullPath:      c.FullPath,
			RelativePath:  c.RelativePath,
		})
	}
	return api.ResolveSessionFileResponse{
		Path:       r.Path,
		Candidates: candidates,
	}
}

func SessionSnapshotStateToAPI(s domain.SessionSnapshot) (api.SessionSnapshotState, error) {
	streams := make([]api.Stream, 0, len(s.Streams))
	for _, st := range s.Streams {
		streams = append(streams, StreamToAPI(st))
	}

	events := make([]api.StreamEvent, len(s.Events))
	if len(s.Events) < 16 {
		for i, ev := range s.Events {
			apiEv, err := StreamEventToAPI(ev)
			if err != nil {
				return api.SessionSnapshotState{}, err
			}
			events[i] = apiEv
		}
	} else {
		workers := min(len(s.Events), max(1, min(runtime.GOMAXPROCS(0), 8)))
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				for i := workerID; i < len(s.Events); i += workers {
					apiEv, err := StreamEventToAPI(s.Events[i])
					if err != nil {
						errs[workerID] = err
						return
					}
					events[i] = apiEv
				}
			}(w)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return api.SessionSnapshotState{}, err
			}
		}
	}

	queue := make([]api.QueuedMessage, 0, len(s.Queue))
	for _, q := range s.Queue {
		queue = append(queue, QueuedMessageToAPI(q))
	}

	dialogs := make([]api.Dialog, len(s.Dialogs))
	if len(s.Dialogs) < 8 {
		for i, d := range s.Dialogs {
			dialogs[i] = DialogToAPI(d)
		}
	} else {
		workers := min(len(s.Dialogs), max(1, min(runtime.GOMAXPROCS(0), 8)))
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				for i := workerID; i < len(s.Dialogs); i += workers {
					dialogs[i] = DialogToAPI(s.Dialogs[i])
				}
			}(w)
		}
		wg.Wait()
	}

	projects := make([]api.ProjectRef, 0, len(s.Projects))
	for _, p := range s.Projects {
		projects = append(projects, ProjectRefToAPI(p))
	}

	return api.SessionSnapshotState{
		Session:                SessionToAPI(s.Session),
		Streams:                streams,
		Events:                 events,
		Queue:                  queue,
		Dialogs:                dialogs,
		Projects:               projects,
		SandboxRestartRequired: s.SandboxRestartRequired || s.Session.SandboxRestartRequired,
	}, nil
}

func NodeHarnessLaunchStateToAPI(state domain.NodeHarnessLaunchState) api.NodeHarnessLaunchConfigResponse {
	entries := make([]api.HarnessLaunchEntry, 0, len(state.Harnesses))
	for _, entry := range state.Harnesses {
		cmd := slices.Clone(entry.Command)
		if cmd == nil {
			cmd = []string{}
		}
		env := maps.Clone(entry.Env)
		if env == nil {
			env = map[string]string{}
		}
		entries = append(entries, api.HarnessLaunchEntry{
			Harness:       entry.Harness,
			DefaultBinary: entry.DefaultBinary,
			Command:       cmd,
			Env:           env,
		})
	}
	return api.NodeHarnessLaunchConfigResponse{Harnesses: entries}
}

func HarnessLaunchConfigFromAPI(req api.UpdateHarnessLaunchConfigRequest) domain.NodeHarnessLaunchConfig {
	if len(req.Harnesses) == 0 {
		return domain.NodeHarnessLaunchConfig{}
	}
	out := make(map[string]domain.HarnessLaunchSpec, len(req.Harnesses))
	for name, spec := range req.Harnesses {
		out[name] = domain.HarnessLaunchSpec{
			Command: slices.Clone(spec.Command),
			Env:     maps.Clone(spec.Env),
		}
	}
	return domain.NodeHarnessLaunchConfig{Harnesses: out}
}

func ChangeRequestToAPI(c domain.ChangeRequest) api.ChangeRequest {
	// Older clients know only pending and have no icon for manual states.
	state := api.ChangeRequestCIState(c.CIState)
	var manual *api.ChangeRequestCiManualState
	if m := api.ChangeRequestCiManualState(c.CIState); m.Valid() {
		manual = &m
		state = api.ChangeRequestCIState(domain.ChangeRequestCIStatePending)
	}
	return api.ChangeRequest{
		Provider:      api.ForgeProvider(c.Provider),
		Host:          c.Host,
		RepoPath:      c.RepoPath,
		Number:        int32(c.Number),
		ProjectName:   strPtr(c.ProjectName),
		Branch:        strPtr(c.Branch),
		Title:         strPtr(c.Title),
		Url:           c.URL,
		State:         api.ChangeRequestState(c.State),
		CiState:       state,
		CiManualState: manual,
		CiUrl:         strPtr(c.CIURL),
		CiRunId:       strPtr(c.CIRunID),
		Source:        api.ChangeRequestSource(c.Source),
		UpdatedAt:     c.UpdatedAt,
	}
}

func ChangeRequestsToAPI(items []domain.ChangeRequest) []api.ChangeRequest {
	out := make([]api.ChangeRequest, 0, len(items))
	for _, c := range items {
		out = append(out, ChangeRequestToAPI(c))
	}
	return out
}

func ChangeRequestsToAPIOpt(items []domain.ChangeRequest) []api.ChangeRequest {
	if len(items) == 0 {
		return nil
	}
	return ChangeRequestsToAPI(items)
}

func WorkspaceForgeIssuesToAPI(items []domain.WorkspaceForgeIssue) []api.WorkspaceForgeIssue {
	if len(items) == 0 {
		return nil
	}
	out := make([]api.WorkspaceForgeIssue, 0, len(items))
	for _, item := range items {
		out = append(out, api.WorkspaceForgeIssue{
			Provider:    api.ForgeProvider(item.Provider),
			Host:        item.Host,
			ProjectName: strPtr(item.ProjectName),
			Status:      api.ForgeHostStatusKind(item.Status),
			Message:     item.Message,
		})
	}
	return out
}

func NodeForgeStatusToAPI(s domain.NodeForgeStatus) api.NodeForgeStatusResponse {
	providers := make([]api.ForgeProviderStatus, 0, len(s.Providers))
	for _, p := range s.Providers {
		hosts := make([]api.ForgeHostStatus, 0, len(p.Hosts))
		for _, h := range p.Hosts {
			var detected *bool
			if h.DetectedFromRepos {
				v := true
				detected = &v
			}
			hosts = append(hosts, api.ForgeHostStatus{
				Host:              h.Host,
				Status:            api.ForgeHostStatusKind(h.Status),
				Username:          strPtr(h.Username),
				Protocol:          strPtr(h.Protocol),
				DetectedFromRepos: detected,
				Message:           strPtr(h.Message),
				TokenUrl:          strPtr(h.TokenURL),
			})
		}
		var env map[string]string
		if len(p.Env) > 0 {
			env = maps.Clone(p.Env)
		}
		providers = append(providers, api.ForgeProviderStatus{
			Provider:     api.ForgeProvider(p.Provider),
			Binary:       p.Binary,
			Installed:    p.Installed,
			ResolvedPath: strPtr(p.ResolvedPath),
			Version:      strPtr(p.Version),
			InstallHint:  strPtr(p.InstallHint),
			Env:          env,
			Hosts:        hosts,
		})
	}
	return api.NodeForgeStatusResponse{
		Providers: providers,
		CheckedAt: s.CheckedAt,
	}
}

func ForgeConfigFromAPI(req api.UpdateForgeConfigRequest) domain.NodeForgeConfig {
	out := domain.NodeForgeConfig{
		Providers: make(map[domain.ForgeProvider]domain.ForgeProviderConfig, len(req.Providers)),
	}
	for rawProv, pcfg := range req.Providers {
		bin := ""
		if pcfg.Binary != nil {
			bin = *pcfg.Binary
		}
		out.Providers[domain.ForgeProvider(rawProv)] = domain.ForgeProviderConfig{
			Binary: bin,
			Env:    maps.Clone(pcfg.Env),
		}
	}
	return out
}

func ForgeAuthLoginFromAPI(req api.ForgeAuthLoginRequest) domain.ForgeAuthLoginCmd {
	proto := ""
	if req.GitProtocol != nil {
		proto = string(*req.GitProtocol)
	}
	return domain.ForgeAuthLoginCmd{
		Provider:    domain.ForgeProvider(req.Provider),
		Host:        req.Host,
		Token:       req.Token,
		GitProtocol: proto,
	}
}

func ForgeAuthLogoutFromAPI(req api.ForgeAuthLogoutRequest) domain.ForgeAuthLogoutCmd {
	return domain.ForgeAuthLogoutCmd{
		Provider: domain.ForgeProvider(req.Provider),
		Host:     req.Host,
	}
}

func ProjectFileSearchResultToAPI(r domain.ProjectFileSearchResult) api.ProjectFileSearchResponse {
	files := make([]api.ProjectFileMatch, 0, len(r.Files))
	for _, f := range r.Files {
		files = append(files, api.ProjectFileMatch{
			ProjectName: f.ProjectName,
			Path:        f.Path,
			FullPath:    f.FullPath,
		})
	}
	return api.ProjectFileSearchResponse{
		Files:     files,
		Truncated: r.Truncated,
	}
}

func HarnessCommandCatalogToAPI(c domain.HarnessCommandCatalog) api.HarnessCommandCatalogResponse {
	cmds := make([]api.HarnessCommandItem, 0, len(c.Commands))
	for _, item := range c.Commands {
		cmds = append(cmds, api.HarnessCommandItem{
			Name:        item.Name,
			Command:     item.Command,
			Kind:        api.HarnessCommandKind(item.Kind),
			Source:      item.Source,
			OwnerLabel:  item.OwnerLabel,
			ActionHint:  item.ActionHint,
			Description: strPtr(item.Description),
		})
	}
	return api.HarnessCommandCatalogResponse{
		Harness:  c.Harness,
		Commands: cmds,
	}
}

func HandoffSessionResultToAPI(r domain.HandoffSessionResult) api.HandoffSessionResponse {
	strategy := api.HandoffStrategy(r.Strategy)
	if !strategy.Valid() {
		strategy = api.HandoffStrategyFull
	}
	return api.HandoffSessionResponse{
		Session:          SessionToAPI(r.Session),
		Strategy:         strategy,
		TranscriptPath:   r.TranscriptPath,
		IncludedMessages: max(r.IncludedMessages, 0),
		OmittedMessages:  max(r.OmittedMessages, 0),
	}
}

func ForkSessionResultToAPI(r domain.ForkSessionResult) api.ForkSessionResponse {
	strategy := api.ForkStrategy(r.Strategy)
	if !strategy.Valid() {
		strategy = api.ForkStrategyHandoff
	}
	return api.ForkSessionResponse{
		Session:          SessionToAPI(r.Session),
		Strategy:         strategy,
		PrefillText:      strPtr(r.PrefillText),
		TranscriptPath:   strPtr(r.TranscriptPath),
		IncludedMessages: max(r.IncludedMessages, 0),
		OmittedMessages:  max(r.OmittedMessages, 0),
	}
}
