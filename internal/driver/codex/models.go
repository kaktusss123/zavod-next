package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const maxModelListPages = 10

type modelListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

type reasoningEffortWire struct {
	ReasoningEffort string `json:"reasoningEffort"`
	Description     string `json:"description,omitempty"`
}

type modelListItemWire struct {
	ID                        string                `json:"id"`
	Model                     string                `json:"model"`
	DisplayName               string                `json:"displayName"`
	Hidden                    bool                  `json:"hidden"`
	IsDefault                 bool                  `json:"isDefault"`
	SupportedReasoningEfforts []reasoningEffortWire `json:"supportedReasoningEfforts"`
	DefaultReasoningEffort    string                `json:"defaultReasoningEffort"`
}

type modelListResponse struct {
	Data       []modelListItemWire `json:"data"`
	NextCursor *string             `json:"nextCursor"`
}

type modelFetch struct {
	done   chan struct{}
	models []domain.ModelInfo
}

type modelCache struct {
	mu         sync.Mutex
	generation uint64
	models     []domain.ModelInfo
	expires    time.Time
	inflight   *modelFetch
}

func (d *Driver) invalidateModelCache() {
	d.modelCache.mu.Lock()
	d.modelCache.generation++
	d.modelCache.models = nil
	d.modelCache.expires = time.Time{}
	d.modelCache.inflight = nil
	d.modelCache.mu.Unlock()
}

func cloneModels(models []domain.ModelInfo) []domain.ModelInfo {
	if len(models) == 0 {
		return nil
	}
	out := make([]domain.ModelInfo, len(models))
	for i, m := range models {
		out[i] = domain.ModelInfo{
			ID:             m.ID,
			DisplayName:    m.DisplayName,
			ThinkingLevels: append([]string(nil), m.ThinkingLevels...),
		}
	}
	return out
}

func (d *Driver) resolveModels(ctx context.Context) []domain.ModelInfo {
	if len(d.cfg.Models) > 0 {
		return cloneModels(d.cfg.Models)
	}

	d.modelCache.mu.Lock()
	if len(d.modelCache.models) > 0 && time.Now().Before(d.modelCache.expires) {
		cached := cloneModels(d.modelCache.models)
		d.modelCache.mu.Unlock()
		return cached
	}
	if ctx.Err() != nil {
		d.modelCache.mu.Unlock()
		return DefaultModels()
	}
	if call := d.modelCache.inflight; call != nil {
		d.modelCache.mu.Unlock()
		select {
		case <-call.done:
			return cloneModels(call.models)
		case <-ctx.Done():
			return DefaultModels()
		}
	}

	call := &modelFetch{done: make(chan struct{})}
	fetchGen := d.modelCache.generation
	d.modelCache.inflight = call
	d.modelCache.mu.Unlock()

	models, err := d.fetchModels(ctx)
	cacheTTL := d.cfg.ModelListCacheTTL
	shouldCache := true
	if err != nil || len(models) == 0 {
		models = DefaultModels()
		cacheTTL = d.cfg.ModelListFailureCooldown
		if errors.Is(ctx.Err(), context.Canceled) {
			shouldCache = false
		}
	}

	d.modelCache.mu.Lock()
	if shouldCache && d.modelCache.generation == fetchGen {
		d.modelCache.models = cloneModels(models)
		d.modelCache.expires = time.Now().Add(cacheTTL)
	}
	if d.modelCache.inflight == call {
		d.modelCache.inflight = nil
	}
	call.models = models
	close(call.done)
	d.modelCache.mu.Unlock()

	return cloneModels(models)
}

func (d *Driver) fetchModels(ctx context.Context) ([]domain.ModelInfo, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, d.cfg.ModelListTimeout)
	defer cancel()

	tr, err := transport.Start(fetchCtx, d.baseTransportConfig())
	if err != nil {
		if tr != nil {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			_ = d.closeTr(closeCtx, tr)
			closeCancel()
		}
		return nil, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
		defer closeCancel()
		_ = d.closeTr(closeCtx, tr)
	}()

	if err := d.initialize(fetchCtx, tr); err != nil {
		return nil, err
	}

	var allItems []modelListItemWire
	seenCursors := make(map[string]struct{})
	cursor := ""
	for page := 0; page < maxModelListPages; page++ {
		res := tr.Call(fetchCtx, "model/list", modelListParams{Cursor: cursor}, nil)
		if res.Err != nil {
			return nil, fmt.Errorf("codex model/list: %w", res.Err)
		}
		var resp modelListResponse
		if err := json.Unmarshal(res.Result, &resp); err != nil {
			return nil, fmt.Errorf("decode codex model/list response: %w", err)
		}
		allItems = append(allItems, resp.Data...)

		if resp.NextCursor == nil {
			break
		}
		next := strings.TrimSpace(*resp.NextCursor)
		if next == "" {
			break
		}
		if _, seen := seenCursors[next]; seen {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}

	models := mapModelListItems(allItems)
	if len(models) == 0 {
		return nil, errors.New("codex model/list returned no visible models")
	}
	return models, nil
}

func mapModelListItems(items []modelListItemWire) []domain.ModelInfo {
	defaults := make([]domain.ModelInfo, 0, len(items))
	others := make([]domain.ModelInfo, 0, len(items))
	seenIDs := make(map[string]struct{}, len(items))

	for _, item := range items {
		if item.Hidden {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = strings.TrimSpace(item.Model)
		}
		if id == "" {
			continue
		}
		if _, dup := seenIDs[id]; dup {
			continue
		}
		seenIDs[id] = struct{}{}

		displayName := strings.TrimSpace(item.DisplayName)
		if displayName == "" {
			displayName = id
		}

		info := domain.ModelInfo{
			ID:             id,
			DisplayName:    displayName,
			ThinkingLevels: mapThinkingLevels(item.SupportedReasoningEfforts),
		}
		if item.IsDefault {
			defaults = append(defaults, info)
		} else {
			others = append(others, info)
		}
	}

	return append(defaults, others...)
}

func mapThinkingLevels(efforts []reasoningEffortWire) []string {
	if len(efforts) == 0 {
		return nil
	}
	levels := make([]string, 0, len(efforts))
	seen := make(map[string]struct{}, len(efforts))
	for _, e := range efforts {
		level := strings.TrimSpace(e.ReasoningEffort)
		if level == "" {
			continue
		}
		if _, dup := seen[level]; dup {
			continue
		}
		seen[level] = struct{}{}
		levels = append(levels, level)
	}
	if len(levels) == 0 {
		return nil
	}
	return levels
}
