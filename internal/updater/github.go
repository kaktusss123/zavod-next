package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	DefaultRepo       = "kaktusss123/zavod-next"
	DefaultAPIBaseURL = "https://api.github.com"

	maxMetadataBytes    = 1 << 20   // 1 MiB for release-meta.json / SHA256SUMS
	maxReleaseListBytes = 4 << 20   // 4 MiB per fallback release page
	maxBinaryBytes      = 256 << 20 // 256 MiB safety cap for executable download
	ghTokenTimeout      = 2 * time.Second
)

var (
	errGitHubNotFound  = errors.New("GitHub release not found (HTTP 404)")
	errNoStableRelease = errors.New("no stable vMAJOR.MINOR.PATCH release found")
)

type assetHTTPStatusError struct {
	StatusCode int
}

func (e assetHTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

type missingAssetError struct {
	msg string
}

func (e missingAssetError) Error() string {
	return e.msg
}

func isTransientPublishError(err error) bool {
	if err == nil {
		return false
	}
	var statusErr assetHTTPStatusError
	if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
		return true
	}
	var missingErr missingAssetError
	return errors.As(err, &missingErr)
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	HTMLURL     string        `json:"html_url"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt *time.Time    `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type releaseMeta struct {
	Tag     string `json:"tag"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"builtAt"`
}

type fetchedRelease struct {
	release githubRelease
	meta    releaseMeta
	info    domain.UpdateRelease
}

func (r githubRelease) findAsset(name string) (githubAsset, bool) {
	for _, asset := range r.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return githubAsset{}, false
}

// DefaultTokenResolver resolves an optional GitHub API token in order:
// GH_TOKEN -> GITHUB_TOKEN -> `gh auth token` -> empty (unauthenticated).
func DefaultTokenResolver(ctx context.Context) string {
	if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		return tok
	}
	tCtx, cancel := context.WithTimeout(ctx, ghTokenTimeout)
	defer cancel()
	cmd := exec.CommandContext(tCtx, "gh", "auth", "token")
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newDefaultHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if len(via) > 0 {
				for _, prev := range via {
					if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
						return errors.New("refusing redirect downgrade from HTTPS")
					}
				}
				// Never forward GitHub API tokens across host or scheme boundaries (e.g. S3 presigned URLs).
				if !strings.EqualFold(req.URL.Host, via[0].URL.Host) || !strings.EqualFold(req.URL.Scheme, via[0].URL.Scheme) {
					req.Header.Del("Authorization")
				}
			}
			return nil
		},
	}
}

type githubClient struct {
	apiBaseURL     string
	repo           string
	metaClient     *http.Client
	downloadClient *http.Client
	tokenResolver  func(context.Context) string
}

func (g *githubClient) resolveToken(ctx context.Context) string {
	if g.tokenResolver == nil {
		return ""
	}
	return strings.TrimSpace(g.tokenResolver(ctx))
}

func (g *githubClient) releaseEndpoint(channel domain.UpdateChannel) (string, error) {
	base := strings.TrimRight(g.apiBaseURL, "/")
	repo := strings.Trim(g.repo, "/")
	if base == "" || repo == "" {
		return "", fmt.Errorf("invalid update repository configuration")
	}
	switch channel {
	case domain.UpdateChannelEdge:
		return base + "/repos/" + repo + "/releases/tags/edge", nil
	case domain.UpdateChannelStable:
		return base + "/repos/" + repo + "/releases/latest", nil
	default:
		return "", fmt.Errorf("unsupported update channel %q", channel)
	}
}

func (g *githubClient) fetchRelease(
	ctx context.Context,
	channel domain.UpdateChannel,
	etag string,
	cached *fetchedRelease,
) (*fetchedRelease, string, error) {
	endpoint, err := g.releaseEndpoint(channel)
	if err != nil {
		return nil, etag, err
	}
	token := g.resolveToken(ctx)

	rel, newETag, notModified, err := g.getReleaseJSON(ctx, endpoint, token, etag)
	if err != nil {
		if channel == domain.UpdateChannelStable && errors.Is(err, errGitHubNotFound) {
			fallbackRel, found, fallbackErr := g.findLatestStableFromList(ctx, token)
			switch {
			case fallbackErr == nil && found:
				rel = fallbackRel
				newETag = ""
				err = nil
			case fallbackErr == nil && !found:
				return nil, "", errNoStableRelease
			case fallbackErr != nil && !errors.Is(fallbackErr, errGitHubNotFound):
				return nil, etag, fallbackErr
			default:
				return nil, etag, err
			}
		}
		if err != nil {
			return nil, etag, err
		}
	}
	if notModified {
		if cached != nil {
			return cached, newETag, nil
		}
		// Defensive fallback if cache was unexpectedly empty on 304: re-fetch without ETag.
		rel, newETag, _, err = g.getReleaseJSON(ctx, endpoint, token, "")
		if err != nil {
			return nil, "", err
		}
	}

	switch channel {
	case domain.UpdateChannelStable:
		if !isValidStableRelease(rel) {
			fallbackRel, found, fallbackErr := g.findLatestStableFromList(ctx, token)
			switch {
			case fallbackErr == nil && found:
				rel = fallbackRel
				// Never reuse /releases/latest ETag when the chosen release came from /releases fallback.
				newETag = ""
			case fallbackErr == nil && !found:
				return nil, "", errNoStableRelease
			case fallbackErr != nil && !errors.Is(fallbackErr, errGitHubNotFound):
				return nil, newETag, fallbackErr
			case rel.Draft || rel.Prerelease:
				return nil, newETag, fmt.Errorf("latest release %q is draft or prerelease", rel.TagName)
			default:
				return nil, newETag, fmt.Errorf("latest release tag %q is not strict vMAJOR.MINOR.PATCH", rel.TagName)
			}
		}
	case domain.UpdateChannelEdge:
		if rel.TagName != "edge" {
			return nil, newETag, fmt.Errorf("edge release has unexpected tag %q", rel.TagName)
		}
	}

	metaAsset, ok := rel.findAsset("release-meta.json")
	if !ok {
		return nil, newETag, missingAssetError{msg: fmt.Sprintf("release %q is missing release-meta.json", rel.TagName)}
	}
	metaRaw, err := g.downloadAssetBytes(ctx, metaAsset, token, maxMetadataBytes)
	if err != nil {
		return nil, newETag, fmt.Errorf("download release-meta.json: %w", err)
	}
	meta, err := parseAndValidateReleaseMeta(metaRaw, rel.TagName)
	if err != nil {
		return nil, newETag, err
	}

	version := strings.TrimSpace(meta.Version)
	if version == "" {
		version = rel.TagName
	}
	info := domain.UpdateRelease{
		Tag:         rel.TagName,
		Version:     version,
		Commit:      meta.Commit,
		BuiltAt:     meta.BuiltAt,
		PublishedAt: rel.PublishedAt,
		HTMLURL:     rel.HTMLURL,
		Prerelease:  rel.Prerelease,
	}
	return &fetchedRelease{
		release: rel,
		meta:    meta,
		info:    info,
	}, newETag, nil
}

func isValidStableRelease(rel githubRelease) bool {
	if rel.Draft || rel.Prerelease {
		return false
	}
	_, ok := ParseStableVersion(rel.TagName)
	return ok
}

func (g *githubClient) findLatestStableFromList(
	ctx context.Context,
	token string,
) (githubRelease, bool, error) {
	base := strings.TrimRight(g.apiBaseURL, "/")
	repo := strings.Trim(g.repo, "/")
	if base == "" || repo == "" {
		return githubRelease{}, false, fmt.Errorf("invalid update repository configuration")
	}
	var (
		best    githubRelease
		bestVer StableVersion
		found   bool
	)
	// Use GitHub's page numbers on the configured origin. Never forward a token to a Link URL.
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s/repos/%s/releases?per_page=30&page=%d", base, repo, page)
		releases, more, err := g.releasePage(ctx, endpoint, token)
		if err != nil {
			return githubRelease{}, false, err
		}
		for _, cand := range releases {
			if cand.Draft || cand.Prerelease {
				continue
			}
			v, ok := ParseStableVersion(cand.TagName)
			if !ok {
				continue
			}
			if !found || CompareStableVersions(v, bestVer) > 0 {
				best = cand
				bestVer = v
				found = true
			}
		}

		if !more {
			return best, found, nil
		}
	}
}

func (g *githubClient) releasePage(ctx context.Context, endpoint, token string) ([]githubRelease, bool, error) {
	resp, err := g.requestRelease(ctx, endpoint, token, "")
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false, formatGitHubHTTPError(resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseListBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read GitHub releases list: %w", err)
	}
	if len(body) > maxReleaseListBytes {
		return nil, false, fmt.Errorf("GitHub releases list exceeds size limit")
	}

	var releases []githubRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, false, fmt.Errorf("decode GitHub releases list JSON: %w", err)
	}

	return releases, strings.Contains(resp.Header.Get("Link"), `rel="next"`), nil
}

func (g *githubClient) requestRelease(ctx context.Context, endpoint, token, etag string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "zavod-updater")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := g.metaClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query GitHub releases: %w", err)
	}
	return resp, nil
}

func (g *githubClient) getReleaseJSON(
	ctx context.Context,
	endpoint, token, etag string,
) (githubRelease, string, bool, error) {
	resp, err := g.requestRelease(ctx, endpoint, token, etag)
	if err != nil {
		return githubRelease{}, etag, false, err
	}
	defer func() { _ = resp.Body.Close() }()

	respETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		if respETag == "" {
			respETag = etag
		}
		return githubRelease{}, respETag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return githubRelease{}, etag, false, formatGitHubHTTPError(resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		return githubRelease{}, etag, false, fmt.Errorf("read GitHub release response: %w", err)
	}
	if len(body) > maxMetadataBytes {
		return githubRelease{}, etag, false, fmt.Errorf("GitHub release response exceeds size limit")
	}

	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return githubRelease{}, etag, false, fmt.Errorf("decode GitHub release JSON: %w", err)
	}
	return rel, respETag, false, nil
}

func formatGitHubHTTPError(resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return fmt.Errorf("GitHub API rate limit exceeded (HTTP 403)")
	}
	if resp.StatusCode == http.StatusNotFound {
		return errGitHubNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("GitHub API authorization failed (HTTP %d)", resp.StatusCode)
	}
	return fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
}

func (g *githubClient) openAssetRequest(ctx context.Context, asset githubAsset, token string) (*http.Request, error) {
	var targetURL string
	useAPI := token != "" && strings.TrimSpace(asset.URL) != ""
	if useAPI {
		targetURL = strings.TrimSpace(asset.URL)
	} else {
		targetURL = strings.TrimSpace(asset.BrowserDownloadURL)
		if targetURL == "" {
			targetURL = strings.TrimSpace(asset.URL)
		}
	}
	if targetURL == "" {
		return nil, fmt.Errorf("release asset %q has no download URL", asset.Name)
	}

	baseURL, err := url.Parse(strings.TrimSpace(g.apiBaseURL))
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" {
		return nil, fmt.Errorf("invalid update API base URL")
	}
	parsedTarget, err := url.Parse(targetURL)
	if err != nil || parsedTarget.Scheme == "" || parsedTarget.Host == "" {
		return nil, fmt.Errorf("release asset %q has invalid download URL", asset.Name)
	}
	if strings.EqualFold(baseURL.Scheme, "https") && !strings.EqualFold(parsedTarget.Scheme, "https") {
		return nil, fmt.Errorf("release asset %q must use HTTPS", asset.Name)
	}
	if useAPI && (!strings.EqualFold(parsedTarget.Scheme, baseURL.Scheme) || !strings.EqualFold(parsedTarget.Host, baseURL.Host)) {
		return nil, fmt.Errorf("release asset %q API URL host mismatch", asset.Name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "zavod-updater")
	if useAPI {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/octet-stream")
	}
	return req, nil
}

func (g *githubClient) downloadAssetBytes(ctx context.Context, asset githubAsset, token string, limit int64) ([]byte, error) {
	req, err := g.openAssetRequest(ctx, asset, token)
	if err != nil {
		return nil, err
	}
	resp, err := g.metaClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, assetHTTPStatusError{StatusCode: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("asset %s exceeds size limit", asset.Name)
	}
	return data, nil
}

func (g *githubClient) downloadAssetToFile(
	ctx context.Context,
	asset githubAsset,
	token string,
	dstPath string,
	onProgress func(downloaded, total int64),
) (string, error) {
	req, err := g.openAssetRequest(ctx, asset, token)
	if err != nil {
		return "", err
	}
	resp, err := g.downloadClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", assetHTTPStatusError{StatusCode: resp.StatusCode}
	}

	total := resp.ContentLength
	if total <= 0 && asset.Size > 0 {
		total = asset.Size
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	hasher := sha256.New()
	buf := make([]byte, 32*1024)
	var downloaded int64
	if onProgress != nil {
		onProgress(0, total)
	}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxBinaryBytes {
				return "", fmt.Errorf("asset %s exceeds maximum binary size (%d bytes)", asset.Name, maxBinaryBytes)
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			if onProgress != nil {
				onProgress(downloaded, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", readErr
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func parseAndValidateReleaseMeta(raw []byte, expectedTag string) (releaseMeta, error) {
	var meta releaseMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return releaseMeta{}, fmt.Errorf("invalid release-meta.json: %w", err)
	}
	meta.Tag = strings.TrimSpace(meta.Tag)
	meta.Version = strings.TrimSpace(meta.Version)
	meta.Commit = strings.TrimSpace(meta.Commit)
	meta.BuiltAt = strings.TrimSpace(meta.BuiltAt)
	if meta.Tag != expectedTag {
		return releaseMeta{}, fmt.Errorf("release-meta.json tag %q does not match release tag %q", meta.Tag, expectedTag)
	}
	if !IsValidCommitSHA(meta.Commit) {
		return releaseMeta{}, fmt.Errorf("release-meta.json has invalid commit SHA %q", meta.Commit)
	}
	return meta, nil
}
