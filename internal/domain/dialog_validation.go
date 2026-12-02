package domain

import (
	"fmt"
	"math"
	"reflect"
	"strings"
)

// ValidatePermissionGrant ensures an approval cannot expand the requested access.
func ValidatePermissionGrant(granted, requested map[string]any) error {
	for category, value := range granted {
		switch category {
		case "network":
			if !networkGrantWithinRequest(value, requested[category]) {
				return fmt.Errorf("%w: network permissions exceed the request", ErrBadRequest)
			}
		case "fileSystem":
			if !fileSystemGrantWithinRequest(value, requested[category]) {
				return fmt.Errorf("%w: file system permissions exceed the request", ErrBadRequest)
			}
		default:
			return fmt.Errorf("%w: unsupported permission category %q", ErrBadRequest, category)
		}
	}
	return nil
}

func networkGrantWithinRequest(grant, request any) bool {
	if grant == nil {
		return true
	}
	g, ok := grant.(map[string]any)
	if !ok {
		return false
	}
	r, _ := request.(map[string]any)
	for key, value := range g {
		if key != "enabled" {
			return false
		}
		if value != nil {
			enabled, ok := value.(bool)
			requestedEnabled, _ := r[key].(bool)
			if !ok || (enabled && !requestedEnabled) {
				return false
			}
		}
	}
	return true
}

func fileSystemGrantWithinRequest(grant, request any) bool {
	if grant == nil {
		return true
	}
	g, ok := grant.(map[string]any)
	if !ok {
		return false
	}
	r, _ := request.(map[string]any)
	var hasEntries bool
	for key, value := range g {
		switch key {
		case "read", "write", "entries":
			if value == nil {
				continue
			}
			isEntry := key == "entries"
			entries, ok := value.([]any)
			requestedEntries, _ := r[key].([]any)
			if !ok || !requestedFileSystemEntries(entries, requestedEntries, isEntry) {
				return false
			}
			hasEntries = hasEntries || len(entries) != 0
		case "globScanMaxDepth":
			if value == nil {
				continue
			}
			depth, ok := value.(float64)
			if !ok || depth < 1 || depth > 1<<53-1 || depth != math.Trunc(depth) ||
				!reflect.DeepEqual(value, r[key]) {
				return false
			}
		default:
			return false
		}
	}

	if hasEntries {
		// Subsetting grants cannot drop a denial or change the depth at which
		// glob rules apply, including patterns that act as denials.
		if !reflect.DeepEqual(g["globScanMaxDepth"], r["globScanMaxDepth"]) {
			return false
		}
		entries, _ := g["entries"].([]any)
		requestedEntries, _ := r["entries"].([]any)
		for _, value := range requestedEntries {
			entry, _ := value.(map[string]any)
			if entry["access"] == "deny" && !containsJSONValue(entries, value) {
				return false
			}
		}
	}
	return true
}

func requestedFileSystemEntries(granted, requested []any, structured bool) bool {
	for _, value := range granted {
		if structured {
			entry, ok := value.(map[string]any)
			if !ok {
				return false
			}
			switch entry["access"] {
			case "read", "write", "deny":
			default:
				return false
			}
			if path, ok := entry["path"].(map[string]any); !ok || len(path) == 0 {
				return false
			}
		} else {
			path, ok := value.(string)
			if !ok || strings.TrimSpace(path) == "" || !containsJSONValue(requested, value) {
				return false
			}
			continue
		}

		// Preserve the relative order of requested rules when selecting a subset.
		for len(requested) > 0 && !reflect.DeepEqual(requested[0], value) {
			requested = requested[1:]
		}
		if len(requested) == 0 {
			return false
		}
		requested = requested[1:]
	}
	return true
}

func containsJSONValue(values []any, value any) bool {
	for _, candidate := range values {
		if reflect.DeepEqual(candidate, value) {
			return true
		}
	}
	return false
}

// NormalizeQuestionAnswers checks the exact requested question IDs and produces
// the response shape accepted by the harness.
func NormalizeQuestionAnswers(payload, answer map[string]any) (map[string]map[string][]string, error) {
	answers, ok := answer["answers"].(map[string]any)
	if !ok || answers == nil {
		return nil, fmt.Errorf("%w: user input requires an answers object", ErrBadRequest)
	}

	questions, ok := payload["questions"].([]any)
	if !ok || len(questions) != len(answers) {
		return nil, fmt.Errorf("%w: answers must match the requested questions", ErrBadRequest)
	}

	normalized := make(map[string]map[string][]string, len(answers))
	for _, question := range questions {
		q, _ := question.(map[string]any)
		id, _ := q["id"].(string)
		if id == "" || normalized[id] != nil {
			return nil, fmt.Errorf("%w: invalid question ID %q", ErrBadRequest, id)
		}

		entry, _ := answers[id].(map[string]any)
		values, ok := entry["answers"].([]any)
		if !ok || len(values) == 0 {
			return nil, fmt.Errorf("%w: expected answers for question %q", ErrBadRequest, id)
		}
		texts := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("%w: invalid answer for question %q", ErrBadRequest, id)
			}
			texts = append(texts, text)
		}
		normalized[id] = map[string][]string{"answers": texts}
	}
	return normalized, nil
}
