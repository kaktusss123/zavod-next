package atlassian

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	customSchemaEpicLink    = "com.pyxis.greenhopper.jira:gh-epic-link"
	customSchemaEpicName    = "com.pyxis.greenhopper.jira:gh-epic-label"
	customSchemaParentLink  = "com.atlassian.jpo:jpo-custom-field-parent"
	customSchemaStoryPoints = "com.pyxis.greenhopper.jira:jsw-story-points"
	customSchemaSprint      = "com.pyxis.greenhopper.jira:gh-sprint"
	customSchemaFloat       = "com.atlassian.jira.plugin.system.customfieldtypes:float"

	maxDiscoveredCustomFields = 4
)

var (
	customFieldIDPattern = regexp.MustCompile(`^customfield_([1-9][0-9]{0,11})$`)
	dcSprintKVBoundary   = regexp.MustCompile(`,([a-zA-Z][a-zA-Z0-9]*)=`)
)

type SprintRef struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state,omitempty"`
	BoardID   int    `json:"boardId,omitempty"`
	BoardName string `json:"boardName,omitempty"`
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
}

type jiraFieldMap struct {
	epicLinkIDs    []string
	epicNameIDs    []string
	parentLinkIDs  []string
	storyPointsIDs []string
	sprintIDs      []string
}

func (m jiraFieldMap) requestIDs() []string {
	total := len(m.epicLinkIDs) + len(m.epicNameIDs) + len(m.parentLinkIDs) + len(m.storyPointsIDs) + len(m.sprintIDs)
	if total == 0 {
		return nil
	}
	seen := make(map[string]struct{}, total)
	out := make([]string, 0, total)
	for _, group := range [][]string{m.epicLinkIDs, m.epicNameIDs, m.parentLinkIDs, m.storyPointsIDs, m.sprintIDs} {
		for _, id := range group {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

type jiraFieldMeta struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Custom bool   `json:"custom"`
	Schema struct {
		Type   string `json:"type"`
		Custom string `json:"custom"`
	} `json:"schema"`
}

func (s *Service) jiraFields(ctx context.Context, c *connection) (jiraFieldMap, error) {
	c.fieldsMu.Lock()
	if c.fieldsReady {
		cached := c.fields
		c.fieldsMu.Unlock()
		return cached, nil
	}
	c.fieldsMu.Unlock()

	var raw []jiraFieldMeta
	err := s.request(ctx, c, "/rest/api/2/field", nil, nil, &raw)
	if err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return jiraFieldMap{}, err
		}
		// Cache empty discovery only for permanent endpoint unavailability (403/404);
		// transient failures degrade gracefully without poisoning future calls.
		if errors.Is(err, errUnavailable) {
			c.fieldsMu.Lock()
			if !c.fieldsReady {
				c.fieldsReady = true
			}
			c.fieldsMu.Unlock()
		}
		return jiraFieldMap{}, nil
	}

	discovered := classifyJiraFields(raw)
	c.fieldsMu.Lock()
	if !c.fieldsReady {
		c.fields = discovered
		c.fieldsReady = true
	}
	cached := c.fields
	c.fieldsMu.Unlock()
	return cached, nil
}

func classifyJiraFields(fields []jiraFieldMeta) jiraFieldMap {
	var epicLinks, epicNames, parentLinks, jswPoints, floatPoints, sprints []string
	for _, f := range fields {
		id := strings.TrimSpace(f.ID)
		if !customFieldIDPattern.MatchString(id) {
			continue
		}
		schema := strings.TrimSpace(f.Schema.Custom)
		name := strings.TrimSpace(f.Name)
		switch schema {
		case customSchemaEpicLink:
			epicLinks = append(epicLinks, id)
		case customSchemaEpicName:
			epicNames = append(epicNames, id)
		case customSchemaParentLink:
			parentLinks = append(parentLinks, id)
		case customSchemaStoryPoints:
			jswPoints = append(jswPoints, id)
		case customSchemaSprint:
			sprints = append(sprints, id)
		case customSchemaFloat:
			if strings.EqualFold(name, "Story Points") || strings.EqualFold(name, "Story point estimate") {
				floatPoints = append(floatPoints, id)
			}
		}
	}
	points := append(sortAndCapFieldIDs(jswPoints), sortAndCapFieldIDs(floatPoints)...)
	if len(points) > maxDiscoveredCustomFields {
		points = points[:maxDiscoveredCustomFields]
	}
	return jiraFieldMap{
		epicLinkIDs:    sortAndCapFieldIDs(epicLinks),
		epicNameIDs:    sortAndCapFieldIDs(epicNames),
		parentLinkIDs:  sortAndCapFieldIDs(parentLinks),
		storyPointsIDs: points,
		sprintIDs:      sortAndCapFieldIDs(sprints),
	}
}

func sortAndCapFieldIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	slices.SortFunc(ids, func(a, b string) int {
		na, _ := customFieldNum(a)
		nb, _ := customFieldNum(b)
		return cmp.Compare(na, nb)
	})
	ids = slices.Compact(ids)
	if len(ids) > maxDiscoveredCustomFields {
		ids = ids[:maxDiscoveredCustomFields]
	}
	return ids
}

func customFieldNum(id string) (uint64, bool) {
	m := customFieldIDPattern.FindStringSubmatch(id)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func epicChildrenJQL(c *connection, fmap jiraFieldMap, epicKey string) string {
	if c.Edition == cloud {
		return `parent = "` + epicKey + `"`
	}
	if len(fmap.epicLinkIDs) == 0 {
		return `"Epic Link" = "` + epicKey + `"`
	}
	parts := make([]string, 0, len(fmap.epicLinkIDs))
	for _, id := range fmap.epicLinkIDs {
		if m := customFieldIDPattern.FindStringSubmatch(id); m != nil {
			parts = append(parts, `cf[`+m[1]+`] = "`+epicKey+`"`)
		}
	}
	if len(parts) == 0 {
		return `"Epic Link" = "` + epicKey + `"`
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func isEpicIssue(it jiraIssueType, epicName string) bool {
	if it.HierarchyLevel != nil && *it.HierarchyLevel == 1 {
		return true
	}
	if strings.TrimSpace(epicName) != "" {
		return true
	}
	name := strings.TrimSpace(it.Name)
	return strings.EqualFold(name, "Epic") || strings.EqualFold(name, "Эпик")
}

func extractCustomString(raw map[string]json.RawMessage, ids []string) string {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(val, &s) == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// extractCustomIssueKey extracts a canonical Jira issue key from either a plain
// string custom field (gh-epic-link, DC Parent Link) or an object wrapper
// (Advanced Roadmaps / JPO Parent Link {"key":...} or {"data":{"key":...}}).
func extractCustomIssueKey(raw map[string]json.RawMessage, ids []string) string {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(val, &s) == nil {
			key := strings.ToUpper(strings.TrimSpace(s))
			if domain.JiraProjectKey(key) != "" {
				return key
			}
			continue
		}
		var obj struct {
			Key  string `json:"key"`
			Data struct {
				Key string `json:"key"`
			} `json:"data"`
		}
		if json.Unmarshal(val, &obj) == nil {
			for _, candidate := range []string{obj.Key, obj.Data.Key} {
				key := strings.ToUpper(strings.TrimSpace(candidate))
				if domain.JiraProjectKey(key) != "" {
					return key
				}
			}
		}
	}
	return ""
}

func extractCustomFloat(raw map[string]json.RawMessage, ids []string) *float64 {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var n float64
		if json.Unmarshal(val, &n) == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			return &n
		}
	}
	return nil
}

// extractCustomSprints decodes Jira Software gh-sprint custom field values in both
// Jira Cloud JSON object form and Jira Data Center Java Sprint.toString() form.
func extractCustomSprints(raw map[string]json.RawMessage, ids []string) []SprintRef {
	seen := make(map[int]struct{})
	var out []SprintRef
	add := func(s SprintRef) {
		if s.ID <= 0 || s.Name == "" {
			return
		}
		if _, dup := seen[s.ID]; dup {
			return
		}
		seen[s.ID] = struct{}{}
		s.State = strings.ToLower(strings.TrimSpace(s.State))
		out = append(out, s)
	}
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var list []json.RawMessage
		if json.Unmarshal(val, &list) != nil {
			continue
		}
		for _, elem := range list {
			var str string
			if json.Unmarshal(elem, &str) == nil {
				if parsed, ok := parseDataCenterSprintString(str); ok {
					add(parsed)
				}
				continue
			}
			var obj struct {
				ID            int    `json:"id"`
				Name          string `json:"name"`
				State         string `json:"state"`
				BoardID       int    `json:"boardId"`
				OriginBoardID int    `json:"originBoardId"`
				StartDate     string `json:"startDate"`
				EndDate       string `json:"endDate"`
			}
			if json.Unmarshal(elem, &obj) == nil && obj.ID > 0 {
				boardID := obj.BoardID
				if boardID <= 0 {
					boardID = obj.OriginBoardID
				}
				add(SprintRef{
					ID:        obj.ID,
					Name:      strings.TrimSpace(obj.Name),
					State:     obj.State,
					BoardID:   boardID,
					StartDate: strings.TrimSpace(obj.StartDate),
					EndDate:   strings.TrimSpace(obj.EndDate),
				})
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	stateRank := func(state string) int {
		switch state {
		case "active":
			return 0
		case "future":
			return 1
		default:
			return 2
		}
	}
	slices.SortFunc(out, func(a, b SprintRef) int {
		if r := cmp.Compare(stateRank(a.State), stateRank(b.State)); r != 0 {
			return r
		}
		return cmp.Compare(b.ID, a.ID)
	})
	if len(out) > maxLinkedItems {
		out = out[:maxLinkedItems]
	}
	return out
}

func parseDataCenterSprintString(s string) (SprintRef, bool) {
	open := strings.IndexByte(s, '[')
	closeIdx := strings.LastIndexByte(s, ']')
	if open < 0 || closeIdx <= open+1 {
		return SprintRef{}, false
	}
	inner := s[open+1 : closeIdx]
	matches := dcSprintKVBoundary.FindAllStringSubmatchIndex(inner, -1)
	starts := make([]int, 0, len(matches)+1)
	starts = append(starts, 0)
	for _, m := range matches {
		starts = append(starts, m[0]+1)
	}
	var out SprintRef
	for i, start := range starts {
		end := len(inner)
		if i+1 < len(starts) {
			end = starts[i+1] - 1
		}
		part := inner[start:end]
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "<null>" {
			v = ""
		}
		switch strings.TrimSpace(k) {
		case "id":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				out.ID = n
			}
		case "rapidViewId":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				out.BoardID = n
			}
		case "state":
			out.State = strings.ToLower(v)
		case "name":
			out.Name = v
		case "startDate":
			out.StartDate = v
		case "endDate":
			out.EndDate = v
		}
	}
	if out.ID <= 0 || out.Name == "" {
		return SprintRef{}, false
	}
	return out, true
}

// hasAmbiguousUnparenthesizedOR reports whether a Jira text search query mixes
// top-level Lucene OR with implicit or explicit AND outside parentheses. In
// Jira's Lucene QueryParser (default AND), "service a OR b" parses as
// "+service (SHOULD a) (SHOULD b)", silently ignoring a and b.
func hasAmbiguousUnparenthesizedOR(text string) bool {
	type tokenKind int
	const (
		tokTerm tokenKind = iota
		tokOR
		tokAND
		tokNOT
	)
	var tokens []tokenKind
	inQuote := false
	parenDepth := 0
	inToken := false
	for i := 0; i < len(text); {
		b := text[i]
		if inQuote {
			if b == '\\' && i+1 < len(text) {
				i += 2
				continue
			}
			if b == '"' {
				inQuote = false
			}
			i++
			continue
		}
		if parenDepth > 0 {
			switch b {
			case '"':
				inQuote = true
			case '(':
				parenDepth++
			case ')':
				parenDepth--
			}
			i++
			continue
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			inToken = false
			i++
		case '"':
			inQuote = true
			if !inToken {
				tokens = append(tokens, tokTerm)
				inToken = true
			}
			i++
		case '(':
			parenDepth = 1
			if !inToken {
				tokens = append(tokens, tokTerm)
				inToken = true
			}
			i++
		case ')':
			i++
		default:
			start := i
			for i < len(text) {
				c := text[i]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '"' || c == '(' || c == ')' {
					break
				}
				i++
			}
			word := text[start:i]
			switch word {
			case "OR", "||":
				tokens = append(tokens, tokOR)
				inToken = false
			case "AND", "&&":
				tokens = append(tokens, tokAND)
				inToken = false
			case "NOT":
				tokens = append(tokens, tokNOT)
				inToken = false
			default:
				if !inToken {
					tokens = append(tokens, tokTerm)
					inToken = true
				}
			}
		}
	}
	hasOR := false
	hasAND := false
	hasImplicitAND := false
	prevWasTerm := false
	for _, tok := range tokens {
		switch tok {
		case tokOR:
			hasOR = true
			prevWasTerm = false
		case tokAND:
			hasAND = true
			prevWasTerm = false
		case tokNOT:
			// Unary prefix NOT does not reset a preceding implicit-AND boundary:
			// "A NOT B OR C" still mixes implicit AND with OR.
		case tokTerm:
			if prevWasTerm {
				hasImplicitAND = true
			}
			prevWasTerm = true
		}
	}
	return hasOR && (hasAND || hasImplicitAND)
}
