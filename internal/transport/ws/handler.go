package ws

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const (
	defaultSendBufferSize = 128
	defaultWriteTimeout   = 5 * time.Second
	defaultReadLimit      = 4 << 20 // 4 MiB
)

// PeerRouter is the narrow peer hub dependency consumed by the WebSocket handler.
type PeerRouter interface {
	ListPeerNodes(ctx context.Context) ([]domain.NodeInfo, error)
	FetchShellSnapshot(ctx context.Context, nodeID string) (domain.ShellSnapshot, error)
	SubscribeSession(ctx context.Context, nodeID, sessionID, afterEpoch string, afterSeq int64) (domain.SessionSubscription, error)
	SubscribeHubEvents(fn peer.HubEventListener) func()
}

// Config configures the browser WebSocket /api/ws handler.
type Config struct {
	AuthStore      domain.AuthPeerStore
	Engine         domain.EngineService
	Peers          PeerRouter
	AllowedOrigins []string
	SendBufferSize int
	WriteTimeout   time.Duration
	Logger         *slog.Logger
}

// Handler upgrades and multiplexes browser /api/ws connections across local and peer nodes.
type Handler struct {
	authStore      domain.AuthPeerStore
	engine         domain.EngineService
	peers          PeerRouter
	allowedOrigins []string
	sendBufferSize int
	writeTimeout   time.Duration
	logger         *slog.Logger

	mu            sync.Mutex
	clients       map[*client]string
	closed        bool
	cachedLocalID string
}

// NewHandler constructs a multiplexed browser WebSocket handler.
func NewHandler(cfg Config) *Handler {
	bufSize := cfg.SendBufferSize
	if bufSize <= 0 {
		bufSize = defaultSendBufferSize
	}
	writeTimeout := cfg.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = defaultWriteTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var allowedOrigins []string
	if len(cfg.AllowedOrigins) > 0 {
		allowedOrigins = append([]string(nil), cfg.AllowedOrigins...)
	}
	return &Handler{
		authStore:      cfg.AuthStore,
		engine:         cfg.Engine,
		peers:          cfg.Peers,
		allowedOrigins: allowedOrigins,
		sendBufferSize: bufSize,
		writeTimeout:   writeTimeout,
		logger:         logger,
		clients:        make(map[*client]string),
	}
}

// ServeHTTP upgrades an HTTP request to a multiplexed browser WebSocket connection.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  h.allowedOrigins,
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(defaultReadLimit)

	principal, _ := auth.PrincipalFromContext(r.Context())
	c := newClient(h, conn)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	h.clients[c] = principal.SessionID
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
	}()

	// Registration precedes the fresh read. A concurrent revoke either sees
	// this client or has already committed before the check.
	if principal.SessionID != "" {
		active, err := h.authStore.AuthSessionActive(r.Context(), principal.SessionID)
		if err != nil {
			c.shutdown(websocket.StatusInternalError, "session check failed")
		} else if !active {
			c.shutdown(statusSessionRevoked, "session revoked")
		}
	}
	c.run(r.Context())
}

const statusSessionRevoked websocket.StatusCode = 4001

// DisconnectSession stops all browser tabs authenticated by this session.
func (h *Handler) DisconnectSession(id string) {
	if id == "" {
		return
	}
	h.mu.Lock()
	var clients []*client
	for c, sessionID := range h.clients {
		if id == sessionID {
			clients = append(clients, c)
		}
	}
	h.mu.Unlock()
	for _, c := range clients {
		c.shutdown(statusSessionRevoked, "session revoked")
	}
}

// Close terminates all active browser WebSocket connections.
func (h *Handler) Close() error {
	h.mu.Lock()
	h.closed = true
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	for _, c := range clients {
		c.shutdown(websocket.StatusGoingAway, "server shutting down")
	}
	return nil
}

type nodeMetaProvider interface {
	NodeMeta(ctx context.Context) (domain.NodeMeta, error)
}

func (h *Handler) localNodeID(ctx context.Context) string {
	if h.engine == nil {
		return ""
	}
	h.mu.Lock()
	cached := h.cachedLocalID
	h.mu.Unlock()
	if cached != "" {
		return cached
	}

	var id string
	if metaProvider, ok := h.engine.(nodeMetaProvider); ok {
		meta, err := metaProvider.NodeMeta(ctx)
		if err != nil {
			return ""
		}
		id = meta.NodeID
	} else {
		info, err := h.engine.NodeInfo(ctx)
		if err != nil {
			return ""
		}
		id = info.NodeID
	}

	if id != "" {
		h.mu.Lock()
		if h.cachedLocalID == "" {
			h.cachedLocalID = id
		}
		h.mu.Unlock()
	}
	return id
}
