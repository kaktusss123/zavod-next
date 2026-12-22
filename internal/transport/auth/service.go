package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	DefaultCookieName      = "zavod_session"
	DefaultCookieMaxAge    = 365 * 24 * time.Hour
	DefaultAuthLinkTTL     = 5 * time.Minute
	DefaultInviteTTL       = 15 * time.Minute
	tokenByteLen           = 32
	pendingTokenHashPrefix = "pending:"
)

// Config configures the single-user authentication and peer pairing service.
type Config struct {
	Store         domain.AuthPeerStore
	TrustedLAN    bool
	CookieName    string
	CookieMaxAge  time.Duration
	CookieSecure  bool
	OnPeerRevoked func(peerID string)
	Now           func() time.Time
}

// Service manages operator auth sessions and peer pairing credentials.
type Service struct {
	store        domain.AuthPeerStore
	trustedLAN   bool
	cookieName   string
	cookieMaxAge time.Duration
	cookieSecure bool
	now          func() time.Time

	revokeMu      sync.RWMutex
	onPeerRevoked func(peerID string)
	onAuthRevoked func(sessionID string)
}

// NewService creates an authentication and pairing service.
func NewService(cfg Config) *Service {
	cookieName := cfg.CookieName
	if cookieName == "" {
		cookieName = DefaultCookieName
	}
	cookieMaxAge := cfg.CookieMaxAge
	if cookieMaxAge <= 0 {
		cookieMaxAge = DefaultCookieMaxAge
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		store:         cfg.Store,
		trustedLAN:    cfg.TrustedLAN,
		cookieName:    cookieName,
		cookieMaxAge:  cookieMaxAge,
		cookieSecure:  cfg.CookieSecure,
		now:           nowFn,
		onPeerRevoked: cfg.OnPeerRevoked,
	}
}

// SetOnPeerRevoked registers a callback invoked immediately after a peer is revoked.
func (s *Service) SetOnPeerRevoked(fn func(peerID string)) {
	s.revokeMu.Lock()
	s.onPeerRevoked = fn
	s.revokeMu.Unlock()
}

// CookieName returns the configured auth cookie name.
func (s *Service) CookieName() string {
	return s.cookieName
}

// TrustedLAN reports whether non-loopback requests are trusted without an auth session.
func (s *Service) TrustedLAN() bool {
	return s.trustedLAN
}

// GenerateToken generates a 256-bit cryptographically random token and its SHA-256 hex digest.
func GenerateToken() (raw string, hash string, err error) {
	buf := make([]byte, tokenByteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate random token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(buf)
	return raw, HashToken(raw), nil
}

// IsGeneratedToken verifies the wire form of tokens issued by this service.
func IsGeneratedToken(raw string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	return err == nil && len(decoded) == tokenByteLen
}

// HashToken returns the SHA-256 hex digest of a raw secret token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// HashExchangeCode returns a reserved-prefix SHA-256 digest for a pending one-time login link.
// Live session hashes are bare hex digests, so a pending hash can never satisfy normal Bearer,
// cookie, or legacy /api/auth/redeem authentication.
func HashExchangeCode(rawCode string) string {
	return pendingTokenHashPrefix + HashToken(rawCode)
}

// CreateAuthLink creates a short-lived, one-time operator login link backed by an auth_sessions row.
// The returned rawCode is only valid for POST /api/auth/exchange before expiry and revocation.
func (s *Service) CreateAuthLink(ctx context.Context, label string, ttl time.Duration) (domain.AuthSession, string, error) {
	if s.store == nil {
		return domain.AuthSession{}, "", fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	if ttl <= 0 {
		ttl = DefaultAuthLinkTTL
	}
	rawCode, _, err := GenerateToken()
	if err != nil {
		return domain.AuthSession{}, "", err
	}
	sess, err := s.store.CreateAuthLink(ctx, strings.TrimSpace(label), HashExchangeCode(rawCode), ttl)
	if err != nil {
		return domain.AuthSession{}, "", err
	}
	return sess, rawCode, nil
}

// RedeemAuthLink atomically exchanges a one-time login link (sessionID + rawCode) for a new
// independent operator session cookie secret on the same session ID.
func (s *Service) RedeemAuthLink(ctx context.Context, sessionID, rawCode string) (*domain.AuthSession, string, error) {
	sessionID = strings.TrimSpace(sessionID)
	rawCode = strings.TrimSpace(rawCode)
	if sessionID == "" || rawCode == "" || s.store == nil {
		return nil, "", domain.ErrUnauthorized
	}
	rawCookieToken, cookieHash, err := GenerateToken()
	if err != nil {
		return nil, "", err
	}
	sess, err := s.store.RedeemAuthLink(ctx, sessionID, HashExchangeCode(rawCode), cookieHash)
	if err != nil {
		return nil, "", err
	}
	if sess == nil || sess.RevokedAt != nil {
		return nil, "", domain.ErrUnauthorized
	}
	return sess, rawCookieToken, nil
}

// CreateAuthSession creates a new revocable operator auth session and returns its raw secret token once.
func (s *Service) CreateAuthSession(ctx context.Context, label string) (domain.AuthSession, string, error) {
	if s.store == nil {
		return domain.AuthSession{}, "", fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	raw, hash, err := GenerateToken()
	if err != nil {
		return domain.AuthSession{}, "", err
	}
	sess, err := s.store.CreateAuthSession(ctx, strings.TrimSpace(label), hash)
	if err != nil {
		return domain.AuthSession{}, "", err
	}
	return sess, raw, nil
}

// VerifyAuthToken validates an operator bearer/cookie token and advances its sliding last_used_at timestamp.
func (s *Service) VerifyAuthToken(ctx context.Context, rawToken string) (*domain.AuthSession, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || s.store == nil {
		return nil, domain.ErrUnauthorized
	}
	sess, err := s.store.TouchAuthSession(ctx, HashToken(rawToken), s.now())
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.RevokedAt != nil {
		return nil, domain.ErrUnauthorized
	}
	return sess, nil
}

// ListAuthSessions returns active and pending operator sessions.
func (s *Service) ListAuthSessions(ctx context.Context) ([]domain.AuthSession, error) {
	if s.store == nil {
		return nil, fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	return s.store.ListAuthSessions(ctx)
}

// SetOnAuthRevoked registers the active browser connection cleanup hook.
func (s *Service) SetOnAuthRevoked(fn func(string)) {
	s.revokeMu.Lock()
	defer s.revokeMu.Unlock()
	s.onAuthRevoked = fn
}

// RevokeAuthSession revokes an operator auth session by ID.
func (s *Service) RevokeAuthSession(ctx context.Context, sessionID string) error {
	if s.store == nil {
		return fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	if err := s.store.RevokeAuthSession(ctx, sessionID); err != nil {
		return err
	}
	s.revokeMu.RLock()
	fn := s.onAuthRevoked
	s.revokeMu.RUnlock()
	if fn != nil {
		fn(sessionID)
	}
	return nil
}

// CreatePeerInvite generates a one-time peer invite token and stores its SHA-256 hash.
func (s *Service) CreatePeerInvite(ctx context.Context, name string, ttl time.Duration) (domain.PeerInvite, string, error) {
	return s.CreatePeerInviteCommand(ctx, name, ttl, nil)
}

func (s *Service) CreatePeerInviteCommand(ctx context.Context, name string, ttl time.Duration, identity *domain.IntakeIdentity) (domain.PeerInvite, string, error) {
	if s.store == nil {
		return domain.PeerInvite{}, "", fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.PeerInvite{}, "", fmt.Errorf("%w: peer name is required", domain.ErrBadRequest)
	}
	if ttl <= 0 {
		ttl = DefaultInviteTTL
	}
	raw, hash, err := GenerateToken()
	if err != nil {
		return domain.PeerInvite{}, "", err
	}
	var inv domain.PeerInvite
	if identity == nil {
		inv, err = s.store.CreatePeerInvite(ctx, name, hash, s.now().Add(ttl))
	} else if store, ok := s.store.(domain.PeerIntakeStore); ok {
		inv, err = store.CreatePeerInviteCommand(ctx, name, hash, s.now().Add(ttl), identity)
	} else {
		err = domain.ErrUnsupportedCapability
	}
	if err != nil {
		return domain.PeerInvite{}, "", err
	}
	return inv, raw, nil
}

// JoinPeer atomically consumes a one-time peer invite and issues a revocable peer credential.
func (s *Service) JoinPeer(ctx context.Context, inviteToken, peerID, name string) (domain.Peer, string, error) {
	return s.JoinPeerForHub(ctx, inviteToken, peerID, name, "")
}

// JoinPeerForHub validates the invite token before checking self-join against hubNodeID,
// then atomically consumes the invite and issues a revocable peer credential.
func (s *Service) JoinPeerForHub(ctx context.Context, inviteToken, peerID, name, hubNodeID string) (domain.Peer, string, error) {
	return s.joinPeerForHub(ctx, inviteToken, peerID, name, hubNodeID, "")
}

func (s *Service) joinPeerForHub(ctx context.Context, inviteToken, peerID, name, hubNodeID, key string) (domain.Peer, string, error) {
	if s.store == nil {
		return domain.Peer{}, "", fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	inviteToken = strings.TrimSpace(inviteToken)
	if inviteToken == "" {
		return domain.Peer{}, "", fmt.Errorf("%w: invite token is required", domain.ErrUnauthorized)
	}
	trimmedPeerID := strings.TrimSpace(peerID)
	trimmedHubID := strings.TrimSpace(hubNodeID)
	if strings.EqualFold(trimmedPeerID, "local") {
		if err := s.store.VerifyPeerInvite(ctx, HashToken(inviteToken)); err != nil {
			return domain.Peer{}, "", err
		}
		return domain.Peer{}, "", fmt.Errorf("%w: peer nodeId %q is reserved", domain.ErrBadRequest, trimmedPeerID)
	}
	if trimmedHubID != "" && trimmedPeerID == trimmedHubID {
		if err := s.store.VerifyPeerInvite(ctx, HashToken(inviteToken)); err != nil {
			return domain.Peer{}, "", err
		}
		return domain.Peer{}, "", fmt.Errorf("%w: cannot connect a node to itself", domain.ErrBadRequest)
	}
	rawCred, _, err := GenerateToken()
	if err != nil {
		return domain.Peer{}, "", err
	}
	peer, err := s.store.ConsumePeerInvite(ctx, HashToken(inviteToken), domain.Peer{
		PeerID:         trimmedPeerID,
		Name:           strings.TrimSpace(name),
		Role:           domain.PeerRoleNode,
		CredentialHash: HashToken(bindPeerCredential(rawCred, key)),
	})
	if err != nil {
		return domain.Peer{}, "", err
	}
	return peer, rawCred, nil
}

// VerifyPeerCredential validates a peer tunnel credential against the store.
func (s *Service) VerifyPeerCredential(ctx context.Context, rawCredential string) (*domain.Peer, error) {
	rawCredential = strings.TrimSpace(rawCredential)
	if rawCredential == "" || s.store == nil {
		return nil, domain.ErrUnauthorized
	}
	peer, err := s.store.VerifyPeerCredential(ctx, HashToken(rawCredential))
	if err != nil {
		return nil, err
	}
	if peer == nil || peer.RevokedAt != nil {
		return nil, domain.ErrUnauthorized
	}
	return peer, nil
}

// TouchPeer updates a peer's last_seen_at timestamp.
func (s *Service) TouchPeer(ctx context.Context, peerID string) error {
	if s.store == nil {
		return nil
	}
	return s.store.TouchPeer(ctx, peerID, s.now())
}

// ListPeers returns all peers persisted in the store.
func (s *Service) ListPeers(ctx context.Context) ([]domain.Peer, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.ListPeers(ctx)
}

// RevokePeer marks a peer revoked in the store and immediately disconnects any active tunnel.
func (s *Service) RevokePeer(ctx context.Context, peerID string) error {
	if s.store == nil {
		return fmt.Errorf("%w: auth store not configured", domain.ErrBadRequest)
	}
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return fmt.Errorf("%w: peerId is required", domain.ErrBadRequest)
	}
	if err := s.store.RevokePeer(ctx, peerID); err != nil {
		return err
	}
	s.revokeMu.RLock()
	cb := s.onPeerRevoked
	s.revokeMu.RUnlock()
	if cb != nil {
		cb(peerID)
	}
	return nil
}
