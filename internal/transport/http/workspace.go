package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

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

type peerRelativeFileResolverRouter interface {
	ResolveSessionFile(ctx context.Context, nodeID, sessionID, reqPath string) (domain.ResolveSessionFileResult, error)
}

func (s *Server) ResolveSessionFile(ctx context.Context, req api.ResolveSessionFileRequestObject) (api.ResolveSessionFileResponseObject, error) {
	if strings.TrimSpace(req.Params.Path) == "" {
		return nil, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.ResolveSessionFileResult
	if isLocal {
		svc, ok := s.engine.(domain.RelativeFileResolverService)
		if !ok {
			return api.ResolveSessionFile501JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: domain.ErrUnsupportedCapability.Error(),
			}, nil
		}
		res, err = svc.ResolveSessionFile(ctx, req.Id, req.Params.Path)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		resolverPeers, ok := peers.(peerRelativeFileResolverRouter)
		if !ok {
			return api.ResolveSessionFile501JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: domain.ErrUnsupportedCapability.Error(),
			}, nil
		}
		res, err = resolverPeers.ResolveSessionFile(ctx, req.NodeId, req.Id, req.Params.Path)
	}
	if err != nil {
		if errors.Is(err, domain.ErrUnsupportedCapability) {
			return api.ResolveSessionFile501JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, err
	}
	return api.ResolveSessionFile200JSONResponse(convert.ResolveSessionFileResultToAPI(res)), nil
}

type uploadedFileStream struct {
	filename string
	mimeType string
	part     *multipart.Part
	reader   *boundedUploadStreamReader
}

func (u *uploadedFileStream) Close() error {
	if u == nil || u.part == nil {
		return nil
	}
	return u.part.Close()
}

type uploadResponseControllerKey struct{}

type uploadAbortState struct {
	mu      sync.Mutex
	rc      *http.ResponseController
	aborted bool
	done    bool
}

func attachUploadResponseController(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
	switch operationID {
	case "UploadSessionFile", "PutSessionUpload", "AcceptCommandUpload":
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			var state *uploadAbortState
			if w != nil {
				state = &uploadAbortState{rc: http.NewResponseController(w)}
				ctx = context.WithValue(ctx, uploadResponseControllerKey{}, state)
			}
			resp, err := next(ctx, w, r, request)
			if state != nil {
				state.mu.Lock()
				state.done = true
				if state.aborted {
					// An expired read deadline leaves the underlying connection unreadable for
					// subsequent keep-alive requests; clear it and close this connection cleanly.
					w.Header().Set("Connection", "close")
					_ = state.rc.SetReadDeadline(time.Time{})
				}
				state.mu.Unlock()
			}
			return resp, err
		}
	default:
		return next
	}
}

func uploadAbortController(ctx context.Context) *uploadAbortState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(uploadResponseControllerKey{}).(*uploadAbortState)
	return state
}

type boundedUploadStreamReader struct {
	r     io.Reader
	limit int64
	read  int64
	abort *uploadAbortState
}

// AbortRead unblocks a stalled HTTP upload body read by expiring the
// connection read deadline instead of closing multipart.Part concurrently.
func (b *boundedUploadStreamReader) AbortRead(error) {
	if b == nil || b.abort == nil {
		return
	}
	b.abort.mu.Lock()
	defer b.abort.mu.Unlock()
	if b.abort.done || b.abort.rc == nil {
		return
	}
	b.abort.aborted = true
	_ = b.abort.rc.SetReadDeadline(time.Now())
}

func (b *boundedUploadStreamReader) Read(p []byte) (int, error) {
	if b.limit > 0 && b.read >= b.limit {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, domain.ErrPayloadTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if b.limit > 0 {
		remaining := b.limit - b.read
		if int64(len(p)) > remaining+1 {
			p = p[:remaining+1]
		}
	}
	n, err := b.r.Read(p)
	if n > 0 {
		if b.limit > 0 && b.read+int64(n) > b.limit {
			return 0, domain.ErrPayloadTooLarge
		}
		b.read += int64(n)
	}
	return n, err
}

func (s *Server) openMultipartUpload(ctx context.Context, body *multipart.Reader) (*uploadedFileStream, error) {
	if body == nil {
		return nil, fmt.Errorf("%w: multipart body is required", domain.ErrBadRequest)
	}
	for {
		part, err := body.NextPart()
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
		filename := part.FileName()
		if filename == "" {
			filename = "upload.bin"
		}
		mimeType := part.Header.Get("Content-Type")
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		return &uploadedFileStream{
			filename: filename,
			mimeType: mimeType,
			part:     part,
			reader: &boundedUploadStreamReader{
				r:     part,
				limit: s.maxUploadBytes,
				abort: uploadAbortController(ctx),
			},
		}, nil
	}
	return nil, fmt.Errorf("%w: multipart field 'file' is required", domain.ErrBadRequest)
}

func (s *Server) UploadSessionFile(ctx context.Context, req api.UploadSessionFileRequestObject) (_ api.UploadSessionFileResponseObject, retErr error) {
	file, err := s.openMultipartUpload(ctx, req.Body)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr == nil {
			_ = file.Close()
		}
	}()

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.SaveUpload(ctx, req.Id, file.filename, file.mimeType, file.reader)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.SaveUpload(ctx, req.NodeId, req.Id, file.filename, file.mimeType, file.reader)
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

func (s *Server) PutSessionUpload(ctx context.Context, req api.PutSessionUploadRequestObject) (_ api.PutSessionUploadResponseObject, retErr error) {
	if strings.TrimSpace(req.Id) == "" || strings.TrimSpace(req.AttachmentId) == "" {
		return nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	file, err := s.openMultipartUpload(ctx, req.Body)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr == nil {
			_ = file.Close()
		}
	}()

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var att domain.AttachmentRef
	if isLocal {
		att, err = s.engine.PutUpload(ctx, req.Id, req.AttachmentId, file.filename, file.mimeType, file.reader)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		att, err = peers.PutUpload(ctx, req.NodeId, req.Id, req.AttachmentId, file.filename, file.mimeType, file.reader)
	}
	if err != nil {
		return nil, err
	}
	size := file.reader.read
	if err := att.ValidateUploadRef(req.AttachmentId, &size); err != nil {
		return nil, invalidReceiptError(isLocal, err.Error())
	}
	return api.PutSessionUpload200JSONResponse(convert.AttachmentRefToAPI(att)), nil
}

type peerUploadContentRouter interface {
	ReadUploadContent(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, []byte, error)
}

type peerUploadStreamRouter interface {
	OpenUploadContent(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, io.ReadCloser, error)
}

type peerFileStreamRouter interface {
	OpenFileContent(ctx context.Context, nodeID, sessionID, reqPath, ref string) (domain.FileStream, error)
}

const (
	htmlPreviewCSP   = "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; media-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
	svgPreviewCSP    = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
	rasterPreviewCSP = "sandbox; frame-ancestors 'self'"
)

var safeInlineRasterMimes = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/webp": {},
	"image/gif":  {},
	"image/bmp":  {},
	"image/avif": {},
}

// HandleGetSessionUploadContent streams verified raw bytes for a previously uploaded
// attachment so the UI can preview or download sent images and files safely.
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
		att    domain.AttachmentRef
		reader io.ReadCloser
		data   []byte
	)
	if isLocal {
		if svc, ok := s.engine.(domain.UploadStreamService); ok {
			att, reader, err = svc.OpenUploadContent(ctx, sessionID, attachmentID)
		} else if svc, ok := s.engine.(domain.UploadContentService); ok {
			att, data, err = svc.ReadUploadContent(ctx, sessionID, attachmentID)
		} else {
			convert.WriteError(w, domain.ErrUnsupportedCapability)
			return
		}
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			convert.WriteError(w, pErr)
			return
		}
		if streamPeers, ok := peers.(peerUploadStreamRouter); ok {
			att, reader, err = streamPeers.OpenUploadContent(ctx, nodeID, sessionID, attachmentID)
		} else if contentPeers, ok := peers.(peerUploadContentRouter); ok {
			att, data, err = contentPeers.ReadUploadContent(ctx, nodeID, sessionID, attachmentID)
		} else {
			convert.WriteError(w, domain.ErrUnsupportedCapability)
			return
		}
	}
	if err != nil {
		convert.WriteError(w, err)
		return
	}
	if reader != nil {
		defer func() { _ = reader.Close() }()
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
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": att.Name}))
	if reader != nil {
		if att.SizeBytes >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(att.SizeBytes, 10))
		}
		w.WriteHeader(http.StatusOK)
		streamToResponseWriter(w, reader)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// HandleGetSessionFileContent streams an authorized session, project, or host file
// (working tree or Git revision) of unlimited size for download or isolated preview.
func (s *Server) HandleGetSessionFileContent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nodeID := chi.URLParam(r, "nodeId")
	sessionID := chi.URLParam(r, "id")
	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))

	if strings.TrimSpace(nodeID) == "" || strings.TrimSpace(sessionID) == "" || reqPath == "" {
		convert.WriteError(w, fmt.Errorf("%w: nodeId, sessionId, and path are required", domain.ErrBadRequest))
		return
	}
	if mode != "" && mode != "download" && mode != "preview" {
		convert.WriteError(w, fmt.Errorf("%w: mode must be download or preview", domain.ErrBadRequest))
		return
	}

	isLocal, err := s.isLocalNode(ctx, nodeID)
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	var stream domain.FileStream
	if isLocal {
		svc, ok := s.engine.(domain.FileContentService)
		if !ok {
			writeFileContentError(w, domain.ErrUnsupportedCapability)
			return
		}
		stream, err = svc.OpenFileContent(ctx, sessionID, reqPath, ref)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			convert.WriteError(w, pErr)
			return
		}
		streamPeers, ok := peers.(peerFileStreamRouter)
		if !ok {
			writeFileContentError(w, domain.ErrUnsupportedCapability)
			return
		}
		stream, err = streamPeers.OpenFileContent(ctx, nodeID, sessionID, reqPath, ref)
	}
	if err != nil {
		writeFileContentError(w, err)
		return
	}
	defer func() { _ = stream.Reader.Close() }()

	filename := strings.TrimSpace(stream.Name)
	if filename == "" {
		filename = path.Base(strings.ReplaceAll(reqPath, "\\", "/"))
	}
	if filename == "" || filename == "." || filename == "/" {
		filename = "download.bin"
	}

	contentType, disposition, csp := resolveFileContentHeaders(filename, stream.MimeType, mode == "preview")
	if disposition == "inline" {
		w.Header().Del("X-Frame-Options")
	} else {
		w.Header().Set("X-Frame-Options", "DENY")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": filename}))
	if stream.SizeBytes >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(stream.SizeBytes, 10))
	}

	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	streamToResponseWriter(w, stream.Reader)
}

func resolveFileContentHeaders(filename, detectedMime string, preview bool) (contentType, disposition, csp string) {
	if !preview {
		return "application/octet-stream", "attachment", "sandbox"
	}
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8", "inline", htmlPreviewCSP
	case ".svg":
		return "image/svg+xml", "inline", svgPreviewCSP
	}
	mediaType, _, _ := mime.ParseMediaType(detectedMime)
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if _, ok := safeInlineRasterMimes[mediaType]; ok {
		return mediaType, "inline", rasterPreviewCSP
	}
	return "application/octet-stream", "attachment", "sandbox"
}

func writeFileContentError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrUnsupportedCapability) {
		convert.WriteErrorResponse(w, http.StatusNotImplemented, api.ErrorResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		})
		return
	}
	convert.WriteError(w, err)
}

func streamToResponseWriter(w http.ResponseWriter, src io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 64<<10)
	for {
		n, readErr := src.Read(buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			// Abort the response so HTTP/1.1 chunked or HTTP/2 clients observe an
			// incomplete stream instead of a clean HTTP 200 completion.
			panic(http.ErrAbortHandler)
		}
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			_ = rc.Flush()
		}
		if errors.Is(readErr, io.EOF) {
			return
		}
	}
}
