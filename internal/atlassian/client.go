package atlassian

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

var (
	errMalformed   = errors.New("unexpected Atlassian response")
	errUnavailable = errors.New("object not found or outside allowed scope")
	errRevoked     = errors.New("connection disabled or changed")
	errCredentials = errors.New("server rejected the credentials")
	errBadQuery    = errors.New("server rejected the query")
)

func (c *connection) site() string {
	if c.Product == confluence && c.Edition == cloud {
		return c.BaseURL + "/wiki"
	}
	return c.BaseURL
}

func (c *connection) endpoint() string {
	if c.CloudID == "" {
		return c.site()
	}
	base := "https://api.atlassian.com/ex/" + c.Product + "/" + c.CloudID
	if c.Product == confluence {
		return base + "/wiki"
	}
	return base
}

func (s *Service) current(c *connection) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[c.Product] == c
}

func (s *Service) request(ctx context.Context, c *connection, route string, params url.Values, payload, out any) error {
	// A multi-request read can be revoked while waiting for its first reply.
	if !s.current(c) {
		return errRevoked
	}
	return s.doRequest(ctx, c, route, params, payload, out)
}

// Only code-owned routes reach this method. Neither redirect locations nor
// pagination links may select where credentials are sent.
func (s *Service) doRequest(ctx context.Context, c *connection, route string, params url.Values, payload, out any) error {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return errMalformed
		}
		method, body = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint()+route, body)
	if err != nil {
		return errors.New("invalid Atlassian URL")
	}
	req.URL.RawQuery = params.Encode()
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Edition == cloud {
		req.SetBasicAuth(c.Email, c.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("cannot reach Atlassian over HTTPS")
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest:
		return errBadQuery
	case http.StatusUnauthorized:
		return errCredentials
	case http.StatusForbidden, http.StatusNotFound:
		return errUnavailable
	case http.StatusTooManyRequests:
		if n, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 32); err == nil {
			return fmt.Errorf("server rate limit, retry after %d seconds", n)
		}
		return errors.New("server rate limit, try again later")
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if target := sanitizeRedirectTarget(req.URL, resp.Header.Get("Location"), route, c); target != "" {
			return fmt.Errorf("server redirected (HTTP %d) to %s", resp.StatusCode, target)
		}
		return fmt.Errorf("server redirected (HTTP %d)", resp.StatusCode)
	default:
		return fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	const maxBody = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if len(raw) > maxBody {
		return errors.New("server response exceeds 8 MiB")
	}
	if err != nil || json.Unmarshal(raw, out) != nil {
		return errMalformed
	}
	return nil
}

func (c *connection) containsCredential(text string) bool {
	return strings.Contains(text, c.Token) || (c.Edition == cloud && strings.Contains(text, base64.StdEncoding.EncodeToString([]byte(c.Email+":"+c.Token))))
}

// sanitizeRedirectTarget extracts a credential-free, query-free URL from a 3xx Location header.
// When the redirect points at the same API route (for example after a domain rebrand or context
// path move), it strips that route suffix so the caller receives the clean site base URL.
func sanitizeRedirectTarget(base *url.URL, location, route string, c *connection) string {
	raw := strings.TrimSpace(location)
	if raw == "" || base == nil || c.containsCredential(raw) {
		return ""
	}
	u, err := base.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return ""
	}
	if c.containsCredential(u.Host) || c.containsCredential(u.Path) {
		return ""
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		cleanPath = path.Clean(cleanPath)
	}
	if route != "" && strings.HasSuffix(cleanPath, route) {
		cleanPath = strings.TrimRight(strings.TrimSuffix(cleanPath, route), "/")
	}
	out := (&url.URL{
		Scheme: u.Scheme,
		Host:   u.Host,
		Path:   cleanPath,
	}).String()
	if c.containsCredential(out) {
		return ""
	}
	return out
}

func (s *Service) verify(ctx context.Context, c *connection) error {
	verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	route := "/rest/api/2/myself"
	if c.Product == confluence {
		route = "/rest/api/user/current"
	}
	var user struct {
		AccountID, UserKey, Key, Name, Username, DisplayName, Type string
		Active                                                     *bool
	}
	if err := s.doRequest(verifyCtx, c, route, nil, nil, &user); err != nil {
		return err
	}
	if user.Type == "anonymous" || (user.Active != nil && !*user.Active) {
		return errors.New("account is anonymous or disabled")
	}
	if c.Edition == cloud && user.AccountID == "" {
		return errMalformed
	}
	for _, name := range []string{user.DisplayName, user.Username, user.Name, user.AccountID, user.UserKey, user.Key} {
		if strings.TrimSpace(name) != "" && !c.containsCredential(name) {
			c.Account = name
			return nil
		}
	}
	return errMalformed
}
