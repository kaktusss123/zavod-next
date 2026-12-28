package zavodmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/atlassian"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxAtlassianRequestBytes = 32 << 10
	maxAtlassianMutateBytes  = 256 << 10
	maxSessionRequestBytes   = 1 << 20
	maxBridgeResponseBytes   = 4 << 20
)

// SessionRouter is the narrow node-routing port required by Bridge for session tools.
type SessionRouter interface {
	ResolveNodeID(ctx context.Context, nodeID string) (string, bool, error)
	ListNodes(ctx context.Context, refresh bool) (string, []domain.NodeInfo, error)
	ListKnownNodes(ctx context.Context) (string, []domain.NodeInfo, error)
	ListProjectPaths(ctx context.Context, nodeID string) ([]string, error)
	ListSessions(ctx context.Context, nodeID string, filter domain.SessionListFilter) ([]domain.SessionSummary, error)
	GetSessionDetail(ctx context.Context, nodeID, sessionID string) (domain.SessionDetail, error)
	ReadSessionMessages(ctx context.Context, nodeID, sessionID string, opts domain.ReadSessionMessagesOpts) (domain.SessionMessagesPage, error)
	CreateSession(ctx context.Context, nodeID string, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error)
	SubmitInput(ctx context.Context, nodeID string, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error)
	SteerSession(ctx context.Context, nodeID string, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error)
	PatchSession(ctx context.Context, nodeID string, cmd domain.PatchSessionCmd) (domain.Session, error)
	StopSession(ctx context.Context, nodeID, sessionID string) error
	RestartSession(ctx context.Context, nodeID, sessionID string) error
}

// SubagentCoordinator manages parent-child external subagent streams and wake watchers.
type SubagentCoordinator interface {
	RegisterExternalSubagent(ctx context.Context, spec domain.ExternalSubagentSpec) (string, error)
	MarkSubagentLaunchFailed(ctx context.Context, parentSessionID, streamID string) error
	RewatchSubagent(ctx context.Context, parentSessionID, targetNodeID, targetSessionID string) (bool, error)
}

type Bridge struct {
	Path       string
	server     *http.Server
	service    *atlassian.Service
	getSession func(context.Context, string) (domain.Session, error)

	routerMu          sync.RWMutex
	router            SessionRouter
	subagents         SubagentCoordinator
	sessionAccessMode func() domain.MCPSessionAccessMode
}

type request struct {
	SessionDir string          `json:"sessionDir"`
	Query      atlassian.Query `json:"query"`
}

type mutateRequest struct {
	SessionDir string             `json:"sessionDir"`
	Mutation   atlassian.Mutation `json:"mutation"`
}

type bridgeCapabilities struct {
	Products       map[string][]string         `json:"products"`
	ProductAccess  map[string]string           `json:"productAccess,omitempty"`
	Sessions       bool                        `json:"sessions"`
	SessionsAccess domain.MCPSessionAccessMode `json:"sessionsAccess,omitempty"`
}

type sessionAction string

const (
	actionSchedules      sessionAction = "schedules"
	actionScheduleChange sessionAction = "schedule_change"
	actionListNodes      sessionAction = "list_nodes"
	actionListSessions   sessionAction = "list_sessions"
	actionGetSession     sessionAction = "get_session"
	actionCreateSession  sessionAction = "create_session"
	actionSendMessage    sessionAction = "send_message"
	actionControlSession sessionAction = "control_session"
)

type sessionTarget struct {
	NodeID        string
	SessionID     string
	ControlAction string
}

// Listen starts the private local Unix socket bridge used by child `zavod mcp` processes.
// Use a short private directory because the node's data path can exceed the platform limit
// for a Unix socket address.
func Listen(service *atlassian.Service, getSession func(context.Context, string) (domain.Session, error)) (*Bridge, error) {
	dir, err := os.MkdirTemp("/tmp", "zavod-mcp-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	b := &Bridge{
		Path:       path,
		service:    service,
		getSession: getSession,
	}
	b.server = &http.Server{
		Handler:      http.HandlerFunc(b.serveHTTP),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 65 * time.Second,
		IdleTimeout:  10 * time.Second,
	}
	go func() { _ = b.server.Serve(ln) }()
	return b, nil
}

// SetRouter attaches (or replaces) the SessionRouter backing session MCP tools.
// Call before engine startup so auto-resumed sessions immediately see session tools.
func (b *Bridge) SetRouter(r SessionRouter) {
	if b == nil {
		return
	}
	b.routerMu.Lock()
	b.router = r
	b.routerMu.Unlock()
}

func (b *Bridge) getRouter() SessionRouter {
	if b == nil {
		return nil
	}
	b.routerMu.RLock()
	r := b.router
	b.routerMu.RUnlock()
	return r
}

// SetSubagentCoordinator attaches (or replaces) the SubagentCoordinator backing
// kind="subagent" delegation and follow-up re-watching.
func (b *Bridge) SetSubagentCoordinator(c SubagentCoordinator) {
	if b == nil {
		return
	}
	b.routerMu.Lock()
	b.subagents = c
	b.routerMu.Unlock()
}

func (b *Bridge) getSubagentCoordinator() SubagentCoordinator {
	if b == nil {
		return nil
	}
	b.routerMu.RLock()
	c := b.subagents
	b.routerMu.RUnlock()
	return c
}

// SetSessionAccessModeFunc registers a live callback returning the node's
// current MCP session tools access mode (full, read_only, or disabled).
func (b *Bridge) SetSessionAccessModeFunc(fn func() domain.MCPSessionAccessMode) {
	if b == nil {
		return
	}
	b.routerMu.Lock()
	b.sessionAccessMode = fn
	b.routerMu.Unlock()
}

func (b *Bridge) getSessionAccessMode() domain.MCPSessionAccessMode {
	if b == nil {
		return domain.MCPSessionAccessDisabled
	}
	b.routerMu.RLock()
	hasRouter := b.router != nil
	fn := b.sessionAccessMode
	b.routerMu.RUnlock()
	if !hasRouter {
		return domain.MCPSessionAccessDisabled
	}
	if fn == nil {
		return domain.MCPSessionAccessFull
	}
	switch mode := fn(); mode {
	case domain.MCPSessionAccessFull, domain.MCPSessionAccessReadOnly, domain.MCPSessionAccessDisabled:
		return mode
	default:
		return domain.MCPSessionAccessFull
	}
}

func (b *Bridge) Close() {
	if b == nil {
		return
	}
	_ = b.server.Close()
	_ = os.Remove(filepath.Dir(b.Path))
}

func (b *Bridge) validateCaller(ctx context.Context, sessionDir string) (domain.Session, bool) {
	if b.getSession == nil || !filepath.IsAbs(sessionDir) {
		return domain.Session{}, false
	}
	session, err := b.getSession(ctx, filepath.Base(sessionDir))
	if err != nil || session.DeletedAt != nil || session.WorkspaceDir != sessionDir {
		return domain.Session{}, false
	}
	return session, true
}

func validateSessionAccess(caller domain.Session, action sessionAction, target sessionTarget) error {
	if strings.TrimSpace(caller.ID) == "" || caller.DeletedAt != nil {
		return fmt.Errorf("%w: caller session unavailable", domain.ErrForbidden)
	}
	switch action {
	case actionSchedules, actionScheduleChange:
		if caller.Kind != domain.SessionKindUser {
			return domain.ErrForbidden
		}
		if caller.ArchivedAt != nil {
			return fmt.Errorf("%w: session is archived; only the operator can unarchive this session and enable schedules via «Автоматизации» → «Включить автоматизации»", domain.ErrForbidden)
		}
		return nil
	case actionListNodes, actionListSessions, actionCreateSession:
		return nil
	case actionGetSession, actionSendMessage:
		if strings.TrimSpace(target.SessionID) == "" {
			return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
		}
		return nil
	case actionControlSession:
		if strings.TrimSpace(target.SessionID) == "" {
			return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
		}
		switch strings.TrimSpace(strings.ToLower(target.ControlAction)) {
		case "stop", "restart", "archive", "unarchive", "patch":
			return nil
		case "delete", "respond_dialog":
			return fmt.Errorf("%w: action %q is not permitted via MCP", domain.ErrForbidden, target.ControlAction)
		default:
			return fmt.Errorf("%w: unsupported control action %q", domain.ErrBadRequest, target.ControlAction)
		}
	default:
		return fmt.Errorf("%w: action %q is not permitted", domain.ErrForbidden, action)
	}
}

func (b *Bridge) productsMap() (map[string][]string, map[string]string) {
	products := make(map[string][]string)
	access := make(map[string]string)
	if b.service == nil {
		return products, access
	}
	for _, c := range b.service.Status().Connections {
		products[c.Product] = c.Scope
		mode := c.AccessMode
		if mode == "" {
			mode = domain.AtlassianAccessReadOnly
		}
		access[c.Product] = mode
	}
	return products, access
}

func (b *Bridge) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/sessions/") {
		b.serveSessionRoute(w, r)
		return
	}
	if r.URL.Path == "/mutate" {
		b.serveAtlassianMutateRoute(w, r)
		return
	}
	b.serveAtlassianRoute(w, r)
}

func (b *Bridge) serveAtlassianMutateRoute(w http.ResponseWriter, r *http.Request) {
	var req mutateRequest
	if err := decodeBridgeBody(w, r, maxAtlassianMutateBytes, &req); err != nil {
		writeBridgeDecodeError(w, err)
		return
	}
	ctx := r.Context()
	if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
		http.Error(w, "session unavailable", http.StatusForbidden)
		return
	}
	if b.service == nil {
		http.Error(w, "Atlassian service unavailable", http.StatusBadRequest)
		return
	}
	res, err := b.service.Mutate(ctx, req.Mutation)
	if err != nil {
		if errors.Is(err, domain.ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
		http.Error(w, "session unavailable", http.StatusForbidden)
		return
	}
	writeBridgeJSON(w, res)
}

func (b *Bridge) serveAtlassianRoute(w http.ResponseWriter, r *http.Request) {
	var req request
	if err := decodeBridgeBody(w, r, maxAtlassianRequestBytes, &req); err != nil {
		writeBridgeDecodeError(w, err)
		return
	}
	ctx := r.Context()
	if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
		http.Error(w, "session unavailable", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/products":
		products, _ := b.productsMap()
		writeBridgeJSON(w, products)
	case "/capabilities":
		products, access := b.productsMap()
		sessionMode := b.getSessionAccessMode()
		writeBridgeJSON(w, bridgeCapabilities{
			Products:       products,
			ProductAccess:  access,
			Sessions:       sessionMode != domain.MCPSessionAccessDisabled,
			SessionsAccess: sessionMode,
		})
	case "/query":
		if b.service == nil {
			http.Error(w, "Atlassian service unavailable", http.StatusBadRequest)
			return
		}
		res, err := b.service.Query(ctx, req.Query)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
			http.Error(w, "session unavailable", http.StatusForbidden)
			return
		}
		writeBridgeJSON(w, res)
	case "/download-attachment":
		if b.service == nil {
			http.Error(w, "Atlassian service unavailable", http.StatusBadRequest)
			return
		}
		var (
			dl  atlassian.AttachmentDownload
			err error
		)
		switch req.Query.Operation {
		case "", atlassian.JiraAttachment:
			dl, err = b.service.DownloadJiraAttachment(ctx, req.Query.Key, req.Query.AttachmentID, req.SessionDir)
		case atlassian.ConfluenceAttachment:
			dl, err = b.service.DownloadConfluenceAttachment(ctx, req.Query.PageID, req.Query.AttachmentID, req.SessionDir)
		default:
			http.Error(w, "unknown attachment operation", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
			_ = os.Remove(dl.Path)
			http.Error(w, "session unavailable", http.StatusForbidden)
			return
		}
		writeBridgeJSON(w, dl)
	default:
		http.NotFound(w, r)
	}
}

func decodeBridgeBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes)).Decode(dst)
}

func writeBridgeDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		http.Error(w, "request payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "invalid request", http.StatusBadRequest)
}

func writeBridgeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeBridgeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, domain.ErrBadRequest), errors.Is(err, domain.ErrUnsupportedCapability):
		status = http.StatusBadRequest
	case errors.Is(err, domain.ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, domain.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, domain.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrQueuePaused), errors.Is(err, domain.ErrLaunchSuperseded):
		status = http.StatusConflict
	case errors.Is(err, domain.ErrPayloadTooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, domain.ErrPeerUncertain):
		status = http.StatusBadGateway
	case errors.Is(err, domain.ErrNodeOffline):
		status = http.StatusServiceUnavailable
	}
	http.Error(w, err.Error(), status)
}

type bridgeClient struct {
	sessionDir string
	client     *http.Client
}

func newBridgeClient(sessionDir, socket string) bridgeClient {
	return bridgeClient{sessionDir: sessionDir, client: &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
		Timeout:       65 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c bridgeClient) call(ctx context.Context, path string, q atlassian.Query) ([]byte, error) {
	return c.postJSON(ctx, path, request{SessionDir: c.sessionDir, Query: q}, maxAtlassianRequestBytes)
}

func (c bridgeClient) callMutate(ctx context.Context, m atlassian.Mutation) ([]byte, error) {
	return c.postJSON(ctx, "/mutate", mutateRequest{SessionDir: c.sessionDir, Mutation: m}, maxAtlassianMutateBytes)
}

func (c bridgeClient) callSession(ctx context.Context, path string, payload any) ([]byte, error) {
	return c.postJSON(ctx, path, payload, maxSessionRequestBytes)
}

func (c bridgeClient) postJSON(ctx context.Context, path string, body any, maxReqBytes int) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("invalid request payload")
	}
	if len(data) > maxReqBytes {
		return nil, fmt.Errorf("request payload exceeds %d byte limit", maxReqBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://zavod"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return nil, errors.New("local Zavod node unavailable")
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBridgeResponseBytes+1))
	if err != nil {
		return nil, errors.New("cannot read Zavod response")
	}
	if len(raw) > maxBridgeResponseBytes {
		return nil, errors.New("zavod response exceeds 4 MiB limit")
	}
	if res.StatusCode != http.StatusOK {
		msg := string(bytes.TrimSpace(raw))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		return nil, errors.New(msg)
	}
	if !json.Valid(raw) {
		return nil, errors.New("invalid Zavod response")
	}
	return raw, nil
}
