package domain

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type SessionTaskSource string

const (
	SessionTaskSourceManual SessionTaskSource = "manual"
	SessionTaskSourceJira   SessionTaskSource = "jira"
)

// SessionTask represents the single primary task bound to a ZAVOD session (0..1).
// It is tracker-agnostic and decoupled from any external git-worktree tool.
type SessionTask struct {
	Key    string            `json:"key"`
	Title  string            `json:"title,omitempty"`
	URL    string            `json:"url,omitempty"`
	Source SessionTaskSource `json:"source,omitempty"`
}

// SessionTaskPatch sets or clears the session's primary task via PATCH.
// When Task is nil, the existing task binding is cleared.
type SessionTaskPatch struct {
	Task *SessionTask `json:"task,omitempty"`
}

// NormalizeSessionTask trims and validates a SessionTask payload.
func NormalizeSessionTask(in *SessionTask) (*SessionTask, error) {
	if in == nil {
		return nil, nil
	}
	key := strings.TrimSpace(in.Key)
	if key == "" || len(key) > 128 || strings.ContainsRune(key, '`') || strings.IndexFunc(key, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) >= 0 {
		return nil, fmt.Errorf("%w: task.key must be 1..128 non-whitespace characters without backticks", ErrBadRequest)
	}
	title := strings.TrimSpace(in.Title)
	if utf8.RuneCountInString(title) > 300 || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("%w: task.title must be at most 300 characters without control characters", ErrBadRequest)
	}
	rawURL := strings.TrimSpace(in.URL)
	if rawURL != "" {
		if len(rawURL) > 2048 || strings.IndexFunc(rawURL, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("%w: invalid task.url", ErrBadRequest)
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil {
			return nil, fmt.Errorf("%w: task.url must be a valid http(s) URL without credentials", ErrBadRequest)
		}
		rawURL = parsed.String()
	}
	source := SessionTaskSource(strings.TrimSpace(string(in.Source)))
	if source == "" {
		source = SessionTaskSourceManual
	}
	switch source {
	case SessionTaskSourceManual, SessionTaskSourceJira:
	default:
		return nil, fmt.Errorf("%w: unsupported task.source %q", ErrBadRequest, source)
	}
	return &SessionTask{
		Key:    key,
		Title:  title,
		URL:    rawURL,
		Source: source,
	}, nil
}

// Equal reports whether two optional SessionTask bindings carry identical fields.
func (t *SessionTask) Equal(other *SessionTask) bool {
	if t == nil || other == nil {
		return t == other
	}
	return t.Key == other.Key &&
		t.Title == other.Title &&
		t.URL == other.URL &&
		t.Source == other.Source
}
