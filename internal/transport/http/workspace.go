package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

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
		Base:    derefStr(req.Params.Base),
		Commit:  derefStr(req.Params.Commit),
	}
	if req.Params.Mode != nil {
		opts.Mode = domain.DiffMode(*req.Params.Mode)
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

type peerGitRefFileRouter interface {
	ReadFileAtRef(ctx context.Context, nodeID, sessionID, reqPath, ref string) (domain.FileContent, error)
}

func (s *Server) ReadSessionFile(ctx context.Context, req api.ReadSessionFileRequestObject) (api.ReadSessionFileResponseObject, error) {
	if strings.TrimSpace(req.Params.Path) == "" {
		return nil, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	ref := strings.TrimSpace(derefStr(req.Params.Ref))
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var fc domain.FileContent
	if isLocal {
		if ref != "" {
			svc, ok := s.engine.(domain.GitRefFileService)
			if !ok {
				return nil, domain.ErrUnsupportedCapability
			}
			fc, err = svc.ReadFileAtRef(ctx, req.Id, req.Params.Path, ref)
		} else {
			fc, err = s.engine.ReadFile(ctx, req.Id, req.Params.Path)
		}
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		if ref != "" {
			refPeers, ok := peers.(peerGitRefFileRouter)
			if !ok {
				return nil, domain.ErrUnsupportedCapability
			}
			fc, err = refPeers.ReadFileAtRef(ctx, req.NodeId, req.Id, req.Params.Path, ref)
		} else {
			fc, err = peers.ReadFile(ctx, req.NodeId, req.Id, req.Params.Path)
		}
	}
	if err != nil {
		return nil, err
	}
	return api.ReadSessionFile200JSONResponse(convert.FileContentToAPI(fc)), nil
}

type uploadedFile struct {
	filename string
	mimeType string
	data     []byte
}

func (s *Server) readMultipartUpload(body *multipart.Reader) (uploadedFile, error) {
	if body == nil {
		return uploadedFile{}, fmt.Errorf("%w: multipart body is required", domain.ErrBadRequest)
	}
	for {
		part, err := body.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return uploadedFile{}, fmt.Errorf("%w: read multipart part: %w", domain.ErrBadRequest, err)
		}
		if part.FormName() != "file" && part.FileName() == "" {
			_ = part.Close()
			continue
		}
		filename := part.FileName()
		if filename == "" {
			filename = "upload.bin"
		}
		mimeType := part.Header.Get("Content-Type")
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		limited := io.LimitReader(part, s.maxUploadBytes+1)
		buf, readErr := io.ReadAll(limited)
		_ = part.Close()
		if readErr != nil {
			return uploadedFile{}, fmt.Errorf("%w: read upload file: %w", domain.ErrBadRequest, readErr)
		}
		if int64(len(buf)) > s.maxUploadBytes {
			return uploadedFile{}, domain.ErrPayloadTooLarge
		}
		return uploadedFile{
			filename: filename,
			mimeType: mimeType,
			data:     buf,
		}, nil
	}
	return uploadedFile{}, fmt.Errorf("%w: multipart field 'file' is required", domain.ErrBadRequest)
}

func (s *Server) UploadSessionFile(ctx context.Context, req api.UploadSessionFileRequestObject) (api.UploadSessionFileResponseObject, error) {
	file, err := s.readMultipartUpload(req.Body)
	if err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.SaveUpload(ctx, req.Id, file.filename, file.mimeType, bytes.NewReader(file.data))
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.SaveUpload(ctx, req.NodeId, req.Id, file.filename, file.mimeType, bytes.NewReader(file.data))
	}
	if err != nil {
		return nil, err
	}
	return api.UploadSessionFile201JSONResponse(convert.AttachmentRefToAPI(att)), nil
}

func (s *Server) GetSessionUpload(ctx context.Context, req api.GetSessionUploadRequestObject) (api.GetSessionUploadResponseObject, error) {
	if strings.TrimSpace(req.Id) == "" || strings.TrimSpace(req.AttachmentId) == "" {
		return nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.GetUpload(ctx, req.Id, req.AttachmentId)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.GetUpload(ctx, req.NodeId, req.Id, req.AttachmentId)
	}
	if err != nil {
		return nil, err
	}
	if err := att.ValidateUploadRef(req.AttachmentId, nil); err != nil {
		return nil, invalidReceiptError(isLocal, err.Error())
	}
	return api.GetSessionUpload200JSONResponse(convert.AttachmentRefToAPI(att)), nil
}

func (s *Server) PutSessionUpload(ctx context.Context, req api.PutSessionUploadRequestObject) (api.PutSessionUploadResponseObject, error) {
	if strings.TrimSpace(req.Id) == "" || strings.TrimSpace(req.AttachmentId) == "" {
		return nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	file, err := s.readMultipartUpload(req.Body)
	if err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.PutUpload(ctx, req.Id, req.AttachmentId, file.filename, file.mimeType, bytes.NewReader(file.data))
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.PutUpload(ctx, req.NodeId, req.Id, req.AttachmentId, file.filename, file.mimeType, bytes.NewReader(file.data))
	}
	if err != nil {
		return nil, err
	}
	size := int64(len(file.data))
	if err := att.ValidateUploadRef(req.AttachmentId, &size); err != nil {
		return nil, invalidReceiptError(isLocal, err.Error())
	}
	return api.PutSessionUpload200JSONResponse(convert.AttachmentRefToAPI(att)), nil
}

type peerUploadContentRouter interface {
	ReadUploadContent(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, []byte, error)
}

var safeInlineRasterMimes = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/webp": {},
	"image/gif":  {},
	"image/bmp":  {},
	"image/avif": {},
}

// HandleGetSessionUploadContent streams verified raw bytes for a previously uploaded
// attachment so the UI can preview sent images and files safely.
func (s *Server) HandleGetSessionUploadContent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nodeID := chi.URLParam(r, "nodeId")
	sessionID := chi.URLParam(r, "id")
	attachmentID := chi.URLParam(r, "attachmentId")
	if strings.TrimSpace(nodeID) == "" || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		convert.WriteError(w, fmt.Errorf("%w: nodeId, sessionId, and attachmentId are required", domain.ErrBadRequest))
		return
	}

	isLocal, err := s.isLocalNode(ctx, nodeID)
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	var (
		att  domain.AttachmentRef
		data []byte
	)
	if isLocal {
		svc, ok := s.engine.(domain.UploadContentService)
		if !ok {
			convert.WriteError(w, domain.ErrUnsupportedCapability)
			return
		}
		att, data, err = svc.ReadUploadContent(ctx, sessionID, attachmentID)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			convert.WriteError(w, pErr)
			return
		}
		contentPeers, ok := peers.(peerUploadContentRouter)
		if !ok {
			convert.WriteError(w, domain.ErrUnsupportedCapability)
			return
		}
		att, data, err = contentPeers.ReadUploadContent(ctx, nodeID, sessionID, attachmentID)
	}
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	mediaType, _, _ := mime.ParseMediaType(att.MimeType)
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	disposition := "attachment"
	contentType := "application/octet-stream"
	if _, ok := safeInlineRasterMimes[mediaType]; ok {
		contentType = mediaType
		disposition = "inline"
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": att.Name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
