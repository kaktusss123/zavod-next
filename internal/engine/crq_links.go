package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type changeRequestLinks interface {
	SetSessionChangeRequestLink(ctx context.Context, sessionID string, item domain.ChangeRequest, linked bool) (int64, bool, error)
	PruneLegacySessionChangeRequests(ctx context.Context, sessionID string, discard []domain.ChangeRequest) (int64, bool, error)
}

func (e *Engine) pruneLegacyCRQs(ctx context.Context, id string, discard []domain.ChangeRequest) error {
	links, ok := e.crqs.(changeRequestLinks)
	if !ok {
		return nil
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	seq, changed, err := links.PruneLegacySessionChangeRequests(ctx, id, discard)
	if err == nil && changed {
		e.publishShellUpsert(id, seq)
	}
	return err
}

func (e *Engine) SetSessionChangeRequestLink(ctx context.Context, id, raw string, linked bool) ([]domain.ChangeRequest, error) {
	links, ok := e.crqs.(changeRequestLinks)
	if !ok || e.forge == nil {
		return nil, fmt.Errorf("%w: change request links unavailable", domain.ErrBadRequest)
	}
	if _, err := e.store.GetSession(ctx, id); err != nil {
		return nil, err
	}
	gh, gl := e.forge.KnownHosts()
	ref, ok := (crqHosts{gh, gl}).link(raw)
	if !ok {
		return nil, fmt.Errorf("%w: expected one pull request or merge request URL", domain.ErrBadRequest)
	}
	item := crqEvidence{ref, domain.ChangeRequestSourceManual}.stub("")
	if linked {
		item.ProjectName = e.mapSessionRemotesToProjects(ctx, id)[remoteRepoKey(ref.Host, ref.RepoPath)]
	}
	e.commitPublishMu.Lock()
	seq, changed, err := links.SetSessionChangeRequestLink(ctx, id, item, linked)
	if err == nil && changed {
		e.publishShellUpsert(id, seq)
	}
	e.commitPublishMu.Unlock()
	if err != nil {
		return nil, err
	}
	if linked {
		e.scheduleSessionCRQRefresh(id)
	}
	return e.crqs.ListSessionChangeRequests(ctx, id)
}
