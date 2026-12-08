package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// MayContainSecretMarkerBytes is a lossless byte prefilter for JSON payloads
// that could contain an "isSecret" or "is_secret" object key, including keys
// encoded with \uXXXX escapes or nested inside a JSON string literal.
func MayContainSecretMarkerBytes(raw []byte) bool {
	return bytes.Contains(raw, []byte("isSecret")) ||
		bytes.Contains(raw, []byte("is_secret")) ||
		bytes.Contains(raw, []byte(`\u`))
}

// HasSecretMarkerJSON reports whether raw is a valid JSON value containing a
// structural boolean true for key "isSecret" or "is_secret" anywhere in nested
// objects or arrays. It decodes numbers with UseNumber so valid large JSON
// numbers in sibling fields do not prevent marker detection. Empty, malformed,
// or trailing-garbage inputs return false.
func HasSecretMarkerJSON(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !MayContainSecretMarkerBytes(trimmed) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return false
	}
	return HasSecretMarkerValue(value)
}

// HasSecretMarkerValue reports whether an already-decoded JSON value contains
// a structural boolean true for key "isSecret" or "is_secret" anywhere in
// nested objects or arrays.
func HasSecretMarkerValue(v any) bool {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			if (k == "isSecret" || k == "is_secret") && isTrueBool(child) {
				return true
			}
			if HasSecretMarkerValue(child) {
				return true
			}
		}
	case []any:
		for _, item := range node {
			if HasSecretMarkerValue(item) {
				return true
			}
		}
	}
	return false
}

func isTrueBool(v any) bool {
	marked, ok := v.(bool)
	return ok && marked
}
