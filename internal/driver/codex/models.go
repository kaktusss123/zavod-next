package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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

type modelCatalog struct {
	models         []domain.ModelInfo
	defaultModelID string
	defaultEfforts map[string]string
}

func (c modelCatalog) clone() modelCatalog {
	return modelCatalog{
		models:         cloneModels(c.models),
		defaultModelID: c.defaultModelID,
		defaultEfforts: maps.Clone(c.defaultEfforts),
	}
}

type modelFetch struct {
	done   chan struct{}
	result modelCatalog
}

type modelCache struct {
	mu         sync.Mutex
	generation uint64
	result     modelCatalog
	expires    time.Time
	inflight   *modelFetch
}

func (d *Driver) invalidateModelCache() {
	d.modelCache.mu.Lock()
	d.modelCache.generation++
	d.modelCache.result = modelCatalog{}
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

func (d *Driver) resolveCatalog(ctx context.Context) modelCatalog {
	if len(d.cfg.Models) > 0 {
		return modelCatalog{models: cloneModels(d.cfg.Models)}
	}

	d.modelCache.mu.Lock()
	if len(d.modelCache.result.models) > 0 && time.Now().Before(d.modelCache.expires) {
		cached := d.modelCache.result.clone()
		d.modelCache.mu.Unlock()
		return cached
	}
	if ctx.Err() != nil {
		if len(d.modelCache.result.models) > 0 {
			cached := d.modelCache.result.clone()
			d.modelCache.mu.Unlock()
			return cached
		}
		d.modelCache.mu.Unlock()
		return modelCatalog{models: DefaultModels()}
	}
	if call := d.modelCache.inflight; call != nil {
		d.modelCache.mu.Unlock()
		select {
		case <-call.done:
			return call.result.clone()
		case <-ctx.Done():
			d.modelCache.mu.Lock()
			if len(d.modelCache.result.models) > 0 {
				cached := d.modelCache.result.clone()
				d.modelCache.mu.Unlock()
				return cached
			}
			d.modelCache.mu.Unlock()
			return modelCatalog{models: DefaultModels()}
		}
	}

	call := &modelFetch{done: make(chan struct{})}
	fetchGen := d.modelCache.generation
	d.modelCache.inflight = call
	d.modelCache.mu.Unlock()

	fetched, err := d.fetchCatalog(ctx)
	failed := err != nil || len(fetched.models) == 0
	cacheTTL := d.cfg.ModelListCacheTTL
	shouldCache := true
	if failed {
		cacheTTL = d.cfg.ModelListFailureCooldown
		if errors.Is(ctx.Err(), context.Canceled) {
			shouldCache = false
		}
	}

	d.modelCache.mu.Lock()
	var result modelCatalog
	if failed {
		if d.modelCache.generation == fetchGen && len(d.modelCache.result.models) > 0 {
			result = d.modelCache.result.clone()
			if shouldCache {
				d.modelCache.expires = time.Now().Add(cacheTTL)
			}
		} else {
			result = modelCatalog{models: DefaultModels()}
			if shouldCache && d.modelCache.generation == fetchGen {
				d.modelCache.result = result.clone()
				d.modelCache.expires = time.Now().Add(cacheTTL)
			}
		}
	} else {
		result = fetched.clone()
		if d.modelCache.generation == fetchGen {
			d.modelCache.result = fetched.clone()
			d.modelCache.expires = time.Now().Add(cacheTTL)
		}
	}
	if d.modelCache.inflight == call {
		d.modelCache.inflight = nil
	}
	call.result = result
	close(call.done)
	d.modelCache.mu.Unlock()

	return result.clone()
}

func (d *Driver) fetchCatalog(ctx context.Context) (modelCatalog, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, d.cfg.ModelListTimeout)
	defer cancel()

	tr, err := transport.Start(fetchCtx, d.baseTransportConfig())
	if err != nil {
		if tr != nil {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			_ = d.closeTr(closeCtx, tr)
			closeCancel()
		}
		return modelCatalog{}, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
		defer closeCancel()
		_ = d.closeTr(closeCtx, tr)
	}()

	if err := d.initialize(fetchCtx, tr); err != nil {
		return modelCatalog{}, err
	}

	var allItems []modelListItemWire
	seenCursors := make(map[string]struct{})
	cursor := ""
	for page := 0; page < maxModelListPages; page++ {
		res := tr.Call(fetchCtx, "model/list", modelListParams{Cursor: cursor}, nil)
		if res.Err != nil {
			return modelCatalog{}, fmt.Errorf("codex model/list: %w", res.Err)
		}
		var resp modelListResponse
		if err := json.Unmarshal(res.Result, &resp); err != nil {
			return modelCatalog{}, fmt.Errorf("decode codex model/list response: %w", err)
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

	cat := mapModelListItems(allItems)
	if len(cat.models) == 0 {
		return modelCatalog{}, errors.New("codex model/list returned no visible models")
	}
	return cat, nil
}

func mapModelListItems(items []modelListItemWire) modelCatalog {
	defaults := make([]domain.ModelInfo, 0, len(items))
	others := make([]domain.ModelInfo, 0, len(items))
	seenIDs := make(map[string]struct{}, len(items))
	var (
		defaultModelID string
		defaultEfforts map[string]string
	)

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

		levels := mapThinkingLevels(item.SupportedReasoningEfforts)
		info := domain.ModelInfo{
			ID:             id,
			DisplayName:    displayName,
			ThinkingLevels: levels,
		}
		if effort := strings.TrimSpace(item.DefaultReasoningEffort); effort != "" && slices.Contains(levels, effort) {
			if defaultEfforts == nil {
				defaultEfforts = make(map[string]string)
			}
			defaultEfforts[id] = effort
		}
		if item.IsDefault {
			if defaultModelID == "" {
				defaultModelID = id
			}
			defaults = append(defaults, info)
		} else {
			others = append(others, info)
		}
	}

	return modelCatalog{
		models:         append(defaults, others...),
		defaultModelID: defaultModelID,
		defaultEfforts: defaultEfforts,
	}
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
