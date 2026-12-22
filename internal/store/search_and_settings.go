package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	defaultSearchLimit    = 20
	maxSearchLimit        = 50
	maxSearchQueryChars   = 200
	maxSearchTokens       = 8
	maxSearchSnippetRunes = 160
)

var (
	_ domain.SessionSearchStore = (*Store)(nil)
	_ domain.NodeSettingsStore  = (*Store)(nil)
)

// buildFTS5PrefixQuery converts arbitrary user text into a safe FTS5 prefix
// query ("tok1"* "tok2"*) so punctuation, quotes, hyphens, and SQL operators
// can never trigger FTS5 syntax errors.
func buildFTS5PrefixQuery(raw string) (string, []string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	runes := []rune(trimmed)
	if len(runes) > maxSearchQueryChars {
		trimmed = string(runes[:maxSearchQueryChars])
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", nil
	}
	if len(fields) > maxSearchTokens {
		fields = fields[:maxSearchTokens]
	}

	parts := make([]string, 0, len(fields))
	tokens := make([]string, 0, len(fields))
	for _, field := range fields {
		clean := strings.TrimFunc(field, unicode.IsControl)
		clean = strings.TrimFunc(clean, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		if clean == "" {
			continue
		}
		escaped := strings.ReplaceAll(clean, `"`, `""`)
		parts = append(parts, `"`+escaped+`"*`)
		tokens = append(tokens, strings.ToLower(clean))
	}
	if len(parts) == 0 {
		return "", nil
	}
	return strings.Join(parts, " "), tokens
}

// SearchSessions performs a bounded FTS5 full-text search across non-deleted
// session titles and finalized messages, sanitizing every returned snippet
// against session secret projections so secret values never leak.
func (s *Store) SearchSessions(
	ctx context.Context,
	nodeID, rawQuery string,
	limit int,
	includeArchived bool,
) (domain.SessionSearchResult, error) {
	var res domain.SessionSearchResult
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		var searchErr error
		res, searchErr = s.searchSessionsTx(ctx, tx, q, nodeID, rawQuery, limit, maxSearchLimit, includeArchived)
		return searchErr
	})
	return res, err
}

func (s *Store) searchSessionsTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	nodeID, rawQuery string,
	limit, maxLimit int,
	includeArchived bool,
) (domain.SessionSearchResult, error) {
	trimmed := strings.TrimSpace(rawQuery)
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if maxLimit <= 0 {
		maxLimit = maxSearchLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	ftsQuery, lowerTokens := buildFTS5PrefixQuery(trimmed)
	if ftsQuery == "" {
		return domain.SessionSearchResult{
			Query: trimmed,
			Hits:  []domain.SessionSearchHit{},
		}, nil
	}

	// Keep top-3 hits per session inside SQL so one noisy session cannot crowd
	// out other sessions, while still allowing Go-side secret-stream filtering to
	// fall back to a public hit in the same session when rank #1 is a secret child.
	rawLimit := limit * 6
	if rawLimit < 60 {
		rawLimit = 60
	}
	maxRaw := max(300, maxLimit*3)
	if rawLimit > maxRaw {
		rawLimit = maxRaw
	}

	const searchSQL = `
WITH raw_hits AS (
	SELECT
		f.session_id,
		f.stream_id,
		f.seq,
		f.turn_id,
		f.role,
		f.content,
		s.title,
		s.harness,
		s.status,
		s.archived_at,
		s.updated_at,
		CASE WHEN f.role = 'title' THEN 1 ELSE 0 END AS role_rank,
		bm25(session_search_fts) AS fts_rank
	FROM session_search_fts f
	JOIN sessions s ON s.id = f.session_id
	WHERE session_search_fts MATCH ?
	  AND s.deleted_at IS NULL
	  AND s.kind <> 'subagent'
	  AND (? = 1 OR s.archived_at IS NULL)
	  AND (
	      f.stream_id = ''
	      OR (
	          NOT EXISTS (
	              SELECT 1
	              FROM session_secret_child_streams scs
	              WHERE scs.session_id = f.session_id
	                AND scs.child_stream_id = f.stream_id
	          )
	          AND NOT EXISTS (
	              SELECT 1
	              FROM stream_events stm
	              JOIN stream_events te
	                ON te.session_id = stm.session_id
	               AND te.stream_id = stm.stream_id
	               AND te.turn_id = stm.turn_id
	               AND te.kind = 'tool_call'
	              WHERE stm.session_id = f.session_id
	                AND stm.secret_tool_call_id <> ''
	                AND json_valid(te.payload_json)
	                AND json_extract(te.payload_json, '$.toolCallId') = stm.secret_tool_call_id
	                AND CAST(json_extract(te.payload_json, '$.childStreamId') AS TEXT) = f.stream_id
	          )
	      )
	  )
),
matched AS (
	SELECT
		session_id,
		stream_id,
		seq,
		turn_id,
		role,
		content,
		title,
		harness,
		status,
		archived_at,
		updated_at,
		role_rank,
		fts_rank,
		ROW_NUMBER() OVER (
			PARTITION BY session_id
			ORDER BY role_rank ASC, fts_rank ASC, seq DESC
		) AS rn
	FROM raw_hits
)
SELECT
	session_id,
	stream_id,
	seq,
	turn_id,
	role,
	content,
	title,
	harness,
	status,
	archived_at,
	updated_at
FROM matched
WHERE rn <= 3
ORDER BY rn ASC, role_rank ASC, fts_rank ASC, updated_at DESC
LIMIT ?`

	includeArchivedInt := 0
	if includeArchived {
		includeArchivedInt = 1
	}

	rows, err := tx.QueryContext(ctx, searchSQL, ftsQuery, includeArchivedInt, rawLimit)
	if err != nil {
		return domain.SessionSearchResult{}, fmt.Errorf("fts5 search sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type rawCandidate struct {
		sessionID  string
		streamID   string
		seq        int64
		turnID     string
		role       string
		content    string
		title      string
		harness    string
		status     string
		archivedAt sql.NullString
		updatedAt  string
	}
	candidates := make([]rawCandidate, 0, min(rawLimit, 64))
	for rows.Next() {
		var c rawCandidate
		if err := rows.Scan(
			&c.sessionID,
			&c.streamID,
			&c.seq,
			&c.turnID,
			&c.role,
			&c.content,
			&c.title,
			&c.harness,
			&c.status,
			&c.archivedAt,
			&c.updatedAt,
		); err != nil {
			return domain.SessionSearchResult{}, fmt.Errorf("scan search hit: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return domain.SessionSearchResult{}, fmt.Errorf("iterate search hits: %w", err)
	}

	secretCache := make(map[string]secretProjectionState)
	seenSessions := make(map[string]struct{}, limit)
	hits := make([]domain.SessionSearchHit, 0, min(limit, len(candidates)))

	for _, c := range candidates {
		if len(hits) >= limit {
			break
		}
		if _, dup := seenSessions[c.sessionID]; dup {
			continue
		}

		secrets, loaded := secretCache[c.sessionID]
		if !loaded {
			var secErr error
			secrets, secErr = s.loadSecretProjectionTx(ctx, q, c.sessionID, true)
			if secErr != nil {
				return domain.SessionSearchResult{}, secErr
			}
			secretCache[c.sessionID] = secrets
		}
		if c.streamID != "" {
			if _, isSecretStream := secrets.secretChildStreams[c.streamID]; isSecretStream {
				continue
			}
		}
		if domain.HasSecretMarkerJSON([]byte(c.content)) {
			continue
		}

		updatedAt, _ := parseTime(c.updatedAt)
		seenSessions[c.sessionID] = struct{}{}
		hits = append(hits, domain.SessionSearchHit{
			NodeID:    nodeID,
			SessionID: c.sessionID,
			Title:     c.title,
			Harness:   c.harness,
			Status:    domain.SessionStatus(c.status),
			Archived:  c.archivedAt.Valid && strings.TrimSpace(c.archivedAt.String) != "",
			Seq:       c.seq,
			TurnID:    c.turnID,
			Role:      c.role,
			Snippet:   extractSearchSnippet(c.content, lowerTokens),
			UpdatedAt: updatedAt,
		})
	}
	return domain.SessionSearchResult{
		Query: trimmed,
		Hits:  hits,
	}, nil
}

func extractSearchSnippet(text string, lowerTokens []string) string {
	normalized := strings.Join(strings.Fields(text), " ")
	if normalized == "" {
		return ""
	}
	runes := []rune(normalized)
	if len(runes) <= maxSearchSnippetRunes {
		return normalized
	}

	lowerRunes := []rune(strings.ToLower(normalized))
	matchPos := -1
	for _, tok := range lowerTokens {
		tokRunes := []rune(tok)
		if idx := indexRunes(lowerRunes, tokRunes); idx >= 0 {
			matchPos = idx
			break
		}
	}

	start := 0
	if matchPos > 48 {
		start = matchPos - 48
	}
	end := start + maxSearchSnippetRunes
	if end > len(runes) {
		end = len(runes)
		start = max(0, end-maxSearchSnippetRunes)
	}

	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(strings.TrimSpace(string(runes[start:end])))
	if end < len(runes) {
		b.WriteString("…")
	}
	return b.String()
}

func indexRunes(hay, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(hay) {
		return -1
	}
	for i := 0; i <= len(hay)-len(needle); i++ {
		matched := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// GetNodeSettings reads the singleton versioned node settings row, returning
// defaults with Version 0 when no settings have been persisted yet.
func (s *Store) GetNodeSettings(ctx context.Context) (domain.NodeSettingsState, error) {
	state := domain.NodeSettingsState{
		Version:  0,
		Settings: domain.DefaultNodeSettings(),
	}

	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, _ *db.Queries) error {
		var version int64
		var rawJSON, updatedAtStr string
		err := tx.QueryRowContext(ctx, `SELECT version, settings_json, updated_at FROM node_settings WHERE id = 1`).
			Scan(&version, &rawJSON, &updatedAtStr)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read node_settings: %w", err)
		}
		var parsed domain.NodeSettings
		if len(strings.TrimSpace(rawJSON)) > 0 {
			if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
				return fmt.Errorf("decode node_settings: %w", err)
			}
		}
		normalized, err := domain.ValidateAndNormalizeNodeSettings(parsed)
		if err != nil {
			return err
		}
		state.Version = version
		state.Settings = normalized
		if ts, parseErr := parseTime(updatedAtStr); parseErr == nil && !ts.IsZero() {
			state.UpdatedAt = &ts
		}
		return nil
	})
	return state, err
}

// UpdateNodeSettings atomically validates expectedVersion and stores normalized
// node settings, returning ErrConflict on optimistic version mismatch.
func (s *Store) UpdateNodeSettings(
	ctx context.Context,
	expectedVersion int64,
	settings domain.NodeSettings,
) (domain.NodeSettingsState, error) {
	if expectedVersion < 0 {
		return domain.NodeSettingsState{}, fmt.Errorf("%w: expectedVersion must be non-negative", domain.ErrBadRequest)
	}
	normalized, err := domain.ValidateAndNormalizeNodeSettings(settings)
	if err != nil {
		return domain.NodeSettingsState{}, err
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return domain.NodeSettingsState{}, fmt.Errorf("marshal node_settings: %w", err)
	}

	var result domain.NodeSettingsState
	err = s.withWriterTxSQL(ctx, func(tx *sql.Tx, _ *db.Queries) error {
		var currentVersion int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM node_settings WHERE id = 1`).Scan(&currentVersion)
		if errors.Is(err, sql.ErrNoRows) {
			currentVersion = 0
		} else if err != nil {
			return fmt.Errorf("read node_settings version: %w", err)
		}
		if currentVersion != expectedVersion {
			return fmt.Errorf("%w: node settings version conflict (expected %d, current %d)", domain.ErrConflict, expectedVersion, currentVersion)
		}

		nextVersion := currentVersion + 1
		now := s.now().UTC()
		nowStr := formatTime(now)
		if currentVersion == 0 {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO node_settings (id, version, settings_json, updated_at) VALUES (1, ?, ?, ?)`,
				nextVersion, string(raw), nowStr,
			); err != nil {
				return mapSQLiteErr(err, "insert node_settings")
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`UPDATE node_settings SET version = ?, settings_json = ?, updated_at = ? WHERE id = 1`,
				nextVersion, string(raw), nowStr,
			); err != nil {
				return mapSQLiteErr(err, "update node_settings")
			}
		}
		result = domain.NodeSettingsState{
			Version:   nextVersion,
			Settings:  normalized,
			UpdatedAt: &now,
		}
		return nil
	})
	return result, err
}
