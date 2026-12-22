package transport

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/ws"
)

// Config configures the complete transport server (HTTP REST, browser WS, Peer Hub tunnel, Auth, and SPA).
type Config struct {
	Engine           domain.EngineService
	AuthStore        domain.AuthPeerStore
	PublicURL        string
	DirectPeer       *DirectPeerEndpoint
	OutboundManager  *peer.OutboundManager
	StaticFS         fs.FS
	TrustedLAN       bool
	AllowedOrigins   []string
	CookieName       string
	CookieMaxAge     time.Duration
	CookieSecure     bool
	MaxUploadBytes   int64
	WSSendBufferSize int
	WSWriteTimeout   time.Duration
	PeerWriteTimeout time.Duration
	PeerRPCTimeout   time.Duration
	PeerPingInterval time.Duration
	Logger           *slog.Logger
}

// Server owns the assembled HTTP router, Auth service, Peer Hub, and browser WS handler.
type Server struct {
	Router       chi.Router
	PeerOnly     http.Handler
	Auth         *auth.Service
	PeerHub      *peer.Hub
	NodeRouter   *NodeRouter
	Subagents    *SubagentCoordinator
	WS           *ws.Handler
	peerHandlers *peerHandlers
}

// NewServer builds the complete transport router ready to pass to http.Server.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Engine == nil {
		return nil, fmt.Errorf("%w: engine is required", domain.ErrBadRequest)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	localNodeIDFn := func(ctx context.Context) (string, error) {
		if metaProvider, ok := cfg.Engine.(interface {
			NodeMeta(context.Context) (domain.NodeMeta, error)
		}); ok {
			meta, err := metaProvider.NodeMeta(ctx)
			if err != nil {
				return "", err
			}
			return meta.NodeID, nil
		}
		info, err := cfg.Engine.NodeInfo(ctx)
		if err != nil {
			return "", err
		}
		return info.NodeID, nil
	}

	authSvc := auth.NewService(auth.Config{
		Store:        cfg.AuthStore,
		TrustedLAN:   cfg.TrustedLAN,
		CookieName:   cfg.CookieName,
		CookieMaxAge: cfg.CookieMaxAge,
		CookieSecure: cfg.CookieSecure,
	})

	var outboundLister func() []domain.NodeInfo
	if cfg.OutboundManager != nil {
		outboundLister = cfg.OutboundManager.ListOfflineNodeInfos
	}

	peerHub := peer.NewHub(peer.HubConfig{
		PublicURL:       cfg.PublicURL,
		Auth:            authSvc,
		Engine:          cfg.Engine,
		LocalNodeIDFunc: localNodeIDFn,
		OutboundLister:  outboundLister,
		WriteTimeout:    cfg.PeerWriteTimeout,
		RPCTimeout:      cfg.PeerRPCTimeout,
		PingInterval:    cfg.PeerPingInterval,
		MaxUploadBytes:  cfg.MaxUploadBytes,
		Logger:          logger,
	})

	// Ensure RevokePeer immediately drops any active peer tunnel.
	authSvc.SetOnPeerRevoked(peerHub.DisconnectPeer)

	wsHandler := ws.NewHandler(ws.Config{
		AuthStore:      cfg.AuthStore,
		Engine:         cfg.Engine,
		Peers:          peerHub,
		AllowedOrigins: cfg.AllowedOrigins,
		SendBufferSize: cfg.WSSendBufferSize,
		WriteTimeout:   cfg.WSWriteTimeout,
		Logger:         logger,
	})

	authSvc.SetOnAuthRevoked(wsHandler.DisconnectSession)

	pHandlers := newPeerHandlers(cfg.Engine, authSvc, cfg.AuthStore != nil, peerHub, cfg.OutboundManager)
	pHandlers.direct, pHandlers.publicURL = cfg.DirectPeer, cfg.PublicURL
	pHandlers.intake, _ = cfg.AuthStore.(domain.PeerIntakeStore)
	restSrv, err := httpapi.NewServer(httpapi.ServerConfig{
		Engine:         cfg.Engine,
		Peers:          peerHub,
		PeerCommands:   pHandlers,
		MaxUploadBytes: cfg.MaxUploadBytes,
	})
	if err != nil {
		return nil, err
	}

	localHubInfoFn := func(ctx context.Context) (auth.HubInfo, error) {
		if identityProvider, ok := cfg.Engine.(interface {
			NodeIdentity(context.Context) (domain.NodeInfo, error)
		}); ok {
			info, err := identityProvider.NodeIdentity(ctx)
			if err != nil {
				return auth.HubInfo{}, err
			}
			return auth.HubInfo{
				NodeID: info.NodeID,
				Name:   info.Name,
			}, nil
		}
		info, err := cfg.Engine.NodeInfo(ctx)
		if err != nil {
			return auth.HubInfo{}, err
		}
		return auth.HubInfo{
			NodeID: info.NodeID,
			Name:   info.Name,
		}, nil
	}

	authHandlers := auth.NewHandlers(authSvc, localHubInfoFn)

	r := chi.NewRouter()
	r.Use(noStoreAPI)
	r.Use(guardHTTPOriginAndHost(cfg.TrustedLAN))

	// Unauthenticated / credential-specific transport endpoints:
	peerOnly := chi.NewRouter()
	peerOnly.Use(noStoreAPI)
	for _, router := range []chi.Router{r, peerOnly} {
		router.Get("/api/peer/connect", peerHub.HandlePeerConnect)
		router.Post("/api/peer/join", authHandlers.HandlePeerJoin)
	}
	r.Get("/api/auth/redeem", authHandlers.HandleRedeem)
	r.Post("/api/auth/redeem", authHandlers.HandleRedeem)
	r.Post("/api/auth/exchange", authHandlers.HandleExchange)
	r.Post("/api/auth/logout", authHandlers.HandleLogout)
	r.Get("/api/auth/status", authHandlers.HandleStatus)

	// Operator-authenticated API & realtime WebSocket group:
	r.Group(func(protected chi.Router) {
		protected.Use(authSvc.Middleware)
		mountDevices(protected, peerHub)
		protected.Get("/api/ws", wsHandler.ServeHTTP)
		protected.Get("/api/health", healthHandler(cfg.Engine))
		protected.Get("/api/peers", pHandlers.HandleListPeers)
		protected.Post("/api/peers/connect", pHandlers.HandleConnectPeer)
		protected.Post("/api/peer/invites", authHandlers.HandleCreatePeerInvite)
		protected.Delete("/api/peers/{peerId}", pHandlers.HandleDeletePeer)
		httpapi.MountOpenAPI(protected, restSrv)
	})

	// SPA static asset & history fallback for non-/api/ routes:
	spa := httpapi.NewSPAHandler(cfg.StaticFS)
	r.NotFound(spa.ServeHTTP)

	nodeRouter := NewNodeRouter(cfg.Engine, peerHub)
	var subagents *SubagentCoordinator
	if subHost, ok := cfg.Engine.(domain.SubagentHostService); ok {
		subagents = NewSubagentCoordinator(subHost, nodeRouter, peerHub, logger)
		subHost.SetOnSessionStop(subagents.OnParentStopped)
	}

	return &Server{
		Router:       r,
		PeerOnly:     peerOnly,
		Auth:         authSvc,
		PeerHub:      peerHub,
		NodeRouter:   nodeRouter,
		Subagents:    subagents,
		WS:           wsHandler,
		peerHandlers: pHandlers,
	}, nil
}

func noStoreAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		}
		next.ServeHTTP(w, r)
	})
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
			if strings.Contains(h, ":") {
				host = "[" + h + "]"
			} else {
				host = h
			}
		}
	}
	return scheme + "://" + host
}

// guardHTTPOriginAndHost blocks DNS rebinding on the unencrypted loopback listener
// and enforces same-origin browser metadata on all mutating /api/* requests.
func guardHTTPOriginAndHost(trustedLAN bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil && !trustedLAN && auth.IsLoopbackRequest(r) && !auth.IsLoopbackHost(r.Host) {
				convert.WriteError(w, domain.ErrForbidden)
				return
			}
			if isAPIPath(r.URL.Path) && isMutatingMethod(r.Method) {
				sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
				if sfs != "" && sfs != "same-origin" && sfs != "none" {
					convert.WriteError(w, domain.ErrForbidden)
					return
				}
				expectedOrigin := requestOrigin(r)
				if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
					if !strings.EqualFold(origin, expectedOrigin) {
						convert.WriteError(w, domain.ErrForbidden)
						return
					}
				} else if sfs == "" {
					if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
						u, err := url.Parse(ref)
						if err != nil || u.Scheme == "" || u.Host == "" || !strings.EqualFold(u.Scheme+"://"+u.Host, expectedOrigin) {
							convert.WriteError(w, domain.ErrForbidden)
							return
						}
					}
				}
				if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
					mediaType, _, err := mime.ParseMediaType(ct)
					if err != nil {
						convert.WriteError(w, domain.ErrForbidden)
						return
					}
					switch strings.ToLower(mediaType) {
					case "text/plain", "application/x-www-form-urlencoded":
						convert.WriteError(w, domain.ErrForbidden)
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SetOutboundManager wires an OutboundManager into the server's peer management HTTP endpoints
// and registers its offline peer lister on PeerHub.
func (s *Server) SetOutboundManager(mgr *peer.OutboundManager) {
	if s.peerHandlers != nil {
		s.peerHandlers.setOutboundManager(mgr)
	}
	if s.PeerHub != nil {
		if mgr != nil {
			s.PeerHub.SetOutboundLister(mgr.ListOfflineNodeInfos)
		} else {
			s.PeerHub.SetOutboundLister(nil)
		}
	}
}

// ServeHTTP delegates HTTP handling to the assembled chi router.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Router.ServeHTTP(w, r)
}

// StartSubagents subscribes to peer online events and recovers watchers for any
// running external subagent streams persisted before restart.
func (s *Server) StartSubagents(ctx context.Context) error {
	if s == nil || s.Subagents == nil {
		return nil
	}
	return s.Subagents.Start(ctx)
}

// Close shuts down active browser WebSocket connections, subagent watchers, and peer tunnels.
func (s *Server) Close() error {
	var firstErr error
	if s.Subagents != nil {
		if err := s.Subagents.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.WS != nil {
		if err := s.WS.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.PeerHub != nil {
		if err := s.PeerHub.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
