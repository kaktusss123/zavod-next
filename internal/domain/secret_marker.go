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
		containsSecretMarkerUnicodeEscape(raw)
}

// containsSecretMarkerUnicodeEscape reports whether raw contains a \u00XX
// escape whose decoded byte lies in 0x30..0x7f excluding '<' (0x3c) and '>'
// (0x3e). That range covers every ASCII character that can appear in
// "isSecret"/"is_secret" as well as every character of a nested JSON \u00XX
// escape sequence ('\', 'u', '0'-'9', 'A'-'F', 'a'-'f'), keeping the prefilter
// lossless at arbitrary JSON string nesting depth while avoiding false
// positives on Go json.Marshal escapes (\u0026, \u003c, \u003e, control chars,
// and non-ASCII escapes).
func containsSecretMarkerUnicodeEscape(raw []byte) bool {
	for i := 0; i+6 <= len(raw); {
		rel := bytes.Index(raw[i:], []byte(`\u`))
		if rel < 0 {
			return false
		}
		pos := i + rel
		if pos+6 > len(raw) {
			return false
		}
		if raw[pos+2] == '0' && raw[pos+3] == '0' && isSecretMarkerHexByte(raw[pos+4], raw[pos+5]) {
			return true
		}
		i = pos + 2
	}
	return false
}

func isSecretMarkerHexByte(hi, lo byte) bool {
	h, okH := hexNibble(hi)
	l, okL := hexNibble(lo)
	if !okH || !okL {
		return false
	}
	b := (h << 4) | l
	return b >= 0x30 && b <= 0x7f && b != '<' && b != '>'
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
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
