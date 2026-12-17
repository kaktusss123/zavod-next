package atlassian

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	attachmentUploadsSubdir    = "uploads"
	attachmentJiraSubdir       = "jira-attachments"
	attachmentConfluenceSubdir = "confluence-attachments"
	maxAttachmentNameBytes     = 80
)

var confluenceAttachmentIDPattern = regexp.MustCompile(`^(att)?[1-9][0-9]{0,19}$`)

// DownloadJiraAttachment verifies that attachmentID belongs to an in-scope Jira
// issue, downloads its content with bounded size and strict credential handling,
// and saves it atomically inside <sessionDir>/uploads/jira-attachments/.
func (s *Service) DownloadJiraAttachment(ctx context.Context, rawKey, rawAttachmentID, sessionDir string) (AttachmentDownload, error) {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	attachmentID := strings.TrimSpace(rawAttachmentID)
	if domain.JiraProjectKey(key) == "" || !idPattern.MatchString(attachmentID) {
		return AttachmentDownload{}, errors.New("valid Jira issue key and numeric attachmentId are required")
	}
	if !filepath.IsAbs(sessionDir) {
		return AttachmentDownload{}, errors.New("invalid session directory")
	}

	s.mu.Lock()
	c, err := s.load(jira)
	s.mu.Unlock()
	if err != nil {
		return AttachmentDownload{}, errStorage
	}
	if c == nil {
		return AttachmentDownload{}, errRevoked
	}
	if !c.allows(domain.JiraProjectKey(key)) {
		return AttachmentDownload{}, errUnavailable
	}

	dlCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	var issue jiraIssue
	if err := s.request(dlCtx, c, "/rest/api/2/issue/"+key, url.Values{"fields": {"project,summary,attachment"}}, nil, &issue); err != nil {
		return AttachmentDownload{}, err
	}
	fields, err := issue.decode(c)
	if err != nil {
		return AttachmentDownload{}, err
	}
	var att *Attachment
	for _, rawAtt := range fields.Attachment {
		parsed, ok := rawAtt.toAttachment()
		if !ok {
			continue
		}
		if parsed.ID == attachmentID {
			att = &parsed
			break
		}
	}
	if att == nil {
		return AttachmentDownload{}, errUnavailable
	}
	if att.Size > maxAttachmentBytes {
		return AttachmentDownload{}, fmt.Errorf("attachment exceeds %d MiB limit", maxAttachmentBytes>>20)
	}

	data, err := s.downloadAttachmentBytes(dlCtx, c, *att)
	if err != nil {
		return AttachmentDownload{}, err
	}
	if !s.current(c) {
		return AttachmentDownload{}, errRevoked
	}
	if containsCredentialBytes(c, data) {
		return AttachmentDownload{}, errMalformed
	}

	safeName := safeAttachmentFilename(issue.Key, att.ID, att.Filename)
	outPath, err := writeSessionAttachment(sessionDir, attachmentJiraSubdir, safeName, data)
	if err != nil {
		return AttachmentDownload{}, err
	}
	sum := sha256.Sum256(data)
	return AttachmentDownload{
		Path:         outPath,
		IssueKey:     issue.Key,
		AttachmentID: att.ID,
		Filename:     att.Filename,
		MimeType:     att.MimeType,
		Size:         int64(len(data)),
		SHA256:       hex.EncodeToString(sum[:]),
	}, nil
}

func (s *Service) downloadAttachmentBytes(ctx context.Context, c *connection, att Attachment) ([]byte, error) {
	if c.Edition == cloud {
		return s.downloadRouteBytes(ctx, c, "/rest/api/2/attachment/content/"+att.ID)
	}
	return s.downloadRouteBytes(ctx, c, "/secure/attachment/"+att.ID+"/"+url.PathEscape(att.Filename))
}

func (s *Service) downloadConfluenceAttachmentBytes(ctx context.Context, c *connection, pageID string, att Attachment) ([]byte, error) {
	if c.Edition == cloud {
		return s.downloadRouteBytes(ctx, c, "/rest/api/content/"+pageID+"/child/attachment/"+att.ID+"/download")
	}
	return s.downloadRouteBytes(ctx, c, "/download/attachments/"+pageID+"/"+url.PathEscape(att.Filename))
}

func (s *Service) downloadRouteBytes(ctx context.Context, c *connection, route string) ([]byte, error) {
	if !s.current(c) {
		return nil, errRevoked
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint()+route, nil)
	if err != nil {
		return nil, errors.New("invalid Atlassian URL")
	}
	req.Header.Set("Accept", "*/*")
	if c.Edition == cloud {
		req.SetBasicAuth(c.Email, c.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("cannot reach Atlassian over HTTPS")
	}
	defer func() { _ = resp.Body.Close() }()

	if c.Edition == cloud && (resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther || resp.StatusCode == http.StatusTemporaryRedirect) {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc == "" {
			return nil, errMalformed
		}
		target, parseErr := req.URL.Parse(loc)
		if parseErr != nil || target.Scheme != "https" || target.User != nil || !isAllowedCloudMediaHost(c, target.Hostname()) {
			return nil, errMalformed
		}
		// Never forward Atlassian credentials to a pre-signed media redirect target.
		mediaReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if reqErr != nil {
			return nil, errMalformed
		}
		mediaReq.Header.Set("Accept", "*/*")
		mediaResp, doErr := s.client.Do(mediaReq)
		if doErr != nil {
			return nil, errors.New("cannot download Atlassian attachment")
		}
		defer func() { _ = mediaResp.Body.Close() }()
		return readAttachmentResponse(mediaResp)
	}

	if c.Edition == datacenter && (resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther) {
		// Data Center redirects unauthenticated attachment requests to login.
		return nil, errCredentials
	}
	return readAttachmentResponse(resp)
}

func readAttachmentResponse(resp *http.Response) ([]byte, error) {
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, errCredentials
	case http.StatusForbidden, http.StatusNotFound:
		return nil, errUnavailable
	case http.StatusTooManyRequests:
		if n, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 32); err == nil {
			return nil, fmt.Errorf("server rate limit, retry after %d seconds", n)
		}
		return nil, errors.New("server rate limit, try again later")
	default:
		return nil, fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, errors.New("cannot read Atlassian attachment")
	}
	if len(data) > maxAttachmentBytes {
		return nil, fmt.Errorf("attachment exceeds %d MiB limit", maxAttachmentBytes>>20)
	}
	return data, nil
}

func isAllowedCloudMediaHost(c *connection, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if base, err := url.Parse(c.BaseURL); err == nil && strings.EqualFold(host, base.Hostname()) {
		return true
	}
	for _, suffix := range []string{"atlassian.com", "atlassian.net", "atl-paas.net"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func containsCredentialBytes(c *connection, data []byte) bool {
	if bytes.Contains(data, []byte(c.Token)) {
		return true
	}
	if c.Edition == cloud {
		basic := base64.StdEncoding.EncodeToString([]byte(c.Email + ":" + c.Token))
		if bytes.Contains(data, []byte(basic)) {
			return true
		}
	}
	return false
}

func safeAttachmentFilename(issueKey, attachmentID, rawName string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(rawName), `\`, "/"))
	var cleaned strings.Builder
	for _, r := range base {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.':
			cleaned.WriteRune(r)
		default:
			cleaned.WriteByte('_')
		}
	}
	name := strings.TrimLeft(cleaned.String(), ".")
	if name == "" {
		name = "attachment"
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if len(ext) > 16 {
		ext = ""
		stem = name
	}
	if stem == "" {
		stem = "attachment"
	}
	maxStem := maxAttachmentNameBytes - len(ext)
	if maxStem < 8 {
		maxStem = 8
	}
	if len(stem) > maxStem {
		n := maxStem
		for n > 0 && !utf8.RuneStart(stem[n]) {
			n--
		}
		if n == 0 {
			stem = "attachment"
		} else {
			stem = stem[:n]
		}
	}
	return fmt.Sprintf("%s-%s-%s%s", issueKey, attachmentID, stem, ext)
}

// DownloadConfluenceAttachment verifies that attachmentID belongs to an in-scope
// Confluence page, downloads its content with bounded size and strict credential
// handling, and saves it atomically inside <sessionDir>/uploads/confluence-attachments/.
func (s *Service) DownloadConfluenceAttachment(ctx context.Context, rawPageID, rawAttachmentID, sessionDir string) (AttachmentDownload, error) {
	pageID := strings.TrimSpace(rawPageID)
	attachmentID := strings.TrimSpace(rawAttachmentID)
	if !idPattern.MatchString(pageID) || !confluenceAttachmentIDPattern.MatchString(attachmentID) {
		return AttachmentDownload{}, errors.New("valid Confluence pageId and attachmentId are required")
	}
	if !filepath.IsAbs(sessionDir) {
		return AttachmentDownload{}, errors.New("invalid session directory")
	}

	s.mu.Lock()
	c, err := s.load(confluence)
	s.mu.Unlock()
	if err != nil {
		return AttachmentDownload{}, errStorage
	}
	if c == nil {
		return AttachmentDownload{}, errRevoked
	}

	dlCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	if err := s.verifyConfluencePageScope(dlCtx, c, pageID); err != nil {
		return AttachmentDownload{}, err
	}
	att, err := s.getConfluenceAttachmentMeta(dlCtx, c, pageID, attachmentID)
	if err != nil {
		return AttachmentDownload{}, err
	}
	if att.Size > maxAttachmentBytes {
		return AttachmentDownload{}, fmt.Errorf("attachment exceeds %d MiB limit", maxAttachmentBytes>>20)
	}

	data, err := s.downloadConfluenceAttachmentBytes(dlCtx, c, pageID, att)
	if err != nil {
		return AttachmentDownload{}, err
	}
	if !s.current(c) {
		return AttachmentDownload{}, errRevoked
	}
	if containsCredentialBytes(c, data) {
		return AttachmentDownload{}, errMalformed
	}

	safeName := safeAttachmentFilename("page-"+pageID, att.ID, att.Filename)
	outPath, err := writeSessionAttachment(sessionDir, attachmentConfluenceSubdir, safeName, data)
	if err != nil {
		return AttachmentDownload{}, err
	}
	sum := sha256.Sum256(data)
	return AttachmentDownload{
		Path:         outPath,
		PageID:       pageID,
		AttachmentID: att.ID,
		Filename:     att.Filename,
		MimeType:     att.MimeType,
		Size:         int64(len(data)),
		SHA256:       hex.EncodeToString(sum[:]),
	}, nil
}

func (s *Service) verifyConfluencePageScope(ctx context.Context, c *connection, pageID string) error {
	var p content
	if c.Edition == cloud {
		if err := s.request(ctx, c, "/api/v2/pages/"+pageID, nil, nil, &p); err != nil {
			return err
		}
		if p.ID != pageID || !idPattern.MatchString(p.SpaceID) {
			return errMalformed
		}
		if err := s.request(ctx, c, "/api/v2/spaces/"+p.SpaceID, nil, nil, &p.Space); err != nil {
			return err
		}
		if !c.allows(p.Space.Key) {
			return errUnavailable
		}
		return nil
	}
	if err := s.request(ctx, c, "/rest/api/content/"+pageID, url.Values{"expand": {"space"}}, nil, &p); err != nil {
		return err
	}
	if p.ID != pageID || p.Type != "page" {
		return errMalformed
	}
	if !c.allows(p.Space.Key) {
		return errUnavailable
	}
	return nil
}

func (s *Service) getConfluenceAttachmentMeta(ctx context.Context, c *connection, pageID, attachmentID string) (Attachment, error) {
	if c.Edition == cloud {
		var raw struct {
			ID        string `json:"id"`
			PageID    string `json:"pageId"`
			Title     string `json:"title"`
			MediaType string `json:"mediaType"`
			FileSize  int64  `json:"fileSize"`
		}
		if err := s.request(ctx, c, "/api/v2/attachments/"+attachmentID, nil, nil, &raw); err != nil {
			return Attachment{}, err
		}
		name := strings.TrimSpace(raw.Title)
		if raw.ID != attachmentID || raw.PageID != pageID || name == "" {
			return Attachment{}, errUnavailable
		}
		return Attachment{
			ID:       raw.ID,
			Filename: name,
			MimeType: strings.TrimSpace(raw.MediaType),
			Size:     raw.FileSize,
		}, nil
	}

	var raw struct {
		ID        string               `json:"id"`
		Type      string               `json:"type"`
		Title     string               `json:"title"`
		Space     struct{ Key string } `json:"space"`
		Container struct{ ID string }  `json:"container"`
		Metadata  struct {
			MediaType string `json:"mediaType"`
		} `json:"metadata"`
		Extensions struct {
			MediaType string `json:"mediaType"`
			FileSize  int64  `json:"fileSize"`
		} `json:"extensions"`
	}
	if err := s.request(ctx, c, "/rest/api/content/"+attachmentID, url.Values{"expand": {"container,space"}}, nil, &raw); err != nil {
		return Attachment{}, err
	}
	name := strings.TrimSpace(raw.Title)
	if raw.ID != attachmentID || raw.Type != "attachment" || raw.Container.ID != pageID || !c.allows(raw.Space.Key) || name == "" {
		return Attachment{}, errUnavailable
	}
	mime := strings.TrimSpace(raw.Metadata.MediaType)
	if mime == "" {
		mime = strings.TrimSpace(raw.Extensions.MediaType)
	}
	return Attachment{
		ID:       raw.ID,
		Filename: name,
		MimeType: mime,
		Size:     raw.Extensions.FileSize,
	}, nil
}

func writeSessionAttachment(sessionDir, subdir, fileName string, data []byte) (string, error) {
	sessionRoot, err := os.OpenRoot(sessionDir)
	if err != nil {
		return "", errors.New("cannot open session directory")
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensurePrivateSubdir(sessionRoot, attachmentUploadsSubdir); err != nil {
		return "", err
	}
	uploadsRoot, err := sessionRoot.OpenRoot(attachmentUploadsSubdir)
	if err != nil {
		return "", errors.New("cannot open session uploads directory")
	}
	defer func() { _ = uploadsRoot.Close() }()

	if err := ensurePrivateSubdir(uploadsRoot, subdir); err != nil {
		return "", err
	}
	attRoot, err := uploadsRoot.OpenRoot(subdir)
	if err != nil {
		return "", errors.New("cannot open attachment directory")
	}
	defer func() { _ = attRoot.Close() }()

	tmpName := fmt.Sprintf(".%s.%s.tmp", fileName, uuid.NewString())
	f, err := attRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", errors.New("cannot create attachment file")
	}
	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = attRoot.Remove(tmpName)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return "", errors.New("cannot write attachment file")
	}
	if err := f.Sync(); err != nil {
		return "", errors.New("cannot sync attachment file")
	}
	if err := f.Close(); err != nil {
		return "", errors.New("cannot close attachment file")
	}
	if err := attRoot.Rename(tmpName, fileName); err != nil {
		return "", errors.New("cannot finalize attachment file")
	}
	committed = true
	return filepath.Join(sessionDir, attachmentUploadsSubdir, subdir, fileName), nil
}

func ensurePrivateSubdir(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot inspect session uploads directory")
		}
		if mkErr := root.Mkdir(name, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return errors.New("cannot create session uploads directory")
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("session uploads path is invalid")
	}
	return nil
}
