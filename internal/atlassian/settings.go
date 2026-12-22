// Package atlassian owns the node's Jira and Confluence credentials and reads.
package atlassian

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/localkey"
)

const (
	jira       = "jira"
	confluence = "confluence"
	cloud      = "cloud"
	datacenter = "datacenter"
)

type connection struct {
	domain.AtlassianConnection
	Token         string
	SelfAccountID string `json:"selfAccountId,omitempty"`
	SelfUsername  string `json:"selfUsername,omitempty"`

	fieldsMu         sync.Mutex   `json:"-"`
	fieldsReady      bool         `json:"-"`
	fields           jiraFieldMap `json:"-"`
	selfMu           sync.Mutex   `json:"-"`
	myProjects       []string     `json:"-"`
	recentProjects   []string     `json:"-"`
	recentProjectsAt time.Time    `json:"-"`
}

type Service struct {
	dir        string
	client     *http.Client
	mu         sync.Mutex
	active     map[string]*connection
	generation map[string]uint64
}

var (
	scopeKey   = regexp.MustCompile(`^[a-zA-Z0-9_~.-]{1,128}$`)
	cloudID    = regexp.MustCompile(`^[a-zA-Z0-9-]{1,80}$`)
	errStorage = errors.New("cannot access private Atlassian settings")
)

func New(dir string, transport http.RoundTripper) *Service {
	// Per-operation deadlines live on request contexts (15s verify, 25s query, 60s attachment download)
	// so a client-level timeout does not cut off large attachment reads prematurely.
	return &Service{dir: dir, client: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, active: make(map[string]*connection), generation: make(map[string]uint64)}
}

func normalize(product string, login domain.AtlassianLogin) (*connection, error) {
	if product != jira && product != confluence {
		return nil, domain.ErrBadRequest
	}
	u, err := url.Parse(strings.TrimSpace(login.BaseURL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || strings.ContainsAny(u.Path, "\\%") {
		return nil, fmt.Errorf("%w: use the HTTPS site URL without credentials, query or fragment", domain.ErrBadRequest)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path != "" && path.Clean(u.Path) != u.Path {
		return nil, domain.ErrBadRequest
	}
	email, id, token := strings.TrimSpace(login.Email), strings.TrimSpace(login.CloudID), strings.TrimSpace(login.Token)
	if token == "" || len(token) > 8192 || strings.ContainsAny(token, " \r\n\t") {
		return nil, fmt.Errorf("%w: invalid token", domain.ErrBadRequest)
	}
	switch login.Edition {
	case cloud:
		if !strings.Contains(email, "@") || strings.ContainsAny(email, ": \r\n\t") || (id != "" && !cloudID.MatchString(id)) {
			return nil, fmt.Errorf("%w: invalid Cloud email or Cloud ID", domain.ErrBadRequest)
		}
		if u.Path != "" && (product != confluence || u.Path != "/wiki") {
			return nil, fmt.Errorf("%w: enter the Cloud site root", domain.ErrBadRequest)
		}
		u.Path = ""
	case datacenter:
		if email != "" || id != "" {
			return nil, fmt.Errorf("%w: Data Center uses a personal access token", domain.ErrBadRequest)
		}
	default:
		return nil, domain.ErrBadRequest
	}
	if len(login.Scope) == 0 || len(login.Scope) > 50 {
		return nil, fmt.Errorf("%w: specify up to 50 keys or *", domain.ErrBadRequest)
	}
	keys := make([]string, 0, len(login.Scope))
	seen := make(map[string]struct{}, len(login.Scope))
	for _, key := range login.Scope {
		key = strings.TrimSpace(key)
		if !scopeKey.MatchString(key) && (len(login.Scope) != 1 || key != "*") {
			return nil, fmt.Errorf("%w: invalid project or space key", domain.ErrBadRequest)
		}
		lower := strings.ToLower(key)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		keys = append(keys, key)
	}
	accessMode := strings.TrimSpace(login.AccessMode)
	if accessMode == "" {
		accessMode = domain.AtlassianAccessReadOnly
	}
	switch accessMode {
	case domain.AtlassianAccessReadOnly:
	case domain.AtlassianAccessReadWrite:
		if product != jira {
			return nil, fmt.Errorf("%w: read_write access mode is supported for Jira only", domain.ErrBadRequest)
		}
	default:
		return nil, fmt.Errorf("%w: invalid accessMode", domain.ErrBadRequest)
	}
	defaultProject := strings.TrimSpace(login.DefaultProject)
	if defaultProject != "" {
		if product != jira {
			return nil, fmt.Errorf("%w: defaultProject is supported for Jira only", domain.ErrBadRequest)
		}
		if defaultProject == "*" || !scopeKey.MatchString(defaultProject) {
			return nil, fmt.Errorf("%w: invalid defaultProject", domain.ErrBadRequest)
		}
		defaultProject = strings.ToUpper(defaultProject)
		if keys[0] != "*" && !slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, defaultProject) }) {
			return nil, fmt.Errorf("%w: defaultProject %q must be allowed by scope", domain.ErrBadRequest, defaultProject)
		}
	}
	return &connection{AtlassianConnection: domain.AtlassianConnection{
		Product: product, Edition: login.Edition, BaseURL: u.String(), Email: email, CloudID: id, Scope: keys, AccessMode: accessMode, DefaultProject: defaultProject,
	}, Token: token}, nil
}

func (c *connection) allows(key string) bool {
	return key != "" && (c.Scope[0] == "*" || slices.ContainsFunc(c.Scope, func(k string) bool { return strings.EqualFold(k, key) }))
}

func (s *Service) Status() domain.AtlassianStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := domain.AtlassianStatus{Connections: []domain.AtlassianConnection{}}
	for _, p := range []string{jira, confluence} {
		c, err := s.load(p)
		if err != nil {
			out.Unavailable = append(out.Unavailable, p)
			continue
		}
		if c != nil {
			status := c.AtlassianConnection
			status.Scope = slices.Clone(status.Scope)
			out.Connections = append(out.Connections, status)
		}
	}
	return out
}

func (s *Service) Connect(ctx context.Context, product string, login domain.AtlassianLogin) error {
	if product != jira && product != confluence {
		return domain.ErrBadRequest
	}
	s.mu.Lock()
	existing, loadErr := s.load(product)
	generation := s.generation[product]
	s.mu.Unlock()
	var (
		c   *connection
		err error
	)
	if strings.TrimSpace(login.Token) == "" {
		if loadErr != nil || existing == nil {
			return fmt.Errorf("%w: invalid token", domain.ErrBadRequest)
		}
		// Reuse the stored credential only when destination and account identity
		// match exactly, preventing scope edits from redirecting tokens elsewhere.
		login.Token = existing.Token
		c, err = normalize(product, login)
		if err != nil {
			return err
		}
		if c.Edition != existing.Edition || c.BaseURL != existing.BaseURL || c.Email != existing.Email || c.CloudID != existing.CloudID {
			return fmt.Errorf("%w: re-enter the token when changing connection target", domain.ErrBadRequest)
		}
	} else {
		c, err = normalize(product, login)
		if err != nil {
			return err
		}
	}
	if err = s.verify(ctx, c); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation[product] != generation {
		return fmt.Errorf("%w: connection changed, refresh settings", domain.ErrBadRequest)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = s.save(c); err != nil {
		return errStorage
	}
	s.active[product] = c
	s.generation[product]++
	return nil
}

func (s *Service) Disconnect(product string) error {
	if product != jira && product != confluence {
		return domain.ErrBadRequest
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.filename(product)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errStorage
	}
	delete(s.active, product)
	s.generation[product]++
	return nil
}

func (s *Service) filename(product string) string {
	return filepath.Join(s.dir, "atlassian-"+product+".bin")
}

func (s *Service) aead() (cipher.AEAD, error) {
	key, err := localkey.LoadOrCreate(filepath.Join(s.dir, "atlassian.key"))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// load runs under mu. A replacement always publishes a new immutable pointer,
// so a query can detect revocation even after an identical reconnect.
func (s *Service) load(product string) (*connection, error) {
	if c := s.active[product]; c != nil {
		return c, nil
	}
	data, err := os.ReadFile(s.filename(product))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	aead, err := s.aead()
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, data, []byte(product))
	if err != nil {
		return nil, err
	}
	var c connection
	if err = json.Unmarshal(plain, &c); err != nil || c.Product != product || len(c.Scope) == 0 {
		return nil, errStorage
	}
	if c.AccessMode == "" {
		c.AccessMode = domain.AtlassianAccessReadOnly
	}
	if c.AccessMode != domain.AtlassianAccessReadOnly && (c.AccessMode != domain.AtlassianAccessReadWrite || product != jira) {
		return nil, errStorage
	}
	if c.DefaultProject != "" {
		trimmed := strings.ToUpper(strings.TrimSpace(c.DefaultProject))
		if product != jira || trimmed == "*" || !scopeKey.MatchString(trimmed) || !c.allows(trimmed) {
			c.DefaultProject = ""
		} else {
			c.DefaultProject = trimmed
		}
	}
	s.active[product] = &c
	return &c, nil
}

func (s *Service) save(c *connection) error {
	aead, err := s.aead()
	if err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".atlassian-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(aead.Seal(nil, nil, data, []byte(c.Product)))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.filename(c.Product))
}
