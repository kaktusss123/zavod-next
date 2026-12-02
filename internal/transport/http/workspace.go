package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func (s *Server) AttachProject(ctx context.Context, req api.AttachProjectRequestObject) (api.AttachProjectResponseObject, error) {
	if req.Body == nil || strings.TrimSpace(req.Body.Path) == "" {
		return nil, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var proj domain.ProjectRef
	var restartRequired bool
	if isLocal {
		proj, err = s.engine.AttachProject(ctx, req.Id, req.Body.Path)
		if err == nil {
			if view, vErr := s.engine.InspectWorkspace(ctx, req.Id); vErr == nil {
				restartRequired = view.SandboxRestartRequired
			}
		}
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		proj, err = peers.AttachProject(ctx, req.NodeId, req.Id, req.Body.Path)
		if err == nil {
			if view, vErr := peers.InspectWorkspace(ctx, req.NodeId, req.Id); vErr == nil {
				restartRequired = view.SandboxRestartRequired
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return api.AttachProject200JSONResponse{
		Project:                convert.ProjectRefToAPI(proj),
		SandboxRestartRequired: restartRequired,
	}, nil
}

func (s *Server) DetachProject(ctx context.Context, req api.DetachProjectRequestObject) (api.DetachProjectResponseObject, error) {
	if strings.TrimSpace(req.Params.Name) == "" {
		return nil, fmt.Errorf("%w: project name is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var restartRequired bool
	if isLocal {
		err = s.engine.DetachProject(ctx, req.Id, req.Params.Name)
		if err == nil {
			if view, vErr := s.engine.InspectWorkspace(ctx, req.Id); vErr == nil {
				restartRequired = view.SandboxRestartRequired
			}
		}
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.DetachProject(ctx, req.NodeId, req.Id, req.Params.Name)
		if err == nil {
			if view, vErr := peers.InspectWorkspace(ctx, req.NodeId, req.Id); vErr == nil {
				restartRequired = view.SandboxRestartRequired
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return api.DetachProject200JSONResponse{
		ProjectName:            req.Params.Name,
		SandboxRestartRequired: restartRequired,
	}, nil
}

func (s *Server) InspectWorkspace(ctx context.Context, req api.InspectWorkspaceRequestObject) (api.InspectWorkspaceResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var view domain.WorkspaceView
	if isLocal {
		view, err = s.engine.InspectWorkspace(ctx, req.Id)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		view, err = peers.InspectWorkspace(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.InspectWorkspace200JSONResponse(convert.WorkspaceViewToAPI(view)), nil
}

func (s *Server) GetLocalDiff(ctx context.Context, req api.GetLocalDiffRequestObject) (api.GetLocalDiffResponseObject, error) {
	opts := domain.DiffOpts{
		Project: derefStr(req.Params.Project),
		Cursor:  derefStr(req.Params.Cursor),
	}
	if req.Params.Limit != nil {
		opts.Limit = int(*req.Params.Limit)
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var diff domain.WorkspaceDiff
	if isLocal {
		diff, err = s.engine.LocalDiff(ctx, req.Id, opts)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		diff, err = peers.LocalDiff(ctx, req.NodeId, req.Id, opts)
	}
	if err != nil {
		return nil, err
	}
	return api.GetLocalDiff200JSONResponse(convert.WorkspaceDiffToAPI(diff)), nil
}

func (s *Server) ReadSessionFile(ctx context.Context, req api.ReadSessionFileRequestObject) (api.ReadSessionFileResponseObject, error) {
	if strings.TrimSpace(req.Params.Path) == "" {
		return nil, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var fc domain.FileContent
	if isLocal {
		fc, err = s.engine.ReadFile(ctx, req.Id, req.Params.Path)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		fc, err = peers.ReadFile(ctx, req.NodeId, req.Id, req.Params.Path)
	}
	if err != nil {
		return nil, err
	}
	return api.ReadSessionFile200JSONResponse(convert.FileContentToAPI(fc)), nil
}

func (s *Server) UploadSessionFile(ctx context.Context, req api.UploadSessionFileRequestObject) (api.UploadSessionFileResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: multipart body is required", domain.ErrBadRequest)
	}

	var (
		filename string
		mimeType string
		data     []byte
		found    bool
	)
	for {
		part, err := req.Body.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: read multipart part: %w", domain.ErrBadRequest, err)
		}
		if part.FormName() != "file" && part.FileName() == "" {
			_ = part.Close()
			continue
		}
		filename = part.FileName()
		if filename == "" {
			filename = "upload.bin"
		}
		mimeType = part.Header.Get("Content-Type")
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		limited := io.LimitReader(part, s.maxUploadBytes+1)
		buf, readErr := io.ReadAll(limited)
		_ = part.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: read upload file: %w", domain.ErrBadRequest, readErr)
		}
		if int64(len(buf)) > s.maxUploadBytes {
			return nil, domain.ErrPayloadTooLarge
		}
		data = buf
		found = true
		break
	}
	if !found {
		return nil, fmt.Errorf("%w: multipart field 'file' is required", domain.ErrBadRequest)
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.SaveUpload(ctx, req.Id, filename, mimeType, bytes.NewReader(data))
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.SaveUpload(ctx, req.NodeId, req.Id, filename, mimeType, bytes.NewReader(data))
	}
	if err != nil {
		return nil, err
	}
	return api.UploadSessionFile201JSONResponse(convert.AttachmentRefToAPI(att)), nil
}
