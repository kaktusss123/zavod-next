package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const ghPRJSONFields = "number,title,state,isDraft,url,headRefName,statusCheckRollup,updatedAt"

type ghPRPayload struct {
	Number            int                `json:"number"`
	Title             string             `json:"title"`
	State             string             `json:"state"`
	IsDraft           bool               `json:"isDraft"`
	URL               string             `json:"url"`
	HeadRefName       string             `json:"headRefName"`
	UpdatedAt         string             `json:"updatedAt"`
	StatusCheckRollup []ghCheckItemEntry `json:"statusCheckRollup"`
}

type ghCheckItemEntry struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
	DetailsURL string `json:"detailsUrl"`
	TargetURL  string `json:"targetUrl"`
}

type gitlabMRPayload struct {
	IID            int                    `json:"iid"`
	Title          string                 `json:"title"`
	State          string                 `json:"state"`
	Draft          bool                   `json:"draft"`
	WorkInProgress bool                   `json:"work_in_progress"`
	WebURL         string                 `json:"web_url"`
	SourceBranch   string                 `json:"source_branch"`
	UpdatedAt      string                 `json:"updated_at"`
	HeadPipeline   *gitlabPipelinePayload `json:"head_pipeline"`
}

type gitlabPipelinePayload struct {
	ProjectID   int64  `json:"project_id"`
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	WebURL      string `json:"web_url"`
	manualState domain.ChangeRequestCIState
}

func (c *Client) QueryByBranch(
	ctx context.Context,
	provider domain.ForgeProvider,
	host, repoPath, branch string,
	force bool,
) ([]domain.ChangeRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if domain.IsDefaultBaseBranch(branch) || strings.TrimSpace(repoPath) == "" {
		return nil, nil
	}
	normHost, err := domain.NormalizeForgeHost(provider, host)
	if err != nil {
		return nil, err
	}
	if !c.IsTrustedHost(provider, normHost) {
		return nil, nil
	}
	cfgSnap, gen := c.snapshotConfig()
	repoPath = strings.Trim(strings.TrimSpace(repoPath), "/")
	cacheKey := fmt.Sprintf("branch|%s|%s|%s|%s", provider, normHost, strings.ToLower(repoPath), branch)

	if !force {
		if entry, ok := c.getQueryCache(gen, cacheKey); ok {
			return append([]domain.ChangeRequest(nil), entry.crqs...), nil
		}
	}

	flightKey := fmt.Sprintf("g%d|%s", gen, cacheKey)
	res, err := c.doSingleflight(ctx, flightKey, func() (any, error) {
		queryCtx, cancel := context.WithTimeout(context.Background(), queryCmdTimeout*2)
		defer cancel()
		var (
			items []domain.ChangeRequest
			qErr  error
		)
		switch provider {
		case domain.ForgeProviderGitHub:
			items, qErr = c.queryGitHubByBranch(queryCtx, cfgSnap, gen, normHost, repoPath, branch)
		case domain.ForgeProviderGitLab:
			items, qErr = c.queryGitLabByBranch(queryCtx, cfgSnap, gen, normHost, repoPath, branch)
		default:
			return nil, fmt.Errorf("%w: unsupported provider %q", domain.ErrBadRequest, provider)
		}
		if qErr != nil {
			if !errors.Is(qErr, context.Canceled) && !errors.Is(qErr, context.DeadlineExceeded) {
				c.setQueryCache(gen, cacheKey, queryCacheEntry{expiresAt: c.now().Add(negativeQueryTTL)})
			}
			return nil, qErr
		}
		ttl := ttlForChangeRequests(items)
		expiresAt := c.now().Add(ttl)
		c.setQueryCache(gen, cacheKey, queryCacheEntry{
			crqs:      append([]domain.ChangeRequest(nil), items...),
			expiresAt: expiresAt,
		})
		for _, item := range items {
			if item.Number <= 0 || !item.Authoritative {
				continue
			}
			cp := item
			numKey := fmt.Sprintf("num|%s|%s|%s|%d", provider, normHost, strings.ToLower(repoPath), item.Number)
			c.setQueryCache(gen, numKey, queryCacheEntry{
				single:    &cp,
				expiresAt: expiresAt,
			})
		}
		return items, nil
	})
	if err != nil {
		return nil, err
	}
	// Clone per caller outside singleflight so concurrent callers never share backing arrays.
	return append([]domain.ChangeRequest(nil), res.([]domain.ChangeRequest)...), nil
}

func (c *Client) QueryByNumber(
	ctx context.Context,
	provider domain.ForgeProvider,
	host, repoPath string,
	number int,
	force bool,
) (*domain.ChangeRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if number <= 0 || strings.TrimSpace(repoPath) == "" {
		return nil, nil
	}
	normHost, err := domain.NormalizeForgeHost(provider, host)
	if err != nil {
		return nil, err
	}
	if !c.IsTrustedHost(provider, normHost) {
		return nil, nil
	}
	cfgSnap, gen := c.snapshotConfig()
	repoPath = strings.Trim(strings.TrimSpace(repoPath), "/")
	cacheKey := fmt.Sprintf("num|%s|%s|%s|%d", provider, normHost, strings.ToLower(repoPath), number)

	if !force {
		if entry, ok := c.getQueryCache(gen, cacheKey); ok {
			if entry.single == nil {
				return nil, nil
			}
			cp := *entry.single
			return &cp, nil
		}
	}

	flightKey := fmt.Sprintf("g%d|%s", gen, cacheKey)
	res, err := c.doSingleflight(ctx, flightKey, func() (any, error) {
		queryCtx, cancel := context.WithTimeout(context.Background(), queryCmdTimeout*2)
		defer cancel()
		var (
			item *domain.ChangeRequest
			qErr error
		)
		switch provider {
		case domain.ForgeProviderGitHub:
			item, qErr = c.queryGitHubByNumber(queryCtx, cfgSnap, gen, normHost, repoPath, number)
		case domain.ForgeProviderGitLab:
			item, qErr = c.queryGitLabByNumber(queryCtx, cfgSnap, gen, normHost, repoPath, number)
		default:
			return nil, fmt.Errorf("%w: unsupported provider %q", domain.ErrBadRequest, provider)
		}
		if qErr != nil {
			if !errors.Is(qErr, context.Canceled) && !errors.Is(qErr, context.DeadlineExceeded) {
				c.setQueryCache(gen, cacheKey, queryCacheEntry{expiresAt: c.now().Add(negativeQueryTTL)})
			}
			return nil, qErr
		}
		var ttl time.Duration
		var cachedCopy *domain.ChangeRequest
		if item == nil {
			ttl = negativeQueryTTL
		} else {
			ttl = ttlForChangeRequests([]domain.ChangeRequest{*item})
			cp := *item
			cachedCopy = &cp
		}
		c.setQueryCache(gen, cacheKey, queryCacheEntry{
			single:    cachedCopy,
			expiresAt: c.now().Add(ttl),
		})
		if cachedCopy != nil && cachedCopy.Branch != "" {
			branchKey := fmt.Sprintf("branch|%s|%s|%s|%s", provider, normHost, strings.ToLower(repoPath), cachedCopy.Branch)
			c.deleteQueryCache(gen, branchKey)
		}
		return cachedCopy, nil
	})
	if err != nil {
		return nil, err
	}
	// Clone per caller outside singleflight so concurrent sessions mutating ProjectName never race.
	shared := res.(*domain.ChangeRequest)
	if shared == nil {
		return nil, nil
	}
	cp := *shared
	return &cp, nil
}

func (c *Client) queryGitHubByBranch(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	gen uint64,
	host, repoPath, branch string,
) ([]domain.ChangeRequest, error) {
	resolved, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitHub))
	if err != nil {
		return nil, err
	}
	repoArg := ghRepoArg(host, repoPath)
	runCtx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()

	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolved,
		Args: []string{
			"pr", "list",
			"--repo", repoArg,
			"--head", branch,
			"--state", "all",
			"--limit", "3",
			"--json", ghPRJSONFields,
		},
		Env: buildEnvFromConfig(cfg, domain.ForgeProviderGitHub),
	})
	if res.Err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("gh pr list: %w", runCtx.Err())
		}
		raw := combinedOutput(res)
		if looksLikeQueryAuthError(strings.ToLower(raw)) {
			c.expireStatusCache(gen)
		}
		return nil, fmt.Errorf("gh pr list: %s", firstMeaningfulErrorLine(raw))
	}
	var raw []ghPRPayload
	if err := json.Unmarshal(res.Stdout, &raw); err != nil {
		return nil, fmt.Errorf("decode gh pr list: %w", err)
	}
	now := c.now()
	out := make([]domain.ChangeRequest, 0, len(raw))
	for _, pr := range raw {
		out = append(out, ghPRToDomain(host, repoPath, pr, domain.ChangeRequestSourceBranch, now))
	}
	return out, nil
}

func (c *Client) queryGitHubByNumber(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	gen uint64,
	host, repoPath string,
	number int,
) (*domain.ChangeRequest, error) {
	resolved, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitHub))
	if err != nil {
		return nil, err
	}
	repoArg := ghRepoArg(host, repoPath)
	runCtx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()

	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolved,
		Args: []string{
			"pr", "view", strconv.Itoa(number),
			"--repo", repoArg,
			"--json", ghPRJSONFields,
		},
		Env: buildEnvFromConfig(cfg, domain.ForgeProviderGitHub),
	})
	if res.Err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("gh pr view: %w", runCtx.Err())
		}
		raw := combinedOutput(res)
		if looksLikeQueryAuthError(strings.ToLower(raw)) {
			c.expireStatusCache(gen)
		}
		return nil, fmt.Errorf("gh pr view: %s", firstMeaningfulErrorLine(raw))
	}
	var pr ghPRPayload
	if err := json.Unmarshal(res.Stdout, &pr); err != nil {
		return nil, fmt.Errorf("decode gh pr view: %w", err)
	}
	crq := ghPRToDomain(host, repoPath, pr, domain.ChangeRequestSourceEvent, c.now())
	return &crq, nil
}

func (c *Client) queryGitLabByBranch(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	gen uint64,
	host, repoPath, branch string,
) ([]domain.ChangeRequest, error) {
	resolved, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitLab))
	if err != nil {
		return nil, err
	}
	env := buildEnvFromConfig(cfg, domain.ForgeProviderGitLab)
	endpoint := fmt.Sprintf(
		"projects/%s/merge_requests?source_branch=%s&order_by=updated_at&sort=desc&per_page=3",
		url.PathEscape(repoPath),
		url.QueryEscape(branch),
	)
	runCtx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()

	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolved,
		Args:   []string{"api", "--hostname", host, endpoint},
		Env:    env,
	})
	if res.Err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("glab api mr list: %w", runCtx.Err())
		}
		raw := combinedOutput(res)
		if looksLikeQueryAuthError(strings.ToLower(raw)) {
			c.expireStatusCache(gen)
		}
		return nil, fmt.Errorf("glab api mr list: %s", firstMeaningfulErrorLine(raw))
	}
	var raw []gitlabMRPayload
	if err := json.Unmarshal(res.Stdout, &raw); err != nil {
		return nil, fmt.Errorf("decode glab mr list: %w", err)
	}

	now := c.now()
	out := make([]domain.ChangeRequest, 0, len(raw))
	for _, mr := range raw {
		// GitLab's list endpoint omits head_pipeline; fetch the detailed MR for the most recent item
		// (or open/draft MRs) so CI status and exact pipeline web_url stay accurate.
		detailed := mr
		hasDetail := mr.HeadPipeline != nil
		if mr.IID > 0 && (len(out) == 0 || strings.EqualFold(mr.State, "opened")) {
			if full, detailErr := c.fetchGitLabMRDetail(ctx, gen, resolved, env, host, repoPath, mr.IID); detailErr == nil && full != nil {
				detailed = *full
				hasDetail = true
			}
		}
		crq := gitlabMRToDomain(host, repoPath, detailed, domain.ChangeRequestSourceBranch, now)
		if !hasDetail {
			crq.CIState = domain.ChangeRequestCIStateUnknown
			crq.Authoritative = false
		}
		out = append(out, crq)
	}
	return out, nil
}

func (c *Client) queryGitLabByNumber(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	gen uint64,
	host, repoPath string,
	number int,
) (*domain.ChangeRequest, error) {
	resolved, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitLab))
	if err != nil {
		return nil, err
	}
	env := buildEnvFromConfig(cfg, domain.ForgeProviderGitLab)
	mr, err := c.fetchGitLabMRDetail(ctx, gen, resolved, env, host, repoPath, number)
	if err != nil {
		return nil, err
	}
	if mr == nil {
		return nil, nil
	}
	crq := gitlabMRToDomain(host, repoPath, *mr, domain.ChangeRequestSourceEvent, c.now())
	return &crq, nil
}

func (c *Client) fetchGitLabMRDetail(
	ctx context.Context,
	gen uint64,
	resolvedBin string,
	env []string,
	host, repoPath string,
	iid int,
) (*gitlabMRPayload, error) {
	endpoint := fmt.Sprintf("projects/%s/merge_requests/%d", url.PathEscape(repoPath), iid)
	runCtx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()

	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolvedBin,
		Args:   []string{"api", "--hostname", host, endpoint},
		Env:    env,
	})
	if res.Err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("glab api mr view: %w", runCtx.Err())
		}
		raw := combinedOutput(res)
		if looksLikeQueryAuthError(strings.ToLower(raw)) {
			c.expireStatusCache(gen)
		}
		return nil, fmt.Errorf("glab api mr view: %s", firstMeaningfulErrorLine(raw))
	}
	var mr gitlabMRPayload
	if err := json.Unmarshal(res.Stdout, &mr); err != nil {
		return nil, fmt.Errorf("decode glab mr view: %w", err)
	}
	if p := mr.HeadPipeline; p != nil && p.ID > 0 && normalizeGitLabPipelineStatus(p.Status) == domain.ChangeRequestCIStateManual {
		project := url.PathEscape(repoPath)
		if p.ProjectID > 0 {
			project = strconv.FormatInt(p.ProjectID, 10)
		}
		// A blocked pipeline can still contain failed jobs with allow_failure.
		endpoint := fmt.Sprintf("projects/%s/pipelines/%d/jobs?scope%%5B%%5D=failed&per_page=1", project, p.ID)
		jobs := c.runner.Run(runCtx, ExecRequest{Binary: resolvedBin, Args: []string{"api", "--hostname", host, endpoint}, Env: env})
		p.manualState = manualPipelineState(jobs)
	}
	return &mr, nil
}

func manualPipelineState(res ExecResult) domain.ChangeRequestCIState {
	var jobs []struct {
		Status string `json:"status"`
	}
	if res.Err != nil || json.Unmarshal(res.Stdout, &jobs) != nil || jobs == nil {
		return domain.ChangeRequestCIStateManual
	}
	if len(jobs) == 0 {
		return domain.ChangeRequestCIStateManualClean
	}
	if jobs[0].Status == "failed" {
		return domain.ChangeRequestCIStateManualWarning
	}
	return domain.ChangeRequestCIStateManual
}

func ghRepoArg(host, repoPath string) string {
	if strings.EqualFold(host, "github.com") {
		return repoPath
	}
	return host + "/" + repoPath
}

func ghPRToDomain(
	host, repoPath string,
	pr ghPRPayload,
	source domain.ChangeRequestSource,
	now time.Time,
) domain.ChangeRequest {
	state := normalizeGitHubPRState(pr.State, pr.IsDraft)
	ciState, ciURL, ciRunID := summarizeGitHubChecks(pr.StatusCheckRollup)
	crqURL := strings.TrimSpace(pr.URL)
	if crqURL == "" && pr.Number > 0 {
		crqURL = fmt.Sprintf("https://%s/%s/pull/%d", host, repoPath, pr.Number)
	}
	return domain.ChangeRequest{
		Provider:      domain.ForgeProviderGitHub,
		Host:          host,
		RepoPath:      repoPath,
		Number:        pr.Number,
		Branch:        strings.TrimSpace(pr.HeadRefName),
		Title:         strings.TrimSpace(pr.Title),
		URL:           crqURL,
		State:         state,
		CIState:       ciState,
		CIURL:         ciURL,
		CIRunID:       ciRunID,
		Source:        source,
		UpdatedAt:     now,
		Authoritative: true,
	}
}

func normalizeGitHubPRState(raw string, isDraft bool) domain.ChangeRequestState {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "OPEN":
		if isDraft {
			return domain.ChangeRequestStateDraft
		}
		return domain.ChangeRequestStateOpen
	case "MERGED":
		return domain.ChangeRequestStateMerged
	case "CLOSED":
		return domain.ChangeRequestStateClosed
	default:
		return domain.ChangeRequestStateUnknown
	}
}

var ghRunIDRe = regexp.MustCompile(`/actions/runs/([0-9]+)`)

// summarizeGitHubChecks computes aggregate CI state and exact run link with strict priority:
// failed > running > pending > cancelled > passed (all non-skipped checks green) > skipped > unknown.
// An empty check rollup from an authoritative PR query reports "none" (no CI configured/reported).
func summarizeGitHubChecks(items []ghCheckItemEntry) (domain.ChangeRequestCIState, string, string) {
	if len(items) == 0 {
		return domain.ChangeRequestCIStateNone, "", ""
	}

	var (
		failedURL, runningURL, pendingURL, cancelledURL, passedURL string
		hasFailed, hasRunning, hasPending, hasCancelled            bool
		passedCount, skippedCount                                  int
	)

	for _, item := range items {
		link := strings.TrimSpace(item.DetailsURL)
		if link == "" {
			link = strings.TrimSpace(item.TargetURL)
		}
		st := classifyGitHubCheckItem(item)
		switch st {
		case domain.ChangeRequestCIStateFailed:
			hasFailed = true
			if failedURL == "" && link != "" {
				failedURL = link
			}
		case domain.ChangeRequestCIStateRunning:
			hasRunning = true
			if runningURL == "" && link != "" {
				runningURL = link
			}
		case domain.ChangeRequestCIStatePending:
			hasPending = true
			if pendingURL == "" && link != "" {
				pendingURL = link
			}
		case domain.ChangeRequestCIStateCancelled:
			hasCancelled = true
			if cancelledURL == "" && link != "" {
				cancelledURL = link
			}
		case domain.ChangeRequestCIStatePassed:
			passedCount++
			if passedURL == "" && link != "" {
				passedURL = link
			}
		case domain.ChangeRequestCIStateSkipped:
			skippedCount++
		}
	}

	var chosenState domain.ChangeRequestCIState
	var chosenURL string
	switch {
	case hasFailed:
		chosenState, chosenURL = domain.ChangeRequestCIStateFailed, failedURL
	case hasRunning:
		chosenState, chosenURL = domain.ChangeRequestCIStateRunning, runningURL
	case hasPending:
		chosenState, chosenURL = domain.ChangeRequestCIStatePending, pendingURL
	case hasCancelled:
		chosenState, chosenURL = domain.ChangeRequestCIStateCancelled, cancelledURL
	case passedCount > 0:
		chosenState, chosenURL = domain.ChangeRequestCIStatePassed, passedURL
	case skippedCount > 0:
		chosenState = domain.ChangeRequestCIStateSkipped
	default:
		chosenState = domain.ChangeRequestCIStateUnknown
	}

	runID := ""
	if m := ghRunIDRe.FindStringSubmatch(chosenURL); len(m) > 1 {
		runID = m[1]
	}
	return chosenState, chosenURL, runID
}

func classifyGitHubCheckItem(item ghCheckItemEntry) domain.ChangeRequestCIState {
	// StatusContext uses "state" (SUCCESS, FAILURE, ERROR, PENDING, EXPECTED).
	if strings.EqualFold(item.Typename, "StatusContext") || (item.Status == "" && item.State != "") {
		switch strings.ToUpper(strings.TrimSpace(item.State)) {
		case "FAILURE", "ERROR":
			return domain.ChangeRequestCIStateFailed
		case "PENDING", "EXPECTED":
			return domain.ChangeRequestCIStatePending
		case "SUCCESS":
			return domain.ChangeRequestCIStatePassed
		default:
			return domain.ChangeRequestCIStateUnknown
		}
	}

	// CheckRun uses "status" + "conclusion".
	switch strings.ToUpper(strings.TrimSpace(item.Status)) {
	case "IN_PROGRESS":
		return domain.ChangeRequestCIStateRunning
	case "QUEUED", "WAITING", "PENDING", "REQUESTED":
		return domain.ChangeRequestCIStatePending
	case "COMPLETED":
		switch strings.ToUpper(strings.TrimSpace(item.Conclusion)) {
		case "FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED":
			return domain.ChangeRequestCIStateFailed
		case "CANCELLED":
			return domain.ChangeRequestCIStateCancelled
		case "SKIPPED", "NEUTRAL", "STALE":
			return domain.ChangeRequestCIStateSkipped
		case "SUCCESS":
			return domain.ChangeRequestCIStatePassed
		default:
			return domain.ChangeRequestCIStateUnknown
		}
	default:
		return domain.ChangeRequestCIStateUnknown
	}
}

func gitlabMRToDomain(
	host, repoPath string,
	mr gitlabMRPayload,
	source domain.ChangeRequestSource,
	now time.Time,
) domain.ChangeRequest {
	isDraft := mr.Draft || mr.WorkInProgress ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(mr.Title)), "draft:") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(mr.Title)), "wip:")
	state := normalizeGitLabMRState(mr.State, isDraft)
	ciState := domain.ChangeRequestCIStateNone
	ciURL := ""
	ciRunID := ""
	if mr.HeadPipeline != nil {
		ciState = normalizeGitLabPipelineStatus(mr.HeadPipeline.Status)
		if mr.HeadPipeline.manualState != "" {
			ciState = mr.HeadPipeline.manualState
		}
		ciURL = strings.TrimSpace(mr.HeadPipeline.WebURL)
		if mr.HeadPipeline.ID > 0 {
			ciRunID = strconv.FormatInt(mr.HeadPipeline.ID, 10)
		}
	}
	crqURL := strings.TrimSpace(mr.WebURL)
	if crqURL == "" && mr.IID > 0 {
		crqURL = fmt.Sprintf("https://%s/%s/-/merge_requests/%d", host, repoPath, mr.IID)
	}
	return domain.ChangeRequest{
		Provider:      domain.ForgeProviderGitLab,
		Host:          host,
		RepoPath:      repoPath,
		Number:        mr.IID,
		Branch:        strings.TrimSpace(mr.SourceBranch),
		Title:         strings.TrimSpace(mr.Title),
		URL:           crqURL,
		State:         state,
		CIState:       ciState,
		CIURL:         ciURL,
		CIRunID:       ciRunID,
		Source:        source,
		UpdatedAt:     now,
		Authoritative: true,
	}
}

func normalizeGitLabMRState(raw string, isDraft bool) domain.ChangeRequestState {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "opened":
		if isDraft {
			return domain.ChangeRequestStateDraft
		}
		return domain.ChangeRequestStateOpen
	case "merged":
		return domain.ChangeRequestStateMerged
	case "closed":
		return domain.ChangeRequestStateClosed
	default:
		return domain.ChangeRequestStateUnknown
	}
}

func normalizeGitLabPipelineStatus(raw string) domain.ChangeRequestCIState {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success":
		return domain.ChangeRequestCIStatePassed
	case "failed":
		return domain.ChangeRequestCIStateFailed
	case "running":
		return domain.ChangeRequestCIStateRunning
	case "pending", "created", "waiting_for_resource", "preparing", "scheduled":
		return domain.ChangeRequestCIStatePending
	case "manual":
		return domain.ChangeRequestCIStateManual
	case "canceled", "canceling":
		return domain.ChangeRequestCIStateCancelled
	case "skipped":
		return domain.ChangeRequestCIStateSkipped
	default:
		return domain.ChangeRequestCIStateUnknown
	}
}

func ttlForChangeRequests(items []domain.ChangeRequest) time.Duration {
	if len(items) == 0 {
		return settledOpenQueryTTL
	}
	allSettledClosed := true
	for _, item := range items {
		if item.CIState.IsActive() {
			return activeQueryTTL
		}
		if item.State != domain.ChangeRequestStateMerged && item.State != domain.ChangeRequestStateClosed {
			allSettledClosed = false
		}
	}
	if allSettledClosed {
		return closedQueryTTL
	}
	return settledOpenQueryTTL
}

func (c *Client) getQueryCache(gen uint64, key string) (queryCacheEntry, bool) {
	c.queryMu.RLock()
	defer c.queryMu.RUnlock()
	if c.queryGen != gen {
		return queryCacheEntry{}, false
	}
	entry, ok := c.queryCache[key]
	if !ok || c.now().After(entry.expiresAt) {
		return queryCacheEntry{}, false
	}
	return entry, true
}

func (c *Client) setQueryCache(gen uint64, key string, entry queryCacheEntry) {
	c.queryMu.Lock()
	defer c.queryMu.Unlock()
	if c.queryGen != gen {
		return
	}
	if len(c.queryCache) >= maxQueryCacheSize {
		now := c.now()
		for k, v := range c.queryCache {
			if now.After(v.expiresAt) {
				delete(c.queryCache, k)
			}
		}
		if len(c.queryCache) >= maxQueryCacheSize {
			// Evict oldest expiring entry if still at capacity.
			var oldestKey string
			var oldestExp time.Time
			for k, v := range c.queryCache {
				if oldestKey == "" || v.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.expiresAt
				}
			}
			if oldestKey != "" {
				delete(c.queryCache, oldestKey)
			}
		}
	}
	c.queryCache[key] = entry
}

func (c *Client) deleteQueryCache(gen uint64, key string) {
	c.queryMu.Lock()
	if c.queryGen == gen {
		delete(c.queryCache, key)
	}
	c.queryMu.Unlock()
}
