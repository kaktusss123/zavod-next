package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func TestOneTimeAuthLinkExchangeLifecycleAndNoOracle(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var cur atomic.Int64
	cur.Store(now.UnixNano())

	st, err := store.OpenSeeded(context.Background(), filepath.Join(t.TempDir(), "auth-exchange.db"), store.WithClock(func() time.Time {
		return time.Unix(0, cur.Load()).UTC()
	}))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	svc := auth.NewService(auth.Config{
		Store:      st,
		TrustedLAN: false,
	})
	handlers := auth.NewHandlers(svc, nil)
	protected := svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"mode": p.Mode, "sessionId": p.SessionID})
	}))

	ctx := context.Background()
	link, rawCode, err := svc.CreateAuthLink(ctx, "phone", auth.DefaultAuthLinkTTL)
	if err != nil {
		t.Fatalf("CreateAuthLink: %v", err)
	}

	// Before exchange: rawCode is rejected by Bearer, Cookie, legacy GET redeem, and legacy POST redeem.
	for name, req := range map[string]*http.Request{
		"bearer": func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
			r.RemoteAddr = "10.0.0.42:55555"
			r.Header.Set("Authorization", "Bearer "+rawCode)
			return r
		}(),
		"cookie": func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
			r.RemoteAddr = "10.0.0.42:55555"
			r.AddCookie(&http.Cookie{Name: auth.DefaultCookieName, Value: rawCode})
			return r
		}(),
	} {
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("pre-exchange %s: got %d, want 401", name, rec.Code)
		}
	}

	legacyGet := httptest.NewRequest(http.MethodGet, "/api/auth/redeem?token="+rawCode, nil)
	legacyGet.RemoteAddr = "10.0.0.42:55555"
	legacyGetRec := httptest.NewRecorder()
	handlers.HandleRedeem(legacyGetRec, legacyGet)
	if legacyGetRec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy GET redeem with exchange code: got %d, want 401", legacyGetRec.Code)
	}

	legacyPostBody, _ := json.Marshal(map[string]string{"token": rawCode})
	legacyPost := httptest.NewRequest(http.MethodPost, "/api/auth/redeem", bytes.NewReader(legacyPostBody))
	legacyPost.RemoteAddr = "10.0.0.42:55555"
	legacyPostRec := httptest.NewRecorder()
	handlers.HandleRedeem(legacyPostRec, legacyPost)
	if legacyPostRec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy POST redeem with exchange code: got %d, want 401", legacyPostRec.Code)
	}

	// GET /api/auth/exchange is rejected (no secret in URL).
	getExch := httptest.NewRequest(http.MethodGet, "/api/auth/exchange?id="+link.ID+"&code="+rawCode, nil)
	getExchRec := httptest.NewRecorder()
	handlers.HandleExchange(getExchRec, getExch)
	if getExchRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/auth/exchange: got %d, want 405", getExchRec.Code)
	}

	// Oversized body returns 413 payload_too_large.
	hugeBody := `{"id":"` + link.ID + `","code":"` + strings.Repeat("a", 5000) + `"}`
	hugeReq := httptest.NewRequest(http.MethodPost, "/api/auth/exchange", strings.NewReader(hugeBody))
	hugeRec := httptest.NewRecorder()
	handlers.HandleExchange(hugeRec, hugeReq)
	if hugeRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /api/auth/exchange: got %d, want 413 (%s)", hugeRec.Code, hugeRec.Body.String())
	}

	// Uniform 401 across unknown ID, wrong code, expired link, and replay (no existence oracle).
	postExchange := func(id, code string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{"id": id, "code": code})
		req := httptest.NewRequest(http.MethodPost, "/api/auth/exchange", bytes.NewReader(raw))
		req.RemoteAddr = "10.0.0.42:55555"
		rec := httptest.NewRecorder()
		handlers.HandleExchange(rec, req)
		return rec
	}
	unknownRec := postExchange("nonexistent-id", "wrong-code")
	wrongCodeRec := postExchange(link.ID, "wrong-code")
	if unknownRec.Code != http.StatusUnauthorized || wrongCodeRec.Code != http.StatusUnauthorized {
		t.Fatalf("oracle check statuses: unknown=%d wrongCode=%d", unknownRec.Code, wrongCodeRec.Code)
	}
	if unknownRec.Body.String() != wrongCodeRec.Body.String() {
		t.Fatalf("oracle leak: unknown=%q wrongCode=%q", unknownRec.Body.String(), wrongCodeRec.Body.String())
	}

	// Valid exchange succeeds, sets HttpOnly cookie with an independent secret, never echoes secret.
	okRec := postExchange(link.ID, rawCode)
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid POST /api/auth/exchange: got %d (%s)", okRec.Code, okRec.Body.String())
	}
	if got := okRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	cookies := okRec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.DefaultCookieName || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}
	sessionCookie := cookies[0]
	if sessionCookie.Value == "" || sessionCookie.Value == rawCode {
		t.Fatalf("cookie secret must be non-empty and independent of exchange code")
	}
	if strings.Contains(okRec.Body.String(), rawCode) || strings.Contains(okRec.Body.String(), sessionCookie.Value) {
		t.Fatalf("response body must never contain raw secrets: %s", okRec.Body.String())
	}

	var exchResp struct {
		OK        bool   `json:"ok"`
		SessionID string `json:"sessionId"`
		Label     string `json:"label"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &exchResp); err != nil {
		t.Fatalf("decode exchange response: %v", err)
	}
	if !exchResp.OK || exchResp.SessionID != link.ID || exchResp.Label != "phone" {
		t.Fatalf("unexpected exchange response: %+v", exchResp)
	}

	// Replay returns identical 401; rawCode still does not grant access.
	replayRec := postExchange(link.ID, rawCode)
	if replayRec.Code != http.StatusUnauthorized || replayRec.Body.String() != unknownRec.Body.String() {
		t.Fatalf("replay response: status=%d body=%q", replayRec.Code, replayRec.Body.String())
	}

	// Expired link (via Store clock) returns identical 401.
	expLink, expCode, err := svc.CreateAuthLink(ctx, "expiring", auth.DefaultAuthLinkTTL)
	if err != nil {
		t.Fatalf("CreateAuthLink expiring: %v", err)
	}
	cur.Store(now.Add(auth.DefaultAuthLinkTTL).UnixNano())
	expiredRec := postExchange(expLink.ID, expCode)
	if expiredRec.Code != http.StatusUnauthorized || expiredRec.Body.String() != unknownRec.Body.String() {
		t.Fatalf("expired response: status=%d body=%q", expiredRec.Code, expiredRec.Body.String())
	}

	// Issued cookie authenticates protected route and reports exact cookieSessionId on /api/auth/status.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	statusReq.RemoteAddr = "10.0.0.42:55555"
	statusReq.AddCookie(sessionCookie)
	statusRec := httptest.NewRecorder()
	handlers.HandleStatus(statusRec, statusReq)
	var statusBody map[string]any
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusBody); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusBody["authenticated"] != true || statusBody["sessionId"] != link.ID || statusBody["cookieSessionId"] != link.ID {
		t.Fatalf("unexpected status body: %+v", statusBody)
	}

	// Revoke by the same issued ID immediately invalidates the cookie.
	if err := svc.RevokeAuthSession(ctx, link.ID); err != nil {
		t.Fatalf("RevokeAuthSession: %v", err)
	}
	afterRevokeReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	afterRevokeReq.RemoteAddr = "10.0.0.42:55555"
	afterRevokeReq.AddCookie(sessionCookie)
	afterRevokeRec := httptest.NewRecorder()
	protected.ServeHTTP(afterRevokeRec, afterRevokeReq)
	if afterRevokeRec.Code != http.StatusUnauthorized {
		t.Fatalf("after revoke cookie: got %d, want 401", afterRevokeRec.Code)
	}
}

func TestHandleStatusBearerCookieLoopbackAndRevokedMatrix(t *testing.T) {
	st := openTestAuthStore(t)
	ctx := context.Background()

	svcStrict := auth.NewService(auth.Config{Store: st, TrustedLAN: false})
	handlersStrict := auth.NewHandlers(svcStrict, nil)
	protectedStrict := svcStrict.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	}))

	bearerSess, bearerTok, err := svcStrict.CreateAuthSession(ctx, "cli-bearer")
	if err != nil {
		t.Fatalf("CreateAuthSession bearer: %v", err)
	}
	cookieSess, cookieTok, err := svcStrict.CreateAuthSession(ctx, "browser-cookie")
	if err != nil {
		t.Fatalf("CreateAuthSession cookie: %v", err)
	}
	revokedSess, revokedTok, err := svcStrict.CreateAuthSession(ctx, "revoked-cookie")
	if err != nil {
		t.Fatalf("CreateAuthSession revoked: %v", err)
	}
	if err := svcStrict.RevokeAuthSession(ctx, revokedSess.ID); err != nil {
		t.Fatalf("RevokeAuthSession: %v", err)
	}

	queryStatus := func(h *auth.Handlers, remoteAddr, bearer string, cookieVal string) map[string]any {
		t.Helper()
		target := "http://zavod.example.test/api/auth/status"
		if strings.HasPrefix(remoteAddr, "127.0.0.1:") || strings.HasPrefix(remoteAddr, "[::1]:") {
			target = "http://127.0.0.1:7420/api/auth/status"
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = remoteAddr
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: auth.DefaultCookieName, Value: cookieVal})
		}
		rec := httptest.NewRecorder()
		h.HandleStatus(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HandleStatus status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode HandleStatus: %v", err)
		}
		return out
	}

	// 1. Valid Bearer without cookie -> authenticated session, NO cookieSessionId.
	bOnly := queryStatus(handlersStrict, "10.0.0.42:55555", bearerTok, "")
	if bOnly["authenticated"] != true || bOnly["mode"] != "session" || bOnly["sessionId"] != bearerSess.ID || bOnly["cookieSessionId"] != nil {
		t.Fatalf("bearer without cookie: %+v", bOnly)
	}
	// Normal Bearer middleware still succeeds and does not claim CookieSessionID.
	bReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	bReq.RemoteAddr = "10.0.0.42:55555"
	bReq.Header.Set("Authorization", "Bearer "+bearerTok)
	bRec := httptest.NewRecorder()
	protectedStrict.ServeHTTP(bRec, bReq)
	if bRec.Code != http.StatusOK {
		t.Fatalf("bearer middleware: got %d, want 200", bRec.Code)
	}
	var bPrincipal auth.Principal
	if err := json.Unmarshal(bRec.Body.Bytes(), &bPrincipal); err != nil {
		t.Fatalf("decode bearer principal: %v", err)
	}
	if bPrincipal.SessionID != bearerSess.ID || bPrincipal.CookieSessionID != "" {
		t.Fatalf("bearer principal must not set CookieSessionID: %+v", bPrincipal)
	}

	// 2. Valid Bearer together with a DIFFERENT valid cookie -> sessionId is Bearer's, cookieSessionId is cookie's.
	bWithCookie := queryStatus(handlersStrict, "10.0.0.42:55555", bearerTok, cookieTok)
	if bWithCookie["authenticated"] != true || bWithCookie["sessionId"] != bearerSess.ID || bWithCookie["cookieSessionId"] != cookieSess.ID {
		t.Fatalf("bearer with other valid cookie: %+v", bWithCookie)
	}

	// 3. Loopback without cookie -> mode=loopback, NO cookieSessionId.
	lbNoCookie := queryStatus(handlersStrict, "127.0.0.1:41234", "", "")
	if lbNoCookie["authenticated"] != true || lbNoCookie["mode"] != "loopback" || lbNoCookie["cookieSessionId"] != nil {
		t.Fatalf("loopback without cookie: %+v", lbNoCookie)
	}

	// 4. Loopback WITH valid cookie -> mode=loopback, cookieSessionId matches cookie.
	lbWithCookie := queryStatus(handlersStrict, "127.0.0.1:41234", "", cookieTok)
	if lbWithCookie["authenticated"] != true || lbWithCookie["mode"] != "loopback" || lbWithCookie["cookieSessionId"] != cookieSess.ID {
		t.Fatalf("loopback with valid cookie: %+v", lbWithCookie)
	}

	// 5. Revoked cookie: on loopback -> NO cookieSessionId; on non-loopback -> authenticated=false.
	lbRevoked := queryStatus(handlersStrict, "127.0.0.1:41234", "", revokedTok)
	if lbRevoked["authenticated"] != true || lbRevoked["mode"] != "loopback" || lbRevoked["cookieSessionId"] != nil {
		t.Fatalf("loopback with revoked cookie: %+v", lbRevoked)
	}
	extRevoked := queryStatus(handlersStrict, "10.0.0.42:55555", "", revokedTok)
	if extRevoked["authenticated"] != false || extRevoked["cookieSessionId"] != nil {
		t.Fatalf("non-loopback with revoked cookie: %+v", extRevoked)
	}

	// 6. TrustedLAN with mismatched old cookie -> mode=trusted_lan, cookieSessionId reports old cookie ID.
	svcLAN := auth.NewService(auth.Config{Store: st, TrustedLAN: true})
	handlersLAN := auth.NewHandlers(svcLAN, nil)
	lanWithOld := queryStatus(handlersLAN, "192.168.1.50:12345", "", cookieTok)
	if lanWithOld["authenticated"] != true || lanWithOld["mode"] != "trusted_lan" || lanWithOld["cookieSessionId"] != cookieSess.ID {
		t.Fatalf("trusted_lan with old cookie: %+v", lanWithOld)
	}
}

func TestLegacyGETAndPOSTRedeemPreserved(t *testing.T) {
	st := openTestAuthStore(t)
	svc := auth.NewService(auth.Config{Store: st})
	handlers := auth.NewHandlers(svc, nil)

	sess, legacyTok, err := svc.CreateAuthSession(context.Background(), "legacy-phone")
	if err != nil {
		t.Fatalf("CreateAuthSession: %v", err)
	}

	// Legacy GET /api/auth/redeem?token=... still redirects and sets cookie.
	getReq := httptest.NewRequest(http.MethodGet, "/api/auth/redeem?token="+legacyTok, nil)
	getRec := httptest.NewRecorder()
	handlers.HandleRedeem(getRec, getReq)
	if getRec.Code != http.StatusFound || getRec.Header().Get("Location") != "/" {
		t.Fatalf("legacy GET redeem: status=%d location=%q", getRec.Code, getRec.Header().Get("Location"))
	}
	if len(getRec.Result().Cookies()) != 1 || getRec.Result().Cookies()[0].Value != legacyTok {
		t.Fatalf("legacy GET redeem cookies: %+v", getRec.Result().Cookies())
	}

	// Legacy POST /api/auth/redeem {"token":"..."} remains reusable until revoked.
	postBody, _ := json.Marshal(map[string]string{"token": legacyTok})
	postReq := httptest.NewRequest(http.MethodPost, "/api/auth/redeem", bytes.NewReader(postBody))
	postRec := httptest.NewRecorder()
	handlers.HandleRedeem(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("legacy POST redeem: status=%d body=%s", postRec.Code, postRec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(postRec.Body.Bytes(), &resp)
	if resp["ok"] != true || resp["sessionId"] != sess.ID {
		t.Fatalf("legacy POST redeem body: %+v", resp)
	}
}

func TestHTTPConcurrentExchangeSingleWinner(t *testing.T) {
	st := openTestAuthStore(t)
	svc := auth.NewService(auth.Config{Store: st})
	handlers := auth.NewHandlers(svc, nil)

	link, rawCode, err := svc.CreateAuthLink(context.Background(), "race", auth.DefaultAuthLinkTTL)
	if err != nil {
		t.Fatalf("CreateAuthLink: %v", err)
	}
	payload, _ := json.Marshal(map[string]string{"id": link.ID, "code": rawCode})

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var okCount atomic.Int32
	var unauthCount atomic.Int32

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/auth/exchange", bytes.NewReader(payload))
			req.RemoteAddr = "10.0.0.42:55555"
			rec := httptest.NewRecorder()
			handlers.HandleExchange(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusUnauthorized:
				unauthCount.Add(1)
			default:
				t.Errorf("unexpected status %d", rec.Code)
			}
		}()
	}
	close(start)
	wg.Wait()

	if okCount.Load() != 1 || unauthCount.Load() != workers-1 {
		t.Fatalf("concurrent HTTP exchange: ok=%d unauth=%d", okCount.Load(), unauthCount.Load())
	}
}
